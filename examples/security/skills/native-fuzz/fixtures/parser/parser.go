// Package parser implements a minimal binary frame decoder used ONLY
// as a native-fuzz regression fixture. It is intentionally vulnerable.
package parser

import (
	"encoding/binary"
	"errors"
)

var (
	ErrTooShort     = errors.New("packet too short")
	ErrInvalidMagic = errors.New("invalid magic bytes")
)

const Magic = 0x504B5431 // "PKT1"

type Packet struct {
	Type    uint8
	Payload []byte
}

// Decode parses a raw byte slice into a Packet.
//
// Wire format:
// [0..3]: Magic (0x504B5431)
// [4]:    Type
// [5..6]: Payload Length (uint16 big-endian)
// [7..]:  Payload bytes
//
// Invariant that MUST hold:
// Decode MUST never panic on arbitrary input byte slices.
func Decode(data []byte) (*Packet, error) {
	if len(data) < 7 {
		return nil, ErrTooShort
	}

	magic := binary.BigEndian.Uint32(data[0:4])
	if magic != Magic {
		return nil, ErrInvalidMagic
	}

	pktType := data[4]
	length := binary.BigEndian.Uint16(data[5:7])

	// INTENTIONAL BUG: The decoder trusts `length` and slices `data[7 : 7+length]`
	// without checking if len(data) >= 7 + int(length).
	// A fuzzer providing a payload where length > len(data)-7 immediately triggers
	// a slice bounds out of range panic (SIGSEGV/runtime crash).
	payload := data[7 : 7+length]

	return &Packet{
		Type:    pktType,
		Payload: payload,
	}, nil
}
