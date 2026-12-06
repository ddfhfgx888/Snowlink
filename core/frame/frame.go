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
	if len(b) < HeaderLen {
		return Header{}, ErrBadFrame
	}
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

// Settings TLV IDs carried in Settings frames: repeated [ID 2B BE][Len 2B BE][Value].
// Unknown IDs are skipped for forward compatibility; an empty Settings frame is valid.
const (
	SettingVersion    uint16 = 1 // 2B BE uint16 protocol capability version
	SettingMaxStreams uint16 = 2 // 4B BE uint32 advertised max concurrent streams
	SettingKeepalive  uint16 = 3 // 4B BE uint32 suggested keepalive interval (ms)
	SettingPadScheme  uint16 = 4 // repeated [min 2B BE][max 2B BE] handshake padding targets
)

// Setting is one TLV entry inside a Settings frame.
type Setting struct {
	ID    uint16
	Value []byte
}

// AppendSetting appends one TLV setting to dst.
func AppendSetting(dst []byte, id uint16, val []byte) []byte {
	dst = binary.BigEndian.AppendUint16(dst, id)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(val)))
	return append(dst, val...)
}

// ParseSettings decodes TLV settings from a Settings frame payload.
func ParseSettings(p []byte) ([]Setting, error) {
	var out []Setting
	for len(p) > 0 {
		if len(p) < 4 {
			return nil, ErrBadFrame
		}
		id := binary.BigEndian.Uint16(p[0:2])
		n := int(binary.BigEndian.Uint16(p[2:4]))
		if len(p) < 4+n {
			return nil, ErrBadFrame
		}
		v := make([]byte, n)
		copy(v, p[4:4+n])
		out = append(out, Setting{ID: id, Value: v})
		p = p[4+n:]
	}
	return out, nil
}
