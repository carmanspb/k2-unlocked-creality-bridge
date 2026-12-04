# Creality Print LAN for K2 Plus

Add an opt-in LAN configuration to the bridge configuration. Bind it to the
printer's private IPv4 address. TCP 80 requires permission to bind a privileged
port on a typical Linux host. Enable discovery on a multicast-capable interface.

```json
"lan": {
  "bind": "192.168.1.25",
  "discovery": true
}
```

Use the same service and backend profile for Creality Print and Creality Cloud.
Start it with the usual `-run` flag. For a PC emulator without Cloud credentials,
use `-lan-only`. Set `lan.discovery_only` to `true` to expose only discovery and `/info`.
For a Device view rollout, remove `lan.discovery_only` and set `lan.read_only` to
`true` to expose status and file reads with control and upload disabled.
If a local forwarder owns TCP 80, set `lan.http_port` to its upstream port.
The LAN endpoints accept native clients on the configured
interface. Keep that interface on a trusted network. Use a test printer identity
and a loopback or isolated test network for emulator runs.

## Wire contract

The source reference is Creality Print v7.3.3 at
[9c930d82](https://github.com/CrealityOfficial/CrealityPrint/commit/9c930d82f7111f060899b8489c330abfec08b5ef).
The official Linux AppImage is build 7.3.3.6461. Its device-view JavaScript
matches the public release source byte for byte. The fixtures use synthetic
identity, file names, and replies. They are replay cases derived from the client
source and bridge behavior.

| Workflow | Client evidence and bridge behavior | Verification |
| --- | --- | --- |
| Discovery | The client multicasts an IPv4 DNS-SD PTR enumeration query to UDP 5353 and looks for `creality` in the answer. It probes the sender's IPv4 address. The bridge replies by unicast on the configured interface. [Discovery source](https://github.com/CrealityOfficial/CrealityPrint/blob/9c930d82f7111f060899b8489c330abfec08b5ef/src/slic3r/GUI/print_manage/utils/cxmdns.cpp) | Source and packet fixture |
| Manual IP | The preferred probe is HTTPS TCP 443 `/info`. The client also supports HTTP TCP 80 `/info`. The bridge supports HTTP mode and returns `model`, `mac`, `hostname`, and `modelVersion`. K2 Plus is `F008`. [Probe source](https://github.com/CrealityOfficial/CrealityPrint/blob/9c930d82f7111f060899b8489c330abfec08b5ef/src/slic3r/GUI/print_manage/Device/LanDeviceProbe.cpp) | Source and HTTP replay |
| Device connection | HTTP-mode client opens `ws://printer:9999/`. Requests are `{"method":"get\|set","params":{...}}` and replies and status are flat JSON objects. The initialization GET contains `reqGcodeFile` and catalog and CFS keys. The bridge uses `reqGcodeFile` to identify a status consumer. An inventory-only request is a one-shot read. [Device bundle](https://github.com/CrealityOfficial/CrealityPrint/blob/9c930d82f7111f060899b8489c330abfec08b5ef/resources/web/deviceMgr/assets/D-MKTaRJ.js) | Source, packaged bundle and WebSocket replay |
| Live status | `state` identifies job state and `deviceState` distinguishes idle, active and unavailable. `printProgress` is percent. `printJobTime` and `printLeftTime` are seconds. The latter is estimated using elapsed time and Moonraker file progress. `layer` and `TotalLayer` come from Moonraker. Current and target temperatures use separate fields such as `bedTemp0` and `targetBedTemp0`. Fan percentages, `lightSw`, and `boxsInfo.materialBoxs` come from the selected profile. [Device bundle](https://github.com/CrealityOfficial/CrealityPrint/blob/9c930d82f7111f060899b8489c330abfec08b5ef/resources/web/deviceMgr/assets/D-MKTaRJ.js) | Source, bundle and emulator |
| Upload | HTTP multipart POST to TCP 80 `/upload/<encoded filename>` with a `file` part. The desktop client checks the response body for `OK`. The bridge returns it after Moonraker acknowledges the G-code. Upload has a 512 MiB file limit. [Upload source](https://github.com/CrealityOfficial/CrealityPrint/blob/9c930d82f7111f060899b8489c330abfec08b5ef/src/slic3r/GUI/print_manage/Device/Klipper4408Interface.cpp) | Source and emulator |
| Local files and thumbnails | The catalog uses `retGcodeFileInfo2`. The desktop client constructs an HTTP URL under `/downloads/humbnail/`, retaining the legacy spelling. The bridge also serves `/downloads/thumbnail/` and `/downloads/original/current_print_image.png`. It resolves the thumbnail through Moonraker file metadata. [Device bundle](https://github.com/CrealityOfficial/CrealityPrint/blob/9c930d82f7111f060899b8489c330abfec08b5ef/resources/web/deviceMgr/assets/D-MKTaRJ.js) | Source, bundle and emulator PNG response |
| Print controls | A spool-holder print sends `opGcodeFile: "printprt:<path>"` with optional `enableSelfTest:0`. The bridge accepts the slicer's `/usr/data/printer_data/gcodes/` and the stock K2's `/mnt/UDISK/printer_data/gcodes/` aliases. Pause and resume use `pause:1` and `pause:0`. Cancel uses `stop:1`. Moonraker changes appear in the next status frame. [Device bundle](https://github.com/CrealityOfficial/CrealityPrint/blob/9c930d82f7111f060899b8489c330abfec08b5ef/resources/web/deviceMgr/assets/D-MKTaRJ.js) | Source, bundle and emulator |
| Heater and light controls | `nozzleTempControl`, `bedTempControl:{num:0,val:...}`, `boxTempControl`, and `lightSw` use the selected backend profile's commands and heater limits. OpenKlipper uses its chamber supervisor for the temperature reading, requested setpoint, and target limit. The three fan switches and the desktop's bounded fan-speed commands use the same profile mappings. | Source and emulator |
| Movement | The Device view sends `autohome` for XY or Z homing and `setPosition` for single-axis jogs. The bridge checks for a ready, inactive printer before issuing a jog or homing command. Klipper enforces axis limits and homing. | Source and emulator |
| CFS controls | `feedInOrOut`, `refreshBox`, `modifyMaterial`, and `boxConfig` map to operations supported by the backend. K2 Unlocked uses the versioned CFS API. OpenKlipper supports feed, retract, and automatic refill where the applicable objects or macro are present. OpenKlipper slot edits and RFID refresh and stock CFS commands without the versioned API receive an error. | Source, K2 Unlocked emulator, and OpenKlipper backend fixture |
| Errors | Rejected HTTP uploads return an HTTP error. Rejected WebSocket commands use the client-readable `err` object with `errcode`, `key`, and `value`. Bridge error codes and text are synthetic. Unsupported commands include print calibration flags, multicolor print assignment, and profile-specific operations that the configured backend cannot execute. [Device bundle](https://github.com/CrealityOfficial/CrealityPrint/blob/9c930d82f7111f060899b8489c330abfec08b5ef/resources/web/deviceMgr/assets/D-MKTaRJ.js) | Bundle and replay |
| Records | `reqHistory:1` returns Moonraker's latest 100 history entries in `historyList` with filenames, timestamps, duration, and completion state. The view supports read-only access. | Source and backend replay |
| Timelapse catalog | The Device tab sends `reqElapseVideoList:1` and expects a flat `elapseVideoList` with the clip name, video path, start time, and duration. The bridge lists the configured Moonraker timelapse root. | Source and emulator |
| Camera | The desktop sends Base64-encoded JSON containing an SDP offer over HTTP POST to TCP 8000 `/call/webrtc_local`. The answer uses the same encoding and contains an SDP answer. Secure mode uses the advertised video port and can pass a token. Set `lan.camera` to enable the HTTP adapter with the configured camera service. The bridge keeps the camera WebSocket open for the negotiated session and allows up to four LAN viewers. Capture, encoding, and WebRTC media delivery belong to the camera service. [Camera source](https://github.com/CrealityOfficial/CrealityPrint/blob/9c930d82f7111f060899b8489c330abfec08b5ef/src/slic3r/GUI/print_manage/Routes/DeviceMgrRoutes.cpp) | Source inspection |

The same process uses one Moonraker client. When Cloud MQTT subscriptions are
acknowledged, the existing Cloud status loop feeds both transports. When Cloud
disconnects, a LAN status consumer can refresh the shared snapshot. Closing
the last LAN viewer ends LAN-driven refreshes. The nominal status read interval is four seconds for idle and active
printers. New snapshots wake LAN viewers immediately, and accepted controls
can request an earlier shared status read. CFS feed and retract temporarily
reduce the read interval to one second for up to 15 seconds. Discovery and file access don't
start status polling.

## PC verification

Run the [printer emulator](../../development_tools/printer_emulator/README.md)
and the bridge in the same test network as the desktop client. Select K2 Plus
in Creality Print. In Device, scan or enter the bridge IPv4 address, open its
device view, then upload a sliced G-code in LAN mode. Check the local file
thumbnail and use the emulator for pause, resume, and cancel.

Replay tests use the `k2-unlocked` profile with the emulator's `native-k2`
commands and `native-v1` CFS schema, and `stock-k2` with `stock-k2` commands
and `stock-t1` CFS. The Python stock/native emulator does not expose the
OpenKlipper profile's objects. The emulator never executes the uploaded G-code.
