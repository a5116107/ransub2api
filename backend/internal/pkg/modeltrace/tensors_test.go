package modeltrace

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"testing"
)

func TestV6TensorFloatWidthsAndNonfinite(t *testing.T) {
	for _, width := range []int{4, 8} {
		for _, value := range []float64{0, -1.25, 1e-6, math.Inf(1), math.NaN()} {
			b := make([]byte, width)
			if width == 4 {
				binary.LittleEndian.PutUint32(b, math.Float32bits(float32(value)))
			} else {
				binary.LittleEndian.PutUint64(b, math.Float64bits(value))
			}
			got, err := decodeTensorFloats(base64.StdEncoding.EncodeToString(b), width)
			if !finiteNumber(value) {
				if err == nil {
					t.Fatal("nonfinite tensor accepted")
				}
				continue
			}
			if width == 4 {
				value = float64(float32(value))
			}
			if err != nil || len(got) != 1 || got[0] != value {
				t.Fatalf("float%d mismatch %v/%v", width*8, got, err)
			}
		}
	}
	for _, s := range []string{"?", "AQ==", "AB=="} {
		if _, err := decodeTensorFloats(s, 8); err == nil {
			t.Fatal("malformed tensor accepted")
		}
	}
}

func TestV6QuantizedRowsAndCorruption(t *testing.T) {
	for _, bits := range []int{8, 16} {
		scales := make([]byte, 8)
		binary.LittleEndian.PutUint32(scales, math.Float32bits(0.25))
		binary.LittleEndian.PutUint32(scales[4:], math.Float32bits(2))
		data := []byte{0x80, 0x7f, 0, 3}
		want := [][]float64{{-32, 31.75}, {0, 6}}
		if bits == 16 {
			data = []byte{0, 0x80, 0xff, 0x7f, 0, 0, 3, 0}
			want[0] = []float64{-8192, 8191.75}
		}
		raw := map[string]any{"shape": []any{float64(2), float64(2)}, "bits": float64(bits), "scales": base64.StdEncoding.EncodeToString(scales), "data": base64.StdEncoding.EncodeToString(data)}
		n, err := decodeV6Quantized(raw)
		if err != nil {
			t.Fatal(err)
		}
		for r := range want {
			for c := range want[r] {
				if n.matrix[r][c] != want[r][c] {
					t.Fatal("quantized row mismatch")
				}
			}
		}
		for _, change := range []func(){func() { raw["shape"] = []any{1.5, 2.0} }, func() { raw["shape"] = []any{2.0, 2.0}; raw["bits"] = 7.0 }, func() { raw["bits"] = float64(bits); raw["data"] = "" }, func() { raw["data"] = base64.StdEncoding.EncodeToString(data); raw["scales"] = "" }} {
			change()
			if _, err := decodeV6Quantized(raw); err == nil {
				t.Fatal("corrupt matrix accepted")
			}
		}
	}
}

func TestV6PortableDecoderRejectsInvalidFields(t *testing.T) {
	for _, input := range []string{`null`, `{"hazard":false}`, `{"hazard":{"f32":1}}`, `{"hazard":{"f32":"","extra":0}}`, `{"wi":"AQ=="}`} {
		if _, err := parseV6Portable(json.RawMessage(input)); err == nil {
			t.Fatalf("invalid portable accepted: %s", input)
		}
	}
}
