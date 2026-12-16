package sipua

import (
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/fonoster/roomr/internal/node"
	"github.com/fonoster/roomr/internal/rtpio"
	"github.com/fonoster/roomr/internal/sdp"
)

// remoteSDP is a caller's offer at 10.0.0.1:4000 with PCMU, PCMA and telephone-event 101,
// direction dir, the port and the payload types changed by the arguments.
func remoteSDP(port int, pts, dir string) []byte {
	return []byte("v=0\r\no=caller 1 1 IN IP4 10.0.0.1\r\ns=-\r\nc=IN IP4 10.0.0.1\r\nt=0 0\r\n" +
		"m=audio " + strconv.Itoa(port) + " RTP/AVP " + pts + "\r\na=rtpmap:101 telephone-event/8000\r\n" +
		"a=fmtp:101 0-16\r\na=" + dir + "\r\n")
}

func mustParse(t *testing.T, body []byte) sdp.Media {
	t.Helper()
	m, err := sdp.Parse(body)
	if err != nil {
		t.Fatalf("%v in\n%s", err, body)
	}
	return m
}

// inboundLeg is the in-dialog state of a leg the node answered with PCMU to remoteSDP.
func inboundLeg(t *testing.T) (*inDialog, sdp.Media) {
	t.Helper()
	d := &inDialog{}
	answer := sdp.Write("10.0.0.9", 5000, 0, "PCMU/8000", 101)
	if !d.setupInbound(answer, mustParse(t, remoteSDP(4000, "0 8 101", "sendrecv"))) {
		t.Fatal("setup refused")
	}
	return d, mustParse(t, answer)
}

// TestROM036_OfferThatCannotBeHonoredIsRefused: an in-dialog offer that drops the negotiated codec
// or gives an address that is no IPv4 address is answered 488 and changes nothing, even when it
// also moves the port or telephone-event; a later hold offer is still answered against the setup
// stream.
func TestROM036_OfferThatCannotBeHonoredIsRefused(t *testing.T) {
	d, setup := inboundLeg(t)
	at := func(host string, port int) []byte {
		return []byte(strings.Replace(string(remoteSDP(port, "0 8 101", "inactive")), "c=IN IP4 10.0.0.1", "c=IN IP4 "+host, 1))
	}
	for i, body := range [][]byte{
		remoteSDP(4002, "8 101", "inactive"), // PCMU dropped, new port
		at("media.invalid", 4002),            // a name: nothing is resolved in a dialog
		at("10.0.0.2", 70000),                // no such port
		at("127.0.0.1", 4002),                // the node's own host
		at("224.0.0.5", 4002),
		at("255.255.255.255", 4002),
		at("0.0.0.1", 4002),
		[]byte(strings.Replace(string(remoteSDP(4002, "0 8 101", "inactive")), "a=rtpmap", "c=IN IP6 2001:db8::1\r\na=rtpmap", 1)),
	} {
		o := d.handle(sip.INVITE, uint32(2+i), body)
		if o.status != 488 || o.media != nil || len(o.body) != 0 || o.why == "" {
			t.Fatalf("offer %d: %+v", i, o)
		}
	}
	o := d.handle(sip.INVITE, 20, remoteSDP(4000, "0 8 101", "inactive"))
	if o.status != 200 || o.media == nil || *o.media != (node.RemoteMedia{Host: "10.0.0.1", Port: 4000, DTMF: 101}) {
		t.Fatalf("hold after refusals: %+v %+v", o, o.media)
	}
	a := mustParse(t, o.body)
	if a.Direction != sdp.Inactive || a.Port != 5000 || a.SessionID != setup.SessionID || a.SessionVersion != setup.SessionVersion+1 {
		t.Fatalf("answer %+v (setup %+v)", a, setup)
	}
}

// onemaxSDP is Onemax's SDP on a call the node dialed (roomr#95): its 200, and the re-INVITE that
// follows it, differ in the o= version, port, payload types and telephone-event number.
func onemaxSDP(version, port int, pts string, dtmf int) []byte {
	return []byte("v=0\r\no=PortaSIP 1 " + strconv.Itoa(version) + " IN IP4 200.89.88.154\r\ns=-\r\nt=0 0\r\n" +
		"m=audio " + strconv.Itoa(port) + " RTP/AVP " + pts + "\r\nc=IN IP4 200.89.88.154\r\n" +
		"a=rtpmap:0 PCMU/8000\r\na=rtpmap:" + strconv.Itoa(dtmf) + " telephone-event/8000\r\n")
}

// TestROM036_OfferThatMovesMediaIsTaken: a callee's re-INVITE that moves its RTP port, its address
// or its telephone-event payload type is answered 200 with the node's same stream and reported,
// and the next offer is compared with the moved stream.
func TestROM036_OfferThatMovesMediaIsTaken(t *testing.T) {
	d := &inDialog{}
	offer := sdp.WriteDescription(sdp.Description{Host: "10.0.0.9", Port: 5000, DTMF: 101, Codecs: []sdp.Codec{
		{PT: 111, Name: "opus/48000"}, {PT: 9, Name: "G722/8000"}, {PT: 0, Name: "PCMU/8000"}, {PT: 8, Name: "PCMA/8000"}}})
	if !d.setupDialed(offer, onemaxSDP(1, 51602, "0 8 111 9 101", 101)) {
		t.Fatal("setup refused")
	}
	const host = "200.89.88.154"
	other := []byte(strings.Replace(string(onemaxSDP(4, 61254, "0 8 18 96", 96)), "c=IN IP4 "+host, "c=IN IP4 200.89.88.149", 1))
	both := append(onemaxSDP(5, 61254, "0 8 96 97", 96), "a=rtpmap:97 telephone-event/48000\r\n"...)
	for i, s := range []struct {
		name string
		body []byte
		want node.RemoteMedia
	}{
		{"port", onemaxSDP(2, 61254, "0 8 18 101", 101), node.RemoteMedia{Host: host, Port: 61254, DTMF: 101}},
		{"telephone-event", onemaxSDP(3, 61254, "0 8 18 96", 96), node.RemoteMedia{Host: host, Port: 61254, DTMF: 96}},
		{"address", other, node.RemoteMedia{Host: "200.89.88.149", Port: 61254, DTMF: 96}},
		{"second telephone-event", both, node.RemoteMedia{Host: host, Port: 61254, DTMF: 96}},
	} {
		s.want.Sends, s.want.Receives = true, true
		o := d.handle(sip.INVITE, uint32(2+i), s.body)
		if o.status != 200 || o.media == nil || *o.media != s.want {
			t.Fatalf("%s: %+v media %+v", s.name, o, o.media)
		}
		a := mustParse(t, o.body)
		if a.Host != "10.0.0.9" || a.Port != 5000 || a.DTMF != s.want.DTMF || a.PayloadTypes[0] != 0 || len(a.PayloadTypes) != 2 {
			t.Fatalf("%s: answer %+v", s.name, a)
		}
	}
}

// TestROM036_OfferWithoutTelephoneEventStopsKeypresses: an offer that leaves telephone-event out is
// answered without it and reported as none, so the node sends no format the offer does not have
// (RFC 3264 section 8.3.2); a later offer that has it, as any payload type, brings it back.
func TestROM036_OfferWithoutTelephoneEventStopsKeypresses(t *testing.T) {
	d, _ := inboundLeg(t)
	without := []byte(strings.Replace(string(remoteSDP(4000, "0 8", "sendrecv")),
		"a=rtpmap:101 telephone-event/8000\r\na=fmtp:101 0-16\r\n", "", 1))
	with96 := []byte(strings.ReplaceAll(strings.ReplaceAll(string(remoteSDP(4000, "0 8 96", "sendrecv")),
		"rtpmap:101", "rtpmap:96"), "fmtp:101", "fmtp:96"))
	for i, s := range []struct {
		body []byte
		dtmf int
	}{{without, -1}, {remoteSDP(4000, "0 8 101", "sendrecv"), 101}, {without, -1}, {with96, 96}} {
		o := d.handle(sip.INVITE, uint32(2+i), s.body)
		if o.status != 200 || o.media == nil || o.media.DTMF != s.dtmf {
			t.Fatalf("offer %d: %+v media %+v, want telephone-event %d", i, o, o.media, s.dtmf)
		}
		if a := mustParse(t, o.body); a.DTMF != s.dtmf {
			t.Fatalf("offer %d answered with telephone-event %d, want %d", i, a.DTMF, s.dtmf)
		}
	}
}

// TestROM036_ZeroAddressDoesNotMoveTheStream: a c=0.0.0.0 hold names no place to send to, so its
// port is not applied: the stream stays where it was until an offer gives an address again.
func TestROM036_ZeroAddressDoesNotMoveTheStream(t *testing.T) {
	d, _ := inboundLeg(t)
	held := strings.Replace(string(remoteSDP(4002, "0 8 101", "sendrecv")), "c=IN IP4 10.0.0.1", "c=IN IP4 0.0.0.0", 1)
	o := d.handle(sip.INVITE, 2, []byte(held))
	if o.status != 200 || o.media == nil || *o.media != (node.RemoteMedia{Host: "10.0.0.1", Port: 4000, DTMF: 101}) {
		t.Fatalf("%+v media %+v", o, o.media)
	}
}

// TestROM036_ZeroAddressHoldIsTaken: an offer with c=0.0.0.0 (the RFC 2543 hold) does not move
// the media: it holds the leg whatever its a= line, is answered inactive with the node's own
// address, and an offer back at the setup address resumes it.
func TestROM036_ZeroAddressHoldIsTaken(t *testing.T) {
	d, setup := inboundLeg(t)
	held := strings.Replace(string(remoteSDP(4000, "0 8 101", "sendrecv")), "c=IN IP4 10.0.0.1", "c=IN IP4 0.0.0.0", 1)
	o := d.handle(sip.INVITE, 2, []byte(held))
	if o.status != 200 || o.media == nil || o.media.Sends || o.media.Receives {
		t.Fatalf("zero-address hold: %+v", o)
	}
	a := mustParse(t, o.body)
	if a.Direction != sdp.Inactive || a.Host != setup.Host || a.Port != 5000 || a.SessionVersion != setup.SessionVersion+1 {
		t.Fatalf("answer %+v (setup %+v)", a, setup)
	}
	o = d.handle(sip.INVITE, 3, remoteSDP(4000, "0 8 101", "sendrecv"))
	if o.status != 200 || o.media == nil || !o.media.Sends || !o.media.Receives {
		t.Fatalf("resume: %+v", o)
	}
}

// TestROM036_AnswerVersionRisesOnlyOnChange: o= keeps the version while the node's SDP is the
// same and raises it by one when it changes (RFC 3264 section 8).
func TestROM036_AnswerVersionRisesOnlyOnChange(t *testing.T) {
	d, setup := inboundLeg(t)
	steps := []struct {
		dir     string
		version uint64
	}{{"sendrecv", 0}, {"inactive", 1}, {"inactive", 1}, {"sendonly", 2}, {"sendrecv", 3}}
	for i, s := range steps {
		o := d.handle(sip.UPDATE, uint32(2+i), remoteSDP(4000, "0 8 101", s.dir))
		a := mustParse(t, o.body)
		if o.status != 200 || a.SessionVersion != setup.SessionVersion+s.version || a.Direction != sdp.AnswerDirection(s.dir) {
			t.Fatalf("step %d (%s): status %d answer %+v", i, s.dir, o.status, a)
		}
	}
}

// TestROM036_RetransmittedReInviteGetsTheSameAnswer: a re-INVITE with the CSeq already answered
// gets the same response (same o= version) and is not applied again; a lower CSeq gets 500.
func TestROM036_RetransmittedReInviteGetsTheSameAnswer(t *testing.T) {
	d, _ := inboundLeg(t)
	first := d.handle(sip.INVITE, 5, remoteSDP(4000, "0 8 101", "inactive"))
	again := d.handle(sip.INVITE, 5, remoteSDP(4000, "0 8 101", "inactive"))
	if first.status != 200 || again.status != 200 || string(first.body) != string(again.body) {
		t.Fatalf("first %d %q, again %d %q", first.status, first.body, again.status, again.body)
	}
	if again.media != nil {
		t.Fatal("a retransmission was applied again")
	}
	if first.acked == nil || again.acked != first.acked {
		t.Fatal("the retransmission does not wait for the same ACK")
	}
	if o := d.handle(sip.INVITE, 4, remoteSDP(4000, "0 8 101", "sendrecv")); o.status != 500 {
		t.Fatalf("lower CSeq answered %d", o.status)
	}
	if o := d.handle(sip.UPDATE, 5, remoteSDP(4000, "0 8 101", "sendrecv")); o.status != 500 {
		t.Fatalf("same CSeq, other method answered %d", o.status)
	}
	d.ack(5, nil)
	select {
	case <-first.acked:
	default:
		t.Fatal("the ACK did not stop the 2xx retransmissions")
	}
}

// TestROM036_DialedLegAnswersWithTheNegotiatedCodec: on a leg the node dialed, the in-dialog
// answer carries the one codec the callee chose, not the node's whole setup offer.
func TestROM036_DialedLegAnswersWithTheNegotiatedCodec(t *testing.T) {
	offer := sdp.WriteDescription(sdp.Description{Host: "10.0.0.9", Port: 5000, DTMF: 101, Codecs: []sdp.Codec{
		{PT: 111, Name: "opus/48000"}, {PT: 9, Name: "G722/8000"}, {PT: 0, Name: "PCMU/8000"}, {PT: 8, Name: "PCMA/8000"}}})
	d := &inDialog{}
	if !d.setupDialed(offer, remoteSDP(4000, "0 101", "sendrecv")) {
		t.Fatal("setup refused")
	}
	o := d.handle(sip.INVITE, 2, remoteSDP(4000, "0 8 101", "inactive"))
	if o.status != 200 || !strings.Contains(string(o.body), "m=audio 5000 RTP/AVP 0 101\r\n") ||
		strings.Contains(string(o.body), "opus") || strings.Contains(string(o.body), "G722") {
		t.Fatalf("answer %d\n%s", o.status, o.body)
	}
	if a := mustParse(t, o.body); a.SessionVersion != mustParse(t, offer).SessionVersion+1 {
		t.Fatalf("version %d, offer's %d", a.SessionVersion, mustParse(t, offer).SessionVersion)
	}
}

// TestROM036_LateOfferHoldInTheACK: a re-INVITE without SDP gets the node's stream as a sendrecv
// offer (version unchanged: it is the same SDP), and the remote's answer in the ACK applies its
// direction; an answer that moves media is not applied.
func TestROM036_LateOfferHoldInTheACK(t *testing.T) {
	d, setup := inboundLeg(t)
	o := d.handle(sip.INVITE, 2, nil)
	a := mustParse(t, o.body)
	if o.status != 200 || o.media != nil || a.Direction != sdp.SendRecv || a.SessionVersion != setup.SessionVersion {
		t.Fatalf("late offer %+v: %+v", o, a)
	}
	m, why := d.ack(2, remoteSDP(4010, "0 101", "inactive"))
	if m == nil || *m != (node.RemoteMedia{Host: "10.0.0.1", Port: 4010, DTMF: 101}) || why != "" {
		t.Fatalf("ACK answer: media %+v why %q", m, why)
	}
	_ = d.handle(sip.INVITE, 3, nil)
	if m, why := d.ack(3, remoteSDP(4012, "8 101", "sendrecv")); m != nil || why == "" {
		t.Fatalf("an answer without the codec was applied: %+v (why %q)", m, why)
	}
	if m, _ := d.ack(3, remoteSDP(4000, "0 101", "sendrecv")); m != nil {
		t.Fatal("a second ACK was applied")
	}
}

// TestROM036_LateAckDoesNotUndoANewerOffer: an offer taken while the node waits for a late offer's
// answer is the newer one, so the ACK that comes after it changes nothing.
func TestROM036_LateAckDoesNotUndoANewerOffer(t *testing.T) {
	d, _ := inboundLeg(t)
	_ = d.handle(sip.INVITE, 5, nil)
	if o := d.handle(sip.UPDATE, 6, remoteSDP(4020, "0 101", "sendrecv")); o.status != 200 || o.media.Port != 4020 {
		t.Fatalf("the newer offer: %+v", o)
	}
	if m, _ := d.ack(5, remoteSDP(4010, "0 101", "sendrecv")); m != nil || d.remote.Port != 4020 {
		t.Fatalf("the late ACK moved the media to %+v", m)
	}
}

// TestROM036_AckWaitsForTheOfferInProgress: an ACK's answer is applied and reported after the offer
// being handled, so the last one applied is also the last one reported.
func TestROM036_AckWaitsForTheOfferInProgress(t *testing.T) {
	u := &UA{cfg: Config{Logger: slog.New(slog.DiscardHandler)}}
	leg := &fakeOfferLeg{gone: make(chan struct{}), conf: true}
	u.legs.Store(sip.DialogIDMake("call-1", "tt", "ft"), leg)
	leg.setupInbound(sdp.Write("10.0.0.9", 5000, 0, "PCMU/8000", 101), mustParse(t, remoteSDP(4000, "0 8 101", "sendrecv")))
	reports := make(chan node.RemoteMedia, 1)
	leg.OnMedia(func(m node.RemoteMedia) { reports <- m })
	_ = leg.handle(sip.INVITE, 2, nil)
	leg.serial.Lock()
	go u.onAckInDialog(inDialogRequest(sip.ACK, 2, remoteSDP(4010, "0 101", "sendrecv")))
	select {
	case <-reports:
		t.Fatal("reported while an offer was being handled")
	case <-time.After(50 * time.Millisecond):
	}
	leg.serial.Unlock()
	select {
	case m := <-reports:
		if m.Port != 4010 {
			t.Fatalf("reported %+v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the ACK's answer was not reported")
	}
}

// TestROM036_OnlyTheFormatListOffers: an rtpmap for a payload type the m= line does not list offers
// nothing: telephone-event is off, and the codec is dropped.
func TestROM036_OnlyTheFormatListOffers(t *testing.T) {
	d, _ := inboundLeg(t)
	o := d.handle(sip.INVITE, 2, remoteSDP(4000, "0 8", "sendrecv")) // rtpmap:101 left over
	if o.status != 200 || o.media.DTMF != -1 || mustParse(t, o.body).DTMF != -1 {
		t.Fatalf("telephone-event not listed: %+v media %+v", o, o.media)
	}
	stale := append(remoteSDP(4002, "8 101", "sendrecv"), "a=rtpmap:0 PCMU/8000\r\n"...)
	if o := d.handle(sip.INVITE, 3, stale); o.status != 488 {
		t.Fatalf("codec not listed answered %d", o.status)
	}
}

// TestROM036_TelephoneEventAtTheNodesRate: of several telephone-events the leg moves to the one at
// 8000 Hz, and to none when there is only another rate; a late offer then still names the last one.
func TestROM036_TelephoneEventAtTheNodesRate(t *testing.T) {
	d, _ := inboundLeg(t)
	both := []byte(strings.Replace(string(remoteSDP(4000, "0 8 96 97", "sendrecv")), "a=rtpmap:101 telephone-event/8000\r\n",
		"a=rtpmap:96 telephone-event/8000\r\na=rtpmap:97 telephone-event/48000\r\n", 1))
	if o := d.handle(sip.INVITE, 2, both); o.status != 200 || o.media.DTMF != 96 {
		t.Fatalf("two rates: %+v media %+v", o, o.media)
	}
	other := []byte(strings.Replace(string(remoteSDP(4000, "0 8 97", "sendrecv")), "a=rtpmap:101 telephone-event/8000\r\n",
		"a=rtpmap:97 telephone-event/48000\r\n", 1))
	if o := d.handle(sip.INVITE, 3, other); o.status != 200 || o.media.DTMF != -1 {
		t.Fatalf("another rate only: %+v media %+v", o, o.media)
	}
	if o := d.handle(sip.INVITE, 4, nil); mustParse(t, o.body).DTMF != 96 {
		t.Fatalf("late offer:\n%s", o.body)
	}
	// The number in use at another rate, and 8000 Hz as another number.
	swapped := []byte(strings.Replace(string(remoteSDP(4000, "0 8 96 98", "sendrecv")), "a=rtpmap:101 telephone-event/8000\r\n",
		"a=rtpmap:96 telephone-event/48000\r\na=rtpmap:98 telephone-event/8000\r\n", 1))
	if o := d.handle(sip.INVITE, 5, swapped); o.status != 200 || o.media.DTMF != 98 {
		t.Fatalf("swapped rates: %+v media %+v", o, o.media)
	}
}

// TestROM036_ReusedPayloadTypeIsNoTelephoneEvent: telephone-event moved to a number that was a codec at
// setup; an offer that gives the number back to the codec has no telephone-event.
func TestROM036_ReusedPayloadTypeIsNoTelephoneEvent(t *testing.T) {
	d := &inDialog{}
	setup := append(remoteSDP(4000, "0 96 101", "sendrecv"), "a=rtpmap:96 opus/48000/2\r\n"...)
	if !d.setupInbound(sdp.Write("10.0.0.9", 5000, 0, "PCMU/8000", 101), mustParse(t, setup)) {
		t.Fatal("setup refused")
	}
	for i, s := range []struct {
		rtpmap string
		dtmf   int
	}{{"telephone-event/8000", 96}, {"opus/48000/2", -1}} {
		o := d.handle(sip.INVITE, uint32(2+i), append(remoteSDP(4000, "0 96", "sendrecv"), "a=rtpmap:96 "+s.rtpmap+"\r\n"...))
		if o.status != 200 || o.media.DTMF != s.dtmf {
			t.Fatalf("%s: %+v media %+v", s.rtpmap, o, o.media)
		}
	}
}

// TestROM036_AddedVideoDoesNotMoveTheAudio: the address of another m= section is not the audio's.
func TestROM036_AddedVideoDoesNotMoveTheAudio(t *testing.T) {
	d, _ := inboundLeg(t)
	video := append(remoteSDP(4000, "0 8 101", "sendrecv"), "m=video 6000 RTP/AVP 97\r\nc=IN IP4 10.0.0.77\r\n"...)
	if o := d.handle(sip.INVITE, 2, video); o.status != 200 || o.media.Host != "10.0.0.1" || o.media.Port != 4000 {
		t.Fatalf("%+v media %+v", o, o.media)
	}
}

// TestROM036_BackToTheSetupHost: a hold may point at another address and the resume at the host
// name given at setup.
func TestROM036_BackToTheSetupHost(t *testing.T) {
	d := &inDialog{}
	named := []byte(strings.Replace(string(remoteSDP(4000, "0 101", "sendrecv")), "c=IN IP4 10.0.0.1", "c=IN IP4 media.example.com", 1))
	if !d.setupInbound(sdp.Write("10.0.0.9", 5000, 0, "PCMU/8000", 101), mustParse(t, named)) {
		t.Fatal("setup refused")
	}
	if o := d.handle(sip.INVITE, 2, remoteSDP(4000, "0 101", "sendonly")); o.status != 200 {
		t.Fatalf("hold answered %d", o.status)
	}
	if o := d.handle(sip.INVITE, 3, named); o.status != 200 || o.media.Host != "media.example.com" || !o.media.Receives {
		t.Fatalf("resume: %+v media %+v", o, o.media)
	}
}

// TestROM036_SRTPKeyChangeIsRefused: on an SRTP leg an offer with another key or address is refused; the
// same key is answered with the offer's crypto tag and the node's own key.
func TestROM036_SRTPKeyChangeIsRefused(t *testing.T) {
	key1, key2, mine := rtpio.NewSRTPKey(), rtpio.NewSRTPKey(), rtpio.NewSRTPKey()
	offer := func(tag, key, dir string) []byte {
		return []byte("v=0\r\no=c 1 1 IN IP4 10.0.0.1\r\ns=-\r\nc=IN IP4 10.0.0.1\r\nt=0 0\r\n" +
			"m=audio 4000 RTP/SAVP 0\r\na=crypto:" + tag + " AES_CM_128_HMAC_SHA1_80 inline:" + key + "\r\na=" + dir + "\r\n")
	}
	answer := sdp.WriteDescription(sdp.Description{Host: "10.0.0.9", Port: 5000, DTMF: -1,
		Codecs: []sdp.Codec{{PT: 0, Name: "PCMU/8000"}}, Crypto: &sdp.Crypto{Tag: 1, Suite: "AES_CM_128_HMAC_SHA1_80", Key: mine}})
	d := &inDialog{}
	if !d.setupInbound(answer, mustParse(t, offer("1", key1, "sendrecv"))) {
		t.Fatal("setup refused")
	}
	if o := d.handle(sip.INVITE, 2, offer("1", key2, "inactive")); o.status != 488 {
		t.Fatalf("new key answered %d", o.status)
	}
	for i, moved := range []string{
		strings.Replace(string(offer("1", key1, "sendrecv")), "m=audio 4000", "m=audio 4002", 1),
		strings.Replace(string(offer("1", key1, "sendrecv")), "c=IN IP4 10.0.0.1", "c=IN IP4 10.0.0.2", 1),
	} {
		if o := d.handle(sip.UPDATE, uint32(3+i), []byte(moved)); o.status != 488 || o.media != nil {
			t.Fatalf("moved SRTP stream answered %d", o.status)
		}
	}
	held := strings.Replace(string(offer("1", key1, "sendrecv")), "c=IN IP4 10.0.0.1", "c=IN IP4 0.0.0.0", 1)
	if o := d.handle(sip.UPDATE, 5, []byte(held)); o.status != 200 {
		t.Fatalf("zero-address hold answered %d", o.status)
	}
	o := d.handle(sip.INVITE, 6, offer("2", key1, "inactive"))
	a := mustParse(t, o.body)
	if o.status != 200 || len(a.Crypto) != 1 || a.Crypto[0].Tag != 2 || a.Crypto[0].Key != mine {
		t.Fatalf("same key: %d %+v", o.status, a)
	}
}

// TestROM036_MediaReplayedToALateHandler: media reported before the node registered its handler (a
// re-INVITE right behind the callee's 200) is delivered when it registers.
func TestROM036_MediaReplayedToALateHandler(t *testing.T) {
	d := &inDialog{}
	moved := node.RemoteMedia{Host: "10.0.0.2", Port: 4002, DTMF: 96, Receives: true}
	d.report(moved)
	var got []node.RemoteMedia
	d.OnMedia(func(m node.RemoteMedia) { got = append(got, m) })
	if len(got) != 1 || got[0] != moved {
		t.Fatalf("replayed %v", got)
	}
	d.report(node.RemoteMedia{Sends: true})
	if len(got) != 2 || !got[1].Sends {
		t.Fatalf("after a later report %v", got)
	}
}

// fakeTx records responses (only Respond is used).
type fakeTx struct {
	sip.ServerTransaction
	mu  sync.Mutex
	res []*sip.Response
}

func (f *fakeTx) Respond(r *sip.Response) error {
	f.mu.Lock()
	f.res = append(f.res, r)
	f.mu.Unlock()
	return nil
}

type fakeOfferLeg struct {
	inDialog
	conf bool
	gone chan struct{}
}

func (l *fakeOfferLeg) offers() *inDialog     { return &l.inDialog }
func (l *fakeOfferLeg) confirmed() bool       { return l.conf }
func (l *fakeOfferLeg) Gone() <-chan struct{} { return l.gone }

func inDialogRequest(method sip.RequestMethod, cseq uint32, body []byte) *sip.Request {
	req := sip.NewRequest(method, sip.Uri{User: "roomr", Host: "10.0.0.9"})
	from := &sip.FromHeader{Address: sip.Uri{User: "caller", Host: "10.0.0.1"}, Params: sip.NewParams()}
	from.Params.Add("tag", "ft")
	to := &sip.ToHeader{Address: sip.Uri{User: "roomr", Host: "10.0.0.9"}, Params: sip.NewParams()}
	to.Params.Add("tag", "tt")
	callID := sip.CallIDHeader("call-1")
	req.AppendHeader(from)
	req.AppendHeader(to)
	req.AppendHeader(&callID)
	req.AppendHeader(&sip.CSeqHeader{SeqNo: cseq, MethodName: method})
	req.SetTransport("TCP")
	req.SetBody(body)
	return req
}

// TestROM036_EarlyOfferChangesNothing: an UPDATE or re-INVITE before the leg is answered is
// answered 500 with Retry-After and reports no direction; a re-INVITE after the 200 but before
// its ACK too, while an UPDATE then is taken (RFC 3311).
func TestROM036_EarlyOfferChangesNothing(t *testing.T) {
	u := &UA{cfg: Config{Logger: slog.New(slog.DiscardHandler)}}
	leg := &fakeOfferLeg{gone: make(chan struct{})}
	u.legs.Store(sip.DialogIDMake("call-1", "tt", "ft"), leg)
	reports := 0
	leg.OnMedia(func(node.RemoteMedia) { reports++ })
	offer := remoteSDP(4000, "0 8 101", "inactive")

	for _, m := range []sip.RequestMethod{sip.UPDATE, sip.INVITE} {
		tx := &fakeTx{}
		u.onOffer(inDialogRequest(m, 2, offer), tx)
		if len(tx.res) != 1 || tx.res[0].StatusCode != 500 || tx.res[0].GetHeader("Retry-After") == nil {
			t.Fatalf("early %s answered %v", m, tx.res)
		}
	}
	if reports != 0 {
		t.Fatal("an early offer changed the hold state")
	}

	leg.setupInbound(sdp.Write("10.0.0.9", 5000, 0, "PCMU/8000", 101), mustParse(t, remoteSDP(4000, "0 8 101", "sendrecv")))
	tx := &fakeTx{}
	u.onOffer(inDialogRequest(sip.INVITE, 3, offer), tx)
	if tx.res[0].StatusCode != 500 || reports != 0 {
		t.Fatalf("re-INVITE before the ACK answered %d", tx.res[0].StatusCode)
	}
	tx = &fakeTx{}
	u.onOffer(inDialogRequest(sip.UPDATE, 4, offer), tx)
	if tx.res[0].StatusCode != 200 || reports != 1 {
		t.Fatalf("UPDATE after the 200 answered %d, %d reports", tx.res[0].StatusCode, reports)
	}
	leg.conf = true
	tx = &fakeTx{}
	u.onOffer(inDialogRequest(sip.INVITE, 5, remoteSDP(4000, "0 8 101", "sendrecv")), tx)
	if tx.res[0].StatusCode != 200 || reports != 2 {
		t.Fatalf("re-INVITE after the ACK answered %d, %d reports", tx.res[0].StatusCode, reports)
	}
	// A dialog the node does not know is 481.
	tx = &fakeTx{}
	other := inDialogRequest(sip.UPDATE, 2, offer)
	callID := sip.CallIDHeader("call-2")
	other.ReplaceHeader(&callID)
	u.onOffer(other, tx)
	if tx.res[0].StatusCode != 481 {
		t.Fatalf("unknown dialog answered %d", tx.res[0].StatusCode)
	}
}

// TestRetransmit2xx: the 2xx goes again at T1, doubling up to T2, until the ACK.
func TestRetransmit2xx(t *testing.T) {
	var mu sync.Mutex
	var at []time.Time
	acked := make(chan struct{})
	done := make(chan struct{})
	start := time.Now()
	go func() {
		retransmit2xx(func() error {
			mu.Lock()
			at = append(at, time.Now())
			mu.Unlock()
			return nil
		}, acked, nil, 20*time.Millisecond, 80*time.Millisecond)
		close(done)
	}()
	time.Sleep(300 * time.Millisecond)
	close(acked)
	<-done
	// retransmit2xx returned on the ACK, so nothing is sent after it.
	mu.Lock()
	defer mu.Unlock()
	// 20, 60, 140, 220 ms: about four sends in 300 ms.
	if len(at) < 3 || len(at) > 5 {
		t.Fatalf("%d sends in 300 ms", len(at))
	}
	if first := at[0].Sub(start); first < 15*time.Millisecond {
		t.Fatalf("first resend after %v, before T1", first)
	}
}
