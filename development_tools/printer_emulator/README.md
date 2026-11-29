# Printer emulator

Run from the repository root with Python 3.11+. The HTTP backend and profiling use the Python standard library.

```sh
python -m development_tools.printer_emulator --cpu-profile
```

This standalone process serves a synthetic Moonraker HTTP backend at
`http://127.0.0.1:17127`. It opens no printer connection, uses no account/key,
and does not connect to Creality Cloud. Stop with Ctrl+C or SIGTERM.
Use `--port 0` for an automatically allocated port; the startup JSON prints it.

The repeating cycle is idle (60 s), heating (30 s), printing (90 s), paused
(20 s), final printing (30 s), complete (20 s), cooling (30 s): 4 min 40 s total.
Every stage is under two minutes. Position, progress, layers and filament levels
change while printing, along with fan/speed/flow readings; temperatures and humidity change continuously. Idle also
occasionally removes/reinserts a simulated spool. Use `--stage-seconds 2` for
fast checks, or any integer 1..120 to override each stage.

Queries and commands affect only generated state and an in-memory file catalog.
Pause/resume/stop/start, bounded heater targets, speed/flow, fans/light, homing,
and native auto-refill are simulated. No G-code is executed. Job, heater
and peripheral overrides last until the next automatic stage boundary, which is logged. Material
editing, RFID refresh, load/unload timing and file thumbnails are simulated.
Physical CFS mechanics are not executed.
`--cfs-schema stock-t1` selects the legacy query layout; default is native-v1.

Use `--commands-profile stock-k2` (default) or `--commands-profile native-k2` to select the emulator’s fan and light commands. You can also set `commands_profile` in the emulator JSON config. Set the bridge’s `printer.commands_profile` to match. Each run supports only the selected command set. CFS schema selection is independent.

```sh
curl http://127.0.0.1:17127/emulator/status
curl 'http://127.0.0.1:17127/printer/objects/query?extruder=temperature,target&print_stats=state,filename,print_duration,info'
curl -H 'Content-Type: application/json' -d '{"script":"M104 S220"}' http://127.0.0.1:17127/printer/gcode/script
```

Each run writes a separate ignored directory under
`local-reports/printer-emulator/`:

| File | Contents |
| --- | --- |
| `run.json` | Endpoint and scenario configuration |
| `traffic.jsonl` | Received backend requests, returned replies, correlation and latency |
| `events.jsonl` | Stage transitions and generated state |
| `profile.jsonl` | Continuous CPU, peak RSS, traffic counts and timing measurements |
| `cpu.prof` | Optional cumulative cProfile snapshot, overwritten every profiling interval |

JSONL logs rotate at 2 MiB with five backups per channel. Headers/credentials are
not logged; sensitive fields and URLs are redacted. Logs are local diagnostic
data, not fixtures to commit. Profiling covers the emulator process, not a separate
bridge process. cProfile adds overhead; omit the flag for baseline measurements.

`RecordingBackendTransport` and `RecordingCloudTransport` in `recording.py` can
wrap test transports to record bridge-side commands and publications. The standalone emulator has no Cloud connection.

A bounded full-cycle check:

```sh
python -m development_tools.printer_emulator --port 0 --stage-seconds 2 --duration 15 --profile-interval 1 --cpu-profile
```

## Fast-print workload

Use `--workload fast-print` or set `"workload": "fast-print"` in the emulator JSON to run a repeating high-motion print. The emulator updates simulated state at 10 Hz by default in this mode. Use `--tick-seconds` to override that interval. The bridge reads the latest state on each Moonraker poll, so the emulator update rate does not change the Cloud reporting cadence.


## Media fixtures

The emulator serves synthetic G-code, generated PNG thumbnails, and the bundled [MP4 timelapse](fixtures/fixture_timelapse.mp4) through its loopback Moonraker file API. Set `printer.media_port` in the bridge config to serve those files to the Creality app through the bridge.

The emulator advertises its speed and flow limits through the Moonraker configuration query. With the native CFS profile, `fixture_multicolor.gcode` reports two tools through
`BOX_PRINT_INFO`. Send both assignments in a Creality Cloud start request, for
example source `T1A` to slot `T1B` and source `T1B` to `R1A`. The emulator
validates the full map before starting the simulated print and shows the first
tool's destination as the loaded slot. Run this check while the emulator is idle.

The emulator accepts small multipart G-code uploads through Moonraker's
`/server/files/upload` route. The complete HTTP body must fit within 64 KiB.
Uploaded files appear in the virtual catalog and can start a simulated print.
The emulator records file metadata in memory and discards the uploaded bytes.

For mapped starts on an uploaded file, include slicer comments for
`filament used [mm]`, `filament_colour`, and `filament_type`. The emulator
uses positive lengths to identify the used tools and preserves their original
indices, including gaps. It keeps the extracted tool metadata with the
catalog entry.
