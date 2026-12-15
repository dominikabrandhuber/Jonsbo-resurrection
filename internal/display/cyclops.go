package display

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"io"
)

// Cyclops uses a class SET_REPORT control request and an OUT-only pixel stream.
// The protocol is from the official RJK CYCLOPS 1.3.6 application; see docs.
type controlTransport interface{ Control([]byte) (int, error) }

func (s *session) cyclops(im image.Image, configure bool) error {
	t, ok := s.transport.(controlTransport)
	if !ok {
		return fmt.Errorf("Cyclops requires USB control transfers")
	}
	frame := make([]byte, 115712) // 115200 RGB565 bytes + 512 padding, 113 x 1024.
	bounds := im.Bounds()
	for y := 0; y < 240; y++ {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		for x := 0; x < 240; x++ {
			r, g, b, _ := im.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
			pixel := uint16((r>>11)<<11 | (g>>10)<<5 | b>>11)
			binary.LittleEndian.PutUint16(frame[(y*240+x)*2:], pixel)
		}
	}
	// The controller can persist 0x81/0x04 even when the values are unchanged.
	// Apply zero hardware rotation and brightness 4/8 once per open connection.
	commands := [][]byte{{0x81, 4, 0, 4, 0, 0, 0, 0x76}, {0x81, 1, 0, 0, 0, 0, 0, 0x7d}}
	if !configure {
		commands = commands[1:]
	}
	for _, command := range commands {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		var n int
		var err error
		if cancellable, ok := t.(interface {
			ControlContext(context.Context, []byte) (int, error)
		}); ok {
			n, err = cancellable.ControlContext(s.ctx, command)
		} else {
			n, err = t.Control(command)
		}
		s.result.BytesWritten += n
		if err != nil {
			return fmt.Errorf("Cyclops display control: %w", err)
		}
		if n != len(command) {
			return io.ErrShortWrite
		}
	}
	for offset := 0; offset < len(frame); offset += 1024 {
		if err := s.write(frame[offset : offset+1024]); err != nil {
			return fmt.Errorf("Cyclops frame at byte %d: %w", offset, err)
		}
	}
	// Vendor sends no IN request and defines no frame acknowledgement.
	return nil
}
