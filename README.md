# K2 Unlocked Creality Bridge

The Creality Bridge is a component of [K2 Unlocked](https://github.com/carmanspb/k2-unlocked). It was created so people who switch their K2 printer to K2 Unlocked can keep using Creality Print over their local network and Creality Cloud for remote access.

The bridge uses Moonraker to submit print jobs, monitor and control prints, and read CFS status. It uses the K2 Unlocked camera service to stream live video to Creality Print and Creality Cloud.

This repository is in early development.

## Documentation

[Creality Cloud messaging](docs/creality-cloud/README.md) is a protocol reference. It describes my current understanding of Creality Cloud requests, replies, status updates, and media exchanges. It identifies which device profiles the examples apply to and where behavior still needs verification.

## Development

Run the [printer emulator](development_tools/printer_emulator/README.md) for a local synthetic Moonraker backend with repeatable printer states, CFS data, and profiling. Use the [replay fixtures](docs/creality-cloud/fixtures/README.md) to check selected Cloud message exchanges.

See [Contributing](CONTRIBUTING.md) for test evidence and pull requests. The project uses [GNU GPL v3 only](LICENSE).
