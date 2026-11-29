# K2 Unlocked Creality Bridge

The Creality Bridge is a component of [K2 Unlocked](https://github.com/carmanspb/k2-unlocked). It was created so people who switch their K2 printer to K2 Unlocked can keep using Creality Print over their local network and Creality Cloud for remote access.

The bridge uses Moonraker to submit print jobs, monitor and control prints, and read CFS status. It uses the K2 Unlocked camera service to stream live video to Creality Print and Creality Cloud.

This repository is in early development.

## Documentation

[Creality Cloud messaging](docs/creality-cloud/README.md) is a protocol reference. It describes my current understanding of Creality Cloud requests, replies, status updates, and media exchanges. It identifies which device profiles the examples apply to and where behavior still needs verification.

## Registration test

Copy [config.example.json](config.example.json) to `config.local.json`. Replace the sample MAC and IP with the intended device settings, choose the model and Cloud region, and set `tk_file` to the exported [Creality Cloud key](docs/creality-cloud/registration.md). Relative paths are resolved from the configuration file's directory.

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

The service requires an explicit `cloud.mqtt_transport` setting. Use `tcp` for the compatible plaintext broker on port 1883 or `tls` for certificate-verified MQTT on port 8883. It publishes the configured device identity and read-only Moonraker job and heater status. Set `chamber_heater` to the Moonraker object name if the printer has one. Pause, resume, stop, and heater targets go through Moonraker. Heater targets use the limits reported by the backend. Set a matching `printer.controls.peripheral_profile` for fans and the LED, and set explicit speed and flow limits to enable those overrides. A zero limit leaves the corresponding override disabled. Set `printer.controls.native_cfs` to enable the native Moonraker CFS inventory and automatic-refill setting. Set `printer.controls.cfs_model` when the accessory model is known. Set `printer.camera_base_url` to the camera service origin on the same host to enable Cloud offer and ICE forwarding. Cloud media still depends on the camera service’s connectivity capabilities.

## Development

Run the [printer emulator](development_tools/printer_emulator/README.md) for a local synthetic Moonraker backend with repeatable printer states, CFS data, and profiling. Use the [replay fixtures](docs/creality-cloud/fixtures/README.md) to check selected Cloud message exchanges.

See [Contributing](CONTRIBUTING.md) for test evidence and pull requests. The project uses [GNU GPL v3 only](LICENSE).
