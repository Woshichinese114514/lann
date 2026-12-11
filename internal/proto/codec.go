package proto

import (
	"encoding/json"
	"fmt"
)

// Codec serialises payloads. JSON is the default; BSON can be plugged in later.
type Codec interface {
	Encode(v any) ([]byte, error)
	Decode(data []byte, v any) error
	Name() string
}

// JSONCodec is the standard library JSON codec.
type JSONCodec struct{}

// Encode marshals v as JSON.
func (JSONCodec) Encode(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("proto: encode json payload: %w", err)
	}
	return b, nil
}

// Decode unmarshals JSON into v.
func (JSONCodec) Decode(data []byte, v any) error {
	if len(data) == 0 {
		return fmt.Errorf("proto: empty payload")
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("proto: decode json payload: %w", err)
	}
	return nil
}

// Name returns the codec name.
func (JSONCodec) Name() string { return "json" }
