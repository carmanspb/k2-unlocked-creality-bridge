# Creality Print LAN for K2 Plus

For desktop client instructions see [Connect your printer to Creality Print](connect.md).
On the printer, the [packaged defaults](../configuration.md) handle network selection.
For PC testing only, pin the emulator to a private address on your test host.

```ini
[lan]
bind = 192.168.1.25
http_port = 8081
discovery = true
camera = false
```

Use `-lan-only` for
standalone testing without Cloud credentials. Disable `camera` and set `discovery_only = true`
to limit Print to discovery and `/info`. For monitoring without uploads or
controls, remove `discovery_only` and set `read_only = true`. The desktop client
probes TCP 80 in HTTP mode. Configure a local forwarder to the packaged
HTTP port if needed. Binding directly to port 80 can require extra privileges.
The LAN endpoints accept native clients on the configured
interface. Keep that interface on a trusted network. Use a test printer identity
and a loopback or isolated test network for emulator runs.

## Wire contract

Native LAN WebSockets normally omit Origin. The Creality Print submission window sends `Origin: null` with a versioned `Creality-Slicer/v` User-Agent. The bridge accepts that combination on the LAN WebSocket only. This check cannot authenticate a client. Keep LAN access on a trusted network.

| Workflow | Protocol and bridge behavior |
| --- | --- |
| Discovery | The client multicasts an IPv4 DNS-SD PTR enumeration query to UDP 5353 and looks for `creality` in the answer. It probes the sender's IPv4 address. The bridge replies by unicast on the configured interface. |
| Manual IP | The preferred probe is HTTPS TCP 443 `/info`. The client also supports HTTP TCP 80 `/info`. The bridge supports HTTP mode and returns `model`, `mac`, `hostname`, and `modelVersion`. K2 Plus is `F008`. |
| Storage check | Send `{"method":"get","params":{"spaceInfo":1}}` over the LAN WebSocket. The bridge replies with, for example, `{"spaceInfo":{"canUseSize":64}}` for 64 MiB of [transfer capacity](../configuration.md#transfer-capacity). The LAN cap is 512 MiB. Unavailable storage returns a LAN error with code 503. |
| Device connection | HTTP-mode client opens `ws://printer:9999/`. Requests are `{"method":"get\|set","params":{...}}` and replies and status are flat JSON objects. The initialization GET contains `reqGcodeFile` and catalog and CFS keys. The bridge uses `reqGcodeFile` to identify a status consumer. An inventory-only request is a one-shot read. |
| Live status | `state` identifies job state and `deviceState` distinguishes idle, active and unavailable. `printProgress` is percent. `printJobTime` and `printLeftTime` are seconds. The latter is estimated using elapsed time and Moonraker file progress. `layer` and `TotalLayer` come from Moonraker. Current and target temperatures use separate fields such as `bedTemp0` and `targetBedTemp0`. Fan percentages, `lightSw`, and `boxsInfo.materialBoxs` come from the selected profile. The native CFS loaded slot or external spool is marked with `selected:1`. |
| Upload | HTTP multipart POST to TCP 80 `/upload/<encoded filename>` with a `file` part. After Moonraker accepts the file, clients with a `CrealityPrint/` User-Agent receive `{"code":0,"message":"OK"}`. Creality Print 7.3.4 checks for `OK` and then parses the same body as JSON. Other clients receive plain `OK`. Upload has a 512 MiB file limit. One LAN upload is admitted at a time; concurrent uploads receive HTTP 503 before their bodies are read or staged. |
| Local files and thumbnails | The catalog uses `retGcodeFileInfo2`. Creality Print sends `opGcodeFile: "deleteprt:<path>"` to remove a writable G-code file. The bridge protects the active or paused print and returns the updated catalog after removal. The desktop client constructs an HTTP URL under `/downloads/humbnail/`, retaining the legacy spelling. The bridge also serves `/downloads/thumbnail/` and `/downloads/original/current_print_image.png`. It resolves the thumbnail through Moonraker file metadata. |
| Print controls | A spool-holder print sends `opGcodeFile: "printprt:<path>"` with optional `enableSelfTest`. For both spool-holder and CFS jobs, `1` requests a fresh mesh for that job and `0` leaves calibration to the normal startup rules. The bridge accepts the slicer's `/usr/data/printer_data/gcodes/` and the stock K2's `/mnt/UDISK/printer_data/gcodes/` aliases. Pause and resume use `pause:1` and `pause:0`. Cancel uses `stop:1`. Stop from either client cancels and finishes any pending Cloud print transfer before forwarding cancellation to Moonraker, so that transfer cannot start a print afterward. Moonraker changes appear in the next status frame. |
| CFS print assignment | Creality Print and Orca's CrealityPrint host send `colorMatch` followed by `multiColorPrint` on the same WebSocket. The bridge binds the assignment to the file and consumes it once. It resolves the slicer's one-based tool labels and the selected CFS box and slot against the native Klipper inventory. |
| Heater and light controls | `nozzleTempControl`, `bedTempControl:{num:0,val:...}`, `boxTempControl`, and `lightSw` use the selected backend profile's commands and heater limits. The three fan switches and the desktop's bounded fan-speed commands use the same profile mappings. |
| Movement | The Device view sends `autohome` for XY or Z homing and `setPosition` for single-axis jogs. The bridge reports the homed state of each axis in `autohome` from Klipper’s `toolhead.homed_axes`. The bridge checks for a ready, inactive printer before issuing a jog or homing command. Klipper enforces axis limits and homing. |
| CFS controls | `feedInOrOut`, `refreshBox`, `modifyMaterial`, and `boxConfig` map to operations supported by the backend. K2 Unlocked uses the versioned CFS API. The bridge follows each accepted feed or retract request through Klipper’s result endpoint. It updates `feedState` during the operation and sends a terminal status or error so Creality Print clears the spinner. RFID refresh sends the desktop client’s `cmd: "refreshBox"` result after Klipper finishes. The active-low `materialDetector1` flag comes from the printhead filament sensor. Native slot details return the effective nozzle temperature after a material edit. |
| Errors | Rejected HTTP uploads return an HTTP error. Rejected WebSocket commands use the client-readable `err` object with `errcode`, `key`, and `value`. Bridge error codes and text are synthetic. Unsupported commands include print calibration flags and profile-specific operations that the configured backend cannot execute. |
| Records | `reqHistory:1` returns Moonraker's latest 100 history entries in `historyList` with filenames, timestamps, duration, and completion state. Creality Print sends `deleteHistory` with the selected job IDs. The bridge removes the records through Moonraker and returns the updated history. |
| Timelapse catalog | The Device tab sends `reqElapseVideoList:1` and expects a flat `elapseVideoList` with the clip name, video path, video name, size in bytes, start time, and duration. The bridge lists the configured Moonraker timelapse root. Creality Print removes a clip with `ctrlVideoFiles` using `cmd: "remove"`, an empty `printId`, and the listed `video` path as `file`. After Moonraker confirms removal, the bridge replies with the updated catalog. |
| Camera | The identity frame advertises `video:1` and `webrtcSupport:1` when LAN camera support is enabled, and `video:0` otherwise. The Send to LAN Printer dialog requires the video capability before it requests a stream. The desktop sends Base64-encoded JSON containing an SDP offer over HTTP POST to TCP 8000 `/call/webrtc_local`. The answer uses the same encoding and contains an SDP answer. Secure mode uses the advertised video port and can pass a token. Set `lan.camera` to enable the HTTP adapter with the configured camera service. The bridge keeps the camera WebSocket open for the negotiated session and allows up to four LAN viewers. Capture, encoding, and WebRTC media delivery belong to the camera service. |

For example, these two requests start a file that uses logical tool
`T1` (the slicer's label is `T1B`) with filament from box 1, slot D.
The assignments must cover the tools used in the file.

```json
{"method":"set","params":{"colorMatch":{"path":"/mnt/UDISK/printer_data/gcodes/part.gcode","list":[{"id":"T1B","type":"PLA","color":"#123456","boxId":1,"materialId":3}]}}}
{"method":"set","params":{"multiColorPrint":{"gcode":"/mnt/UDISK/printer_data/gcodes/part.gcode","enableSelfTest":0}}}
```

The same process uses one Moonraker client. When Cloud MQTT subscriptions are
acknowledged, the existing Cloud status loop feeds both transports. When Cloud
disconnects, a LAN status consumer can refresh the shared snapshot. Closing
the last LAN viewer ends LAN-driven refreshes. The normal polling interval is four seconds. New snapshots wake LAN viewers immediately, and accepted controls
can request an earlier shared status read. CFS feed and retract temporarily
reduce the read interval to one second for up to 15 seconds. Discovery and file access don't
start status polling. File and history reads use a bounded read queue, so a slow
read does not prevent the same connection from delivering printer controls.

## PC verification

Run the [printer emulator](../../development_tools/printer_emulator/README.md)
and the bridge in the same test network as the desktop client. Select K2 Plus
in Creality Print. In Device, scan or enter the bridge IPv4 address, open its
device view, then upload a sliced G-code in LAN mode. Check the local file
thumbnail and use the emulator for pause, resume, and cancel.

Replay tests use the `k2-unlocked` profile with the emulator's `native-k2`
commands and `native-v1` CFS schema, and `stock-k2` with `stock-k2` commands
and `stock-t1` CFS. The emulator never executes the uploaded G-code.
