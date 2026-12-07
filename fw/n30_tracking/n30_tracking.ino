#include <Adafruit_SSD1306.h>
#include <Preferences.h>
#include <RadioLib.h>
#include <TinyGPS++.h>
#include <esp_random.h>
#include <mbedtls/gcm.h>
#include <mbedtls/platform_util.h>
#include <time.h>

#include "device_config.h"
#include "tracking_wire.h"

static_assert(kAccount > 0 && kWorkspace > 0, "Set the assigned resource and workspace IDs in device_config.h");
constexpr uint32_t kMinSendIntervalMs = 5000;
constexpr int kGpsRx = 47;
SX1262 radio = new Module(8, 14, 12, 13);
Adafruit_SSD1306 oled(128, 64, &Wire, 21);
TinyGPSPlus uartGps;
TinyGPSPlus usbGps;
mbedtls_gcm_context cipher;
Preferences nonceStore;
bool displayReady;
bool radioReady;
bool sessionReady;
uint32_t lastFix;
uint32_t lastTx;
uint32_t counter;
uint32_t counterLimit;
uint8_t noncePrefix[3];
uint8_t meshSequence;
uint16_t localId;

#ifdef N30_JTAG_TEST
struct TrackingProbe {
  uint32_t radio;
  uint32_t oled;
  uint32_t session;
  uint32_t lastFix;
  uint32_t sent;
  char line[112];
};
extern "C" {
volatile TrackingProbe trackingProbe;
}
#endif

void screen(const char* title, uint32_t value = 0) {
  if (!displayReady) return;
  oled.clearDisplay();
  oled.setTextColor(SSD1306_WHITE);
  oled.setTextSize(1);
  oled.setCursor(0, 0);
  oled.println("ESP32 Node Mini");
  oled.print("Resource ");
  oled.println(kAccount);
  oled.setCursor(0, 32);
  oled.println(title);
  if (value) oled.println(value);
  oled.display();
}

int32_t degreesMinutes(const RawDegrees& value) {
  uint32_t minutes = (uint64_t(value.billionths) * 600000 + 500000000) / 1000000000;
  int32_t magnitude = value.deg * 1000000 + minutes;
  if (minutes == 600000) magnitude += 400000;
  return value.negative ? -magnitude : magnitude;
}

bool allocateNonce() {
  if (counter == counterLimit) {
    constexpr uint32_t block = 256;
    // Save the skipped range before using it, so a reboot cannot reuse a nonce.
    if (!nonceStore.begin("swl-radio")) return false;
    uint32_t previous = nonceStore.getUInt("nonce", 0);
    bool saved = previous <= UINT32_MAX - block &&
                 nonceStore.putUInt("nonce", previous + block) == sizeof(uint32_t);
    nonceStore.end();
    if (!saved) return false;
    counter = previous;
    counterLimit = previous + block;
  }
  ++counter;
  return true;
}

bool sendFix(const bond::Fix& fix) {
  auto packet = bond::trackingPacket(fix, kAccount, kWorkspace, meshSequence++, localId);
  // Bond EncryptedPacket, using its AES-256-GCM nonce and shortened tag.
  uint8_t encrypted[11 + sizeof(packet.data) + 8] = {0x0a, 7};
  memcpy(encrypted + 2, noncePrefix, sizeof(noncePrefix));
  if (!allocateNonce()) {
    sessionReady = false;
    return false;
  }
  for (unsigned i = 0; i < 4; ++i) encrypted[5 + i] = counter >> (8 * i);
  encrypted[9] = 0x12;
  encrypted[10] = packet.size + 8;
  if (mbedtls_gcm_crypt_and_tag(&cipher, MBEDTLS_GCM_ENCRYPT, packet.size, encrypted + 2,
                               7, nullptr, 0, packet.data, encrypted + 11,
                               8, encrypted + 11 + packet.size) != 0) return false;
  int result = radio.transmit(encrypted, 11 + packet.size + 8);
  Serial.printf("TrackingDelta source=%lu workspace=%lu fix=%lu lat_dm4=%ld lon_dm4=%ld radio=%d\n",
                (unsigned long)kAccount, (unsigned long)kWorkspace, (unsigned long)fix.timestamp,
                (long)fix.latitude, (long)fix.longitude, result);
  return result == RADIOLIB_ERR_NONE;
}

void consumeGps(TinyGPSPlus& gps, char input) {
  if (!gps.encode(input) || !gps.location.isUpdated() || !gps.location.isValid() ||
      !gps.date.isValid() || !gps.time.isValid() || gps.date.age() > 1500 ||
      gps.time.age() > 1500) return;
  tm stamp = {};
  stamp.tm_year = gps.date.year() - 1900;
  stamp.tm_mon = gps.date.month() - 1;
  stamp.tm_mday = gps.date.day();
  stamp.tm_hour = gps.time.hour();
  stamp.tm_min = gps.time.minute();
  stamp.tm_sec = gps.time.second();
  time_t fixTime = mktime(&stamp);
  bond::Fix fix{degreesMinutes(gps.location.rawLat()), degreesMinutes(gps.location.rawLng()),
                uint32_t(fixTime)};
  if (!sessionReady || !radioReady || fixTime < 946684800 || fix.timestamp <= lastFix ||
      (lastFix && millis() - lastTx < kMinSendIntervalMs)) return;
  lastTx = millis();
  if (sendFix(fix)) {
    lastFix = fix.timestamp;
    screen("Location sent", fix.timestamp);
#ifdef N30_JTAG_TEST
    trackingProbe.lastFix = lastFix;
    trackingProbe.sent++;
#endif
  } else {
    screen("Radio send failed");
  }
}

int hexNibble(char digit) {
  if (digit >= '0' && digit <= '9') return digit - '0';
  if (digit >= 'a' && digit <= 'f') return digit - 'a' + 10;
  return -1;
}

bool readHex(const char* text, uint8_t* output, size_t size) {
  if (strlen(text) != size * 2) return false;
  for (size_t i = 0; i < size; ++i) {
    int high = hexNibble(text[i * 2]);
    int low = hexNibble(text[i * 2 + 1]);
    if (high < 0 || low < 0) return false;
    output[i] = (high << 4) | low;
  }
  return true;
}

void command(const char* line) {
  if (!strcmp(line, "STATUS")) {
    Serial.printf("READY radio=%d oled=%d session=%d\n", radioReady, displayReady, sessionReady);
    return;
  }
  if (!strcmp(line, "STOP")) {
    sessionReady = false;
    mbedtls_gcm_free(&cipher);
    mbedtls_gcm_init(&cipher);
    screen("Stopped");
    return;
  }
  if (sessionReady) return;
  char keyHex[65] = {}, prefixHex[7] = {};
  unsigned id = 0;
  if (sscanf(line, "SESSION %64s %6s %u", keyHex, prefixHex, &id) != 3) return;
  uint8_t key[32] = {};
  sessionReady = id <= 2047 && readHex(keyHex, key, sizeof(key)) &&
                 readHex(prefixHex, noncePrefix, sizeof(noncePrefix)) &&
                 mbedtls_gcm_setkey(&cipher, MBEDTLS_CIPHER_ID_AES, key, 256) == 0;
  mbedtls_platform_zeroize(key, sizeof(key));
  mbedtls_platform_zeroize(keyHex, sizeof(keyHex));
  if (!sessionReady) return;
  localId = id;
  lastFix = 0;
  meshSequence = esp_random();
  screen("Waiting for GPS");
  Serial.println("SESSION ready");
}

void processLine(const char* line) {
  if (line[0] == '$') {
    for (size_t i = 0; line[i]; ++i) consumeGps(usbGps, line[i]);
    consumeGps(usbGps, '\n');
  } else {
    command(line);
  }
}

void setup() {
  Serial.begin(115200);
  Serial1.begin(9600, SERIAL_8N1, kGpsRx, -1);
  setenv("TZ", "UTC0", 1);
  tzset();
  mbedtls_gcm_init(&cipher);
  pinMode(36, OUTPUT);
  digitalWrite(36, LOW);
  delay(30);
  Wire.begin(17, 18);
  bool initialized = oled.begin(SSD1306_SWITCHCAPVCC, 0x3c, true, false);
  Wire.beginTransmission(0x3c);
  displayReady = Wire.endTransmission() == 0 && initialized;
  SPI.begin(9, 11, 10, 8);
  int result = radio.begin(kFrequencyMHz, kBandwidthKHz, kSpreadingFactor, 5, 0x12, 10, 9, 1.8);
  if (!result) result = radio.forceLDRO(kLowDataRateOptimize);
  if (!result) result = radio.setCRC(2);
  if (!result) result = radio.invertIQ(true);
  radioReady = result == RADIOLIB_ERR_NONE;
  screen(radioReady ? "Waiting for key" : "Radio init failed");
#ifdef N30_JTAG_TEST
  trackingProbe.radio = radioReady;
  trackingProbe.oled = displayReady;
#endif
}

void loop() {
  static char line[112];
  static size_t size;
  static bool overflow;
#ifdef N30_JTAG_TEST
  if (trackingProbe.line[0]) {
    char input[sizeof(trackingProbe.line)];
    for (size_t i = 0; i < sizeof(input); ++i) {
      input[i] = trackingProbe.line[i];
      trackingProbe.line[i] = 0;
    }
    input[sizeof(input) - 1] = 0;
    processLine(input);
    trackingProbe.session = sessionReady;
    mbedtls_platform_zeroize(input, sizeof(input));
  }
#endif
  while (Serial1.available()) consumeGps(uartGps, Serial1.read());
  while (Serial.available()) {
    char value = Serial.read();
    if (value == '\n' || value == '\r') {
      line[size] = 0;
      if (!overflow && size) processLine(line);
      mbedtls_platform_zeroize(line, sizeof(line));
      size = 0;
      overflow = false;
    } else if (size < sizeof(line) - 1) {
      line[size++] = value;
    } else {
      overflow = true;
    }
  }
  delay(5);
}
