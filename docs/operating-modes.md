# What runs in each mode

Print defaults to on with the packaged LAN section. Cloud defaults to off. The master switch controls the OpenRC service. When it is on, the touchscreen talks directly to Bridge for feature settings and registration. Print and Cloud share one Moonraker client while both are active.

| Component | Bridge off | Both features off | Print only | Cloud only | Both on |
| --- | --- | --- | --- | --- | --- |
| Bridge process and local control socket | Off | On | On | On | On |
| Moonraker client | Off | Off | On | On | On |
| Print HTTP and WebSocket | Off | Off | On | Off | On |
| mDNS discovery and local camera signaling | Off | Off | Configured | Off | Configured |
| MQTT session and Cloud status reporting | Off | Off | Off | On | On |
| HTTP media listener | Off | Off | Off | Configured | Configured |
| Cloud video, previews and transfers | Off | Off | Off | On demand | On demand |

“Configured” means the feature also needs its CFG option. “On demand” means a request or catalog entry can trigger work when the relevant capability is available. The table describes a successful start in managed mode. Discovery-only and read-only restrictions are described in [Print LAN settings](creality-print/lan.md).

With both features off, Bridge waits for a socket command. It can still import a key over HTTPS when you tap Register. Print alone polls for live status while a viewer subscribes. When Cloud has an active session, its status loop supplies Print viewers too. The camera service owns capture and streaming. The switches only control Bridge's access to it.

## Settings and state

| Path | Contents |
| --- | --- |
| `/mnt/UDISK/.k2-unlocked/printer_data/config/k2-unlocked-services/creality-bridge.cfg` | Editable settings. The exported TK file goes beside this file temporarily. |
| `/mnt/UDISK/.k2-unlocked/system/creality-bridge-state/` | Private credentials, media token and saved feature choices in `bridge-modes.json`. Keep this directory private to the service. |
| `/mnt/UDISK/.k2-unlocked/system/creality-bridge-state/lan-uploads/` | Temporary LAN G-code files. Bridge creates this directory when needed and removes the staging file when each request finishes. See [LAN upload storage](configuration.md#lan-upload-storage) to change the path. |
| `/run/k2-unlocked/creality-bridge/control.sock` | Local touchscreen connection while Bridge runs in managed mode. |

The packaged OpenRC service uses `-managed`. For standalone testing, `-lan-only` runs Print without Cloud and `-run` starts Cloud plus any configured LAN service. These manual modes bypass the feature switches and do not open the control socket.

## Reference

- [Packaged defaults and migration](configuration.md) and [registration](https://k2unlocked.org/walkthrough-registration.html)
- [API reference](api.md) and [Cloud message formats](creality-cloud/README.md)
- [Verification](creality-cloud/verification.md) and [printer emulator](../development_tools/printer_emulator/README.md)
