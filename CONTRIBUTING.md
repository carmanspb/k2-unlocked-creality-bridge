# Contributing

Start with the [contributor guide in the main K2 Unlocked repository](https://github.com/carmanspb/k2-unlocked/blob/main/CONTRIBUTING.md). It covers where to report issues, how to identify the component that owns a change, and how K2 Unlocked handles pull requests and validation.

Open a pull request from a task branch. Describe the behavior that changed, the evidence behind it, and the checks you ran. Target `develop` for standalone changes and the dependency branch for stacked work.
The repository owner reviews and merges development PRs, then promotes `develop`
to `main` through a separate merge-commit PR for stable releases. Follow the [shared package release pipeline](https://github.com/carmanspb/k2-unlocked/blob/develop/docs/development/package-releases.md).

## Protocol changes

Document the supported client and backend profiles, message fields, and bridge behavior. Include protocol examples with synthetic values. Use sanitized fixtures to test the protocol path affected by the change. Keep real credentials, device identifiers, private diagnostic data, and vendor firmware out of commits and CI logs. Preserve upstream licenses and attribution when importing code.

## Verification

Use the PC emulator for repeatable integration tests. For changes that affect concurrent LAN and Cloud clients, check that they share printer state and that camera delivery stays in the camera service. When reporting performance, state the machine, workload, stream settings, and per-process and combined resource use. Record which checks ran against fixtures, real clients, or printer hardware.
