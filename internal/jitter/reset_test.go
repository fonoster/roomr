package jitter

import "testing"

// After a Reset a stream numbered behind the old one plays at once (ROM-036: a re-INVITE moves the
// media to a stream with its own numbering); without it, every packet is late.
func TestResetStartsANewStream(t *testing.T) {
	b := New()
	for _, s := range []uint16{30001, 30002, 30003} {
		b.Push(pkt(s))
	}
	drain(b, 2)
	b.Push(pkt(11))
	if s := b.Stats(); s.Late != 1 {
		t.Fatalf("before the reset: %+v", s)
	}
	b.Reset()
	for _, s := range []uint16{11, 12, 13} {
		b.Push(pkt(s))
	}
	if got := drain(b, 3); got[0] != "1" || got[1] != "2" || got[2] != "3" {
		t.Fatalf("played %v", got)
	}
	if s := b.Stats(); s.Late != 1 {
		t.Fatalf("after the reset: %+v", s)
	}
}
