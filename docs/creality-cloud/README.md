# Creality Cloud messaging

Creality Cloud uses MQTT for device commands and status. A command and its reply share a request ID. Telemetry and attributes carry printer state independently of command replies. Video has a separate signaling session.

This reference covers two message profiles. **Stock K2** describes messages observed on a K2 Plus. **TK** describes the key-file compatibility profile. A model label or a successful broker connection alone does not establish which payloads the app accepts. Use the profile verified for the session.

| Topic | What it covers |
| --- | --- |
| [Registration](registration.md) | How to download a TK file from the Creality Cloud app |
| [Sessions and MQTT topics](session.md) | Device credentials, topic directions, and delivery behavior |
| [Commands and replies](commands.md) | Request envelope, correlation, reply shapes, and example fields |
| [Request field contracts](field-contracts.md) | Required fields, value types, profile differences, and replies |
| [Replay fixtures](fixtures/README.md) | Ordered synthetic MQTT exchanges and transcript comparison |
| [Status and files](status-and-files.md) | Telemetry, attributes, CFS, and file-list messages |
| [Printer status and controls](printer-controls.md) | Job state, pause and stop, heaters, fans, light, and speed |
| [Print files and thumbnails](print-files.md) | Browse, prepare, start, transfer, and preview print files |
| [Timelapses](timelapses.md) | History, cover images, clip references, and upload |
| [CFS and spool holder](cfs.md) | Inventory, slot details, RFID, feed, and refill |
| [Video signaling](video-signaling.md) | Token delivery, signaling fields, and camera ownership |

Examples use synthetic values. This reference records known message formats and protocol behavior. Stock K2 and TK examples apply only to their stated profiles.

## Scope and verification

This reference describes known Creality Cloud exchanges and the limits of what we know. App-confirmed means the behavior was observed in a Creality Cloud client. PC-tested means the exchange was exercised with a simulated printer or media source. The two labels describe different kinds of evidence.

| Area | Verified behavior |
| --- | --- |
| Registration and session | Creality Cloud accepted the model-selecting TK import. Broker connection, telemetry acknowledgment, and token delivery were observed. |
| Printer controls | PC tests exercised job transitions, temperature targets, speed, fans, and light. Physical state changes require separate checks. |
| CFS | The app displayed simulated slot colors, filament levels, and box humidity. PC tests covered slot details, edits, RFID, feed, and refill paths. |
| Print files | The Cloud website showed local files with PNG previews. Cloud print download and submission were exercised with fixtures. |
| Timelapses and live video | Cloud playback and timelapse previews were confirmed in the app. PC tests covered upload, removal, and peer lifecycle. |

Mobile file thumbnails and download behavior, relay selection, and some dryer controls still need verification.
