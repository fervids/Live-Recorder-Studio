package discordrpc

import (
	"encoding/binary"
	"errors"
	"io"
)

// Discord IPC opcodes, mirroring discord_rpc.py (_OP_*).
const (
	OpHandshake uint32 = 0
	OpFrame     uint32 = 1
	OpClose     uint32 = 2
	OpPing      uint32 = 3
	OpPong      uint32 = 4
)

// MaxFrame mirrors _MAX_FRAME: a sanity bound on one IPC payload.
const MaxFrame = 1 << 20

// ErrFrameTooLarge is returned by DecodeFrame when a header announces a
// payload larger than MaxFrame (Python closes the transport in this case).
var ErrFrameTooLarge = errors.New("discordrpc: frame length exceeds maximum")

// EncodeFrame mirrors _frame_bytes: an 8-byte little-endian
// (opcode, length) header followed by the payload.
func EncodeFrame(opcode uint32, payload []byte) []byte {
	buf := make([]byte, 8+len(payload))
	binary.LittleEndian.PutUint32(buf[0:4], opcode)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(len(payload)))
	copy(buf[8:], payload)
	return buf
}

// DecodeFrame reads exactly one framed message from r.
func DecodeFrame(r io.Reader) (opcode uint32, payload []byte, err error) {
	var header [8]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	opcode = binary.LittleEndian.Uint32(header[0:4])
	length := binary.LittleEndian.Uint32(header[4:8])
	if length > MaxFrame {
		return opcode, nil, ErrFrameTooLarge
	}
	payload = make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return opcode, nil, err
	}
	return opcode, payload, nil
}

// writeFrame encodes and writes one frame to w.
func writeFrame(w io.Writer, opcode uint32, payload []byte) error {
	_, err := w.Write(EncodeFrame(opcode, payload))
	return err
}
