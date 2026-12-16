package sipua

import (
	"fmt"
	"math/rand/v2"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/fonoster/roomr/internal/node"
	"github.com/fonoster/roomr/internal/rtpio"
	"github.com/fonoster/roomr/internal/sdp"
)

// In-dialog offers (re-INVITE and UPDATE) on an answered leg: roomr, "A silent leg ends the
// call". An offer may hold or resume the stream and move it: the remote's address and port
// (RFC 3264 section 8.3.1) and its telephone-event payload type (section 8.3.2). It must keep the
// negotiated codec and payload type and the SRTP key, and is answered 200 with the node's same
// stream, its direction the offer's mirror (section 6.1). Any other offer is answered 488 and
// changes nothing (RFC 3261 section 14.2: the session stays as it was).

// inDialog is a leg's offer/answer state after setup (node.MediaSource).
type inDialog struct {
	// serial runs one in-dialog offer at a time on the leg.
	serial sync.Mutex

	mu sync.Mutex
	// ready: the setup offer/answer is complete (the node sent its 200, or the callee answered).
	ready bool
	// remote is the remote's description at setup, its address, port and telephone-event kept
	// up to date with the offers taken since: what the leg's RTP endpoint uses (telephone-event
	// keeps its last payload type through an offer without it). pt and codec are the negotiated
	// payload type (the remote's numbering) and codec; key is the remote's SRTP key in use (""
	// for plain RTP). setupHost is its host at setup, maybe a name, which an offer may go back to.
	remote    sdp.Media
	setupHost string
	pt        int
	codec     string
	key       string
	local     sdp.Media
	localKey  string
	version   uint64
	lastShape string
	// cseq is the highest in-dialog offer CSeq seen; last is how it was answered, so a
	// retransmission (same method and CSeq) gets the same response without being handled again.
	cseq uint32
	last *handled
	// lateOffer is the CSeq of a body-less re-INVITE: the node offered in the 200 and the
	// remote's answer comes in the ACK (0: none pending).
	lateOffer uint32
	// acked closes when the ACK for the 2xx to re-INVITE ackCSeq arrives.
	acked   chan struct{}
	ackCSeq uint32
	// fn gets the remote's media after each offer taken; the last one reported is kept and
	// replayed to a handler registered later.
	fn       func(node.RemoteMedia)
	reported *node.RemoteMedia
}

type handled struct {
	method sip.RequestMethod
	status int
	body   []byte
}

// setup records the stream negotiated at setup: local is the SDP the node gave, remote the
// remote's, pt the payload type the node's endpoint sends (remote numbering). It returns false
// when the two do not describe a stream (the leg then takes no in-dialog offer).
func (d *inDialog) setup(local []byte, remote sdp.Media, pt int) bool {
	lm, err := sdp.Parse(local)
	if err != nil {
		return false
	}
	codec, ok := remote.Codecs[pt]
	if !ok {
		return false
	}
	key, localKey := "", ""
	if lm.Secure {
		if len(lm.Crypto) == 0 {
			return false
		}
		localKey = lm.Crypto[0].Key
		for _, c := range remote.Crypto {
			if c.Suite == rtpio.SRTPSuite && rtpio.ValidSRTPKey(c.Key) {
				key = c.Key
				break
			}
		}
		if key == "" {
			return false
		}
	}
	tag := 0
	if len(lm.Crypto) > 0 {
		tag = lm.Crypto[0].Tag
	}
	pts := []int{}
	for _, p := range lm.PayloadTypes {
		if p != lm.DTMF {
			pts = append(pts, p)
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.remote, d.pt, d.codec, d.key = remote, pt, codec, key
	d.setupHost = remote.Host
	d.local, d.localKey, d.version = lm, localKey, lm.SessionVersion
	d.lastShape = shape(lm.Direction, pts, lm.DTMF, tag)
	d.ready = true
	return true
}

// setupInbound is setup for a leg the node answered: its answer names the one payload type it
// chose from the offer.
func (d *inDialog) setupInbound(answer []byte, offer sdp.Media) bool {
	lm, err := sdp.Parse(answer)
	if err != nil {
		return false
	}
	for _, p := range lm.PayloadTypes {
		if p != lm.DTMF {
			return d.setup(answer, offer, p)
		}
	}
	return false
}

// setupDialed is setup for a leg the node dialed: the codec is the first of the answer's that
// the node offered (node.dialOut chooses the same), in the answer's numbering.
func (d *inDialog) setupDialed(offer, answer []byte) bool {
	om, err := sdp.Parse(offer)
	if err != nil {
		return false
	}
	am, err := sdp.Parse(answer)
	if err != nil {
		return false
	}
	for _, p := range am.PayloadTypes {
		for _, q := range om.PayloadTypes {
			if q != om.DTMF && strings.EqualFold(am.Codecs[p], om.Codecs[q]) {
				return d.setup(offer, am, p)
			}
		}
	}
	return false
}

func (d *inDialog) isReady() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ready
}

func shape(dir string, pts []int, dtmf, tag int) string {
	return fmt.Sprint(dir, pts, dtmf, tag)
}

// offers reports whether m lists payload type pt in its m= line as codec. An rtpmap alone offers
// nothing.
func offers(m sdp.Media, pt int, codec string) bool {
	return slices.Contains(m.PayloadTypes, pt) && strings.EqualFold(m.Codecs[pt], codec)
}

// accepts checks an offer (or a late answer) against the stream the leg's endpoint uses. It
// returns the node's description for it, or why the node cannot take it. Nothing changes until
// apply. d.mu must be held.
func (d *inDialog) accepts(m sdp.Media) (sdp.Description, string) {
	// The 200 promises the node sends there, so an address it cannot send to is refused here.
	if m.Host != d.remote.Host && m.Host != d.setupHost && !d.reachable(m.Host) || m.Port < 1 || m.Port > 65535 {
		return sdp.Description{}, fmt.Sprintf("moves the remote's media to %s:%d", m.Host, m.Port)
	}
	if !offers(m, d.pt, d.codec) {
		return sdp.Description{}, fmt.Sprintf("drops payload type %d (%s)", d.pt, d.codec)
	}
	if m.Secure != (d.key != "") {
		return sdp.Description{}, "changes the RTP profile"
	}
	if d.key != "" && (m.Port != d.remote.Port || m.Host != d.remote.Host && m.Host != sdp.ZeroAddress) {
		// The rollover counts of both directions belong to the old stream (RFC 3711 section 3.3.1).
		return sdp.Description{}, "moves an SRTP stream"
	}
	desc := sdp.Description{Host: d.local.Host, Port: d.local.Port,
		Codecs: []sdp.Codec{{PT: d.pt, Name: d.codec}}, DTMF: -1}
	if d.key != "" {
		tag := -1
		for _, c := range m.Crypto {
			if c.Suite == rtpio.SRTPSuite && c.Key == d.key {
				tag = c.Tag
				break
			}
		}
		if tag < 0 {
			return sdp.Description{}, "changes the SRTP key"
		}
		desc.Crypto = &sdp.Crypto{Tag: tag, Suite: rtpio.SRTPSuite, Key: d.localKey}
	}
	desc.DTMF = d.dtmfIn(m)
	return desc, ""
}

// reachable reports whether a remote can take RTP at host: an IPv4 address of one machine, and the
// node's own loopback only when the node listens there. 0.0.0.0 is a hold (apply).
func (d *inDialog) reachable(host string) bool {
	ip := net.ParseIP(host).To4()
	if ip == nil || ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
		return false
	}
	if ip.IsLoopback() {
		return net.ParseIP(d.local.Host).IsLoopback()
	}
	return ip[0] != 0 || host == sdp.ZeroAddress
}

// telephoneEvent is the one telephone-event the node writes and sends.
const telephoneEvent = "telephone-event/8000"

// dtmfIn is the telephone-event payload type m gives the leg: the same while m still offers it, else
// the first at 8000 Hz (an offer may list one per rate), else the setup's if that had another rate.
// -1 when m has none, because the node may not send a format the offer leaves out (RFC 3264 section
// 8.3.2), or the leg never had it. d.mu must be held.
func (d *inDialog) dtmfIn(m sdp.Media) int {
	now := d.remote.DTMF
	if now < 0 {
		return -1
	}
	for _, pt := range append([]int{now}, m.PayloadTypes...) {
		if offers(m, pt, telephoneEvent) {
			return pt
		}
	}
	if setup := d.remote.Codecs[now]; strings.HasPrefix(strings.ToLower(setup), "telephone-event/") && offers(m, now, setup) {
		return now
	}
	return -1
}

// apply makes m, which accepts took, the leg's remote and returns what the endpoint must use.
// d.mu must be held.
func (d *inDialog) apply(m sdp.Media) *node.RemoteMedia {
	// c=0.0.0.0 holds the stream (sdp.ZeroAddress) and does not move it.
	if m.Host != sdp.ZeroAddress {
		d.remote.Host, d.remote.Port = m.Host, m.Port
	}
	dtmf := d.dtmfIn(m)
	if dtmf >= 0 {
		d.remote.DTMF = dtmf
	}
	return &node.RemoteMedia{Host: d.remote.Host, Port: d.remote.Port, DTMF: dtmf,
		Sends: m.Sends(), Receives: m.Receives()}
}

// write is desc with direction dir, the session's o= ID and a version one higher than the last
// SDP the node gave when it differs from it (RFC 3264 section 8). d.mu must be held.
func (d *inDialog) write(desc sdp.Description, dir string) []byte {
	tag := 0
	if desc.Crypto != nil {
		tag = desc.Crypto.Tag
	}
	s := shape(dir, []int{desc.Codecs[0].PT}, desc.DTMF, tag)
	if s != d.lastShape {
		d.version++
		d.lastShape = s
	}
	desc.Direction, desc.SessionID, desc.SessionVersion = dir, d.local.SessionID, d.version
	return sdp.WriteDescription(desc)
}

// outcome is how the node answers one in-dialog offer.
type outcome struct {
	status int
	reason string
	body   []byte
	// media is what the offer makes the leg's media, to be reported (nil: nothing to apply).
	media *node.RemoteMedia
	// acked closes when the 2xx to a re-INVITE is ACKed (nil otherwise).
	acked chan struct{}
	// why, for a 488: what the offer would change.
	why string
}

// handle answers an in-dialog offer: method and CSeq, body its SDP (empty: none). The caller
// holds d.serial.
func (d *inDialog) handle(method sip.RequestMethod, cseq uint32, body []byte) outcome {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.last != nil && cseq == d.cseq && method == d.last.method {
		o := outcome{status: d.last.status, body: d.last.body, reason: reason(d.last.status)}
		if method == sip.INVITE && o.status == 200 {
			o.acked = d.awaitAck(cseq)
		}
		return o
	}
	if cseq <= d.cseq && d.last != nil {
		// A lower CSeq is out of order (RFC 3261 section 12.2.2); the same CSeq with another
		// method is not a retransmission.
		return outcome{status: 500, reason: "Server Internal Error"}
	}
	o := d.answer(method, cseq, body)
	d.cseq, d.last = cseq, &handled{method: method, status: o.status, body: o.body}
	if method == sip.INVITE && o.status == 200 {
		o.acked = d.awaitAck(cseq)
	}
	return o
}

func (d *inDialog) answer(method sip.RequestMethod, cseq uint32, body []byte) outcome {
	if len(body) == 0 {
		if method != sip.INVITE {
			return outcome{status: 200, reason: "OK"} // an UPDATE without offer refreshes nothing
		}
		// A late offer: the node offers its stream, sendrecv because it never holds a leg itself
		// (RFC 6337 section 5.3: the offer says what the offerer wants, not the last answer's
		// mirror); the remote's answer in the ACK applies its direction.
		desc, _ := d.accepts(d.remote)
		desc.DTMF = d.remote.DTMF
		d.lateOffer = cseq
		return outcome{status: 200, reason: "OK", body: d.write(desc, sdp.SendRecv)}
	}
	m, err := sdp.Parse(body)
	if err != nil {
		return outcome{status: 488, reason: "Not Acceptable Here", why: err.Error()}
	}
	desc, why := d.accepts(m)
	if why != "" {
		return outcome{status: 488, reason: "Not Acceptable Here", why: why}
	}
	d.lateOffer = 0 // this offer is newer than an answer still to come in a late ACK
	return outcome{status: 200, reason: "OK", body: d.write(desc, sdp.AnswerDirection(m.Direction)),
		media: d.apply(m)}
}

func reason(status int) string {
	switch status {
	case 200:
		return "OK"
	case 488:
		return "Not Acceptable Here"
	}
	return "Server Internal Error"
}

// awaitAck returns a channel the ACK for the 2xx to re-INVITE cseq closes. d.mu must be held.
func (d *inDialog) awaitAck(cseq uint32) chan struct{} {
	if d.acked != nil && d.ackCSeq == cseq {
		return d.acked
	}
	d.acked, d.ackCSeq = make(chan struct{}), cseq
	return d.acked
}

// ack reads an ACK on the leg: it stops the 2xx retransmissions of its re-INVITE, and for a late
// offer its SDP is the remote's answer. An answer the node cannot apply (it drops the codec) cannot
// be refused in an ACK: it is logged and the leg keeps its media and direction.
func (d *inDialog) ack(cseq uint32, body []byte) (media *node.RemoteMedia, why string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.acked != nil && d.ackCSeq == cseq {
		close(d.acked)
		d.acked = nil
	}
	if d.lateOffer == 0 || d.lateOffer != cseq {
		return nil, ""
	}
	d.lateOffer = 0
	m, err := sdp.Parse(body)
	if err != nil {
		return nil, "no answer in the ACK"
	}
	if _, why := d.accepts(m); why != "" {
		return nil, why
	}
	return d.apply(m), ""
}

// OnMedia registers the handler for the remote's media; what was reported before it was registered
// is delivered at once.
func (d *inDialog) OnMedia(fn func(node.RemoteMedia)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fn = fn
	if d.reported != nil && fn != nil {
		fn(*d.reported)
	}
}

// report delivers the remote's media (under d.mu, so reports reach the handler in order).
func (d *inDialog) report(m node.RemoteMedia) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reported = &m
	if d.fn != nil {
		d.fn(m)
	}
}

// offerLeg is a leg that takes in-dialog offers.
type offerLeg interface {
	offers() *inDialog
	// confirmed: the setup INVITE was ACKed (a re-INVITE before it is refused, RFC 3261
	// section 14.2).
	confirmed() bool
	Gone() <-chan struct{}
}

func (l *inviteLeg) offers() *inDialog { return &l.inDialog }
func (l *outLeg) offers() *inDialog    { return &l.inDialog }

func (l *inviteLeg) confirmed() bool { return l.dlg.LoadState() == sip.DialogStateConfirmed }
func (l *outLeg) confirmed() bool    { return true } // stored once the node ACKed the callee's 200

// retryLater answers an offer the node cannot take yet: the setup offer/answer is not complete
// (RFC 3261 section 14.2 and RFC 3311 section 5.2: 500 with Retry-After, 0 to 10 s).
func retryLater(req *sip.Request, tx sip.ServerTransaction) {
	res := sip.NewResponseFromRequest(req, 500, "Server Internal Error", nil)
	res.AppendHeader(sip.NewHeader("Retry-After", strconv.Itoa(rand.IntN(11))))
	_ = tx.Respond(res)
}

// onOffer answers a re-INVITE or UPDATE: see inDialog. Before the leg's setup offer/answer is
// complete it is answered 500 with Retry-After and changes nothing.
func (u *UA) onOffer(req *sip.Request, tx sip.ServerTransaction) {
	v, found := u.legFor(req)
	leg, ok := v.(offerLeg)
	if !found || !ok {
		if _, dialing := u.dialing.Load(req.CallID().Value()); dialing {
			retryLater(req, tx) // an early dialog of a call the node is placing
			return
		}
		_ = tx.Respond(sip.NewResponseFromRequest(req, 481, "Call/Transaction Does Not Exist", nil))
		return
	}
	d := leg.offers()
	if !d.isReady() || (req.IsInvite() && !leg.confirmed()) {
		retryLater(req, tx)
		return
	}
	d.serial.Lock()
	o := d.handle(req.Method, req.CSeq().SeqNo, req.Body())
	if o.media != nil {
		// Before the 200: if sending it fails, the remote retransmits and gets the same answer,
		// which is not applied again.
		u.cfg.Logger.Debug("in-dialog offer", "method", string(req.Method), "media", *o.media)
		d.report(*o.media)
	}
	d.serial.Unlock()
	res := sip.NewResponseFromRequest(req, o.status, o.reason, o.body)
	if len(o.body) > 0 {
		res.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	}
	if o.status == 200 {
		contact := u.contact
		if u.dialogsTLS != nil && strings.EqualFold(req.Transport(), "TLS") {
			contact = u.tlsContact
		}
		res.AppendHeader(sip.HeaderClone(&contact))
	}
	if o.why != "" {
		u.cfg.Logger.Info("in-dialog offer refused", "method", string(req.Method), "why", o.why)
	}
	if err := tx.Respond(res); err != nil {
		return
	}
	if o.acked != nil && strings.EqualFold(req.Transport(), "UDP") {
		// The INVITE server transaction does not retransmit a 2xx; the UAS core does, until
		// the ACK (RFC 3261 section 13.3.1.4).
		go retransmit2xx(func() error { return tx.Respond(res) }, o.acked, leg.Gone(), sip.T1, sip.T2)
	}
}

// onAckInDialog reads the ACK of a re-INVITE's 2xx on a leg (see inDialog.ack).
func (u *UA) onAckInDialog(req *sip.Request) {
	v, found := u.legFor(req)
	leg, ok := v.(offerLeg)
	if !found || !ok {
		return
	}
	d := leg.offers()
	d.serial.Lock() // applied and reported in one go, as in onOffer
	defer d.serial.Unlock()
	media, why := d.ack(req.CSeq().SeqNo, req.Body())
	if why != "" {
		u.cfg.Logger.Warn("late-offer answer not applied", "why", why)
	}
	if media != nil {
		d.report(*media)
	}
}

// retransmit2xx resends a 2xx at T1, doubling up to T2, until acked or gone closes or 64*T1
// passes (RFC 3261 section 13.3.1.4).
func retransmit2xx(send func() error, acked, gone <-chan struct{}, t1, t2 time.Duration) {
	interval := t1
	deadline := time.NewTimer(64 * t1)
	defer deadline.Stop()
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-acked:
			return
		case <-gone:
			return
		case <-deadline.C:
			return
		case <-timer.C:
			if send() != nil {
				return
			}
			interval = min(2*interval, t2)
			timer.Reset(interval)
		}
	}
}
