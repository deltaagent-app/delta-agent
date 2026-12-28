package webauthn

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// A minimal CBOR decoder (RFC 8949) for what WebAuthn hands a relying party:
// the attestation object and the COSE public key inside it. Authenticators
// encode them in CTAP2's canonical form, so indefinite lengths are refused.
// Integers decode to int64, byte strings to []byte, text to string, arrays to
// []any and maps to map[any]any; a tag is dropped and its content kept.

// errCBOR reports malformed or unsupported CBOR.
var errCBOR = errors.New("webauthn: malformed CBOR")

const (
	maxCBORDepth = 16
	maxCBORItems = 4096
)

type cborDecoder struct {
	b     []byte
	off   int
	items int
}

// decodeCBOR decodes the first item of b and returns it with how many bytes
// it took, so what follows it (authenticator data's extensions) can be read.
func decodeCBOR(b []byte) (any, int, error) {
	d := &cborDecoder{b: b}
	v, err := d.item(0)
	if err != nil {
		return nil, 0, err
	}
	return v, d.off, nil
}

func (d *cborDecoder) fail(format string, args ...any) error {
	return fmt.Errorf("%w: %s at byte %d", errCBOR, fmt.Sprintf(format, args...), d.off)
}

func (d *cborDecoder) byte() (byte, error) {
	if d.off >= len(d.b) {
		return 0, d.fail("unexpected end")
	}
	c := d.b[d.off]
	d.off++
	return c, nil
}

func (d *cborDecoder) take(n uint64) ([]byte, error) {
	if n > uint64(len(d.b)-d.off) {
		return nil, d.fail("length %d past the end", n)
	}
	out := d.b[d.off : d.off+int(n)]
	d.off += int(n)
	return out, nil
}

// argument reads the head's argument for additional information ai.
func (d *cborDecoder) argument(ai byte) (uint64, error) {
	switch {
	case ai < 24:
		return uint64(ai), nil
	case ai == 24:
		c, err := d.byte()
		return uint64(c), err
	case ai == 25:
		b, err := d.take(2)
		if err != nil {
			return 0, err
		}
		return uint64(binary.BigEndian.Uint16(b)), nil
	case ai == 26:
		b, err := d.take(4)
		if err != nil {
			return 0, err
		}
		return uint64(binary.BigEndian.Uint32(b)), nil
	case ai == 27:
		b, err := d.take(8)
		if err != nil {
			return 0, err
		}
		return binary.BigEndian.Uint64(b), nil
	}
	return 0, d.fail("indefinite or reserved length")
}

func (d *cborDecoder) item(depth int) (any, error) {
	if depth > maxCBORDepth {
		return nil, d.fail("nested too deep")
	}
	d.items++
	if d.items > maxCBORItems {
		return nil, d.fail("too many items")
	}
	head, err := d.byte()
	if err != nil {
		return nil, err
	}
	major, ai := head>>5, head&0x1f
	if major == 7 {
		return d.simple(ai)
	}
	arg, err := d.argument(ai)
	if err != nil {
		return nil, err
	}
	switch major {
	case 0:
		if arg > math.MaxInt64 {
			return nil, d.fail("integer out of range")
		}
		return int64(arg), nil
	case 1:
		if arg > math.MaxInt64 {
			return nil, d.fail("integer out of range")
		}
		return -1 - int64(arg), nil
	case 2:
		b, err := d.take(arg)
		if err != nil {
			return nil, err
		}
		return append([]byte(nil), b...), nil
	case 3:
		b, err := d.take(arg)
		if err != nil {
			return nil, err
		}
		return string(b), nil
	case 4:
		if arg > uint64(len(d.b)-d.off) {
			return nil, d.fail("array longer than the input")
		}
		out := make([]any, 0, arg)
		for range arg {
			v, err := d.item(depth + 1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case 5:
		if arg > uint64(len(d.b)-d.off) {
			return nil, d.fail("map longer than the input")
		}
		out := make(map[any]any, arg)
		for range arg {
			k, err := d.item(depth + 1)
			if err != nil {
				return nil, err
			}
			switch k.(type) {
			case int64, string:
			default:
				return nil, d.fail("map key of type %T", k)
			}
			if _, dup := out[k]; dup {
				return nil, d.fail("duplicate map key %v", k)
			}
			v, err := d.item(depth + 1)
			if err != nil {
				return nil, err
			}
			out[k] = v
		}
		return out, nil
	case 6:
		return d.item(depth + 1)
	}
	return nil, d.fail("major type %d", major)
}

func (d *cborDecoder) simple(ai byte) (any, error) {
	switch ai {
	case 20:
		return false, nil
	case 21:
		return true, nil
	case 22, 23:
		return nil, nil
	case 25:
		b, err := d.take(2)
		if err != nil {
			return nil, err
		}
		return float64(halfFloat(binary.BigEndian.Uint16(b))), nil
	case 26:
		b, err := d.take(4)
		if err != nil {
			return nil, err
		}
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b))), nil
	case 27:
		b, err := d.take(8)
		if err != nil {
			return nil, err
		}
		return math.Float64frombits(binary.BigEndian.Uint64(b)), nil
	}
	return nil, d.fail("simple value %d", ai)
}

// halfFloat widens an IEEE 754 half-precision value.
func halfFloat(h uint16) float32 {
	sign := uint32(h>>15) << 31
	exp := uint32(h>>10) & 0x1f
	frac := uint32(h) & 0x3ff
	switch {
	case exp == 0:
		v := float32(frac) / 1024 / 16384
		if sign != 0 {
			v = -v
		}
		return v
	case exp == 0x1f:
		return math.Float32frombits(sign | 0x7f800000 | frac<<13)
	}
	return math.Float32frombits(sign | (exp+112)<<23 | frac<<13)
}
