# K2 Unlocked Creality Bridge

The Creality Bridge is a component of [K2 Unlocked](https://github.com/carmanspb/k2-unlocked). It was created so people who switch their K2 printer to K2 Unlocked can keep using Creality Print over their local network and Creality Cloud for remote access.

The bridge uses Moonraker to submit print jobs, monitor and control prints, and read CFS status. It uses the K2 Unlocked camera service to stream live video to Creality Print and Creality Cloud.

The production bridge is in early development. Installation instructions and supported printer combinations will follow validation.

## Development

The [research repository](https://github.com/carmanspb/k2-unlocked-creality-bridge-research) contains the Python bridge, protocol evidence, PC printer emulator, and profiling tools. The initial Go prototype will use the emulator to verify LAN and Cloud sessions, including concurrent viewing. Performance comparisons cover combined camera and bridge CPU, memory, and bandwidth under the same workload.

See [Contributing](CONTRIBUTING.md) for test evidence and pull requests. The project uses [GNU GPL v3 only](LICENSE).
