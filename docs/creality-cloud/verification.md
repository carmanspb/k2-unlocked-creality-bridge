# Creality Cloud verification handoff

The Go bridge uses Moonraker for printer operations and the K2 Unlocked camera service for WebRTC. The PC emulator and sanitized fixtures can exercise the bridge without a physical printer or a Cloud account. The deployed binary may lag the task branch. Verify its revision before interpreting a client result.

| Area | Local evidence | Maintainer check |
| --- | --- | --- |
| TK and device status | Registration fixtures exercise first registration and saved credential reuse. Go tests check device declaration and Moonraker status translation. A loopback MQTT broker verifies subscription acceptance, RPC correlation, duplicate suppression, and file publication order. | Reopen the existing Cloud device and verify the K2 model, device details, idle state, and live temperatures. |
| Print actions and controls | The Go bridge and PC emulator exercise mapped print start, pause, resume, cancel, nozzle targets, speed, flow, LED, and all three fan channels. | Run a short job and confirm each action and its subsequent status in the app. Check the fan controls against the selected printer profile. |
| CFS and external holder | Go tests cover inventory, humidity, material editing, RFID, load, unload, refill, and mapped start. The Go-to-emulator test checks RFID slot activity, feed temperature and progress, slot selection, profile readback, preloading settings, same-material groups, and a mapped start. | Compare installed slots and the spool holder with the app. Check edits, the RFID busy-to-idle transition, feed temperature and progress, refill groups, and a mapped print. Dryer commands and per-slot nozzle limits and pressure advance need further protocol or backend support. |
| Local files and thumbnails | Go tests cover stock and TK pagination, file detail, local start, deletion, rename, and hosted thumbnail references. | Check browse, preview, and start in the web and mobile clients. Test rename with disposable files if enabled. |
| Cloud file transfer | Go fixtures cover download, checksum validation, decompression, Moonraker upload, print start, cancellation, and progress. | Test transfer-only and print-start actions with the expected download hosts configured. Check print preparation and displayed transfer progress. Cloud-download starts with self-test enabled are rejected. Local self-test option handling is covered by the PC emulator. |
| Timelapses | Go fixtures cover history, covers, removal, upload authorization and storage, and record persistence. The Go-to-emulator test fetches the advertised cover and full MP4, checks byte ranges, and confirms the clip disappears after removal. The storage fixture covers rejection, retry, and history after restart. | Check local history, cover, playback, seek, and save. Then enable upload for a controlled test and verify Cloud playback and mobile save with the returned video ID. The separate Cloud playback and download HTTP exchange still needs evidence. |
| Cloud video | Two-viewer loopback tests cover answer routing, viewer ICE, replacement offers, peer state, and cleanup. The deployed PC camera advertised version 1 answerer mode with offer generation and local TURN disabled. | Check LAN playback and concurrent viewers. Validate an off-LAN client when the camera service supports the needed STUN/TURN flow. Camera-generated offers and Cloud-specific departure messages still need capability or protocol evidence. |

## Local checks

From the bridge checkout, run the following with local loopback sockets available. The Go integration test starts the Python emulator on ephemeral ports. It also exercises real PNG and MP4 responses when FFmpeg with the libx264 encoder is installed.

```sh
go test -race ./...
go vet ./...
python3 -m unittest discover -s tests
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -o /tmp/creality-bridge-armv7 ./cmd/creality-bridge
```

For client testing, keep the existing registration and use the [printer emulator](../../development_tools/printer_emulator/README.md). See [print files](print-files.md) for download hosts and hosted previews, [timelapses](timelapses.md) for upload and media settings, and [video signaling](video-signaling.md) for the camera endpoint. Creality Print LAN integration and hardware performance measurements are deferred.

To check the configured camera API from the bridge host, run `./creality-bridge -config config.local.json -check-camera`. This reads capabilities and reports offerer, answerer, and local TURN support. The check opens no viewer session.

## Evidence still needed

- **Cloud-hosted timelapse media.** The bridge publishes the Cloud video record ID after storage accepts the clip. Local tests cover the MP4 and storage contracts. To implement any additional device-side behavior for mobile save, first determine whether the client requests it through the device or resolves the video directly through Cloud. Capture only the redacted message shape, response status, and required header names.
- **Off-LAN video.** Capture and WebRTC stay in the camera service. Confirm the selected candidate pair during an off-LAN client test to determine whether the session needs a camera-side relay. A camera-generated offer requires camera API support if the client uses that role.
- **Printer-side gaps.** CFS dryer values and results, detailed feed stages, print-time self-test, and per-tool usage units still need a verified protocol or backend mapping. The emulator verifies the supported controls. Physical behavior remains a maintainer check.
- **Print preparation flags and motion.** The PC emulator stored `enableSelfTest`, `autoLeveling`, and `chatteringOpt` values and simulated homing and movement. An emulator acknowledgment verifies request handling only. It does not show that a K2 executes a self-test, leveling, or vibration compensation when those flags arrive, or establish the printer's motion preconditions. Confirm the Moonraker-backed operation and its observable completion or rejection before exposing any of these controls.

## Non-video parity checklist

Use the experimental Python PC workflow at revision `861bb71` as the reference. Its PC service uses the TK session with the printer emulator, chamber temperature, stock K2 fan and LED objects, and the CFS adapter. The reference records successful Cloud tests for CFS interactions, timelapse previews and playback, and web file lists with thumbnails. Its automated PC command tests also simulate motion, preparation flags, file deletion, and filament operations. Exercise those separately when checking Cloud acceptance.

| Workflow | Compare against the reference |
| --- | --- |
| Identity and reconnect | Saved TK session, device identity, compatibility version, and heater limits. Check `connect` on backend loss and recovery. Verify the first snapshot after MQTT reconnect. |
| Status and controls | Idle/printing/paused/completed transitions, current versus target temperatures, progress and elapsed time, current-job preview, speed and flow, LED and three fan controls. Check acknowledgments and subsequent backend readback. |
| Print preparation | Local and downloaded starts, job ID, CFS assignments, preparation flags, and start/pause/resume/stop. Verify rejection of invalid files and mappings, and duplicate request handling. |
| CFS and spool holder | Compare inventory and settings replies, `cfsList` and `boxsInfo` attributes, material edits, humidity, selected slot, RFID, feed activity and automatic refill. Check which settings persist and which are emulator simulations. |
| Files and thumbnails | Compare the first and later pages, structured and legacy records, file detail, thumbnail URLs, rename and deletion. Check attribute publication before the correlated reply. |
| Cloud transfer | Compare transfer-only and print-start requests, progress, checksum failure, cancellation, and when the file becomes available in Moonraker. |
| Timelapses | Compare history paging, job metadata, cover aliases, MP4 URLs and ranges, deletion, upload acknowledgment, and all Cloud video ID fields. Verify playback and save with the web and mobile clients. |

### Reference dispatch inventory

The reference PC session combines the TK decoder in `creality_bridge/protocol.py` with the app decoder in `creality_bridge/app_protocol.py`. Its dispatchers are `creality_bridge/bridge.py` and `tools/developer/pc_app.py`. Check both paths when a property can reach more than one adapter.

| Area | Requests and transitions to replay |
| --- | --- |
| Registration and session | TK import, saved-credential reuse, initial declaration, subscription rejection, backend recovery, reconnect, and duplicate command IDs. Verify that token delivery reaches the Cloud media handlers. |
| Status and controls | `nozzleTemp2`, `bedTemp2`, `boxTemp2`, `setFeedratePct`, `setFlowratePct`, `modelFanPct`, `caseFanPct`, `auxiliaryFanPct`, `fan`, `led`, `autohome`, `gcodeCmd`, `pause`, and `stop`. Compare acknowledgment, backend effect, and subsequent state, including rejected moves and unsupported values. |
| Preparation | `parseLocalGCodeFile`, `queryParseGCode`, `enableSelfTest`, `autoLeveling`, `chatteringOpt`, and `opGcodeFile` with and without a CFS assignment. Compare preparation metadata and backend option handling separately from actual print start. |
| CFS | `cfsList`, `cfsInfo`, `cId` detail and edit, `cRFIDRefresh`, `feed`, `autoRefill`, `cAutoFeed`, and `cSelfTest`. Compare inventory updates, external holder fields, same-material groups, and slot activity. |
| Files and media | `pFileList`, `reqGcodeFile`, `deleteLocalFiles`, `opGcodeFile` deletion and rename, `reNameGcode`, `print`, `sendFile`, `getElapseInfor`, and `ctrlVideoFiles`. Compare the reply and ordered attributes, then fetch the advertised PNG and MP4 paths, including byte ranges. Track app save and download separately from a successful upload. |

The Python dispatcher also has an owner-profile refresh branch. Check whether the PC session enables it before treating it as a PC acceptance requirement.
