# Meshnology N30 tracking firmware

The N30 firmware reads GPS fixes and sends one-point `TrackingDelta` payloads using Bond’s native low-speed mesh protocol. The receiving Node decodes the parcel and forwards it through its normal app connection. The N30’s OLED shows when it transmits a location. Native tracking broadcasts do not request a receipt.

## Hardware

- Meshnology N30 with a Heltec WiFi LoRa 32 V3 pinout, an ESP32-S3, an SX1262, and a 128 × 64 OLED. The build profile matches the tested board’s 16 MB flash. [Amazon listing](https://www.amazon.com/dp/B0FRS36YQK?ref=ppx_yo2ov_dt_b_fed_asin_title&th=1)
- An attached antenna and a receiving Bond Node whose low-speed channel matches the N30 configuration.
- An external 3.3 V UART GPS feeding NMEA at 9600 baud into GPIO47, with a shared ground, or a host streaming NMEA over USB. The N30 has no onboard GPS.

![Meshnology N30 handheld with its OLED and antenna beside a Bond Node on the bench](images/n30-bench.jpg)

## Build and flash

From the cookbook root, copy the configuration template and edit `device_config.h` with the assigned resource account ID, workspace ID, and the receiver’s low-speed radio settings. The example radio profile is the one used on the bench. Keep the local configuration outside version control.

```sh
cp fw/n30_tracking/device_config.example.h fw/n30_tracking/device_config.h
arduino-cli compile --profile n30 --build-path fw/n30_tracking/build fw/n30_tracking
arduino-cli upload --profile n30 --input-dir fw/n30_tracking/build \
  --port /dev/cu.usbmodemXXXX fw/n30_tracking
```

The Arduino profile pins the ESP32 platform and library versions. For the optional USB JTAG RAM probe used on the bench, compile with `--build-property compiler.cpp.extra_flags=-DN30_JTAG_TEST`. The ordinary build uses USB serial for provisioning.

## Provision and send

At 115200 baud over USB serial, send one newline-terminated line.

```text
SESSION <64 hex characters> <6 hex characters> <mesh-local-id>
```

The first field is the receiving Node’s active 32-byte traffic key in lowercase hex. If the workspace uses a rotation stamp, provision the derived traffic key. The second field is a lowercase, three-byte nonce prefix assigned to this transmitter and unique for the shared key. Use the assigned mesh local ID for V1 or `0` for a resource using a V0 mesh. Bond can change its operating mesh version on receipt of a valid V0 packet, so match the receiver’s mesh version.

The N30 replies with `SESSION ready`. The key stays in RAM and is cleared by `STOP` or reset. The packet counter is reserved in flash before use so resets don’t reuse a nonce. When a session is active, a valid new fix can transmit immediately, followed by at most one transmission every five seconds.

## Verify in Beam

```sh
tail -F ~/.somewear/beam/log/output.log |
  rg --line-buffered 'packageType=TrackingDelta|source_user_id|mesh_key_decrypt_radio'
```

For a delivered fix, look for `packageType=TrackingDelta`, `status=ParcelStatusDelivered`, and `channel=ParcelChannelRadio`. Check the resource account and workspace IDs in the receiving Node’s routing log. A decrypt error indicates radio reception without an authenticated location.

The initial bench test verified that the receiver heard the N30 on its normal low-speed channel. It used a throwaway key and did not verify delivery with an active workspace key.
