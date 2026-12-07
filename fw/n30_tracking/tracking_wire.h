#pragma once

#include <stddef.h>
#include <stdint.h>
#include <string.h>

namespace bond {

struct Fix {
  int32_t latitude;
  int32_t longitude;
  uint32_t timestamp;
};

class SmallMessage {
 public:
  uint8_t data[96];
  size_t size = 0;

  void byte(uint8_t value) { data[size++] = value; }

  void varint(uint32_t value) {
    while (value >= 128) {
      byte(uint8_t(value) | 0x80);
      value >>= 7;
    }
    byte(value);
  }

  void signedVarint(int32_t value) {
    varint((uint32_t(value) << 1) ^ (value < 0 ? UINT32_MAX : 0));
  }

  void fixed32(uint32_t value) {
    for (unsigned i = 0; i < 4; ++i) byte(value >> (8 * i));
  }

  void integerField(uint8_t field, uint32_t value) {
    byte(field << 3);
    varint(value);
  }

  void field(uint8_t field, const SmallMessage& value) {
    byte((field << 3) | 2);
    vector(value);
  }

  void vector(const SmallMessage& value) {
    varint(value.size);
    memcpy(data + size, value.data, value.size);
    size += value.size;
  }
};

// A single base point uses the same TrackingDelta payload as the first FIX
// sent by Bond's GPS tracker. The receiving Node stamps the outer Parcel.
inline SmallMessage trackingPacket(const Fix& fix, uint32_t account, uint32_t workspace,
                                   uint8_t sequence, uint16_t localId) {
  SmallMessage location;
  location.signedVarint(fix.longitude);
  location.signedVarint(fix.latitude);
  location.fixed32(fix.timestamp);
  SmallMessage package;
  package.integerField(1, 9); // Package_TrackingDelta
  package.field(2, location);
  package.integerField(4, account);
  package.integerField(7, workspace);
  SmallMessage info;
  info.integerField(6, 2); // Parcel schema 1, bench backhaul disabled
  SmallMessage parcel;
  parcel.field(1, package);
  parcel.field(2, info);
  SmallMessage lossless;
  lossless.byte(0); // RadioLosslessHeader::Start
  lossless.byte(1); // one fragment
  lossless.byte(0); // PacketFlags::None
  lossless.vector(parcel);

  SmallMessage phy;
  // Postcard struct layout from Limon. Resources without a local ID use V0.
  if (localId) {
    phy.byte(1); // Header::V1
    phy.byte(1); // broadcast flag
    phy.varint(account);
    phy.varint(0); // broadcast encoded using the flag above
    phy.varint(localId);
    phy.byte(sequence);
    phy.byte(0);    // RSSI sum
    phy.byte(0x40); // TTL 4, distance 0
    phy.byte(0);    // backhaul score
    phy.byte(3);    // FloodType::NonReliable
    phy.byte(0);    // encoded neighbor count
    phy.byte(0);    // empty encoded neighbor vector
  } else {
    phy.byte(0); // Header::V0
    phy.varint(account);
    phy.varint(UINT32_MAX); // destination
    phy.varint(account);    // previous hop
    phy.varint(UINT32_MAX); // next hop
    phy.byte(sequence);
    phy.varint(0); // RSSI sum
    phy.byte(0);   // distance
    phy.byte(4);   // TTL
    phy.byte(0);   // source backhaul score
    phy.byte(0);   // previous-hop backhaul score
  }
  phy.vector(lossless);
  return phy;
}

} // namespace bond
