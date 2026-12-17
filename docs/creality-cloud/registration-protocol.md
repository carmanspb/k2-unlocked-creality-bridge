# Creality Cloud registration protocol

For touchscreen instructions, see [Register your printer with Creality Cloud](registration.md).

## Manual registration

Run this command as the Bridge service account with Cloud stopped. For the packaged CFG, pass the factory model in the environment as OpenRC does. The example uses a K2 Plus. The account needs read access to the exported key. Legacy JSON configurations use the explicit `cloud.tk_file` path and retain the original file.

```sh
K2_BRIDGE_MODEL=K2Plus /usr/lib/k2-unlocked/creality-bridge/creality-bridge -config /mnt/UDISK/.k2-unlocked/printer_data/config/k2-unlocked-services/creality-bridge.cfg -register
```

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
