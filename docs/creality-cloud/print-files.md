# Print files and thumbnails

## Browse and inspect local files

The stock-style request uses a one-based page. This example shows the request and a single-item result on the correlated RPC topic.

```json
{"method":"get","params":{"pFileList":1}}
```

```json
{
  "pFileList": [
    {
      "name": "bracket.gcode",
      "path": "/mnt/UDISK/printer_data/gcodes/bracket.gcode",
      "file_size": 20480,
      "file_create_time": 1785508800,
      "thumbnail": "/mnt/UDISK/creality/local_gcode/original/bracket.png"
    }
  ],
  "page_size": 1,
  "total_page": 1,
  "code": 0,
  "msg": "success"
}
```

`page_size` counts the entries in this reply. Stock sends the page as attributes before adding `code` and `msg` to the RPC reply. `cxy_thumbnail` holds a preview URL. With a media origin, a `get reqGcodeFile: 0` response can include `pFileList`, `retGcodeFileInfo` and `retGcodeFileInfo2`. The separate TK plugin-style `get reqGcodeFile` uses packed origin/page and a text record format. See [Status and file messages](status-and-files.md).

| Action | Request | Reply or follow-up |
| --- | --- | --- |
| Prepare file details | `{"method":"set","params":{"parseLocalGCodeFile":"printbox:/local/bracket.gcode"}}` | Control acknowledgment |
| Read file details | `{"method":"get","params":{"queryParseGCode":"/local/bracket.gcode"}}` | `state`, `url`, `filamentsList`, `filamentColorUsedList` |
| Delete one local file | `{"method":"set","params":{"opGcodeFile":"deletebox:/local/bracket.gcode"}}` | Control acknowledgment |
| Delete a batch | `{"method":"set","params":{"deleteLocalFiles":["/local/bracket.gcode"]}}` | Control acknowledgment |

## Start a local print

The local selection format uses a catalog path. An existing file can be selected with `opGcodeFile: "printbox:/local/bracket.gcode"`. App-style tests also accept the printer storage path prefixed with `printbox:`. A CFS request can carry slot assignments in the same envelope.

```json
{
  "method": "set",
  "params": {
    "opGcodeFile": "printbox:/mnt/UDISK/printer_data/gcodes/bracket.gcode",
    "printId": "example-job",
    "enableCfs": 1,
    "enableSelfTest": 0,
    "filamentsList": [{"filamentId":"T1A","cId":"T1B"}]
  }
}
```

`filamentId` identifies the print material, and `cId` identifies the selected slot in the ID-based mapping. Color/type-assisted mappings use `filamentType`, `filamentsColor`, and `cId`. Those depend on file metadata. A valid mapping alone cannot confirm a physical filament change.

## Retrieve a Cloud-supplied print file

`{"method":"set","params":{"sendFile":"https://media.example.invalid/bracket.gcode.gz"}}` requests transfer without starting a print. A Cloud print request uses `print` for the URL and can carry a `printId`, `gcodeName`, CFS options, and self-test options.

The request carries a URL. The printer-side client retrieves the file body over HTTP(S) with GET. The documented stock transfer uses the filename from `Content-Disposition` and checks `x-oss-hash-crc64ecma` against the downloaded bytes before any gzip decompression. The TK plugin-style transfer uses `Content-Length` and has a separate intake contract. For a stock response with both an attachment filename and CRC64, the bridge uses the attachment filename even if the URL contains a G-code name. Other TK print downloads use the name in the URL when available and fall back to a valid attachment filename for an opaque URL. A start acknowledgment does not report that the bytes arrived or that the job started.

## Where thumbnail images come from

A local thumbnail can come from a slicer preview embedded in the G-code. Bridge reads Moonraker file metadata for thumbnail paths and serves the selected PNG. A direct LAN URL requires the viewer to reach the advertised media address.

Bridge sends a JSON POST to `/api/cxy/v2/device/user/localPrint`. The request contains `printer` model metadata, `localPrintId`, `fileName`, `thumbnailMd5`, and `type`. The response supplies `result.id` and an `uploadPolicy` with a storage host and object key. A multipart POST sends the policy fields and a `file` part with MIME type `image/png`. The storage URL is then used in `cxy_thumbnail` and can also appear as `thumbnail` or `preview` in related records.

```json
{
  "printer": {"internalName":"F008","name":"K2 Plus","type":1},
  "localPrintId": "0123456789abcdef01234567",
  "fileName": "bracket.gcode",
  "thumbnailMd5": "00000000000000000000000000000000",
  "type": 1
}
```

The storage POST uses fields named `key`, `OSSAccessKeyId`, `policy`, `Signature`, and `callback` from the issued policy, followed by the PNG file part. The example digest above is a placeholder for the MD5 of the actual PNG bytes.

## Keep file and image references separate

A catalog item's `path` identifies a printer-local file. A prepare or print request uses a local-file reference derived from that identity. The stock `thumbnail` field can contain a printer-side image path. The Cloud preview extension `cxy_thumbnail` contains the URL used for image retrieval. `print` and `sendFile` can carry inbound download URLs. These fields serve different directions and should be documented separately in any fixture.

| Transfer | Where the reference comes from | What crosses HTTP |
| --- | --- | --- |
| Cloud print or file delivery | Incoming RPC `print` or `sendFile` | Print file body downloaded by the device |
| Local file thumbnail | Moonraker thumbnail metadata or the embedded print preview | PNG bytes served from a reachable media address |
| Cloud file thumbnail | Cloud preview upload authorization | PNG bytes uploaded to object storage, then referenced by URL |

## Message order by operation

| Operation | Incoming RPC | Outgoing messages and validation |
| --- | --- | --- |
| Browse in File Manager | `set reqGcodeFile: 0` | Publishes one `retGcodeFileInfo` attribute update containing the text catalog, then returns a correlated `code: 0` acknowledgment. |
| Browse with thumbnails | `get reqGcodeFile: 0` with a media origin | Publishes a legacy attribute update with `retGcodeFileInfo` and `retGcodeFileInfo2`, then a separate `pFileList` update, then the correlated reply. |
| Prepare and inspect | `set parseLocalGCodeFile`, followed by `get queryParseGCode` | Acknowledges the preparation request and returns a separate detail result with `state`, `url`, and filament metadata. A ready result has `state:2`. Preparation and file-detail queries accept `/local/`, `printbox:/local/`, and the printer G-code catalog path. File Manager uses the prefixed reference, and the web Local File tab uses the catalog path. |
| Start a TK local job | `set opGcodeFile` with a local catalog reference | The dedicated TK local-print path publishes a normalized `opGcodeFile` attribute and a correlated acknowledgment. Later job state reports printing. App requests can include print options and CFS fields. |
| Receive a Cloud job | `set print` with a URL | The correlated response acknowledges admission. Download telemetry uses `dProgress`, separately from the job's `printProgress`. |

The File Manager form uses integer Unix timestamps in its text records and returns an empty `fileinfo` string with the requested page number when there are no more files. The separate preview-aware response carries two legacy forms. `retGcodeFileInfo.fileInfo` is a text record field with a capital `I`, and `retGcodeFileInfo2` is an array of richer file objects. Legacy thumbnail references can start with the literal `humbnail/`. The separate TK plugin-style listing uses a lowercase `fileinfo` field. In a live K2 Plus test, the web **Local File** tab rendered preview URLs supplied by `get pFileList`. The **File Manager** drawer listed the files from `set reqGcodeFile` with generic icons. Adding `retGcodeFileInfo2` or the legacy `fileInfo` thumbnail records to that attribute update did not change the icons. The bridge keeps the File Manager reply in the verified text-only format. The Creality Cloud web File Manager reads only `retGcodeFileInfo.fileinfo` and uses records with exactly four colon-separated fields (folder, filename, size, and timestamp). Its parser leaves the row thumbnail empty. The structured `pFileList` reader uses `cxy_thumbnail`. A fifth field in the text record would cause the web File Manager to skip that file.

The bridge's local file path uses the Moonraker G-code catalog. Set `printer.media_port` to serve thumbnails through the bridge. The bridge reads candidate PNG paths from Moonraker metadata. Local and downloaded Cloud jobs support the app print envelope with a print ID and an empty filament list. With native CFS enabled, an empty list leaves material selection to the printer. For a nonempty slot mapping, enable native CFS and send `enableCfs:1`. The bridge submits `BOX_PRINT_INFO` through Moonraker to inspect the file. It requires a destination for every inspected tool and rejects missing or ambiguous material matches. It then submits one `BOX_PRINT_START` command with the complete map. Klipper validates the file and the live slot state before starting. Local print starts can record an enabled self-test option when the PC emulator accepts it. The emulator records the option for client verification. Cloud-download starts with self-test enabled are rejected before transfer. For Cloud downloads, the stock value `enableSelfTest:-1` leaves self-test untouched. The stock envelope can also carry an empty `gcodeName` or `printId`.

The Go bridge accepts TK Cloud print downloads and stock attachment downloads only from exact hostnames in `cloud.download_hosts`. The list is empty by default. Transfers use HTTPS and require every DNS answer for the host to be public. Redirects are disabled. The bridge requires a bounded content length for TK print downloads. Stock attachments may omit the length for transfer-only and print-start requests when the response includes an attachment filename and CRC64. The bridge still caps bytes read, verifies the required stock checksum before optional gzip decompression, and streams the file into Moonraker. It rejects known name collisions. Completion progress reaches 100 after Moonraker accepts the upload and any requested print start. Stopping a pending Cloud print cancels its transfer before the bridge forwards the stop to Moonraker. The bridge resets a failed or cancelled transfer to `dProgress:0` so a partial percentage does not appear indefinitely. A separate Cloud failure code for this telemetry has not been verified.

Both delete forms use the Moonraker G-code catalog. Every requested path must identify a writable catalog entry before deletion starts. A batch accepts up to 100 paths, skips duplicates, and stops at the first Moonraker failure. Earlier successful deletions in that batch remain applied. Refresh the catalog after a failure to see which files remain.

With native CFS enabled, `queryParseGCode` can include `filamentsList` from Klipper's file inspection. Each entry carries the source `filamentId` accepted by the mapped start request, plus `filamentType` and `filamentsColor` when the file provides them. Destination slots are chosen in the start request. When native inspection is unavailable, the bridge still returns the basic file detail. Per-tool usage is omitted because the native inspection reports tool identities and profiles without usage lengths.

Set `cloud.file_previews` to `true` to let the bridge upload local G-code thumbnails to Creality Cloud after it receives a Cloud session token. This uses the local media PNG and the upload policy described above. The catalog initially uses the local image. Later replies and attribute updates use the hosted `cxy_thumbnail` URL once upload succeeds. Hosted previews are cached across restarts by file path, size, and modification time. The default leaves images on the local media origin.

Set `cloud.file_rename` to `true` to accept the TK request `opGcodeFile: "renamebox:/local:sub/old.gcode:new.gcode"` and the stock request `reNameGcode: {"filePath":"/mnt/UDISK/printer_data/gcodes/sub/old.gcode","type":1,"reName":"new.gcode"}`. Both move a writable G-code file to a new basename at the catalog root. A successful TK rename publishes its `opGcodeFile` value. Moonraker's move API has no atomic no-overwrite option. The bridge checks for a collision in the catalog before moving, but a file created by another client after that check can still be replaced. Rename defaults to disabled.

The bridge accepts the stock `get pFileList` request with a positive, one-based page number. This form returns up to ten entries and publishes the catalog attributes before the RPC acknowledgment. It uses the same Moonraker catalog as the other file-list formats.

In app listings, names with a colon or semicolon appear in the structured file arrays. The bridge omits those entries from the delimited text fields, which have no escaping. The legacy-only TK listing rejects a refresh containing an ambiguous filename.

The bridge includes `filamentColorUsedList` when the backend supplies a valid `used_mm` value for every tool in `print_info.tools`. Entries follow the same order as `filamentsList`. The PC emulator supplies these values, including the reference fixture's 1200 value. The current native Klipper mapping reports tool identity without usage length. Check the client’s units before displaying these values.
