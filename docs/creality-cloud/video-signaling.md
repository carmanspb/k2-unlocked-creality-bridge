# Video signaling

MQTT can deliver a video token to the device in a `set` RPC under `jwtToken`. The TK compatibility profile also accepts `token` and supports token delivery as a shared attribute. An RPC gets a correlated reply. A shared-attribute update carries no RPC ID.

Cloud video signaling uses a secure WebSocket. The client sends a `join` action with `clientCtx` metadata and a token under `token.jwtToken`. SDP and ICE travel in signaling messages. Preserve field casing when implementing the codec. In the documented `ice_msg` exchange, incoming messages use `sdpMessage` and outgoing answers use `sdpmessage`.

The envelopes below record offer, answer, and ICE roles exercised in PC tests. Relay selection and behavior across client versions are separate verification points.

## Message sequence

1. The Cloud delivers the video token by RPC or, in the TK profile, as a shared attribute.
2. The device opens a signaling connection. A known WebSocket route has the form `/api/cxy/ws/webrtc/signal/push/<device-name>`. The route parameter's exact identity rules still need validation across profiles.
3. The signaling exchange carries a join, SDP, and ICE data. A successful MQTT reply confirms receipt of the token. SDP and ICE establish the separate peer session.

This example shows the token RPC shape with a placeholder value.

```json
{"method":"set","params":{"jwtToken":"example-token"}}
```

A PC app flow also exercised `{"method":"set","params":{"livestream":1}}` and the corresponding off value `0`. Match control and signaling fields to the target client version before treating these as one universal sequence.

## Signaling envelopes

PC tests covered a signaling join, an H.264 WebRTC offer, ICE candidates, an answer addressed to the peer, media delivery, and cleanup. Live playback was also confirmed in Creality Cloud.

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

The session also accepts ICE server information in the signaling exchange. A successful Cloud video test verifies playback for the tested client and network. It does not identify whether a TURN relay was selected.

## Camera session relay

Set `printer.camera_base_url` to the camera service's HTTP origin on loopback or a private IP assigned to the same host. The bridge checks the camera's versioned capabilities and opens a camera WebSocket per viewer. It forwards each offer and the viewer's ICE candidates, then sends the camera's SDP answer back to that viewer. A replacement offer closes the old session. Turning video off, changing the token, or closing the Cloud connection closes the associated camera sessions. The bridge uses no media socket or encoding pipeline.

When the camera advertises `ice_config_version:1`, the bridge enables full ICE before sending the offer. It copies the signaling exchange's `iceServers` into the camera session, including supported UDP URLs and temporary TURN credentials. Unsupported TCP/TLS alternatives are filtered; no Cloud authorization token is forwarded. Camera-generated candidates are returned through Creality signaling with their media identifiers. Credentials remain session-local and are not logged or persisted by this adapter. A camera without that capability retains the original answerer path.

The camera remains the SDP answerer. Server-generated offers and TURN over TCP/TLS require separate capabilities. Cloud connectivity must be verified on the actual selected path. A camera capability check or successful signaling join does not prove internet media connectivity. The bridge queries the state of active camera sessions every two seconds and sends `push_state` when a reported state changes or a reported session closes. The timestamp is when the bridge observed the change. Cloud-specific departure notifications still need protocol evidence.

The bridge sends WebSocket pings every 20 seconds while connected. If the signaling socket stops answering, its read deadline expires after 60 seconds and the bridge closes the camera sessions attached to that socket.

If the token declares an expiration, the bridge stops using it at that time and closes its signaling session. A reconnect can reuse a token that is still current. Creality Cloud authenticates the token during signaling and media authorization.

The camera accepts UDP component-1 candidates and an empty end-of-candidates marker. The bridge skips unsupported candidates such as TCP candidates so a mixed candidate list does not close the camera session. The SDP answer contains the camera's own candidate.

## Connection diagnostics

`Video signaling` log events report WebSocket connection, join transmission, ICE configuration acceptance/rejection, offer receipt, answer forwarding and camera state changes. Each offer receives a local numeric session counter. Camera reports distinguish ICE connectivity from completed DTLS and identify selected candidate types. Terminal errors are restricted to fixed codes such as `relay_unavailable`, `ice_timeout` and `dtls_timeout`. Logs contain no tokens, credentials, SDP, Cloud peer identifiers or endpoint addresses. A join being sent or an answer being forwarded does not prove the viewer received it or decoded video.
