# K2 Unlocked Creality Bridge

The Creality Bridge is a component of [K2 Unlocked](https://github.com/carmanspb/k2-unlocked). It was created so people who switch their K2 printer to K2 Unlocked can keep using Creality Print over their local network and Creality Cloud for remote access.

The bridge uses Moonraker to submit print jobs, monitor and control prints, and read CFS status. The K2 Unlocked camera service owns live video. The bridge relays Creality Cloud signaling to that service. Creality Print LAN integration is planned.

This repository is in early development.

## Documentation

[Creality Cloud messaging](docs/creality-cloud/README.md) is a protocol reference. It describes Creality Cloud requests, replies, status updates, and media exchanges. It identifies which device profiles the examples apply to and where behavior still needs verification.

## Registration test

Copy [config.example.json](config.example.json) to `config.local.json`. Replace the sample MAC with the intended device setting, choose the model and Cloud region, and set `tk_file` to the exported [Creality Cloud key](docs/creality-cloud/registration.md). Relative paths are resolved from the configuration file's directory. The bridge reports the local address used by its Creality Cloud connection. Set `printer.media_port` to listen for app file downloads on that address. The bridge streams the files from Moonraker.

```sh
go build -o creality-bridge ./cmd/creality-bridge
./creality-bridge -config config.local.json
./creality-bridge -config config.local.json -check-backend -register
```

The first invocation validates the configuration locally. The optional `-check-backend` queries the configured Moonraker endpoint for readiness. The explicit `-register` invocation imports the key if the state directory has no credentials. After acceptance, verify the device in Creality Cloud. A second invocation with the same MAC, model, and region reuses the saved credentials, even if the TK file has been moved. Use a private state directory per device and keep exported keys and issued credentials outside Git.

The registration command exits after saving or reusing credentials. Start the Cloud status service separately.

```sh
./creality-bridge -config config.local.json -run
```

The service requires an explicit `cloud.mqtt_transport` setting. Use `tcp` for the compatible plaintext broker on port 1883 or `tls` for certificate-verified MQTT on port 8883. It publishes the configured device identity and reads printer status from Moonraker. Print actions and supported controls also go through Moonraker.

## Service configuration

On K2 Unlocked, OpenRC routes Creality Bridge stdout and stderr to the
rotating RAM-backed system log, `/var/log/messages`, under the
`k2-creality-bridge` tag. Filter the log by tag when troubleshooting. The
service no longer writes a separate `creality-bridge.log` file.

Keep the configuration and state directory stable across service restarts. Changes to the JSON take effect when the process restarts. Run the same `-config … -run` command from your service manager.

The bridge discovers the chamber heater from Moonraker’s heater configuration, detects CFS from the backend box inventory and reads speed and flow limits from the backend’s `_K2_OVERRIDE_LIMITS` macro settings.

| Setting | When to set it |
| --- | --- |
| `printer.backend_profile` | Select the embedded `stock-k2`, `k2-openklipper`, or `k2-unlocked` mapping. A backend mismatch blocks bridge requests. |
| `printer.media_port` | Listen for Creality app file downloads backed by Moonraker. |
| `printer.media_base_url` | Optional external media origin for existing deployments. Use either this setting or `printer.media_port`. |
| `printer.timelapse_root` | Set the name of the registered Moonraker timelapse root served by the media origin. |
| `cloud.download_hosts` | List the exact HTTPS hosts the bridge can use to download Cloud print files. |
| `cloud.file_previews`, `cloud.timelapse_upload`, and `cloud.file_rename` | Enable these operations individually when needed. See the [file](docs/creality-cloud/print-files.md) and [timelapse](docs/creality-cloud/timelapses.md) configuration notes. |
| `printer.camera_port` | Set the camera signaling port. The bridge uses its Cloud connection’s local IP to reach the camera. See the [camera signaling limits](docs/creality-cloud/video-signaling.md). |

Use the [verification handoff](docs/creality-cloud/verification.md) for client checks and current protocol gaps.

## Creality Print LAN

Enable the LAN listener with `lan.bind` and optionally `lan.discovery`. See the
[Creality Print LAN setup and protocol notes](docs/creality-print/lan.md).

## Development

The example selects `k2-unlocked`. For emulator testing with it, start the emulator with `--commands-profile native-k2 --cfs-schema native-v1`. To test `stock-k2`, use `--commands-profile stock-k2 --cfs-schema stock-t1`. Legacy configs using `printer.commands_profile` retain their existing behavior during migration. When no `printer.backend_profile` is selected and Moonraker has no override limits macro, the bridge uses the legacy `printer.controls.max_speed_percent` and `max_flow_percent` settings.

Run the [printer emulator](development_tools/printer_emulator/README.md) for a local synthetic Moonraker backend with repeatable printer states, CFS data, and profiling. Use the [replay fixtures](docs/creality-cloud/fixtures/README.md) to check selected Cloud message exchanges.

See [Contributing](CONTRIBUTING.md) for test evidence and pull requests. The project uses [GNU GPL v3 only](LICENSE).
