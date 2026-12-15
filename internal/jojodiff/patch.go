package jojodiff

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

const (
	opESC byte = 0xA7
	opMOD byte = 0xA6
	opINS byte = 0xA5
	opDEL byte = 0xA4
	opEQL byte = 0xA3
	opBKT byte = 0xA2

	ioBufferSize = 128 * 1024
)

type streamMode uint8

const (
	modeNone streamMode = iota
	modeMOD
	modeINS
	modeDEL
	modeEQL
	modeBKT
)

// Apply reconstructs target bytes into dst from patch against random-access src.
func Apply(src io.ReadSeeker, patch io.Reader, dst io.Writer) error {
	if src == nil || patch == nil || dst == nil {
		return errors.New("jojodiff: source, patch, and destination streams must be non-nil")
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("jojodiff: seek source start: %w", err)
	}

	br := bufio.NewReaderSize(patch, ioBufferSize)
	bw := bufio.NewWriterSize(dst, ioBufferSize)

	mode := modeNone
	var modSkip int64

	emit := func(b byte) error {
		switch mode {
		case modeMOD:
			if err := bw.WriteByte(b); err != nil {
				return fmt.Errorf("jojodiff: write modified byte: %w", err)
			}
			modSkip++
		case modeINS:
			if err := bw.WriteByte(b); err != nil {
				return fmt.Errorf("jojodiff: write inserted byte: %w", err)
			}
		}
		return nil
	}

	for {
		b, err := br.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("jojodiff: read patch stream: %w", err)
		}

		if b != opESC {
			if err := emit(b); err != nil {
				return err
			}
			continue
		}

		op, err := br.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("jojodiff: read escape opcode: %w", err)
		}

		switch op {
		case opMOD:
			mode = modeMOD

		case opINS:
			mode = modeINS

		case opDEL:
			n, err := readLength(br)
			if err != nil {
				return err
			}
			if modSkip > math.MaxInt64-n {
				return fmt.Errorf("jojodiff: DEL seek offset overflows int64 (%d + %d)", modSkip, n)
			}
			if err := seekRelative(src, modSkip+n); err != nil {
				return err
			}
			modSkip = 0
			mode = modeDEL

		case opEQL:
			n, err := readLength(br)
			if err != nil {
				return err
			}
			if modSkip > 0 {
				if err := seekRelative(src, modSkip); err != nil {
					return err
				}
				modSkip = 0
			}
			if n > 0 {
				copied, err := io.CopyN(bw, src, n)
				if err != nil {
					if errors.Is(err, io.EOF) {
						return fmt.Errorf("jojodiff: source truncated during EQL (%d of %d bytes): %w", copied, n, io.ErrUnexpectedEOF)
					}
					return fmt.Errorf("jojodiff: copy EQL bytes: %w", err)
				}
			}
			mode = modeEQL

		case opBKT:
			n, err := readLength(br)
			if err != nil {
				return err
			}
			if err := seekRelative(src, modSkip-n); err != nil {
				return err
			}
			modSkip = 0
			mode = modeBKT

		case opESC:
			if err := emit(opESC); err != nil {
				return err
			}

		default:
			if err := emit(opESC); err != nil {
				return err
			}
			if err := emit(op); err != nil {
				return err
			}
		}
	}

	if err := bw.Flush(); err != nil {
		return fmt.Errorf("jojodiff: flush destination stream: %w", err)
	}
	return nil
}

func seekRelative(src io.ReadSeeker, delta int64) error {
	if delta == 0 {
		return nil
	}
	pos, err := src.Seek(delta, io.SeekCurrent)
	if err != nil {
		return fmt.Errorf("jojodiff: seek source by %d: %w", delta, err)
	}
	if pos < 0 {
		return fmt.Errorf("jojodiff: seek produced negative source offset %d", pos)
	}
	return nil
}

func readLength(r *bufio.Reader) (int64, error) {
	prefix, err := r.ReadByte()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return 0, fmt.Errorf("jojodiff: truncated length prefix: %w", io.ErrUnexpectedEOF)
		}
		return 0, fmt.Errorf("jojodiff: read length prefix: %w", err)
	}

	switch {
	case prefix < 252:
		return int64(prefix) + 1, nil

	case prefix == 252:
		x, err := r.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return 0, fmt.Errorf("jojodiff: truncated 1-byte length: %w", io.ErrUnexpectedEOF)
			}
			return 0, fmt.Errorf("jojodiff: read 1-byte length: %w", err)
		}
		return 253 + int64(x), nil

	case prefix == 253:
		var buf [2]byte
		if err := readFullExact(r, buf[:], "2-byte"); err != nil {
			return 0, err
		}
		return int64(binary.BigEndian.Uint16(buf[:])), nil

	case prefix == 254:
		var buf [4]byte
		if err := readFullExact(r, buf[:], "4-byte"); err != nil {
			return 0, err
		}
		return int64(binary.BigEndian.Uint32(buf[:])), nil

	default:
		var buf [8]byte
		if err := readFullExact(r, buf[:], "8-byte"); err != nil {
			return 0, err
		}
		v := binary.BigEndian.Uint64(buf[:])
		if v > math.MaxInt64 {
			return 0, fmt.Errorf("jojodiff: 8-byte length %d overflows int64", v)
		}
		return int64(v), nil
	}
}

func readFullExact(r io.Reader, buf []byte, label string) error {
	if _, err := io.ReadFull(r, buf); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("jojodiff: truncated %s length: %w", label, io.ErrUnexpectedEOF)
		}
		return fmt.Errorf("jojodiff: read %s length: %w", label, err)
	}
	return nil
}
