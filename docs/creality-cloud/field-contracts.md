# Request field contracts

These tables describe known Cloud request and reply formats. Ranges labeled as PC test limits apply to those fixtures. A capability can vary by device profile or client version.

## Common envelope

MQTT requests use `v1/devices/me/rpc/request/<id>`. Verified exchanges use positive decimal IDs and replies on the matching response topic. The UTF-8 JSON body has exactly two required fields: `method` is `get` or `set`, and `params` is an object. A single property is expected unless the operation defines a compound request. JSON booleans are distinct from integers such as `0` and `1`.

A successful TK control returns `{"code":0}`. A stock-style control adds `"msg":"success"`. Query replies can instead be data-only or contain data next to the acknowledgment. Invalid or unsupported requests can return `code:-1`. Backend failures may leave the physical outcome unknown. A repeat can issue the same printer action again if the first attempt took effect.

## Printer controls

All rows use `set`. The named parameter is required.

| Parameter | Type and accepted values | Separate report |
| --- | --- | --- |
| `pause` | Integer. TK accepts `0` resume or `1` pause. | Job `state` |
| `stop` | Integer. `1` cancels. TK treats `0` and `2` as no-ops. | Job `state`. An in-flight print download can end before the printer reports cancellation. |
| `nozzleTemp2`, `bedTemp2`, `boxTemp2` | Nonnegative integer Celsius. The configured heater limit applies separately. | Target attribute and independent current-temperature telemetry |
| `setFeedratePct`, `setFlowratePct` | Positive integer percentage. The configured override bounds apply separately. | The speed report uses `curFeedratePct`. |
| `modelFanPct`, `caseFanPct`, `auxiliaryFanPct` | Integer percent from 0 to 100. These identify separate fans. | Matching fan setting |
| `led` | Use integer `0` or `1` for off/on. Intermediate brightness behavior needs separate verification. | `led_state` for off/on |

## Print files

| Operation | Required fields | Optional fields or variation | Reply and later messages |
| --- | --- | --- | --- |
| Stock browse | `get`, `pFileList` positive one-based integer | PC app tests used a page limit of 65,535. | Page attributes, then correlated page reply. `page_size` is the number of records returned. |
| TK browse | `reqGcodeFile` integer. The tested local format uses origin zero and a 16-bit page. | Plugin-style `get`. The PC app also exercised `set`. | Depending on the path, legacy file records and preview-aware objects precede the correlated result. |
| Prepare and inspect | `set parseLocalGCodeFile` or `get queryParseGCode` with a string local reference | Separate RPC IDs for preparation and inspection. | Preparation acknowledgment. Inspection returns state, URL/reference, and available filament metadata. |
| TK local start | `set opGcodeFile` string with a catalog reference such as `printbox:/local/bracket.gcode`. | PC app variant accepts `printId` string, `token` string, `enableCfs` and `enableSelfTest` integer 0/1, and `filamentsList` array of up to 16 entries. | The dedicated TK path sends a normalized file attribute before the RPC acknowledgment. Job state changes separately. |
| Cloud job | `set print` string URL | The TK transfer path accepts optional `printId` string. The stock format also carries job metadata, self-test, and CFS fields. | Admission acknowledgment, independent `dProgress` updates, then print state if the job starts. |
| Stock file transfer | `set sendFile` string URL | Use an encoded URL. The server's maximum accepted URL length is unverified. | Admission acknowledgment. Transfer completion is separate. |

## CFS and spool holder

| Operation | Required fields | Reply and later messages |
| --- | --- | --- |
| Inventory | `get cfsList` integer `1` | Box environment and slots appear under `cfsList`. External spool details are in `rackFilament`. The TK reply adds `code` and a `result` copy. |
| Slot detail | `get cId` string. Physical slot IDs follow `T[1-4][A-D]`. Stock accepts external `R1A`; TK also accepts `T0A`. | Material detail, including string nozzle limits and pressure advance. |
| Material edit | `set` with all eight string fields shown in [CFS](cfs.md#read-or-edit-a-slot). | Acknowledgment. Read the detail again to verify the stored fields. |
| Refresh RFID | `set` with a physical slot `cId` and integer `cRFIDRefresh:1`. | Acknowledgment, then slot RFID and activity state. |
| Feed | `set feed` integer `1` load or `0` unload. | In the PC-tested format, optional fields include `cId` and integer `feedStateTemp2` in Celsius. Later reports show activity and selection. |
| Read settings | `get cfsInfo` integer `1` in the PC app path. | Includes `autoRefill`, `cAutoFeed`, `cSelfTest`, `cAutoUpdateFilament`, and `cfsName`. |
| Toggle refill | `set autoRefill` integer `0` or `1`. | Acknowledgment and later inventory or settings report. It does not report a physical swap. |

[Box environment and dryer status](cfs.md#box-environment-and-dryer-status) describes optional bin fields and the limits of known dryer controls.

## Timelapses and video

| Operation | Required fields | Optional fields or variation | Reply and later messages |
| --- | --- | --- | --- |
| Timelapse history | `get` with integer `getElapseInfor:1` and integer `pageNo` from 1 to 65,535 in the PC-tested format. | Pagination metadata is in the reply. | Top-level history object. Cover and clip references are fetched separately. |
| Timelapse control | `set ctrlVideoFiles` object with `cmd` string `upload` or `remove`, plus string `printId` and `file`. | The request parser accepts an optional `token` string. The tested Cloud upload also requires authorization. | Acknowledgment. Query history again for `upload:1` and the Cloud record ID, or for removal. |
| Video token | `set jwtToken` string. | TK also accepts `token` and shared attributes. | RPC acknowledges delivery. Shared attributes do not carry an RPC ID. |
| Video switch | `set livestream` integer `0` or `1` in the PC-tested format. | Optional string `token`. | Correlated result includes `livestream`. SDP, ICE, and peer status use the separate signaling connection. |

See [replay fixtures](fixtures/README.md) for the message order and which fields each example checks.
