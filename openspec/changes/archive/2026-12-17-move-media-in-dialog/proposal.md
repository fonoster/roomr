## Why

Onemax SIP Trunking (PortaSIP) sends a re-INVITE about 100 ms after it answers an outbound call,
and some of these move its RTP port (53 calls by 2026-12-16) or its telephone-event payload type
(13 calls). The node answers them `488` and Onemax hangs up, so an answered call drops before
anyone speaks (#95). RFC 3264 sections 8.3.1 and 8.3.2 let an offer change both on a running
stream.

## What Changes

- An in-dialog offer may move the remote's RTP address, port and telephone-event payload type. It
  is answered `200 OK` with the node's same stream, and the leg's RTP endpoint follows it.
- While the remote's offer has no telephone-event the node sends no keypresses on the leg. Before, it
  answered without telephone-event and kept sending it, which RFC 3264 section 8.3.2 forbids.
- The jitter buffer starts over when a leg's SSRC changes or its numbering falls far behind. A moved stream has its own sequence
  numbers; numbered behind the old one, it would be dropped as late for up to 11 minutes.
- After a move the node chooses the leg's source as at setup (RV-B8): the first one heard, until the
  address in the new SDP sends. A peer behind NAT can go unheard if a late packet of its old port
  comes first.
- A move restarts the count of the leg's silence.
- Still `488`: an offer that drops the negotiated codec or payload type, changes the SRTP key or
  profile, moves an SRTP stream, or gives something other than a unicast IPv4 address and port.

## Capabilities

### Modified Capabilities
- `roomr`: "A silent leg ends the call" takes offers that move media.

## Impact

- `internal/sipua` (offer rule), `internal/node` (`MediaSource` replaces `DirectionSource`),
  `internal/rtpio` (`Move`), `internal/jitter` (`Reset`), docs/CONTRACT.md.
- No proto, config or event change.
