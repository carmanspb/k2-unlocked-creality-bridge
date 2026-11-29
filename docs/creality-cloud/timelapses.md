# Timelapses

Timelapse history is a paginated MQTT query. The reply carries JSON metadata and media references. The image and video bytes are fetched separately.

```json
{"method":"get","params":{"getElapseInfor":1,"pageNo":1}}
```

The correlated reply is a top-level data object. This example shows fields exercised in the PC workflow.

```json
{
  "cmd": "getElapseInfor",
  "sn": "EXAMPLE-DEVICE",
  "pageNo": 1,
  "total_pages": 1,
  "totalPrint": 1,
  "content": [
    {
      "printId": "example-job",
      "gcodeFile": "bracket.gcode",
      "gcodeName": "Bracket",
      "start": "2026-11-28_12-00-00",
      "end": "2026-11-28_12-02-00",
      "thumbnail": "https://media.example.invalid/bracket.png",
      "elapsefiles": [
        {
          "file": "https://media.example.invalid/bracket.mp4",
          "name": "bracket.mp4",
          "duration": 3,
          "size": 20480,
          "upload": 0,
          "thumbnail": "https://media.example.invalid/bracket.png"
        }
      ]
    }
  ]
}
```

The PC workflow uses a PNG print preview as the cover and an MP4 clip for playback. Preview references can appear at job and clip level. A local clip uses the advertised media URL in `file`, which the viewer must be able to reach. Uploaded records can include a Cloud identifier in `cloudElapseVideoId` and the compatibility spelling `cloudElapseVideold`. The exact Cloud playback URL exchange and the app's separate save/download behavior still need validation.

## Upload or remove a clip

The request carries a job reference and the clip reference supplied in the list. Upload may also carry a video-operation token. The example intentionally omits credentials.

```json
{"method":"set","params":{"ctrlVideoFiles":{"cmd":"upload","printId":"example-job","file":"https://media.example.invalid/bracket.mp4","token":"<REDACTED>"}}}
```

Use `cmd: "remove"` for removal. The token is optional for removal and required for upload. The RPC acknowledges the operation. A later list response reflects whether the clip was uploaded or removed.

The tested Cloud upload flow sends JSON to `/api/cxy/v2/device/preSubmitTimelapse`. This example shows the request body. The digest and device identity are placeholders.

```json
{
  "mac": "020000000001",
  "printId": "",
  "deviceName": "example-device",
  "md5": "00000000000000000000000000000000",
  "manually": true,
  "name": "bracket.mp4",
  "size": 20480
}
```

The response provides `result.enough`, `result.vodCredential`, and `result.createUploadVideoRequest`. The subsequent video-storage authorization returns `UploadAddress`, `UploadAuth`, and `VideoId`. The file transfer is an object-storage PUT with MIME type `video/mp4`. The tested workflow associates the Cloud record returned during authorization with the timelapse listing. Token values and temporary storage credentials remain private.

## Read the reply by level

| Location | Fields and meaning |
| --- | --- |
| History reply | `pageNo`, `total_pages`, and `totalPrint` describe pagination. `content` contains the print records. |
| Print record | `printId` identifies the job. `gcodeFile` and `gcodeName` label it. `start` and `end` use the illustrated date/time strings. Timezone interpretation is unverified. |
| Clip record | `file` is the media reference, `name` the filename, `duration` the clip length, `size` the byte count, and `upload` the upload status. |
| Cover reference | `thumbnail` can appear both on the print and on each clip. A Cloud preview URL can also appear as `preview` or `cxy_thumbnail`. |

The clip URL and the cover URL identify different objects. The history reply carries neither object body. The exact HTTP headers required for seeking or downloading Cloud-hosted clips are still unverified.

## Verified exchange and follow-up

Cloud testing confirmed timelapse covers and playback. PC tests covered history and upload, plus a removal followed by a history response that no longer listed the clip.

For upload, `ctrlVideoFiles` acknowledges the request before the transfer finishes. Query history again to observe an uploaded clip with `upload:1` and a Cloud video record identifier. The original local clip reference and the Cloud record identifier carry different information. Web playback or upload acceptance does not establish the mobile app's separate save/download request.

## Local media from Moonraker

Set `printer.timelapse_root` to a registered Moonraker file root and set `printer.media_base_url` to a read-only origin that serves that root. The history lists readable MP4 files. Playback and download use the returned file URL, including byte ranges when the media server supports them. A readable PNG in the same directory with the same basename as the MP4 is used as the local cover. If no such PNG exists and catalog metadata includes `gcode_file`, the bridge looks up that G-code file’s PNG cover. Duration is included when the catalog provides it. When catalog metadata supplies `gcode_name` or a valid pair of `start` and `end` strings in the format above, history preserves those values. Unknown job timestamps and Cloud upload IDs stay absent.

A remove request must match both the clip URL and the record ID in the current history. Moonraker handles deletion for writable entries. Cloud upload and Cloud-hosted playback use a separate authorization flow.

Set `cloud.timelapse_upload` to `true` to enable manual uploads. The bridge accepts one transfer at a time and records the Cloud ID only after storage accepts the entire clip. That ID survives bridge restarts and appears in subsequent history replies alongside the local media URL. Live Cloud playback and mobile download for newly uploaded clips still need client verification.

With uploads enabled, a history request can also queue a PNG cover for Cloud hosting after the bridge receives a Cloud session token. The bridge submits the cover digest and printer model to `/api/cxy/v2/device/user/localPrint`, then posts the image with the returned multipart storage policy. The initial history reply uses the local cover URL. A later reply can include the Cloud print ID and the hosted URL in `thumbnail`, `preview`, and `cxy_thumbnail`. Both the local and Cloud print IDs are accepted for clip controls when paired with the exact clip URL.

A clip cannot be removed while its upload is running. After Moonraker confirms local removal, the bridge drops the local upload-history reference. The Cloud-hosted video has its own lifecycle.

The bridge queues missing covers and file previews from a catalog page in one bounded queue. A single worker uploads them in sequence. Duplicate requests for a queued image reuse the pending work, and an MQTT disconnect cancels the queue.

Run `./creality-bridge -config config.local.json -check-backend` to confirm that Moonraker can list the configured root. Register a directory containing finished clips. The Moonraker list reports file metadata and has no render-completion flag. Keep files that are still being rendered outside the published catalog or give them an extension other than MP4 until they are ready.
