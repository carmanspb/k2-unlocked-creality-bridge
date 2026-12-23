# Verify Creality Bridge

Use synthetic identities, files and broker credentials for host checks. Keep
real tokens, printer identifiers, and private diagnostic data out of shared logs and fixtures.
The emulator exercises the protocol without moving hardware.

## Local checks

From the bridge checkout, run the following with local loopback sockets available. The Go integration test starts the Python emulator on ephemeral ports. It also exercises real PNG and MP4 responses when FFmpeg with the libx264 encoder is installed.

```sh
go test -race ./...
go vet ./...
python3 -m unittest discover -s tests
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -o /tmp/creality-bridge-armv7 ./cmd/creality-bridge
```

For client testing, keep the existing registration and use the [printer emulator](../../development_tools/printer_emulator/README.md). See [print files](print-files.md) for download hosts and hosted previews, [timelapses](timelapses.md) for upload and media settings, and [video signaling](video-signaling.md) for the camera endpoint.

To check the configured camera API from the bridge host, run `./creality-bridge -config config.local.cfg -check-camera`. This reads capabilities and reports offerer, answerer, and local TURN support. The check opens no viewer session.

## Check independent controls

1. Use an isolated test network and the [LAN emulator procedure](../creality-print/lan.md#pc-verification). Verify discovery, printer identity and file listing with Cloud off.
2. Check that closing the last Print status viewer stops LAN polling. Open a file list without subscribing and check that polling stays idle.
3. With a test session, enable Cloud and compare state in both clients. Pause or resume an emulated job and check both displays. Disconnect the broker and verify Print still reads Moonraker.
4. Turn Print off. Verify that the HTTP, WebSocket, discovery and LAN camera listeners close. Check the [Cloud media port](../api.md#cloud-media) separately.
5. Turn Cloud off. Verify that MQTT and media access stop and registration survives. Restart Bridge with both features off and check that the control socket responds without Moonraker polling.
6. Test deletion only with disposable credentials. Check that the local media token and registration are gone and Print retains its setting.

## Check Cloud operations

Replay the [synthetic exchanges](fixtures/README.md). Compare the request ID,
response, subsequent telemetry and actual backend state. Repeat a request
with its original ID to check duplicate handling.

| Area | Check |
| --- | --- |
| Registration | Test a missing key, two keys, a rejected import, saved credential reuse and removal of the original key only after success. |
| Actions | Delay homing or print-start acknowledgment beyond three seconds and verify the successful result. Stop from either client while another client has running and queued starts; verify no queued start executes afterward. Repeat the original request ID after a lost acknowledgment and verify no retry. |
| Files | Compare pagination and metadata. Hold a thumbnail metadata response, request Stop on the same MQTT connection, and verify Moonraker receives it before metadata completes. Repeat a catalog request ID and verify one metadata lookup with identical replies. Check that an invalid checksum blocks upload and that a cancelled transfer cannot start printing. |
| CFS | Check slot and RFID readback after edits, feed and unload. Validate assignments before starting a mapped job. |
| Media | Check image and video URLs separately. Confirm range requests, removal from history and the Cloud record after upload. |
| Video | Connect two viewers, disconnect one and verify that the other stays connected. Inspect the selected ICE pair when checking off-LAN delivery. |

Host checks cannot establish physical motion, heater response, filament movement or real client playback. Check those separately on authorized hardware.
