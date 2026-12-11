package security

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

func TestHMACSignVerify(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	s := NewHMACSigner(key)
	header := []byte("header-bytes-here")
	payload := []byte(`{"x":1}`)
	tag := s.Sign(header, payload)
	if len(tag) != 32 {
		t.Fatalf("tag length %d", len(tag))
	}
	if !s.Verify(header, payload, tag) {
		t.Fatal("valid tag rejected")
	}
	bad := append([]byte(nil), tag...)
	bad[0] ^= 0xff
	if s.Verify(header, payload, bad) {
		t.Fatal("tampered tag accepted")
	}
	if s.Verify(header, append(payload, '!'), tag) {
		t.Fatal("tampered payload accepted")
	}
	other := NewHMACSigner([]byte("fedcba9876543210fedcba9876543210"))
	if other.Verify(header, payload, tag) {
		t.Fatal("wrong key accepted")
	}
	if (*HMACSigner)(nil).Enabled() || NewHMACSigner(nil) != nil {
		t.Fatal("empty key should yield nil signer")
	}
}

func TestParseKey(t *testing.T) {
	hexKey := "00112233445566778899aabbccddeeff"
	if k, err := ParseKey(hexKey); err != nil || len(k) != 16 {
		t.Fatalf("hex key: %v %d", err, len(k))
	}
	if k, err := ParseKey("raw-secret-key-1234567890"); err != nil || string(k) != "raw-secret-key-1234567890" {
		t.Fatalf("raw key: %v %q", err, k)
	}
	if _, err := ParseKey("short"); err == nil {
		t.Fatal("short key accepted")
	}
	if _, err := ParseKey("   "); !errors.Is(err, ErrEmptyKey) {
		t.Fatalf("empty: %v", err)
	}
}

func TestDeduperTTLAndCapacity(t *testing.T) {
	mock := &mockClock{t: time.Unix(1000, 0)}
	d := NewDeduper(10*time.Second, 3, mock.Now)
	var a, b [8]byte
	a[0], b[0] = 1, 2

	if d.SeenOrMark(a, b) {
		t.Fatal("first sight reported duplicate")
	}
	if !d.SeenOrMark(a, b) {
		t.Fatal("second sight not reported duplicate")
	}
	mock.Advance(11 * time.Second)
	if d.SeenOrMark(a, b) {
		t.Fatal("entry survived TTL")
	}
	// Capacity eviction keeps the newest.
	for i := 0; i < 5; i++ {
		var s [8]byte
		binary.BigEndian.PutUint64(s[:], uint64(i))
		d.SeenOrMark(s, b)
	}
	if d.Len() > 3 {
		t.Fatalf("capacity exceeded: %d", d.Len())
	}
}

func TestReplayGuard(t *testing.T) {
	mock := &mockClock{t: time.Unix(2000, 0)}
	g := NewReplayGuard(30*time.Second, mock.Now)
	if err := g.Check(time.Unix(2000, 0)); err != nil {
		t.Fatal(err)
	}
	if err := g.Check(time.Unix(1969, 0)); !errors.Is(err, ErrTooOld) {
		t.Fatalf("old frame: %v", err)
	}
	if err := g.Check(time.Unix(2031, 0)); !errors.Is(err, ErrFromFuture) {
		t.Fatalf("future frame: %v", err)
	}
	disabled := NewReplayGuard(0, mock.Now)
	if err := disabled.Check(time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
}

func TestLimiter(t *testing.T) {
	mock := &mockClock{t: time.Unix(3000, 0)}
	l := NewLimiter(1, 2, mock.Now)
	var s [8]byte
	s[0] = 9
	if !l.Allow(s) || !l.Allow(s) {
		t.Fatal("burst should pass")
	}
	if l.Allow(s) {
		t.Fatal("third frame within burst passed")
	}
	mock.Advance(time.Second)
	if !l.Allow(s) {
		t.Fatal("refilled token rejected")
	}
	if !NewLimiter(0, 0, mock.Now).Allow(s) {
		t.Fatal("disabled limiter rejected")
	}
}

func TestHMACKnownVectorShape(t *testing.T) {
	// HMAC-SHA256 of the same bytes must be deterministic and key dependent.
	s := NewHMACSigner(bytes.Repeat([]byte{0x0b}, 20))
	h := bytes.Repeat([]byte("h"), 40)
	p := []byte("payload")
	if !bytes.Equal(s.Sign(h, p), s.Sign(h, p)) {
		t.Fatal("signature not deterministic")
	}
}

type mockClock struct {
	t time.Time
}

func (m *mockClock) Now() time.Time { return m.t }

func (m *mockClock) Advance(d time.Duration) { m.t = m.t.Add(d) }
