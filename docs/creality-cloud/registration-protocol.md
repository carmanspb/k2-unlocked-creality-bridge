# Creality Cloud registration protocol

For touchscreen instructions, see [Register your printer with Creality Cloud](registration.md).

## Manual registration

Run this command as the Bridge service account with Cloud stopped. For the packaged CFG, pass the factory model in the environment as OpenRC does. The example uses a K2 Plus. The account needs read access to the exported key. Legacy JSON configurations use the explicit `cloud.tk_file` path and retain the original file.

```sh
K2_BRIDGE_MODEL=K2Plus /usr/lib/k2-unlocked/creality-bridge/creality-bridge -config /mnt/UDISK/.k2-unlocked/printer_data/config/k2-unlocked-services/creality-bridge.cfg -register
```

## Model-selecting TK import

For first registration, the device client extracts the key from the exported file and sends an HTTPS POST to `/api/cxy/v2/device/user/importDevice` on the API host for its region. The key goes in the `__CXY_JWTOKEN_` header. The body contains the device MAC in both `mac` and `macAddress`, integer `iotType`, and product code in `deviceName`.

For a K2 Plus, the request body looks like this. The MAC is synthetic.

```json
{"mac":"02a1b2c3d4e5","macAddress":"02a1b2c3d4e5","iotType":1,"deviceName":"F008"}
```

| Body field | Value |
| --- | --- |
| `mac` | Stable device MAC as 12 lowercase hexadecimal characters in the tested printer configuration. |
| `macAddress` | Same compact device MAC as `mac` in the current bridge. See the live test results below. |
| `iotType` | Integer `1` for model-selecting import. |
| `deviceName` | Product code. `F008` is K2 Plus, `F012` is K2 Pro, and `F021` is K2. |

The reply must contain `code: 0` and a nonempty `result.tbToken`. The issued `tbToken` is the credential used for later MQTT sessions. The local file path does not appear in the request.

## Observed Cloud response

In live K2 Plus imports, Creality returned the device ID shown in the app as `result.deviceName`. It also returned a separate UUID in `result.tbId`, an empty `result.iotId`, and integer `result.iotType: 2`. The request's `deviceName` held the product code and its `iotType` was `1`.

| HTTPS request | Observed result |
| --- | --- |
| Compact lowercase `mac` alone | Import succeeded. The response's `macAddress` was an empty string. |
| Compact lowercase `mac` and uppercase colon-separated `macAddress` | Import succeeded. The response's `macAddress` and the app's MAC field stayed empty. |
| Both fields as compact lowercase hex | Import succeeded. The response's `macAddress` stayed empty. |

The HTTPS reply arrives before MQTT connects. These tests leave compact uppercase hex and omission of the original `mac` field unverified. They also leave the source of the app's MAC field unverified.

The bridge saves a comparison flag for string MAC and model fields in the reply. An empty MAC string produces a mismatch. Missing or non-string fields leave the corresponding flag absent. The bridge retains its original registration MAC for MQTT. A live test confirmed that the app used the published serial for **SN**. The bridge publishes its synthetic `K2U-<MAC>` serial to keep that field distinct from stock firmware. See [MQTT device identity](session.md#device-identity).

For a fresh test, read the redacted HTTPS JSON reply through the local [registration diagnostic](../api.md#touchscreen-and-local-management). The bridge keeps the response in memory for the current process.
