# Printer status and controls

Status arrives separately from command replies. The examples here use Cloud MQTT topics and the [command envelope](commands.md). JSON examples use synthetic values.

## Print state

The TK job profile sends job identity and state as attributes, and percentage and elapsed seconds as telemetry. This is a sample during a print.

| Publication | JSON |
| --- | --- |
| Attributes | `{"state":1,"print":"bracket.gcode","layer":12}` |
| Telemetry | `[{"printProgress":40,"printJobTime":620}]` |

| `state` | Meaning in the TK job profile |
| --- | --- |
| 0 | Idle |
| 1 | Printing |
| 2 | Complete |
| 3 | Failed |
| 4 | Cancelled |
| 5 | Paused |

For K2 Unlocked, the bridge reports `mcu_is_print: 1` when Moonraker reports printing or paused and `0` otherwise. Workbench uses this flag for jobs without a Cloud print ID. The bridge sends it as an attribute and alongside progress and elapsed time in live telemetry. The bridge also sends `TotalLayer` when Moonraker reports a total and `printStartTime` as Unix seconds when an active history entry matches the current file. The bridge caches the start time for the active job.

The bridge resolves `printFileImg` from the active G-code file's Moonraker
thumbnail. With `cloud.file_previews` enabled and a Cloud media token
available, it also queues that image for hosting and reports the hosted URL
when ready. A file without an embedded thumbnail clears the previous image.

`connect` is a separate availability attribute. `connect:0` indicates an unavailable backend. K2 Unlocked reports estimated seconds remaining in `printLeftTime`, based on elapsed print time and Moonraker file progress. It reports zero while the estimate is unavailable or the job is inactive.

## Pause, resume, and stop

Publish requests on the RPC request topic. Replies use the same ID on the RPC response topic. For a stock control success reply, the known shape is `{"code":0,"msg":"success"}`. The TK control acknowledgment uses `{"code":0}`. A state update reports the resulting transition.

| Action | Request |
| --- | --- |
| Pause | `{"method":"set","params":{"pause":1}}` |
| Resume | `{"method":"set","params":{"pause":0}}` |
| Stop | `{"method":"set","params":{"stop":1}}` |

See [Print files](print-files.md) for local job start and Cloud-supplied print files.

## Temperature, speed, fans, and light

Send the listed key and value under `params` in a `set` RPC. For example, setting the side fan to 50 percent uses `{"method":"set","params":{"auxiliaryFanPct":50}}`.

| Control | Request key and example value | Reported field |
| --- | --- | --- |
| Nozzle target | `nozzleTemp2: 210` | Current `nozzleTemp`, target `nozzleTemp2` |
| Bed target | `bedTemp2: 60` | Current `bedTemp`, target `bedTemp2` |
| Chamber target | `boxTemp2: 35` | Current `boxTemp`, target `boxTemp2` |
| Print speed override | `setFeedratePct: 110` | `curFeedratePct` |
| Model or part cooling fan | `modelFanPct: 75` | `modelFanPct` |
| Back or chamber exhaust fan | `caseFanPct: 40` | `caseFanPct` |
| Side or auxiliary fan | `auxiliaryFanPct: 50` | `auxiliaryFanPct` |
| Chamber light | `led: 1` or `100` for on, `0` for off, and `2`–`99` for brightness | `led_state` |

After Moonraker accepts a fan command, the bridge includes the measured fan value in a subsequent status publication even when it matches the last reported value.



Temperatures are integer degrees Celsius. Fan settings are integer percentages from 0 to 100. The backend profile determines which fan the `fan` alias controls.

## Reading a status update

The status topics can carry a subset of fields. This example is an attribute update after a fan or light change. Speed and flow overrides use telemetry.

```json
{"modelFanPct":75,"caseFanPct":40,"auxiliaryFanPct":50,"led_state":1}
```

Fan percentages and LED state describe reported settings. This example contains no measured fan RPM. During temperature changes, compare the target attribute to the measured value in telemetry. A successful target reply can arrive while the heater is still warming up.

## Control readback

`stop:1` cancels a print or pending transfer. Bridge accepts `stop:0` and `stop:2` without action. Check job status after cancellation. For speed changes, read `curFeedratePct`. Flow has its own control, `setFlowratePct`.

## Manual movement on K2 Unlocked

The bridge forwards single `G28`, `G0`, and `G1` commands from Cloud `gcodeCmd` RPCs directly to Moonraker, including moves with an extruder axis or feed rate. Klipper handles motion validation. Cloud `autohome:0` forwards `G28`.

## Emulator movement and print preparation

With the stock K2 peripheral profile, the bridge accepts `set gcodeCmd` for `G28`, `G28 X Y`, `G28 Z`, and bounded single-axis `G0` or `G1` requests. The simulator interprets the requested coordinate as absolute, checks its axis limits and rejects movement during printing. The bridge requires the backend to advertise `cloud_manual_motion.enabled` in its configuration settings before dispatch. The PC emulator advertises this capability. The native printer backend does not.

The PC emulator accepts standalone `enableSelfTest`, `autoLeveling`, and `chatteringOpt` options with integer values 0 or 1. It also accepts `autoLeveling` and `chatteringOpt` in a single request. The stock K2 peripheral profile forwards these simulated settings to the emulator’s preparation endpoint. After backend acknowledgment, the bridge publishes the settings before the RPC reply. A real print-start self-test, leveling, or vibration compensation requires a native backend operation.

A local print-start request with `enableSelfTest:1` records the simulated option before starting the file when the PC emulator accepts it. If the preparation endpoint rejects the option, the bridge rejects the start. The Cloud-download print-start path still requires the self-test option to be disabled.
