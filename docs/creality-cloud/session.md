# Sessions and MQTT topics

A Cloud session uses account-issued device credentials for the selected region. See [Registration](registration.md) for how to export the TK file. Treat the exported key, broker token, and video token as credentials and keep them out of fixtures and logs.

The printer-side client opens an outbound MQTT connection. The table shows message direction from the client's point of view.

| Direction | Topic | Purpose |
| --- | --- | --- |
| Receive | `v1/devices/me/rpc/request/<id>` | Cloud command or query |
| Send | `v1/devices/me/rpc/response/<id>` | Result for that request ID |
| Send | `v1/devices/me/attributes` | Device properties and state |
| Receive | `v1/devices/me/attributes/response/<id>` | Response to an attribute request |
| Receive, TK | `v1/devices/me/attributes` | Shared attributes, including video-token updates |
| Send, TK | `v1/devices/me/telemetry` | Telemetry array |
| Send, stock K2 | `v1/devices/me/telemetry/<sequence>` | Numbered telemetry publication |

The stock K2 Plus session used MQTT 3.1.1, a persistent session, a 10-second keepalive, and QoS 0. The TK compatibility profile uses a clean session, a 30-second keepalive, and QoS 1 for outgoing reports and RPC replies. A TK PUBACK confirms broker receipt. The stock numbered telemetry path can receive a separate application response on that same numbered topic.

Set `mqtt_transport` in `[cloud]` to `tcp` for plaintext TCP 1883 or `tls` for TLS 8883. Plaintext MQTT exposes session credentials and messages to observers on the network. Verify broker support before relying on TLS.

## Device identity

The bridge sends a client ID of `K2Unlocked-<registration-mac>` in MQTT CONNECT and uses the token issued at import as the username. A MAC-only client ID remains untested. See [TK import](registration-protocol.md#model-selecting-tk-import) for how Creality assigns the Cloud device ID.

The bridge publishes these fields on `v1/devices/me/attributes` after connecting.

| Fields | Value |
| --- | --- |
| `sn`, `deviceSn`, `productionSn`, `factorySn` | The bridge serial, `K2U-<MAC>`, with 12 uppercase hexadecimal MAC digits. The app displays it as **SN**. |
| `mac`, `macAddress` | The registration MAC in uppercase, colon-separated form. The app's MAC field stayed empty in the observed test with these attributes present. |
| `hostname` | `K2 Unlocked bridge`. |
| `netIP` | The advertised LAN address or configured media host and port. |

## Reconnect and message delivery

Bridge sends a fresh status snapshot after reconnect. It rejects retained RPC requests.

The MQTT keepalive and QoS determine transport behavior. A PUBACK confirms a delivery to the broker. A numbered telemetry response is an application message, and an RPC reply is correlated by its request topic suffix. A reconnect may redeliver a command, so delivery and execution are tracked separately. See [Duplicate requests and failures](commands.md#duplicate-requests-and-failures).
