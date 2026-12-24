# Creality Bridge API reference

Use [the mode table](operating-modes.md) to see which listeners and workers run together. Print and Cloud both use `get` and `set` envelopes. Their parameter names differ. Backend profiles and CFG options limit which operations are available.

## Touchscreen and local management

The touchscreen uses K2 System at `/run/k2-unlocked/system.sock` for the master switch only. It calls `service.get` for `k2-creality-bridge` to read `enabled` and `running`. With `service.set`, turning on uses `enable` and `start`. Turning off uses `stop` and `disable`. The touchscreen checks the resulting state.

While Bridge is running in managed mode, the touchscreen opens `/run/k2-unlocked/creality-bridge/control.sock` directly. OpenRC assigns the runtime directory to `creality-bridge:touchscreen` with mode `2710`. The socket inherits the touchscreen group and uses mode `0660`. This gives the touchscreen access to the socket without access to the private credentials directory.

Send one ASCII command terminated by a newline per Unix stream connection. Bridge serializes commands, replies with one JSON line and closes the connection.

| Command | Effect |
| --- | --- |
| `status` | Read active features, saved registration and key availability. |
| `print.on` | Start configured LAN listeners and discovery. Waits for a private LAN address in automatic mode. |
| `print.off` | Close Print listeners and disconnect local viewers. |
| `cloud.on` | Acquire the saved session, open configured media access and start the MQTT worker. |
| `cloud.off` | Stop Cloud workers and media access while retaining credentials. |
| `register` | Import one key over HTTPS or reuse matching credentials. Cloud stays off after a new registration. |
| `delete` | Stop Cloud and remove local credentials and the media token. The touchscreen prompts before sending this command. |

Example reply after registration with only Print running

```json
{"print_enabled":true,"cloud_enabled":false,"registration":{"registered":true,"key_status":"missing"}}
```

The switches report active services. A running Cloud worker may still be connecting. `registered` means the saved credentials match the configured printer and region. It does not confirm broker acceptance. Key status is `available`, `missing`, `multiple` or `unavailable`. See [registration](https://k2unlocked.org/walkthrough-registration.html) for key handling.

| Optional `error` | How to handle it |
| --- | --- |
| `cleanup_needed` | Registration succeeded. Check the shared directory and remove the original imported key if present. |
| `already_registered`, `registration_failed`, `credentials_invalid`, `delete_failed` | Check the returned state, printer identity and private storage before retrying. |
| `print_start_failed`, `cloud_start_failed`, `settings_failed` | Check the relevant CFG settings, ports and state directory. The other feature can continue running. |
| `invalid_request` | Use a documented control command. |

The local `registration.diagnostic` command returns the sent MAC, HTTP status, and the last JSON registration response with credential fields redacted. Bridge keeps this diagnostic in memory until registration is deleted or the process restarts.

After a timeout, read status before repeating an action. The control protocol exposes no config, key material, file paths or general-purpose execution. No management commands are available via LAN WebSocket or MQTT.

## Creality Print

| Interface | Operation |
| --- | --- |
| mDNS UDP 5353 | Reply to service enumeration with `_creality._tcp.local.` when discovery is enabled. |
| HTTP `GET /info` | Printer identity. On the printer nginx forwards port 80 to 127.0.0.1:8081. Omitting `http_port` selects 80. |
| HTTP `POST /upload/{name}` | Upload multipart G-code using the `file` field. |
| HTTP `GET /downloads/thumbnail/{file}`, `GET /downloads/humbnail/{file}` | File thumbnails and timelapse covers. Both spellings are supported. |
| HTTP `GET /downloads/original/current_print_image.png` | Current job preview. |
| WebSocket `ws://{printer}:9999/` | Receive identity, request files, subscribe to status and issue printer commands. |
| HTTP TCP 8000 `POST /call/webrtc_local` | Exchange a local camera offer and answer when LAN camera access is enabled. |

HTTP reads also support HEAD. WebSocket requests have the form `{"method":"get","params":{"reqGcodeFile":1}}`. Responses use flat JSON objects.

| Method | Parameter keys | Purpose |
| --- | --- | --- |
| get | `reqGcodeFile`, `reqGcodeList` | List files. Only `reqGcodeFile:1` also subscribes the viewer to live updates. |
| get | `reqHistory`, `reqElapseVideoList` | History and timelapse catalog. |
| get | `boxsInfo`, `boxConfig` | CFS inventory and settings. |
| set | `opGcodeFile`, `pause`, `stop` | Start a local file using `printprt:`, pause, resume or cancel. Start accepts optional `enableSelfTest` with integer value `0` or `1`. |
| set | `nozzleTempControl`, `bedTempControl`, `boxTempControl` | Nozzle, bed and chamber targets. |
| set | `fan`, `fanCase`, `fanAuxiliary`, `lightSw`, `gcodeCmd` | Fan and light switches. LAN G-code accepts only supported M106 fan speeds. |
| set | `setFeedratePct`, `setFlowratePct` | Speed and flow overrides. |
| set | `autohome`, `setPosition` | Home or jog supported axes. |
| set | `feedInOrOut`, `refreshBox`, `modifyMaterial`, `boxConfig` | Load, unload, refresh RFID, edit materials or change CFS settings. |

See [LAN behavior and restrictions](creality-print/lan.md) for client formats, discovery and read-only mode.

## Creality Cloud

Bridge opens an outbound connection to `mqtt.crealitycloud.com` or `mqtt.crealitycloud.cn` using TCP 1883 or TLS 8883. The packaged template selects plaintext TCP. See [session settings](creality-cloud/session.md).

| MQTT topic under `v1/devices/me/` | Bridge behavior |
| --- | --- |
| `rpc/request/+` | Receive commands with numeric IDs. |
| `rpc/response/+` | Publish replies with matching IDs. Bridge also subscribes to this topic. |
| `attributes` | Publish identity and status, receive shared token updates. |
| `attributes/response/+` | Subscribe to attribute replies. |
| `telemetry` | Publish status samples. |

### Cloud RPC parameters

| Method | Parameter keys | Purpose |
| --- | --- | --- |
| get | `pFileList`, `reqGcodeFile`, `queryParseGCode` | Browse files or retrieve metadata and material requirements. |
| get | `getElapseInfor` with `pageNo` | Page through timelapse history. |
| get | `cfsList`, `cfsInfo`, `cId` | Inventory, settings and individual slot detail. |
| set | `print`, `sendFile` | Download and print or transfer only. Requires an allowed download host. |
| set | `opGcodeFile`, `reqGcodeFile`, `parseLocalGCodeFile`, `reNameGcode`, `deleteLocalFiles` | Start, rename, delete, list or inspect local files. |
| set | `pause`, `stop` | Pause, resume or cancel printing and stop a pending transfer. |
| set | `autohome`, `gcodeCmd` | Restricted homing and single-axis motion on an explicitly enabled stock-profile backend. |
| set | `nozzleTemp2`, `bedTemp2`, `boxTemp2` | Heater targets. |
| set | `fan`, `modelFanPct`, `caseFanPct`, `auxiliaryFanPct`, `led` | Fans and lighting. |
| set | `setFeedratePct`, `setFlowratePct` | Speed and flow overrides. |
| set | `feed`, `cRFIDRefresh`, `cId` with material fields | Load, unload, refresh RFID or edit a slot. |
| set | `cAutoFeed`, `cSelfTest`, `autoRefill` | CFS preferences. |
| set | `enableSelfTest`, `autoLeveling`, `chatteringOpt` | Stock-profile preparation options where supported. |
| set | `ctrlVideoFiles` | Upload or remove a timelapse. |
| set | `jwtToken`, `token`, `livestream`, `video` | Deliver media credentials or switch live video. |

See [field contracts](creality-cloud/field-contracts.md) for combinations and [Cloud messages](creality-cloud/README.md) for profile differences. An acknowledgment can precede the resulting physical change.

### Outbound HTTPS and video

| Operation | Purpose |
| --- | --- |
| `POST /api/cxy/v2/device/user/importDevice` | Register on demand, even with the Cloud switch off. |
| `POST /api/cxy/v2/device/user/localPrint` | Obtain a preview upload grant. |
| `POST /api/cxy/v2/device/preSubmitTimelapse` | Obtain video upload credentials. |
| `WSS /api/cxy/ws/webrtc/signal/push/{subject}` | Relay WebRTC signaling to the local camera service. |

Transfers also contact allowed download hosts and authorized storage endpoints for preview and video uploads.

### Cloud media

**Cloud can expose local files even when Print is off.** With a nonzero `media_port` (17128 in the packaged CFG), Bridge listens on all interfaces and serves HTTP GET and HEAD requests without client authentication. Restrict access to a trusted network. To disable it, set `media_port = 0` and restart Bridge. If you use timelapses or file previews, supply a reachable `media_base_url` or remove `timelapse_root` and disable both `timelapse_upload` and `file_previews`. Local media links that depend on it will no longer work.

| Path | Content |
| --- | --- |
| `/gcodes/{file}` | G-code and supported images. |
| `/downloads/video/{file}`, `/{timelapse_root}/{file}` | Timelapse clips and covers. |
| `/downloads/thumbnail/{file}`, `/downloads/humbnail/{file}` | Preview images. |
| `/{file}.mp4`, `/{file}.png` | Compatibility aliases for clips and previews. |

## Shared backend calls

Bridge calls these existing services. They are separate from the listeners above.

| Service | Method and path |
| --- | --- |
| Moonraker status | `GET /printer/objects/query`, `GET /server/history/list` |
| Print control | `POST /printer/print/start`, `/pause`, `/resume`, `/cancel` under the same print prefix |
| Commands and preparation | `POST /printer/gcode/script`, `GET` and `POST /printer/print/preparation_options` |
| Files | `GET /server/files/list`, `GET /server/files/metadata`, `POST /server/files/upload`, `POST /server/files/move` |
| File contents | `GET`, `HEAD` and `DELETE /server/files/{root}/{file}` |
| Native CFS | `POST /printer/box/api/info`, `POST /printer/box/api/profile`, `POST /printer/box/api/submit` |
| K2 Camera | `GET /api/capabilities`, WebSocket `/api/ws` |

## Long-running printer commands

Motion and print-start requests retain their result until Moonraker acknowledges
completion, with a four-minute action deadline. Status reads, quick settings,
print inspection, pause/resume and Stop retain the short backend timeout.
Stop invalidates queued and running Bridge action requests across LAN and Cloud
before asking Moonraker to cancel. Actions accepted after Stop finishes form a
new command sequence. An orderly LAN socket close allows already accepted
commands to finish; disabling the service cancels their request contexts.

If an accepted motion or print start loses its acknowledgment, Bridge reports
`Command result unknown; check printer state before retrying` (error code 504).
An uncertain result does not establish that Klipper cancelled the operation.
Bridge does not automatically retry it; Cloud duplicates of the same request ID
receive the recorded result. Check the shared printer status before issuing a
new request.
