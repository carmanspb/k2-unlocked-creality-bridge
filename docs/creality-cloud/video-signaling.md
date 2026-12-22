# Video signaling

MQTT can deliver a video token to the device in a `set` RPC under `jwtToken`. The TK compatibility profile also accepts `token` and supports token delivery as a shared attribute. An RPC gets a correlated reply. A shared-attribute update carries no RPC ID.

Cloud video signaling uses a secure WebSocket. The client sends a `join` action with `clientCtx` metadata and a token under `token.jwtToken`. SDP and ICE travel in signaling messages. Preserve field casing when implementing the codec. In the documented `ice_msg` exchange, incoming messages use `sdpMessage` and outgoing answers use `sdpmessage`.

## Message sequence

1. The Cloud delivers the video token by RPC or, in the TK profile, as a shared attribute.
2. The device opens a signaling connection. A known WebSocket route has the form `/api/cxy/ws/webrtc/signal/push/<device-name>`. Bridge takes the route parameter from the token subject.
3. The signaling exchange carries a join, SDP, and ICE data. A successful MQTT reply confirms receipt of the token. SDP and ICE establish the separate peer session.

This example shows the token RPC shape with a placeholder value.

```json
{"method":"set","params":{"jwtToken":"example-token"}}
```

Send `{"method":"set","params":{"livestream":1}}` to enable live video or use `0` to disable it.

## Signaling envelopes

After joining, route the offer, ICE candidates and answer by peer. Release the peer when its session ends.

| Message | Fields |
| --- | --- |
| Join | `action:"join"`, `to:"server"`, `token.jwtToken`, and `clientCtx` with `device_brand`, `os_version`, `platform_type`, and `app_version` |
| Incoming offer | `action:"ice_msg"`, `from`, and `sdpMessage` with `type:"offer"` and `data.type` and `data.sdp` |
| Incoming ICE candidate | `action:"ice_msg"`, `from`, and `sdpMessage` with `type:"candidate"` and `data.candidate`, `data.sdpMid`, and `data.sdpMLineIndex` |
| Outgoing answer | `action:"ice_msg"`, `to`, and `sdpmessage` with `type:"answer"` and `data.type` and `data.sdp` |
| Peer status | `action:"push_state"`, `to:"server"`, and `pushState.pcPool` entries with `clientId`, `iceState`, and `connectedTime` |

The answer envelope below uses a placeholder for the SDP body.

```json
{"action":"ice_msg","to":"example-peer","sdpmessage":{"type":"answer","data":{"type":"answer","sdp":"<SDP answer>"}}}
```

The session also accepts ICE server information in the signaling exchange. Inspect the selected ICE pair to identify the actual relay path.

## Camera session relay

Set `printer.camera_base_url` to the camera service's HTTP origin on loopback or a private IP assigned to the same host. The bridge checks the camera's versioned capabilities and opens a camera WebSocket per viewer. With a compatible Camera service, the Bridge keeps a private viewer reservation open for each running Creality service. Cloud and Creality Print offers use separate paths on the Camera's private IPv4 loopback listener. Each reservation adds one slot above the Camera's configured shared viewer limit, and releasing the reservation removes that extra capacity. It forwards each offer and the viewer's ICE candidates, then sends the camera's SDP answer back to that viewer. A replacement offer closes the old session. The bridge retries briefly if the camera reports its viewer limit or its local socket drops before the offer is sent. Turning video off or closing the Cloud connection closes the associated camera sessions. A token for a different device route also closes them. The bridge uses no media socket or encoding pipeline.

When the camera advertises `ice_config_version:1`, the bridge enables full ICE before sending the offer. It copies the signaling exchange's `iceServers` into the camera session, including supported UDP URLs and temporary TURN credentials. Unsupported TCP/TLS alternatives are filtered; no Cloud authorization token is forwarded. Camera-generated candidates are returned through Creality signaling with their media identifiers. Credentials remain session-local and are not logged or persisted by this adapter. A camera without that capability retains the original answerer path.

The camera remains the SDP answerer. Server-generated offers and TURN over TCP/TLS require separate capabilities. Cloud connectivity must be verified on the actual selected path. A camera capability check or successful signaling join does not prove internet media connectivity. The bridge queries the state of active camera sessions every two seconds and sends `push_state` when a reported state changes or a reported session closes. The timestamp is when the bridge observed the change. If the camera viewer pool rejects an offer, the bridge sends a failed peer state through the same `push_state` message. The bridge logs the local session number of any viewer a replacement offer closes. Do not rely on a Cloud departure notification for cleanup.

The bridge sends WebSocket pings every 20 seconds while connected. If the signaling socket stops answering, its read deadline expires after 60 seconds and the bridge closes the camera sessions attached to that socket.

If a new token targets the same device route while a viewer is connected, the bridge keeps the current Cloud connection until the last viewer session ends or the original token expires. This applies only when the original token has an explicit expiry. While renewal is pending, offers delivered through the existing authenticated Cloud connection can still negotiate before the original token expires. A replacement offer keeps signaling open while negotiating its camera session. The Cloud can close the original connection at any time. On reconnect, the bridge sends the newest token for Cloud authentication.

The camera accepts UDP component-1 candidates and an empty end-of-candidates marker. The bridge skips unsupported candidates such as TCP candidates so a mixed candidate list does not close the camera session. The SDP answer contains the camera's own candidate.

## Connection diagnostics

`Video signaling` log events report WebSocket connection, join transmission, ICE configuration acceptance/rejection, offer receipt, answer forwarding and camera state changes. Each offer receives a local numeric session counter. Camera reports distinguish ICE connectivity from completed DTLS and identify selected candidate types. Terminal errors are restricted to fixed codes such as `relay_unavailable`, `ice_timeout` and `dtls_timeout`. Logs contain no tokens, credentials, SDP, Cloud peer identifiers or endpoint addresses. A join being sent or an answer being forwarded does not prove the viewer received it or decoded video.

ICE configuration events count usable UDP TURN URLs and filtered TCP and secure TURN URLs. Camera state events include candidate gathering progress, remote trickle and relay candidate counts, and the last observed connected pair. WebSocket close events report a fixed reason such as token change, token expiry, server close or read timeout.
