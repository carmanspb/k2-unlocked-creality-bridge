![K2 Unlocked](https://raw.githubusercontent.com/carmanspb/k2-unlocked/main/assets/banner.png)


<h1 align="center"> K2 Unlocked • Creality Bridge </h1>

The Creality Bridge is a component of [K2 Unlocked](https://github.com/carmanspb/k2-unlocked). It was created so people who switch their K2 printer to K2 Unlocked can keep using Creality Print over their local network and Creality Cloud for remote access.

The bridge uses Moonraker to submit print jobs, monitor and control prints, and read CFS status. The K2 Unlocked camera service owns live video. The bridge relays Creality Cloud signaling to that service. Creality Print LAN integration is planned.


## Configure the bridge

On K2 Unlocked, edit `/mnt/UDISK/.k2-unlocked/printer_data/config/k2-unlocked-services/creality-bridge.cfg`.
For a local build, copy [config.example.cfg](config.example.cfg) to `config.local.cfg`.
Enter your model, MAC address without separators, and firmware version. If you use
Creality Print, set `bind` under `[lan]` to the printer's private IPv4 address.

Use one `key = value` per line, without quotes. Put comments on their own lines
starting with `#` or `;`. Use `true` or `false` for switches and separate
`download_hosts` with commas. Relative paths start in the CFG file's directory.

Run `./creality-bridge -config config.local.cfg` to validate a local copy.
See [Cloud registration](docs/creality-cloud/registration.md) for the key file.

### Upgrading from JSON

Keep the original JSON for rollback. Copy your values into the CFG template,
putting top-level settings under `[bridge]` and nested controls under
`[printer.controls]`. Keep the same `state_directory` to reuse your registration.
You can still pass the original JSON to `-config` or set `bridge_config` in
`/etc/conf.d/k2-creality-bridge` to its absolute path.

## Affiliation
K2 Unlocked  is an independent open-source project for Creality K2 printers.
Creality has no affiliation with K2 Unlocked and does not endorse it.
K2 Unlocked does not bundle proprietary Creality code, scripts, or binaries.
The printer's controllers and MCUs continue to run the Creality firmware already installed on them.
