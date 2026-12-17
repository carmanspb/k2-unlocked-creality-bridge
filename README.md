![K2 Unlocked](https://raw.githubusercontent.com/carmanspb/k2-unlocked/main/assets/banner.png)

# Creality Bridge

Creality Bridge connects [K2 Unlocked](https://github.com/carmanspb/k2-unlocked) printers to Creality Print on your local network and Creality Cloud for remote access. You can use either service by itself, or both together. Local printing works without a Cloud account.

## Set up your printer

1. Edit `printer_data/config/k2-unlocked-services/creality-bridge.cfg` on the printer. Enter the printer model, MAC address without separators and firmware version. The [packaged template](packaging/creality-bridge.cfg) shows the full settings.
2. For local printing, enter the printer's private IPv4 address as `bind` under `[lan]`. For Cloud only, remove the entire `[lan]` section. Keep the printer on a trusted network.
3. Open **Software → Creality Bridge** on the touchscreen. Turn on **Creality Bridge**. Restart Bridge after editing the CFG so it reads your changes.

| Switch | What it controls |
| --- | --- |
| Creality Bridge | Starts the service and enables it at boot. Turning it off stops the service and keeps your feature choices. |
| Creality Print | Allows local discovery, file uploads, monitoring and printer controls. Starts on by default when a LAN address is configured. |
| Creality Cloud | Connects to Creality Cloud and starts configured media features. Starts off by default, even with existing credentials. |

For remote access, [download a registration key](docs/creality-cloud/registration.md). Place one `.tk` file beside the CFG, reopen the Bridge page and tap **Register with Creality Cloud**. Then turn on **Creality Cloud**. Turning it off keeps the registration. **Delete Creality Cloud registration** asks for confirmation before removing credentials from this printer.

Cloud can serve media and G-code files over HTTP even with Print off. Review the [ports and access rules](docs/api.md#cloud-media) before enabling remote access.

## Configuration and upgrades

Write one `key = value` per line without quotes. Put comments on their own lines starting with `#` or `;`. Use `true` or `false` for switches. Separate `download_hosts` with commas. Relative paths start in the CFG directory.

For a local build, copy [config.example.cfg](config.example.cfg) to `config.local.cfg` and validate it with `./creality-bridge -config config.local.cfg`.

When moving from JSON, keep a backup. Move top-level settings into `[bridge]` and nested controls into `[printer.controls]`. Keep the same private `state_directory` to reuse issued credentials. Legacy JSON works with `-config` or an absolute `bridge_config` path in `/etc/conf.d/k2-creality-bridge`. Use the default managed mode for touchscreen feature controls.

## Documentation

- [What runs in each mode](docs/README.md)
- [API reference for Print, Cloud, the touchscreen and shared services](docs/api.md)
- [Creality Print LAN protocol](docs/creality-print/lan.md) and [Creality Cloud messages](docs/creality-cloud/README.md)
- [Build and verification](docs/creality-cloud/verification.md) and [contributing](CONTRIBUTING.md)

## Affiliation

K2 Unlocked is an independent open-source project. Creality has no affiliation with the project and does not endorse it. Bridge does not bundle proprietary Creality code, scripts or binaries. See [go.mod](go.mod) for the Go libraries used by Bridge.
