package otlp

import (
	"encoding/binary"
	"errors"
	"math"
)

// message builds a protobuf message. OTLP needs so few types that the official
// library, which would add 1.7 MB to the agent, isn't worth it. The field
// numbers are from github.com/open-telemetry/opentelemetry-proto.
type message []byte

const (
	varint = iota
	fixed64
	length
)

func (m *message) tag(field, wire int) {
	*m = binary.AppendUvarint(*m, uint64(field<<3|wire))
}

func (m *message) uint(field int, v uint64) {
	m.tag(field, varint)
	*m = binary.AppendUvarint(*m, v)
}

func (m *message) fixed(field int, v uint64) {
	m.tag(field, fixed64)
	*m = binary.LittleEndian.AppendUint64(*m, v)
}

func (m *message) double(field int, v float64) { m.fixed(field, math.Float64bits(v)) }

func (m *message) bytes(field int, b []byte) {
	m.tag(field, length)
	*m = binary.AppendUvarint(*m, uint64(len(b)))
	*m = append(*m, b...)
}

func (m *message) sub(field int, build func(*message)) {
	var s message
	build(&s)
	m.bytes(field, s)
}

var errWire = errors.New("invalid protobuf")

// fields calls f for each field of a message: with v for numbers, with b for the rest.
func fields(m []byte, f func(field int, v uint64, b []byte)) error {
	next := func() (uint64, bool) {
		v, n := binary.Uvarint(m)
		if n <= 0 {
			return 0, false
		}
		m = m[n:]
		return v, true
	}
	for len(m) > 0 {
		tag, ok := next()
		if !ok {
			return errWire
		}
		var v uint64
		var b []byte
		switch tag & 7 {
		case varint:
			if v, ok = next(); !ok {
				return errWire
			}
		case fixed64:
			if len(m) < 8 {
				return errWire
			}
			v, m = binary.LittleEndian.Uint64(m), m[8:]
		case length:
			n, ok := next()
			if !ok || n > uint64(len(m)) {
				return errWire
			}
			b, m = m[:n], m[n:]
		default:
			return errWire
		}
		f(int(tag>>3), v, b)
	}
	return nil
}
