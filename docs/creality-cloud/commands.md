# Commands and replies

The Cloud sends a JSON object with a `method` and a `params` object. The keys under `params` identify the requested operations. For example, a stock-style nozzle target request on `v1/devices/me/rpc/request/42` has this shape.

```json
{
  "method": "set",
  "params": {
    "nozzleTemp2": 200
  }
}
```

The device publishes its reply on `v1/devices/me/rpc/response/42`. The topic carries the request ID. Stock K2 replies vary by operation and can contain `code` and `msg`, a data object, or both. The TK compatibility profile uses a `code` field for control acknowledgments. Queries can return operation-specific data.

| Method | Example parameter | Meaning |
| --- | --- | --- |
| `set` | `nozzleTemp2` integer | Requested nozzle target in Celsius |
| `set` | `led` integer | Requested light state |
| `get` | `cfsList` | Request CFS inventory in the stock K2 profile |
| `get` | `pFileList` integer | Request a stock K2 file-list page |
| `set` | `jwtToken` string | Deliver a video signaling token |

A successful control reply acknowledges the request. Printer state changes and job progress are reported separately.

## Put the request and result together

A single user action can produce several messages. This stock-style example distinguishes the correlated reply from the subsequent target report. A broker acknowledgment is a separate transport event.

| Role | MQTT topic | JSON body |
| --- | --- | --- |
| Cloud request | `v1/devices/me/rpc/request/42` | `{"method":"set","params":{"nozzleTemp2":200}}` |
| Device reply | `v1/devices/me/rpc/response/42` | `{"code":0,"msg":"success"}` |
| Device attributes | `v1/devices/me/attributes` | `{"nozzleTemp2":200}` |

The target is the requested setting. The measured temperature appears separately as `nozzleTemp`. Query replies can use a different shape even when they share the same request and response topics.

## Duplicate requests and failures

A redelivered MQTT request can carry the same topic ID and body as the original. PC tests covered replying to an identical redelivery without repeating the printer action, and rejecting a conflicting payload with the same ID. A transport reconnect can occur while an action's outcome is still unknown.

Stock-style failures include a code and message, for example `{"code":-1,"msg":"not support the key"}`. The TK control envelope uses `{"code":-1}`. Stock CFS inventory and slot-detail successes are data-only. The TK versions carry the fields at the root and repeat the data under `result`. The timelapse list is a top-level data reply in the PC app flow.
