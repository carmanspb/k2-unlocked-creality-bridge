# Contributing

Open a pull request from a task branch. Describe the behavior that changed, the evidence behind it, and the checks you ran. The repository owner reviews and merges pull requests to `main`.

## Protocol changes

Identify the client, printer model, firmware version, and source of each wire behavior you document. Record source observations and verified behavior separately. Use sanitized fixtures to test the protocol path affected by the change. Keep real credentials, device identifiers, packet captures, and vendor firmware out of commits and CI logs. Preserve upstream licenses and attribution when importing code.

## Verification

Use the PC emulator for repeatable integration tests. For changes that affect concurrent LAN and Cloud clients, check that they share printer state and that camera delivery stays in the camera service. When reporting performance, state the machine, workload, stream settings, and per-process and combined resource use. Record which checks ran against fixtures, real clients, or printer hardware.
