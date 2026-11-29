# Registration

## Get a TK file from Creality Cloud

The TK file is a device registration credential exported from the Creality Cloud.

1. Sign in to the Creality Cloud app with the account you want to use.
2. Open the device list and choose **Add Device**.
3. Select **Raspberry Pi**, then **Create Raspberry Pi**.
4. Tap **Download Key File** and save the `.tk` file somewhere private.

The location of **Add Device** can vary by app version. [Creality’s key-file instructions](https://www.crealitycloud.com/post-detail/63172fd43f0874f62b74f068)

Keep the file out of Git, logs, and issue attachments.

## Model-selecting TK import

For first registration, the device client extracts the key from the exported file and sends an HTTPS POST to `/api/cxy/v2/device/user/importDevice` on the API host for its region. Creality Cloud accepted this exchange in a PC test. The key goes in the `__CXY_JWTOKEN_` header. The body contains the device MAC, integer `iotType`, and product code in `deviceName`.

For a K2 Plus, the request body looks like this. The MAC is synthetic.

```json
{"mac":"020000000001","iotType":1,"deviceName":"F008"}
```

| Body field | Value |
| --- | --- |
| `mac` | Stable device MAC as 12 hexadecimal characters. |
| `iotType` | Integer `1` for model-selecting import. |
| `deviceName` | Product code. `F008` is K2 Plus, `F012` is K2 Pro, and `F021` is K2. |

The reply must contain `code: 0` and a nonempty `result.tbToken`. The issued `tbToken` is the credential used for later MQTT sessions. The local file path does not appear in the request.

A separate key-import format posts `{"machineCode":"<TK key>"}` to `/api/cxy/v2/device/importDevice` and expects `result.tbToken`, `result.deviceName`, `result.iotType`, and `result.regionId`. This variant was checked with local fixtures. Live acceptance was confirmed for the model-selecting exchange above.

When a fresh import response includes a MAC address or model, the bridge saves a match flag alongside the existing credentials. A missing or non-string identity field leaves its flag absent. These flags describe the import response only. The configured identity remains the identity used in the MQTT declaration.
