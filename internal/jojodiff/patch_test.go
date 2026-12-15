package jojodiff

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"testing"
)

func encodeLen(n int64) []byte {
	switch {
	case n >= 1 && n <= 252:
		return []byte{byte(n - 1)}
	case n >= 253 && n <= 508:
		return []byte{252, byte(n - 253)}
	case n >= 0 && n <= math.MaxUint16:
		var b [3]byte
		b[0] = 253
		binary.BigEndian.PutUint16(b[1:], uint16(n))
		return b[:]
	case n >= 0 && n <= math.MaxUint32:
		var b [5]byte
		b[0] = 254
		binary.BigEndian.PutUint32(b[1:], uint32(n))
		return b[:]
	default:
		var b [9]byte
		b[0] = 255
		binary.BigEndian.PutUint64(b[1:], uint64(n))
		return b[:]
	}
}

func appendOp(dst []byte, op byte, n int64) []byte {
	dst = append(dst, opESC, op)
	return append(dst, encodeLen(n)...)
}

func TestApplyBasicOperations(t *testing.T) {
	src := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")

	var patch []byte
	// Copy "0123" (src pos -> 4).
	patch = appendOp(patch, opEQL, 4)
	// Insert "+++" without advancing source (src pos remains 4).
	patch = append(patch, opESC, opINS)
	patch = append(patch, []byte("+++")...)
	// Modify 3 bytes "456" -> "abc" (modSkip = 3).
	patch = append(patch, opESC, opMOD)
	patch = append(patch, []byte("abc")...)
	// EQL applies deferred modSkip=3 (pos 4->7) then copies "789" (pos 7->10).
	patch = appendOp(patch, opEQL, 3)
	// Delete 6 bytes "ABCDEF" (pos 10->16).
	patch = appendOp(patch, opDEL, 6)
	// Copy "GHI" (pos 16->19).
	patch = appendOp(patch, opEQL, 3)
	// Backtrack 9 bytes (pos 19->10) and copy "ABCD" (pos 10->14).
	patch = appendOp(patch, opBKT, 9)
	patch = appendOp(patch, opEQL, 4)
	// Trailing ESC at EOF must flush and succeed.
	patch = append(patch, opESC)

	r := bytes.NewReader(src)
	// Seek away from zero to verify Apply resets source position.
	if _, err := r.Seek(12, io.SeekStart); err != nil {
		t.Fatalf("pre-seek failed: %v", err)
	}

	var out bytes.Buffer
	if err := Apply(r, bytes.NewReader(patch), &out); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	want := "0123+++abc789GHIABCD"
	if got := out.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestApplyModDeferredSeekVariants(t *testing.T) {
	t.Run("MOD followed by DEL", func(t *testing.T) {
		src := []byte("ABCDEFGHIJ")
		var patch []byte
		patch = append(patch, opESC, opMOD)
		patch = append(patch, []byte("xy")...) // modSkip=2 (skips AB)
		patch = appendOp(patch, opDEL, 3)      // skips CDE -> pos 5
		patch = appendOp(patch, opEQL, 5)      // copies FGHIJ

		var out bytes.Buffer
		if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		if got, want := out.String(), "xyFGHIJ"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("MOD followed by BKT", func(t *testing.T) {
		src := []byte("ABCDEFGHIJ")
		var patch []byte
		patch = appendOp(patch, opEQL, 2)       // copies AB -> pos 2
		patch = append(patch, opESC, opMOD)     // logical pos advances with modSkip
		patch = append(patch, []byte("xyz")...) // modSkip=3 (logical pos 5, physical pos 2)
		patch = appendOp(patch, opBKT, 4)       // delta = 3-4 = -1 -> physical pos 1
		patch = appendOp(patch, opEQL, 3)       // copies BCD

		var out bytes.Buffer
		if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		if got, want := out.String(), "ABxyzBCD"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("MOD followed by BKT equal to modSkip", func(t *testing.T) {
		src := []byte("ABCDEF")
		var patch []byte
		patch = append(patch, opESC, opMOD)
		patch = append(patch, []byte("123")...) // modSkip=3
		patch = appendOp(patch, opBKT, 3)       // delta=0 -> back to offset 0
		patch = appendOp(patch, opEQL, 3)       // copies ABC

		var out bytes.Buffer
		if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		if got, want := out.String(), "123ABC"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("MOD followed by INS preserves modSkip until EQL", func(t *testing.T) {
		src := []byte("ABCDEF")
		var patch []byte
		patch = append(patch, opESC, opMOD)
		patch = append(patch, []byte("12")...) // modSkip=2 (replaces AB)
		patch = append(patch, opESC, opINS)
		patch = append(patch, []byte("!!")...) // does not modify modSkip
		patch = appendOp(patch, opEQL, 4)      // skips AB, copies CDEF

		var out bytes.Buffer
		if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		if got, want := out.String(), "12!!CDEF"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestApplyEscapeSequences(t *testing.T) {
	src := []byte("0123456789")

	t.Run("INS mode escapes", func(t *testing.T) {
		patch := []byte{
			opESC, opINS,
			opESC, opESC, // single 0xA7
			opESC, 0x00, // literal 0xA7, 0x00
			opESC, 0xA1, // literal 0xA7, 0xA1 (just below opBKT)
			opESC, 0xA8, // literal 0xA7, 0xA8 (just above opESC)
			opESC, opESC, opEQL, // literal 0xA7 followed by literal 0xA3
		}
		patch = appendOp(patch, opEQL, 2) // verifies INS did not touch modSkip -> copies "01"

		var out bytes.Buffer
		if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		want := []byte{opESC, opESC, 0x00, opESC, 0xA1, opESC, 0xA8, opESC, opEQL, '0', '1'}
		if !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("got %x, want %x", out.Bytes(), want)
		}
	})

	t.Run("MOD mode escapes update modSkip accurately", func(t *testing.T) {
		patch := []byte{
			opESC, opMOD,
			opESC, opESC, // emits 1 byte (0xA7) -> modSkip = 1
			opESC, 0x42, // emits 2 bytes (0xA7, 0x42) -> modSkip = 3
			'Z', // emits 1 byte ('Z') -> modSkip = 4
		}
		patch = appendOp(patch, opEQL, 3) // skips "0123", copies "456"

		var out bytes.Buffer
		if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		want := []byte{opESC, opESC, 0x42, 'Z', '4', '5', '6'}
		if !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("got %x, want %x", out.Bytes(), want)
		}
	})

	t.Run("non-data mode ignores stray bytes and escapes", func(t *testing.T) {
		patch := []byte{
			'X', 'Y', // ignored in modeNone
			opESC, opESC, // ignored in modeNone
			opESC, 0x11, // ignored in modeNone
		}
		patch = appendOp(patch, opEQL, 3) // copies "012", enters modeEQL
		patch = append(patch, 'Q', opESC, opESC, opESC, 0x22)
		patch = appendOp(patch, opEQL, 2) // copies "34"

		var out bytes.Buffer
		if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err != nil {
			t.Fatalf("Apply failed: %v", err)
		}
		if got, want := out.String(), "01234"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestReadLengthAllEncodings(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
		want int64
	}{
		{name: "min_direct", raw: []byte{0}, want: 1},
		{name: "max_direct", raw: []byte{251}, want: 252},
		{name: "min_252", raw: []byte{252, 0}, want: 253},
		{name: "max_252", raw: []byte{252, 255}, want: 508},
		{name: "uint16_zero", raw: []byte{253, 0x00, 0x00}, want: 0},
		{name: "uint16_509", raw: []byte{253, 0x01, 0xFD}, want: 509},
		{name: "uint16_max", raw: []byte{253, 0xFF, 0xFF}, want: 65535},
		{name: "uint32_val", raw: []byte{254, 0x00, 0x01, 0x02, 0x03}, want: 0x00010203},
		{name: "uint32_max", raw: []byte{254, 0xFF, 0xFF, 0xFF, 0xFF}, want: math.MaxUint32},
		{name: "uint64_val", raw: []byte{255, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x05}, want: (1 << 32) + 5},
		{name: "uint64_max_int64", raw: []byte{255, 0x7F, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}, want: math.MaxInt64},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readLength(bufio.NewReader(bytes.NewReader(tc.raw)))
			if err != nil {
				t.Fatalf("readLength(%x) failed: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("readLength(%x) = %d, want %d", tc.raw, got, tc.want)
			}
		})
	}
}

func TestApplyAllFiveVarintEncodingsEndToEnd(t *testing.T) {
	// Build a source buffer large enough to exercise all five varint formats via EQL.
	src := make([]byte, 1000)
	for i := range src {
		src[i] = byte((i*31 + 7) & 0xFF)
	}

	var patch []byte
	// 1) <252: 10 bytes (offset 0..10)
	patch = append(patch, opESC, opEQL, 9)
	// 2) ==252: 300 bytes (offset 10..310)
	patch = append(patch, opESC, opEQL, 252, byte(300-253))
	// 3) ==253 (uint16): 510 bytes (offset 310..820)
	patch = append(patch, opESC, opEQL, 253, 0x01, 0xFE)
	// 4) ==254 (uint32): 100 bytes (offset 820..920)
	patch = append(patch, opESC, opEQL, 254, 0x00, 0x00, 0x00, 100)
	// 5) ==255 (uint64): 80 bytes (offset 920..1000)
	patch = append(patch, opESC, opEQL, 255, 0, 0, 0, 0, 0, 0, 0, 80)

	var out bytes.Buffer
	if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if !bytes.Equal(out.Bytes(), src) {
		t.Fatalf("reconstructed %d bytes, mismatch against source", out.Len())
	}
}

func TestApplyLargeEQLAcrossMultipleBuffers(t *testing.T) {
	const totalSize = 300*1024 + 137 // > 128 KiB buffer size
	src := make([]byte, totalSize)
	for i := range src {
		src[i] = byte((i*131 + i/257) & 0xFF)
	}

	const firstChunk = 150 * 1024
	const modLen = 16
	const delLen = 32
	tailLen := int64(totalSize - firstChunk - modLen - delLen)

	modBytes := []byte("MODIFIED_16BYTES")

	var patch []byte
	patch = appendOp(patch, opEQL, firstChunk)
	patch = append(patch, opESC, opMOD)
	patch = append(patch, modBytes...)
	patch = appendOp(patch, opDEL, delLen)
	patch = appendOp(patch, opEQL, tailLen)

	var out bytes.Buffer
	if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	var want bytes.Buffer
	want.Write(src[:firstChunk])
	want.Write(modBytes)
	want.Write(src[firstChunk+modLen+delLen:])

	if !bytes.Equal(out.Bytes(), want.Bytes()) {
		t.Fatalf("output mismatch: got %d bytes, want %d bytes", out.Len(), want.Len())
	}
}

func TestApplyErrors(t *testing.T) {
	src := []byte("0123456789")

	t.Run("nil streams", func(t *testing.T) {
		var out bytes.Buffer
		if err := Apply(nil, bytes.NewReader(nil), &out); err == nil {
			t.Fatal("expected error for nil src")
		}
		if err := Apply(bytes.NewReader(src), nil, &out); err == nil {
			t.Fatal("expected error for nil patch")
		}
		if err := Apply(bytes.NewReader(src), bytes.NewReader(nil), nil); err == nil {
			t.Fatal("expected error for nil dst")
		}
	})

	truncatedCases := []struct {
		name  string
		patch []byte
	}{
		{name: "missing_prefix", patch: []byte{opESC, opEQL}},
		{name: "truncated_252", patch: []byte{opESC, opDEL, 252}},
		{name: "truncated_253_empty", patch: []byte{opESC, opEQL, 253}},
		{name: "truncated_253_one", patch: []byte{opESC, opEQL, 253, 0x01}},
		{name: "truncated_254", patch: []byte{opESC, opBKT, 254, 0x00, 0x01}},
		{name: "truncated_255", patch: []byte{opESC, opEQL, 255, 0, 0, 0, 1, 2}},
	}
	for _, tc := range truncatedCases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := Apply(bytes.NewReader(src), bytes.NewReader(tc.patch), &out)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("expected io.ErrUnexpectedEOF, got: %v", err)
			}
		})
	}

	t.Run("uint64_overflow", func(t *testing.T) {
		patch := []byte{opESC, opEQL, 255, 0x80, 0, 0, 0, 0, 0, 0, 0}
		var out bytes.Buffer
		if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err == nil {
			t.Fatal("expected overflow error for uint64 > MaxInt64")
		}
	})

	t.Run("source_truncated_during_EQL", func(t *testing.T) {
		patch := appendOp(nil, opEQL, int64(len(src)+5))
		var out bytes.Buffer
		err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out)
		if err == nil {
			t.Fatal("expected error when source is shorter than EQL length")
		}
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF, got: %v", err)
		}
	})

	t.Run("negative_seek_on_BKT", func(t *testing.T) {
		patch := appendOp(nil, opBKT, 5)
		var out bytes.Buffer
		if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err == nil {
			t.Fatal("expected error for negative BKT seek")
		}
	})

	t.Run("negative_seek_on_MOD_then_BKT", func(t *testing.T) {
		var patch []byte
		patch = appendOp(patch, opEQL, 2)             // pos 2
		patch = append(patch, opESC, opMOD, 'x', 'y') // modSkip 2 (logical pos 4)
		patch = appendOp(patch, opBKT, 5)             // delta = 2 - 5 = -3 -> pos -1
		var out bytes.Buffer
		if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err == nil {
			t.Fatal("expected error for negative seek after MOD+BKT")
		}
	})

	t.Run("DEL_int64_overflow", func(t *testing.T) {
		var patch []byte
		patch = append(patch, opESC, opMOD, 'a') // modSkip = 1
		patch = append(patch, opESC, opDEL, 255, 0x7F, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)
		var out bytes.Buffer
		if err := Apply(bytes.NewReader(src), bytes.NewReader(patch), &out); err == nil {
			t.Fatal("expected overflow error for modSkip + n > MaxInt64")
		}
	})
}
