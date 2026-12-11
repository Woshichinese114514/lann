// Package proto implements the lann wire protocol: a fixed binary header,
// a JSON payload and an optional trailing HMAC-SHA256 tag.
package proto

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Wire constants. All multi-byte integers are big-endian.
const (
	// Magic is "LN01".
	Magic   uint32 = 0x4C4E3031
	Version byte   = 1
	// HeaderLen is the size of the fixed frame header.
	HeaderLen = 40
	// TagLen is the size of the HMAC-SHA256 tag appended to signed frames.
	TagLen = 32
	// MaxFrame is the default maximum datagram size (1500 MTU - 20 IP - 8 UDP).
	MaxFrame = 1472
	// MinMaxFrame guards against nonsensical configuration values.
	MinMaxFrame = 512
	// MaxPayload is the largest payload that fits in a default-sized signed frame.
	MaxPayload = MaxFrame - HeaderLen - TagLen
)

// Flag bits stored in the header. Any other bit is rejected.
const (
	// FlagHMAC marks a frame that carries a 32 byte HMAC-SHA256 tag.
	FlagHMAC uint16 = 1 << 0
)

// MsgType identifies the frame kind.
type MsgType byte

const (
	TypeAnnounce MsgType = iota + 1
	TypeNotify
	TypeACK
	TypeDiscover
	TypeBye
)

// String returns the lowercase name of the message type.
func (t MsgType) String() string {
	switch t {
	case TypeAnnounce:
		return "announce"
	case TypeNotify:
		return "notify"
	case TypeACK:
		return "ack"
	case TypeDiscover:
		return "discover"
	case TypeBye:
		return "bye"
	default:
		return fmt.Sprintf("unknown(%d)", byte(t))
	}
}

// Valid reports whether t is a known message type.
func (t MsgType) Valid() bool {
	return t >= TypeAnnounce && t <= TypeBye
}

// MsgID identifies one message. ACKs reference it.
type MsgID [8]byte

// SenderID is the stable identity of a lann node.
type SenderID [8]byte

// NewMsgID returns a cryptographically random message id.
func NewMsgID() (MsgID, error) {
	var id MsgID
	if _, err := rand.Read(id[:]); err != nil {
		return id, fmt.Errorf("proto: generate msg id: %w", err)
	}
	return id, nil
}

// NewSenderID returns a cryptographically random node id.
func NewSenderID() (SenderID, error) {
	var id SenderID
	if _, err := rand.Read(id[:]); err != nil {
		return id, fmt.Errorf("proto: generate sender id: %w", err)
	}
	return id, nil
}

// Hex renders the id as 16 lowercase hex characters.
func (m MsgID) Hex() string { return hex.EncodeToString(m[:]) }

// MarshalJSON renders the id as a hex string so API output stays readable.
func (m MsgID) MarshalJSON() ([]byte, error) { return json.Marshal(m.Hex()) }

// Hex renders the id as 16 lowercase hex characters.
func (s SenderID) Hex() string { return hex.EncodeToString(s[:]) }

// MarshalJSON renders the id as a hex string so API output stays readable.
func (s SenderID) MarshalJSON() ([]byte, error) { return json.Marshal(s.Hex()) }

// ParseMsgID parses a 16 character hex message id.
func ParseMsgID(s string) (MsgID, error) {
	var id MsgID
	b, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != len(id) {
		return id, fmt.Errorf("proto: invalid msg id %q", s)
	}
	copy(id[:], b)
	return id, nil
}

// ParseSenderID parses a 16 character hex node id.
func ParseSenderID(s string) (SenderID, error) {
	var id SenderID
	b, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != len(id) {
		return id, fmt.Errorf("proto: invalid sender id %q", s)
	}
	copy(id[:], b)
	return id, nil
}

// Sentinel errors returned by the decoder.
var (
	ErrShortFrame  = errors.New("proto: short frame")
	ErrMagic       = errors.New("proto: bad magic")
	ErrVersion     = errors.New("proto: unsupported version")
	ErrType        = errors.New("proto: unknown message type")
	ErrFlags       = errors.New("proto: invalid flags")
	ErrLength      = errors.New("proto: frame length mismatch")
	ErrTooLarge    = errors.New("proto: frame too large")
	ErrPayloadSize = errors.New("proto: payload too large")
)

// Header is the fixed 40 byte frame prefix.
type Header struct {
	Type       MsgType
	Flags      uint16
	MsgID      MsgID
	SenderID   SenderID
	Timestamp  int64 // Unix milliseconds
	PayloadLen uint32
}

// Signed reports whether the frame carries an HMAC tag.
func (h Header) Signed() bool { return h.Flags&FlagHMAC != 0 }

// Validate checks the header fields that do not depend on the datagram length.
func (h Header) Validate() error {
	if !h.Type.Valid() {
		return fmt.Errorf("%w: %d", ErrType, byte(h.Type))
	}
	if h.Flags&^FlagHMAC != 0 {
		return fmt.Errorf("%w: %#04x", ErrFlags, h.Flags)
	}
	return nil
}

// Encode writes the header into dst, which must be at least HeaderLen bytes.
func (h Header) Encode(dst []byte) error {
	if len(dst) < HeaderLen {
		return ErrShortFrame
	}
	if err := h.Validate(); err != nil {
		return err
	}
	binary.BigEndian.PutUint32(dst[0:4], Magic)
	dst[4] = Version
	dst[5] = byte(h.Type)
	binary.BigEndian.PutUint16(dst[6:8], h.Flags)
	copy(dst[8:16], h.MsgID[:])
	copy(dst[16:24], h.SenderID[:])
	binary.BigEndian.PutUint64(dst[24:32], uint64(h.Timestamp))
	binary.BigEndian.PutUint32(dst[32:36], h.PayloadLen)
	binary.BigEndian.PutUint32(dst[36:40], 0)
	return nil
}

// Frame is a decoded or to-be-encoded protocol frame.
type Frame struct {
	Header  Header
	Payload []byte
	Tag     []byte
}

// HeaderBytes encodes the fixed header, filling PayloadLen from the payload.
func (f *Frame) HeaderBytes() ([]byte, error) {
	f.Header.PayloadLen = uint32(len(f.Payload)) //nolint:gosec // payload size is bounded by MaxFrame
	out := make([]byte, HeaderLen)
	if err := f.Header.Encode(out); err != nil {
		return nil, err
	}
	return out, nil
}

// SigningBytes returns header || payload, the bytes covered by the HMAC tag.
func (f *Frame) SigningBytes() ([]byte, error) {
	if err := f.Header.Validate(); err != nil {
		return nil, err
	}
	if uint32(len(f.Payload)) != f.Header.PayloadLen {
		return nil, ErrLength
	}
	out := make([]byte, HeaderLen+len(f.Payload))
	if err := f.Header.Encode(out[:HeaderLen]); err != nil {
		return nil, err
	}
	copy(out[HeaderLen:], f.Payload)
	return out, nil
}

// Marshal serialises the frame as header || payload || [tag].
func (f *Frame) Marshal() ([]byte, error) {
	if err := f.Header.Validate(); err != nil {
		return nil, err
	}
	f.Header.PayloadLen = uint32(len(f.Payload)) //nolint:gosec // payload size is bounded below
	if f.Header.Signed() {
		if len(f.Tag) != TagLen {
			return nil, fmt.Errorf("%w: tag length %d", ErrLength, len(f.Tag))
		}
	} else if len(f.Tag) != 0 {
		return nil, fmt.Errorf("%w: unsigned frame carries tag", ErrFlags)
	}
	out, err := f.SigningBytes()
	if err != nil {
		return nil, err
	}
	if f.Header.Signed() {
		out = append(out, f.Tag...)
	}
	if len(out) > MaxFrame {
		return nil, fmt.Errorf("%w: %d > %d", ErrTooLarge, len(out), MaxFrame)
	}
	return out, nil
}

// Decode parses a datagram. maxFrame <= 0 means MaxFrame.
func Decode(b []byte, maxFrame int) (*Frame, error) {
	if maxFrame <= 0 {
		maxFrame = MaxFrame
	}
	if len(b) < HeaderLen {
		return nil, fmt.Errorf("%w: %d bytes", ErrShortFrame, len(b))
	}
	if len(b) > maxFrame {
		return nil, fmt.Errorf("%w: %d > %d", ErrTooLarge, len(b), maxFrame)
	}
	if got := binary.BigEndian.Uint32(b[0:4]); got != Magic {
		return nil, fmt.Errorf("%w: %#08x", ErrMagic, got)
	}
	if v := b[4]; v != Version {
		return nil, fmt.Errorf("%w: %d", ErrVersion, v)
	}
	t := MsgType(b[5])
	if !t.Valid() {
		return nil, fmt.Errorf("%w: %d", ErrType, byte(t))
	}
	flags := binary.BigEndian.Uint16(b[6:8])
	if flags&^FlagHMAC != 0 {
		return nil, fmt.Errorf("%w: %#04x", ErrFlags, flags)
	}
	payloadLen := binary.BigEndian.Uint32(b[32:36])
	tagLen := 0
	if flags&FlagHMAC != 0 {
		tagLen = TagLen
	}
	total := HeaderLen + int(payloadLen) + tagLen
	if total != len(b) {
		return nil, fmt.Errorf("%w: declared %d, got %d", ErrLength, total, len(b))
	}
	if payloadLen > MaxPayload {
		return nil, fmt.Errorf("%w: %d", ErrPayloadSize, payloadLen)
	}
	h := Header{
		Type:       t,
		Flags:      flags,
		Timestamp:  int64(binary.BigEndian.Uint64(b[24:32])),
		PayloadLen: payloadLen,
	}
	copy(h.MsgID[:], b[8:16])
	copy(h.SenderID[:], b[16:24])
	f := &Frame{Header: h}
	if payloadLen > 0 {
		f.Payload = append([]byte(nil), b[HeaderLen:HeaderLen+int(payloadLen)]...)
	}
	if tagLen > 0 {
		f.Tag = append([]byte(nil), b[HeaderLen+int(payloadLen):]...)
	}
	return f, nil
}
