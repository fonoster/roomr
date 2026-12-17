## MODIFIED Requirements

### Requirement: A silent leg ends the call

The node SHALL end an answered call when a leg sends no RTP for the media timeout (`mediaTimeout`,
one key for the caller leg and the app leg, 15 s by default, like LiveKit), with `cause: "media_timeout"` when
the caller's leg went silent and `cause: "app_gone"` when the app's did, sending BYE on the SIP
leg. A SIP leg is not silent while its remote is on hold: the node SHALL answer a re-INVITE or
UPDATE with SDP on an answered leg with `200 OK` and the same stream, its direction the offer's
mirror (RFC 3264), on a leg the node answered or dialed. The leg is held while the remote's
latest offer (or its answer in the ACK to a late offer) says `a=inactive`, `a=recvonly` or
`a=sendonly`, or has `c=0.0.0.0`, which the node answers `a=inactive` with its own address; it is
active on `a=sendrecv` or no direction. The node SHALL pause a held leg's media timeout, and an
offer that switches the leg between held and active, or moves its RTP address or port, SHALL restart
the count of its silence from that offer. While the remote's latest offer says it receives no RTP
(`a=inactive`, `a=sendonly` or `c=0.0.0.0`) the node SHALL send the leg none, as its answer says. An offer MAY move the
remote's media: its RTP address or port, and its telephone-event payload type. The node SHALL then
send the leg's RTP to the new address and port, play the stream that comes from there whatever its
SSRC and sequence numbers, choose its source as at setup (the first one heard, until the new address
sends), and use the new telephone-event payload type both ways. While the latest offer has no telephone-event the node SHALL
send the leg none. `c=0.0.0.0` moves nothing. An offer that drops the
negotiated codec or payload type, changes the SRTP key or the RTP profile, moves an SRTP stream, or moves the media to
something that is not a unicast IPv4 address and port SHALL be answered `488 Not Acceptable Here` and
change nothing. An offer before the leg is answered (and a re-INVITE
before the setup INVITE is ACKed) SHALL be answered `500` with `Retry-After` and change nothing. A
re-INVITE without SDP SHALL get the node's stream as a `sendrecv` offer, the remote's answer in
the ACK applying its direction. A retransmitted re-INVITE (same CSeq) SHALL get the same answer,
and the node SHALL retransmit its `200` over UDP until the ACK. The node SHALL end a call whose
held SIP leg sends no RTP for `mediaHoldTimeout` (30 min by default, never when negative) with
`cause: "media_timeout"`.

#### Scenario: App stops sending audio
- **WHEN** the app's RTP stops while its control stream stays open
- **THEN** after the media timeout the node sends BYE to the caller and `Ended` with `cause: "app_gone"` on the stream

#### Scenario: Caller stops sending audio
- **WHEN** the caller's RTP stops
- **THEN** after the same media timeout the node ends the call with `cause: "media_timeout"`

#### Scenario: Caller on hold
- **WHEN** the caller sends a re-INVITE with `a=inactive` and then no RTP for longer than the media timeout
- **THEN** the node answers `200 OK` with `a=inactive` and the call stays up

#### Scenario: Caller back from hold
- **WHEN** a held caller sends a re-INVITE with `a=sendrecv` and still no RTP
- **THEN** after the media timeout from that re-INVITE the node ends the call with `cause: "media_timeout"`

#### Scenario: Hold by UPDATE
- **WHEN** the caller sends an UPDATE with `a=recvonly` and then no RTP for longer than the media timeout
- **THEN** the node answers `200 OK` with `a=sendonly` and the call stays up

#### Scenario: A sendonly hold pauses the timer
- **WHEN** the caller sends a re-INVITE with `a=sendonly` and then no RTP for longer than the media timeout
- **THEN** the node answers `200 OK` with `a=recvonly`, sends the caller no RTP and the call stays up

#### Scenario: Hold by zero address
- **WHEN** the caller sends a re-INVITE with `c=0.0.0.0`, its port and codec unchanged, and then no RTP for longer than the media timeout
- **THEN** the node answers `200 OK` with `a=inactive` and its own `c=` address, sends the caller no RTP and the call stays up

#### Scenario: Callee on hold
- **WHEN** the party on a leg the node dialed (`CreateCall`) sends a re-INVITE with `a=inactive` and then no RTP for longer than the media timeout
- **THEN** the node answers `200 OK` with `a=inactive` and the call stays up

#### Scenario: Music on hold outlives the hold timeout
- **WHEN** a held caller keeps sending RTP for longer than `mediaHoldTimeout`
- **THEN** the call stays up

#### Scenario: Held too long
- **WHEN** a held caller sends no RTP for longer than `mediaHoldTimeout`
- **THEN** the node ends the call with `cause: "media_timeout"`

#### Scenario: Offer that moves media
- **WHEN** the party on an answered leg, inbound or dialed, sends a re-INVITE or UPDATE whose SDP moves its RTP address or port and keeps the negotiated codec
- **THEN** the node answers `200 OK` with the same stream, sends its RTP to the new address and port, and the call keeps its audio both ways

#### Scenario: Offer that moves telephone-event
- **WHEN** a callee answers with telephone-event as payload type 101 and then sends a re-INVITE that gives it as 96
- **THEN** the node answers `200 OK` with telephone-event as 96, and keypresses work both ways with it

#### Scenario: Offer without telephone-event
- **WHEN** a leg with telephone-event gets an offer without it, and later one that has it again
- **THEN** the node answers the first without telephone-event and sends the leg no keypresses, and sends them again after the second

#### Scenario: Moved stream numbered behind the old one
- **WHEN** the moved stream has another SSRC and lower sequence numbers than the old one
- **THEN** the node plays it at once

#### Scenario: Moved stream behind NAT after a late packet
- **WHEN** a late packet of the old source is the first one after the move, and the moved stream comes from an address or port the SDP does not name
- **THEN** the node keeps taking the old source, and the call ends with `cause: "media_timeout"` when that stays silent (a known limit)

#### Scenario: Offer that drops the codec
- **WHEN** an answered caller sends a re-INVITE or UPDATE whose SDP drops the negotiated codec, whether or not it moves the port
- **THEN** the node answers `488 Not Acceptable Here` and the call keeps its media both ways

#### Scenario: Offer before the answer
- **WHEN** a ringing caller sends an UPDATE with `a=inactive`
- **THEN** the node answers `500` with `Retry-After` and, once answered, a silent caller still ends the call with `cause: "media_timeout"`

#### Scenario: Hold by late offer
- **WHEN** the caller sends a re-INVITE without SDP and answers the node's `sendrecv` offer with `a=inactive` in the ACK
- **THEN** the call is held as by an offer with `a=inactive`

#### Scenario: Held leg gets no RTP
- **WHEN** the node answered an offer `a=inactive` (or `a=recvonly` to `a=sendonly`)
- **THEN** it sends that leg no RTP until an offer asks for it again

#### Scenario: Retransmitted re-INVITE
- **WHEN** a re-INVITE arrives again with the same CSeq
- **THEN** the node answers it with the same SDP, `o=` version included, and does not apply it again
