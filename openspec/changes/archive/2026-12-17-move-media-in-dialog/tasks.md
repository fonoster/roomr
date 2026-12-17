## 1. Node

- [x] 1.1 `sipua`: take an offer that moves address, port or telephone-event; report it with the direction; refuse what cannot be honored before changing anything
- [x] 1.2 `rtpio`: `Move` a running endpoint; choose the source again as at setup
- [x] 1.3 `jitter` and `node`: start the jitter buffer over on a new stream
- [x] 1.4 `node`: send keypresses with the endpoint's current telephone-event payload type
- [x] 1.5 `sipua` and `rtpio`: send no keypresses while the remote's offer has no telephone-event
- [x] 1.6 docs/CONTRACT.md

## 2. Tests

- [x] 2.1 Unit: Onemax's offers on a dialed leg, refusals, late offer, the moved latch, a stream numbered behind the old one (ROM-036)
- [x] 2.2 E2E: a callee's re-INVITE moves port and telephone-event; audio and keypresses work both ways (ROM-036)
