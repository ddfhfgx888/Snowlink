// Package frame defines the snowlink mux wire format.
//
//	[type 1B][stream id 4B big endian][length 2B big endian][payload]
package frame

import (
	"encoding/binary"
	"errors"
	"io"
)

const HeaderLen = 7
const MaxPayload = 16384

type Type uint8

const (
	Data     Type = 0
	SYN      Type = 1 // payload: kind(1) + address
	FIN      Type = 2 // half close
	RST      Type = 3 // payload: code(1) + message
	Window   Type = 4 // payload: increment uint32; stream id 0 = session window
	Ping     Type = 5 // payload: 8 bytes opaque
	Pong     Type = 6 // echoes ping payload
	Pad      Type = 7 // ignored
	Settings Type = 8 // reserved: TLV options
	SYNACK   Type = 9 // target connected
	maxType       = 9
)

// Stream kinds carried in SYN.
const (
	KindTCP   = 1
	KindUDP   = 2
	KindSpeed = 3 // authenticated speed-test source: payload uint32 byte count
)

// RST codes.
const (
	CodeCancel      = 0
	CodeResolve     = 1
	CodeRefused     = 2
	CodeTimeout     = 3
	CodeUnreachable = 4
	CodeForbidden   = 5
	CodeInternal    = 6
	CodeDuplicate   = 7 // hedged SYN whose id the server already serves
)

type Header struct {
	Type   Type
	Stream uint32
	Length uint16
}

var ErrBadFrame = errors.New("frame: malformed")

func PutHeader(b []byte, t Type, sid uint32, n int) {
	b[0] = byte(t)
	binary.BigEndian.PutUint32(b[1:5], sid)
	binary.BigEndian.PutUint16(b[5:7], uint16(n))
}

func ParseHeader(b []byte) (Header, error) {
	h := Header{Type: Type(b[0]), Stream: binary.BigEndian.Uint32(b[1:5]), Length: binary.BigEndian.Uint16(b[5:7])}
	if h.Type > maxType {
		return h, ErrBadFrame
	}
	if h.Type == Data && h.Length > MaxPayload {
		return h, ErrBadFrame
	}
	return h, nil
}

func ReadHeader(r io.Reader, scratch []byte) (Header, error) {
	if _, err := io.ReadFull(r, scratch[:HeaderLen]); err != nil {
		return Header{}, err
	}
	return ParseHeader(scratch[:HeaderLen])
}
