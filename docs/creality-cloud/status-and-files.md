# Status and file messages

Telemetry carries measurements. Attributes carry properties such as heater targets. Current and target temperatures are separate fields, expressed in whole degrees Celsius.

| Reading | Current telemetry | Target attribute |
| --- | --- | --- |
| Nozzle | `nozzleTemp` | `nozzleTemp2` |
| Bed | `bedTemp` | `bedTemp2` |
| Chamber, where configured | `boxTemp` | `boxTemp2` |

The TK profile publishes an array on its telemetry topic, even for a single record. Attributes use a JSON object.

The bridge reads Moonraker once when it connects to MQTT to publish initial device status. It then polls only while recent Creality app requests indicate activity. The printer view has been observed requesting CFS inventory about every three seconds. Polling stops after twelve seconds without an eligible request and resumes when activity returns. While active, the regular interval is five seconds. The OpenKlipper profile uses three seconds while printing and checks the CFS slot revision on routine polls. It rereads the full slot profiles when the revision changes and on the first poll after 30 seconds. An accepted OpenKlipper temperature, fan, light, or override command can wake the next status poll, with a minimum of one second between reads triggered by commands. The bridge publishes changed fields to Creality Cloud. Between app requests, the Cloud may display the last reported status. Download progress is published from the transfer state independently of Moonraker polling. These intervals govern bridge reporting, while the app controls when users see the updates.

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

The stock K2 `cfsList` result carries accessory, rack, and material information. For files, `get pFileList` takes an integer page number. Observed replies include `pFileList`, `page_size`, and `total_page`. Each entry includes `file_create_time`, `file_size`, `name`, `path`, and `thumbnail`.

The TK plugin-style file list uses `get reqGcodeFile`. Its integer argument packs the origin in the upper 16 bits and a zero-based page in the lower 16 bits. Local files use origin zero and up to five entries per page. The result uses `retGcodeFileInfo` with `tf`, `fileinfo`, and `pageindex`. The `fileinfo` string contains records of the form `/local:<name>:<size>:<modified>;`. This format has local test coverage. App acceptance of this variant still needs validation.

For example, this TK plugin-style request asks for local origin zero and page zero.

```json
{"method":"get","params":{"reqGcodeFile":0}}
```

The data portion of the reply can include the following property. The semicolon terminates the file record. Page zero reads and sorts a fresh catalog. Later pages use that same catalog even if files are added or removed in Moonraker. They require a successful page-zero request in the current MQTT session and return null when the page is beyond the end.

```json
{"retGcodeFileInfo":{"tf":0,"fileinfo":"/local:bracket.gcode:20480:1785508800;","pageindex":0}}
```

See [Print files and thumbnails](print-files.md) for the stock page object and the separate paths for file content and preview images.

## Reporting behavior exercised on the PC

For TK reporting, a successful publication advances the last-reported baseline. A reconnect starts with a fresh snapshot. Missing or invalid readings do not become zero values. The stock numbered telemetry format uses application responses in addition to its MQTT transport behavior. See [Sessions and MQTT topics](session.md) for the topic and QoS differences.
