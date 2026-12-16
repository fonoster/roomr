package rtpio

import (
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fonoster/roomr/internal/audio"
	"github.com/pion/rtp"
)

// moveRig is a served endpoint and a way to send it one packet and learn if it was accepted.
type moveRig struct {
	t   *testing.T
	e   *Endpoint
	got chan uint16
	seq uint16
	// sources counts the calls of Handlers.Source.
	sources atomic.Int32
}

func newMoveRig(t *testing.T, remotePort int) *moveRig {
	t.Helper()
	e, err := Listen("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	if err := e.Configure(audio.L16{}, 96, 101, "127.0.0.1", remotePort); err != nil {
		t.Fatal(err)
	}
	r := &moveRig{t: t, e: e, got: make(chan uint16, 16)}
	go e.Serve(Handlers{Packet: func(p *rtp.Packet) { r.got <- p.SequenceNumber },
		Source: func() { r.sources.Add(1) }})
	return r
}

func socket(t *testing.T) (*net.UDPConn, int) {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, c.LocalAddr().(*net.UDPAddr).Port
}

func (r *moveRig) accepts(from *net.UDPConn) bool {
	r.t.Helper()
	r.seq++
	p := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: r.seq}, Payload: make([]byte, 640)}
	raw, _ := p.Marshal()
	before := r.e.Stats().Foreign
	if _, err := from.WriteToUDP(raw, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: r.e.Port()}); err != nil {
		r.t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		select {
		case <-r.got:
			return true
		default:
		}
		if r.e.Stats().Foreign > before {
			return false
		}
	}
	r.t.Fatal("packet neither accepted nor dropped")
	return false
}

func (r *moveRig) want(from *net.UDPConn, accepted bool, what string) {
	r.t.Helper()
	if r.accepts(from) != accepted {
		r.t.Fatalf("%s: accepted %v, want %v", what, !accepted, accepted)
	}
}

// TestROM036_OfferWithoutAMoveKeepsTheLatch: a hold offer (same address) does not reopen the latch.
func TestROM036_OfferWithoutAMoveKeepsTheLatch(t *testing.T) {
	remote, port := socket(t)
	other, _ := socket(t)
	r := newMoveRig(t, port)
	r.want(remote, true, "the remote")
	if _, err := r.e.Move("127.0.0.1", port, 101); err != nil {
		t.Fatal(err)
	}
	r.want(other, false, "another source")
}

// TestROM036_DroppedTelephoneEventIsStillHeard: once an offer drops telephone-event the endpoint has
// no payload type to send it with, but takes a digit the remote sent before it stopped (RFC 3264
// section 8.3.2).
func TestROM036_DroppedTelephoneEventIsStillHeard(t *testing.T) {
	remote, port := socket(t)
	e, err := Listen("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	if err := e.Configure(audio.L16{}, 96, 101, "127.0.0.1", port); err != nil {
		t.Fatal(err)
	}
	digits := make(chan string, 1)
	go e.Serve(Handlers{DTMF: func(d string) { digits <- d }})
	if _, err := e.Move("127.0.0.1", port, -1); err != nil {
		t.Fatal(err)
	}
	if got := e.dtmfSend; got != -1 {
		t.Fatalf("telephone-event payload type %d, want none", got)
	}
	p := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 101, SequenceNumber: 1, Timestamp: 160},
		Payload: []byte{5, 0x80, 0, 160}} // digit 5, end
	raw, _ := p.Marshal()
	if _, err := remote.WriteToUDP(raw, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: e.Port()}); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-digits:
		if d != "5" {
			t.Fatalf("digit %q", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the digit was not heard")
	}
}

// TestROM036_MoveLooksUpNoName: a host name from setup keeps the address it gave then, and a new name
// is refused: a hold must not wait for DNS or land on another address.
func TestROM036_MoveLooksUpNoName(t *testing.T) {
	r := newMoveRig(t, 9)
	r.e.mu.Lock()
	r.e.setupHost = "media.invalid"
	r.e.mu.Unlock()
	if _, err := r.e.Move("media.invalid", 12, 96); err != nil {
		t.Fatal(err)
	}
	r.e.mu.Lock()
	remote := r.e.remote.String()
	r.e.mu.Unlock()
	if remote != "127.0.0.1:12" {
		t.Fatalf("remote %s", remote)
	}
	// Back to the setup host after an address.
	_, _ = r.e.Move("10.0.0.7", 12, 96)
	if _, err := r.e.Move("media.invalid", 14, 96); err != nil || r.e.remote.String() != "127.0.0.1:14" {
		t.Fatalf("back to the setup host: %v, remote %s", err, r.e.remote)
	}
	if _, err := r.e.Move("other.invalid", 12, 96); err == nil {
		t.Fatal("a new name was taken")
	}
}

// TestROM036_DigitFollowsTheMove: the rest of a digit being sent goes to the new remote with the
// new payload type, its end packets included; once telephone-event is dropped nothing more is sent.
func TestROM036_DigitFollowsTheMove(t *testing.T) {
	_, oldPort := socket(t)
	next, nextPort := socket(t)
	r := newMoveRig(t, oldPort)
	done := make(chan struct{})
	go func() { r.e.SendDigit('5'); close(done) }()
	time.Sleep(10 * time.Millisecond)
	if _, err := r.e.Move("127.0.0.1", nextPort, 97); err != nil {
		t.Fatal(err)
	}
	<-done
	_ = next.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 1500)
	for {
		n, _, err := next.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("no end packet at the new remote: %v", err)
		}
		var p rtp.Packet
		if p.Unmarshal(buf[:n]) == nil && p.PayloadType == 97 && p.Payload[0] == 5 && p.Payload[1]&0x80 != 0 {
			return
		}
	}
}

// TestROM036_OldTelephoneEventUntilTheNewOne: the payload type before a move is still heard until the
// new one is.
func TestROM036_OldTelephoneEventUntilTheNewOne(t *testing.T) {
	r := newMoveRig(t, 9)
	if _, err := r.e.Move("127.0.0.1", 9, 97); err != nil {
		t.Fatal(err)
	}
	r.e.mu.Lock()
	defer r.e.mu.Unlock()
	for i, s := range []struct {
		pt   int
		want bool
	}{{101, true}, {97, true}, {101, false}} {
		if got := r.e.isEventLocked(s.pt); got != s.want {
			t.Fatalf("step %d: payload type %d is an event: %v", i, s.pt, got)
		}
	}
}

// TestROM036_DroppedTelephoneEventStopsTheDigit: an offer that drops telephone-event ends a digit
// being sent.
func TestROM036_DroppedTelephoneEventStopsTheDigit(t *testing.T) {
	_, port := socket(t)
	r := newMoveRig(t, port)
	done := make(chan struct{})
	go func() { r.e.SendDigit('5'); close(done) }()
	time.Sleep(10 * time.Millisecond)
	if _, err := r.e.Move("127.0.0.1", port, -1); err != nil {
		t.Fatal(err)
	}
	<-done
	if n := r.e.Stats().Sent; n > 2 {
		t.Fatalf("%d packets of the digit sent", n)
	}
}

// TestROM036_MoveSendsToTheNewRemote: after Move the endpoint sends to the new port at once, takes the
// old source until the new remote sends, then only the new remote, and reports the new source once.
func TestROM036_MoveSendsToTheNewRemote(t *testing.T) {
	old, oldPort := socket(t)
	next, nextPort := socket(t)
	other, _ := socket(t)
	r := newMoveRig(t, oldPort)
	r.want(old, true, "the remote before the move")
	r.want(next, false, "another source before the move")
	if moved, err := r.e.Move("127.0.0.1", nextPort, 97); err != nil || !moved {
		t.Fatalf("moved %v, %v", moved, err)
	}
	r.e.Send(make(audio.Frame, 320))
	_ = next.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := next.ReadFromUDP(make([]byte, 1500)); err != nil {
		t.Fatalf("nothing sent to the new remote: %v", err)
	}
	r.want(old, true, "a late packet of the old source")
	r.want(other, false, "another source")
	if n := r.sources.Load(); n != 0 {
		t.Fatalf("%d new sources before the new remote sent", n)
	}
	r.want(next, true, "the new remote")
	r.want(old, false, "the old source once the new remote sent")
	r.want(next, true, "the new remote")
	if n := r.sources.Load(); n != 1 {
		t.Fatalf("%d new sources, want 1", n)
	}
}

// TestROM036_MoveBehindNAT: the moved stream comes from a port the SDP does not name: it is the first
// one heard after the move and keeps the stream, as at setup.
func TestROM036_MoveBehindNAT(t *testing.T) {
	old, _ := socket(t)
	next, _ := socket(t)
	r := newMoveRig(t, 9)
	r.want(old, true, "the first source")
	if _, err := r.e.Move("127.0.0.1", 10, 101); err != nil {
		t.Fatal(err)
	}
	r.want(next, true, "the moved source")
	r.want(old, false, "the old source")
}
