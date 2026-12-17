# Creality Cloud messaging

Creality Cloud uses MQTT for device commands and status. A command and its reply share a request ID. Telemetry and attributes carry printer state independently of command replies. Video has a separate signaling session.

This reference covers two message profiles. **Stock K2** describes messages observed on a K2 Plus. **TK** describes the key-file compatibility profile. A model label or a successful broker connection alone does not establish which payloads the app accepts. Use the profile verified for the session.

| Topic | What it covers |
| --- | --- |
| [Registration](registration.md) | Download a key, register on the touchscreen and manage Cloud access. |
| [Registration protocol](registration-protocol.md) | Manual import, request fields and issued credentials. |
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

See the [API reference](../api.md) for supported operations and the [verification guide](verification.md) for checks using synthetic data.
