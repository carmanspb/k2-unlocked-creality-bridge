# K2 Unlocked Creality Bridge agent instructions

The Creality Bridge is part of K2 Unlocked. Follow the [main AGENTS.md](https://github.com/carmanspb/k2-unlocked/blob/main/AGENTS.md). Prefer `../k2-unlocked/AGENTS.md` after verifying the sibling's Git remote is `carmanspb/k2-unlocked`. Use GitHub if the local file is unavailable. Report when neither source is accessible.

## Creality Bridge rules

- The bridge adapts Creality LAN and Cloud clients to Moonraker and the shared camera service. Keep printer control in Moonraker and capture and streaming in the camera service.
- Open K2 PRs against `develop` in `carmanspb/k2-unlocked-creality-bridge`. Follow the [contribution guide](CONTRIBUTING.md).
- For Go service changes, format changed Go files with `gofmt` and run `go test ./...`, `go vet ./...`, and the Linux ARMv7 build from the [CI workflow](.github/workflows/ci.yml). Use the Go version configured in CI.
- Run `python3 -m unittest discover -s tests` for changes affecting the emulator. See the [verification guide](docs/creality-cloud/verification.md) for protocol and integration checks.
- For protocol or client-state changes, use sanitized replay fixtures and the [printer emulator](development_tools/printer_emulator/README.md). Verify that concurrent LAN and Cloud clients share printer state when applicable. Keep credentials, device identifiers, private diagnostic data, and vendor firmware out of commits and CI logs.
