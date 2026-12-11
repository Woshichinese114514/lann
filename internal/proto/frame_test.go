package proto

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"testing"
)

func sampleFrame(t testing.TB, signed bool) *Frame {
	t.Helper()
	id, err := NewMsgID()
	if err != nil {
		t.Fatal(err)
	}
	sid, err := NewSenderID()
	if err != nil {
		t.Fatal(err)
	}
	h := Header{Type: TypeNotify, MsgID: id, SenderID: sid, Timestamp: 1765432100123}
	f := &Frame{Header: h, Payload: []byte(`{"v":1,"title":"hi","body":"there"}`)}
	if signed {
		f.Header.Flags = FlagHMAC
		f.Tag = make([]byte, TagLen)
		if _, err := rand.Read(f.Tag); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func TestFrameRoundTrip(t *testing.T) {
	for _, signed := range []bool{false, true} {
		f := sampleFrame(t, signed)
		b, err := f.Marshal()
		if err != nil {
			t.Fatalf("marshal signed=%v: %v", signed, err)
		}
		got, err := Decode(b, 0)
		if err != nil {
			t.Fatalf("decode signed=%v: %v", signed, err)
		}
		if got.Header.Type != f.Header.Type || got.Header.MsgID != f.Header.MsgID {
			t.Fatalf("header mismatch: %+v vs %+v", got.Header, f.Header)
		}
		if got.Header.Timestamp != f.Header.Timestamp {
			t.Fatalf("timestamp mismatch: %d vs %d", got.Header.Timestamp, f.Header.Timestamp)
		}
		if !bytes.Equal(got.Payload, f.Payload) {
			t.Fatalf("payload mismatch: %q vs %q", got.Payload, f.Payload)
		}
		if signed && !bytes.Equal(got.Tag, f.Tag) {
			t.Fatal("tag mismatch")
		}
		if !signed && len(got.Tag) != 0 {
			t.Fatal("unexpected tag on unsigned frame")
		}
	}
}

func TestHeaderGoldenBytes(t *testing.T) {
	h := Header{
		Type:       TypeNotify,
		Flags:      FlagHMAC,
		MsgID:      MsgID{1, 2, 3, 4, 5, 6, 7, 8},
		SenderID:   SenderID{9, 10, 11, 12, 13, 14, 15, 16},
		Timestamp:  0x0102030405060708,
		PayloadLen: 0x10,
	}
	got := make([]byte, HeaderLen)
	if err := h.Encode(got); err != nil {
		t.Fatal(err)
	}
	want := []byte{
		0x4c, 0x4e, 0x30, 0x31, // "LN01"
		0x01,       // version
		0x02,       // type notify
		0x00, 0x01, // flags hmac
		1, 2, 3, 4, 5, 6, 7, 8, // msg id
		9, 10, 11, 12, 13, 14, 15, 16, // sender id
		0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, // timestamp
		0x00, 0x00, 0x00, 0x10, // payload len
		0x00, 0x00, 0x00, 0x00, // reserved
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("header bytes mismatch:\n got %x\nwant %x", got, want)
	}
}

func TestDecodeRejects(t *testing.T) {
	good, err := sampleFrame(t, false).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		mod  func([]byte) []byte
		want error
	}{
		{"short", func(b []byte) []byte { return b[:HeaderLen-1] }, ErrShortFrame},
		{"empty", func(b []byte) []byte { return nil }, ErrShortFrame},
		{"magic", func(b []byte) []byte { b[0] = 0; return b }, ErrMagic},
		{"version", func(b []byte) []byte { b[4] = 2; return b }, ErrVersion},
		{"type", func(b []byte) []byte { b[5] = 99; return b }, ErrType},
		{"flags", func(b []byte) []byte { b[6] = 0x80; return b }, ErrFlags},
		{"payload len", func(b []byte) []byte {
			binary.BigEndian.PutUint32(b[32:36], 99)
			return b
		}, ErrLength},
		{"too large", func(b []byte) []byte { return b }, ErrTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := append([]byte(nil), good...)
			b = tc.mod(b)
			max := 0
			if tc.want == ErrTooLarge {
				max = len(good) - 1
			}
			_, err := Decode(b, max)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDecodeHMACTrim(t *testing.T) {
	f := sampleFrame(t, true)
	b, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	// Dropping the tag must be reported as a length mismatch.
	if _, err := Decode(b[:len(b)-1], 0); !errors.Is(err, ErrLength) {
		t.Fatalf("got %v, want ErrLength", err)
	}
	// Unsigned declaration with a trailing tag is also a mismatch.
	unsigned := append([]byte(nil), b...)
	unsigned[6], unsigned[7] = 0, 0
	if _, err := Decode(unsigned, 0); !errors.Is(err, ErrLength) {
		t.Fatalf("got %v, want ErrLength", err)
	}
}

func TestPayloadValidate(t *testing.T) {
	if err := (&Notify{}).Validate(); err == nil {
		t.Fatal("empty notify accepted")
	}
	n := &Notify{Title: "x"}
	if err := n.Validate(); err != nil || n.Level != LevelInfo {
		t.Fatalf("level default: %v %q", err, n.Level)
	}
	if err := (&Announce{Node: "a", Port: 47890}).Validate(); err != nil {
		t.Fatal(err)
	}
	id, _ := NewMsgID()
	if err := (&ACK{Ref: id.Hex(), Status: StatusOK}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (&ACK{Ref: "zz", Status: StatusOK}).Validate(); err == nil {
		t.Fatal("bad ref accepted")
	}
}

func FuzzDecode(f *testing.F) {
	good, _ := sampleFrame(f, true).Marshal()
	goodU, _ := sampleFrame(f, false).Marshal()
	f.Add(good)
	f.Add(goodU)
	f.Add([]byte("LN01"))
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = Decode(b, 0) // must never panic
	})
}
