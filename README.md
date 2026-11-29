# K2 Unlocked Creality Bridge

The Creality Bridge is an optional K2 Unlocked service for Creality Print on the local network and Creality Cloud. Production development is in the bootstrap stage. Installation and supported printer combinations will be documented after validation.

## Design

The planned Go service has two protocol adapters. The LAN adapter handles discovery, printer identity, job uploads, status and control for Creality Print. The Cloud adapter manages outbound Creality Cloud sessions. Both use one Moonraker subscription and one command dispatcher for printer and CFS operations.

The K2 Unlocked camera service owns capture, encoding, snapshots, and WebRTC media sessions for all viewers. Mainsail and Fluidd use the camera service directly. The bridge translates Creality Print and Cloud video signaling into local camera session requests. The camera service sends the media and shares one encode among viewers using the same stream profile.

## Development

The [research repository](https://github.com/carmanspb/k2-unlocked-creality-bridge-research/tree/research/stock-creality-protocol) contains the Python bridge, protocol evidence, PC printer emulator, and profiling tools. The initial Go prototype will use the emulator to verify LAN and Cloud sessions, including concurrent viewing. Performance comparisons cover combined camera and bridge CPU, memory, and bandwidth under the same workload.

See [Contributing](CONTRIBUTING.md) for test evidence and pull requests. The project uses [GNU GPL v3 only](LICENSE).
