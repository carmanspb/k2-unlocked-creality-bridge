# Replay fixtures

These synthetic scenarios describe selected Creality Cloud message sequences. They use made-up device values, credentials, and URLs. The fixture transport should intercept the URLs and serve local test data.

| Fixture | Flow |
| --- | --- |
| [Printer controls](printer-controls.json) | Pause, resume, heater, speed, invalid fan setting, and stop |
| [Stock file page](stock-file-page.json) | Page attributes before the RPC reply and an invalid page request |
| [TK app file page](tk-app-file-page.json) | PC app pagination, ordered catalog publication, and page boundaries |
| [TK app timelapse history](tk-app-timelapse-history.json) | Python PC history response with and without clips on the requested page |
| [TK PC CFS inventory](tk-pc-cfs-inventory.json) | Complete Python PC inventory reply with a matching synthetic Go backend response |
| [TK local print](tk-local-print.json) | Select a local file, acknowledge it, and report printing |
| [TK Cloud print](tk-cloud-print.json) | Admit a URL job and report completed download progress |
| [CFS settings](cfs-settings.json) | Box humidity, slots, spool holder, edit readback, and refill state |
| [Timelapse upload](timelapse-upload.json) | History before upload, admission, and history after upload |
| [Video switch](video-switch.json) | Deliver the token and turn the PC app video session on and off |

## Replay a scenario

1. Configure a test backend using the fixture's `setup` text. The `profile` identifies the expected codec. `tk-app` means the TK profile with the app message variants exercised in PC tests.
2. Inject each `cloud` step as an MQTT publication. Before sending the next request, collect the expected `device` messages in order. For asynchronous steps, drive the simulated backend until it reaches the state in the fixture.
3. Save the selected exchange to a JSON document with the same `profile` and a `steps` array containing `side`, `topic`, and `body`. Leave unrelated status messages out of this transcript. In a live session, status updates can interleave with RPCs. Apply ordering assertions to the selected exchange.
4. Compare the transcript with the fixture from this directory.

```sh
python3 check_transcript.py tk-local-print.json observed.json
```

An `exact` step checks the complete JSON value. A `subset` step checks all listed fields recursively and allows extra object fields. Array lengths and element order remain exact in both modes. For example, a fixture with two slots expects two slots. JSON types matter, so `true` does not match `1`.

These fixtures cover selected MQTT messages. They require a harness to supply backend state, negotiate video, serve HTTP fixture responses, and record messages. Cloud playback URL negotiation, mobile media downloads, and unverified dryer messages are outside these fixtures.
