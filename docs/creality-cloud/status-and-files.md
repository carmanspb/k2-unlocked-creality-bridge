# Status and file messages

Telemetry carries measurements. Attributes carry properties such as heater targets. Current and target temperatures are separate fields, expressed in whole degrees Celsius.

| Reading | Current telemetry | Target attribute |
| --- | --- | --- |
| Nozzle | `nozzleTemp` | `nozzleTemp2` |
| Bed | `bedTemp` | `bedTemp2` |
| Chamber, where configured | `boxTemp` | `boxTemp2` |

When Moonraker reports an available chamber heater, the bridge publishes `machine_ptc_exist:1` and the permitted target in `maxBoxTemp`. If Klipper specifies a chamber operating limit, the bridge uses the lower of that limit and the heater limit for both reporting and command validation. A missing or unavailable chamber advertises zero for both fields.

The TK profile publishes an array on its telemetry topic, even for a single record. Attributes use a JSON object.

The bridge polls Moonraker for Cloud status after the Creality Cloud MQTT connection and its required subscriptions are established. Polling continues for the lifetime of that session, regardless of app requests, and stops when the session disconnects. The regular interval is four seconds while idle and while printing. An accepted K2 Unlocked temperature, fan, light, or override command can wake the next status poll, with a minimum of one second between reads triggered by commands. The bridge publishes changed fields to Creality Cloud. These intervals govern bridge reporting, while the app controls when users see the updates.

```json
[
  {
    "nozzleTemp": 198,
    "bedTemp": 59
  }
]
```

```json
{
  "nozzleTemp2": 200,
  "bedTemp2": 60
}
```

The stock K2 `cfsList` result carries accessory, rack, and material information. For files, `get pFileList` takes an integer page number. Replies include `pFileList`, `page_size`, and `total_page`. Each entry includes `file_create_time`, `file_size`, `name`, `path`, and `thumbnail`.

The TK plugin-style file list uses `get reqGcodeFile`. Its integer argument packs the origin in the upper 16 bits and a zero-based page in the lower 16 bits. Local files use origin zero and up to five entries per page. The result uses `retGcodeFileInfo` with `tf`, `fileinfo`, and `pageindex`. The `fileinfo` string contains records of the form `/local:<name>:<size>:<modified>;`. This format has local test coverage. Client support for this variant varies by profile.

For example, this TK plugin-style request asks for local origin zero and page zero.

```json
{"method":"get","params":{"reqGcodeFile":0}}
```

The data portion of the reply can include the following property. The semicolon terminates the file record. Page zero reads and sorts a fresh catalog. Later pages use that same catalog even if files are added or removed in Moonraker. They require a successful page-zero request in the current MQTT session and return null when the page is beyond the end.

```json
{"retGcodeFileInfo":{"tf":0,"fileinfo":"/local:bracket.gcode:20480:1785508800;","pageindex":0}}
```

See [Print files and thumbnails](print-files.md) for the stock page object and the separate paths for file content and preview images.

## Status after reconnect

For TK reporting, a successful publication advances the last-reported baseline. A reconnect starts with a fresh snapshot. Missing or invalid readings do not become zero values. The stock numbered telemetry format uses application responses in addition to its MQTT transport behavior. See [Sessions and MQTT topics](session.md) for the topic and QoS differences.
