# Packaged defaults and PC testing

## Printer startup

The [packaged CFG](../packaging/creality-bridge.cfg) ships without a printer identity or fixed IP. Installation places it in `printer_data/config/k2-unlocked-services/`. The packaged service needs no manual settings for local discovery or registration.

- OpenRC asks K2 System for `factory.model` before dropping privileges. The helper reads no user configuration. The service receives the model in `K2_BRIDGE_MODEL`.
- For new registrations, Bridge reads the Wi-Fi MAC and falls back to Ethernet if Wi-Fi has no valid address. An existing registration keeps its original Cloud MAC in private state, so it survives changes to the network interfaces. Cloud serial fields use the bridge-specific `K2U-<MAC>` identity.
- Bridge reads `/etc/k2-unlocked/firmware-version`. Images without a version file report `K2 Unlocked`.
- The packaged `[lan]` section enables automatic address selection. nginx proxies HTTP from port 80 to loopback port 8081. WebSocket, local camera signaling and discovery follow the active private IPv4 address on Ethernet or Wi-Fi. The service listens for network changes only while Print is enabled.

The packaged Cloud configuration enables file rename, hosted file previews and manual timelapse upload. Creality Print discovery and camera access are also enabled by the packaged configuration.

Cloud media can remain reachable with Print off. See the [media access rules](api.md#cloud-media) and [operating modes](operating-modes.md).

### Temporary transfer storage

The packaged service stages LAN uploads, Cloud G-code downloads and decompression,
and timelapse uploads in `/mnt/UDISK/.k2-unlocked/scratch/creality-bridge/`.
Platform Data Layout creates this private directory for the `creality-bridge`
account at boot. Bridge locks it for its process lifetime, including while
Print and Cloud are off. A second Bridge process using the same storage is
rejected before cleanup. Completed and failed transfers remove their files;
startup and orderly shutdown remove abandoned Bridge staging files, retaining
the lock file and any files outside the reserved staging-name prefixes.
Registration and other persistent state stay in `state_directory`.

Set `temporary_directory` under `[bridge]` to change the directory. Existing
configurations without that setting use `tmp` inside `state_directory`.
An explicit `[lan] upload_directory` still overrides the LAN staging path;
it receives its own exclusive lock and the same cleanup and budget rules.
Use dedicated persistent directories writable by the service account.
There is no fallback to the system temporary directory. Old `lan-uploads`
files from earlier versions are left untouched; after stopping the older
service, abandoned `creality-lan-gcode-*` files there can be removed.

### Transfer capacity

The `spaceInfo` query reports whole MiB available to stage a single file.
The bridge checks the configured transfer filesystem, subtracts headroom and
active reservations, then applies the remaining shared budget and the file
size limit for that protocol. The packaged configuration stages files on the
printer data partition. With custom paths, the result describes the staging
filesystem only. Moonraker still needs space for its own copy. Other transfers,
multipart overhead and decompression can reduce what fits at upload time.

The shared reservation budget is 768 MiB, with 16 MiB free-space headroom.
Known upload lengths reserve their bounded length; unknown LAN lengths reserve
the 512 MiB file limit. Gzip downloads also reserve the 128 MiB decoded-file
limit while retaining compressed input. Timelapses reserve their exact size.
Reservations conservatively include space promised to concurrent transfers.
LAN requests return HTTP 503 when storage is busy or full; Cloud transfers
report failure through their existing progress/log path. Normal file-size
limits remain unchanged. Moonraker saves accepted G-code in `printer_data/gcodes/`.

## PC testing and overrides

For an emulator use explicit model, MAC, firmware version and a test bind address. Explicit values in an existing file override detected values. See [LAN testing](creality-print/lan.md). Restart Bridge after editing the file.

## Configuration and upgrades

Write one `key = value` per line without quotes. Put comments on their own lines starting with `#` or `;`. Use `true` or `false` for switches. Separate `download_hosts` with commas. Relative paths start in the CFG directory.

For a local build, copy [config.example.cfg](../config.example.cfg) to `config.local.cfg` and validate it with `./creality-bridge -config config.local.cfg`.

When moving from JSON, keep a backup. Move top-level settings into `[bridge]` and nested controls into `[printer.controls]`. Keep the same private `state_directory` to reuse issued credentials. Legacy JSON works with `-config` or an absolute `bridge_config` path in `/etc/conf.d/k2-creality-bridge`. Use the default managed mode for touchscreen feature controls.
