# Creality Cloud verification handoff

The Go bridge uses Moonraker for printer operations and the K2 Unlocked camera service for WebRTC. The PC emulator and sanitized fixtures can exercise the bridge without a physical printer or a Cloud account. The deployed binary may lag the task branch. Verify its revision before interpreting a client result.

| Area | Local evidence | Maintainer check |
| --- | --- | --- |
| TK and device status | Registration fixtures exercise first registration and saved credential reuse. Go tests check device declaration and Moonraker status translation. | Reopen the existing Cloud device and verify the K2 model, device details, idle state, and live temperatures. |
| Print actions and controls | Go RPC tests cover start, pause, resume, cancel, temperature targets, speed, flow, LED, and all three fan channels. | Run a short job and confirm each action and its subsequent status in the app. Check the fan controls against the selected printer profile. |
| CFS and external holder | Go tests cover inventory, humidity, material editing, RFID, load, unload, refill, and mapped start. The emulator validates both tools of the multicolor fixture before starting. | Compare installed slots and the spool holder with the app. Check edits, RFID progress, load and unload, and a mapped print. Dryer commands and per-slot nozzle limits and pressure advance need further protocol or backend support. |
| Local files and thumbnails | Go tests cover stock and TK pagination, file detail, local start, deletion, rename, and hosted thumbnail references. | Check browse, preview, and start in the web and mobile clients. Test rename with disposable files if enabled. |
| Cloud file transfer | Go fixtures cover download, checksum validation, decompression, Moonraker upload, print start, cancellation, and progress. | Test transfer-only and print-start actions with the expected download hosts configured. Check print preparation and displayed transfer progress. Self-test on print start has no bridge mapping. |
| Timelapses | Go fixtures cover history, covers, removal, upload authorization and storage, and record persistence. The emulator serves full MP4 responses and byte ranges. | Check local history, cover, playback, seek, and save. Then enable upload for a controlled test and verify Cloud playback and mobile save with the returned video ID. The separate Cloud playback and download HTTP exchange still needs evidence. |
| Cloud video | Two-viewer loopback tests cover answer routing, viewer ICE, replacement offers, peer state, and cleanup. | Check LAN playback and concurrent viewers. Validate an off-LAN client when the camera service supports the needed STUN/TURN flow. Camera-generated offers and Cloud-specific departure messages still need capability or protocol evidence. |

## Local checks

From the bridge checkout, run the following with local loopback sockets available.

```sh
go test -race ./...
go vet ./...
python3 -m unittest discover -s tests
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -o /tmp/creality-bridge-armv7 ./cmd/creality-bridge
```

For client testing, keep the existing registration and use the [printer emulator](../../development_tools/printer_emulator/README.md). See [print files](print-files.md) for download hosts and hosted previews, [timelapses](timelapses.md) for upload and media settings, and [video signaling](video-signaling.md) for the camera endpoint. Creality Print LAN integration and hardware performance measurements are deferred.

To check the configured camera API from the bridge host, run `./creality-bridge -config config.local.json -check-camera`. This reads capabilities and reports offerer, answerer, and local TURN support. The check opens no viewer session.
