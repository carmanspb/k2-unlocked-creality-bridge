# Registration

## Get a TK file from Creality Cloud

The TK file is a device registration credential exported from the Creality Cloud.

1. Sign in to the Creality Cloud app with the account you want to use.
2. Open the device list and choose **Add Device**.
3. Select **Raspberry Pi**, then **Create Raspberry Pi**.
4. Tap **Download Key File** and save the `.tk` file somewhere private.

The location of **Add Device** can vary by app version. [Creality’s key-file instructions](https://www.crealitycloud.com/post-detail/63172fd43f0874f62b74f068)

Keep the file out of Git, logs, and issue attachments.

## Register the bridge

Place one exported `.tk` file beside `creality-bridge.cfg`. Any filename works,
including uppercase `.TK`. Bridge ignores subdirectories and symbolic links.
If several keys are present, move the others out of the folder before registering.
Keep the file readable by the Bridge service account. Legacy JSON configurations
still use the explicit `cloud.tk_file` path.
Anyone with access to the shared configuration directory may be able to read it.

Open **Software → Creality Bridge** after placing the file. Enable Bridge,
then tap **Register with Creality Cloud**. Turn on **Creality Cloud** when
you want remote access. For manual registration, run the following as the
Bridge service account on K2 Unlocked.

```sh
/usr/lib/k2-unlocked/creality-bridge/creality-bridge -config /mnt/UDISK/.k2-unlocked/printer_data/config/k2-unlocked-services/creality-bridge.cfg -register
```

Bridge saves and verifies the issued credentials in the private state
directory before removing the imported CFG key. If cleanup fails, check
the shared folder and remove the imported key manually. Legacy JSON keys
remain in place. LAN printing needs no key.

Turning off Cloud keeps the registration. Confirm **Delete Creality Cloud
registration** to stop Cloud and remove its local credentials and media
token. This leaves Print running if enabled. Manage any account-side
device binding separately in the Creality Cloud app.

## Model-selecting TK import

For first registration, the device client extracts the key from the exported file and sends an HTTPS POST to `/api/cxy/v2/device/user/importDevice` on the API host for its region. The key goes in the `__CXY_JWTOKEN_` header. The body contains the device MAC, integer `iotType`, and product code in `deviceName`.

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

When a fresh import response includes a MAC address or model, the bridge saves a match flag alongside the existing credentials. A missing or non-string identity field leaves its flag absent. These flags describe the import response only. The configured identity remains the identity used in the MQTT declaration.
