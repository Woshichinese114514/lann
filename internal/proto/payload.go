package proto

import (
	"errors"
	"fmt"
	"strings"
)

// PayloadVersion is the version carried inside JSON payloads. It is separate
// from the frame version so payloads can evolve independently.
const PayloadVersion = 1

// Notification levels.
const (
	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelError = "error"
)

// ACK statuses.
const (
	StatusOK       = "ok"
	StatusDup      = "dup"
	StatusRejected = "rejected"
)

// Announce advertises a node to its peers.
type Announce struct {
	V    int      `json:"v"`
	Node string   `json:"node"`
	Port int      `json:"port"`
	Caps []string `json:"caps,omitempty"`
	Seq  int64    `json:"seq"`
}

// Validate checks required fields.
func (a *Announce) Validate() error {
	if a.Node == "" {
		return errors.New("proto: announce without node name")
	}
	if a.Port < 0 || a.Port > 65535 {
		return fmt.Errorf("proto: announce port %d out of range", a.Port)
	}
	return nil
}

// Notify asks a peer to raise a desktop notification.
type Notify struct {
	V     int    `json:"v"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Level string `json:"level,omitempty"`
	Tag   string `json:"tag,omitempty"`
	TS    int64  `json:"ts"`
}

// Validate checks required fields and normalises the level.
func (n *Notify) Validate() error {
	if strings.TrimSpace(n.Title) == "" && strings.TrimSpace(n.Body) == "" {
		return errors.New("proto: notify needs a title or a body")
	}
	if n.Level == "" {
		n.Level = LevelInfo
	}
	if n.Level != LevelInfo && n.Level != LevelWarn && n.Level != LevelError {
		return fmt.Errorf("proto: unknown notify level %q", n.Level)
	}
	return nil
}

// ACK acknowledges receipt of a frame.
type ACK struct {
	V      int    `json:"v"`
	Ref    string `json:"ref"`
	Status string `json:"status"`
	Err    string `json:"err,omitempty"`
}

// Validate checks the referenced message id and status.
func (a *ACK) Validate() error {
	if _, err := ParseMsgID(a.Ref); err != nil {
		return err
	}
	switch a.Status {
	case StatusOK, StatusDup, StatusRejected:
		return nil
	default:
		return fmt.Errorf("proto: unknown ack status %q", a.Status)
	}
}

// Discover asks peers to announce themselves.
type Discover struct {
	V     int    `json:"v"`
	Nonce string `json:"nonce,omitempty"`
}

// Bye announces that a node is leaving.
type Bye struct {
	V    int    `json:"v"`
	Node string `json:"node,omitempty"`
}
