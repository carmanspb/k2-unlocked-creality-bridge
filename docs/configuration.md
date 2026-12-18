# Packaged defaults and PC testing

## Printer startup

The [packaged CFG](../packaging/creality-bridge.cfg) ships without a printer identity or fixed IP. Installation places it in `printer_data/config/k2-unlocked-services/`. The packaged service needs no manual settings for local discovery or registration.

- OpenRC asks K2 System for `factory.model` and `factory.serial` before dropping privileges. The helpers read no user configuration. The service receives the factory model and serial in `K2_BRIDGE_MODEL` and `K2_BRIDGE_SERIAL`. If the serial is unavailable, the bridge leaves serial fields out of its Cloud reports.
- For new registrations, Bridge reads the Wi-Fi MAC and falls back to Ethernet if Wi-Fi has no valid address. An existing registration keeps its original Cloud MAC in private state, so it survives changes to the network interfaces. The factory serial comes from K2 System at startup.
- Bridge reads `/etc/k2-unlocked/firmware-version`. Images without a version file report `K2 Unlocked`.
- The packaged `[lan]` section enables automatic address selection. nginx proxies HTTP from port 80 to loopback port 8081. WebSocket, local camera signaling and discovery follow the active private IPv4 address on Ethernet or Wi-Fi. The service listens for network changes only while Print is enabled.

Cloud media can remain reachable with Print off. See the [media access rules](api.md#cloud-media) and [operating modes](operating-modes.md).

## PC testing and overrides

For an emulator use explicit model, MAC, firmware version and a test bind address. Explicit values in an existing file override detected values. See [LAN testing](creality-print/lan.md). Restart Bridge after editing the file.

## Configuration and upgrades

Write one `key = value` per line without quotes. Put comments on their own lines starting with `#` or `;`. Use `true` or `false` for switches. Separate `download_hosts` with commas. Relative paths start in the CFG directory.

For a local build, copy [config.example.cfg](../config.example.cfg) to `config.local.cfg` and validate it with `./creality-bridge -config config.local.cfg`.

When moving from JSON, keep a backup. Move top-level settings into `[bridge]` and nested controls into `[printer.controls]`. Keep the same private `state_directory` to reuse issued credentials. Legacy JSON works with `-config` or an absolute `bridge_config` path in `/etc/conf.d/k2-creality-bridge`. Use the default managed mode for touchscreen feature controls.
