package modeltrace

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
)

// v6Tensor is an immutable, decoded field of the pinned portable bank. The
// public API never accepts tensors or selects a bank supplied by a caller.
type v6Tensor struct {
	fields map[string]*v6Tensor
	items  []*v6Tensor
	vector []float64
	matrix [][]float64
	number float64
	text   string
}

func finiteNumber(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }

func decodeTensorFloats(encoded string, width int) ([]float64, error) {
	if width != 4 && width != 8 {
		return nil, fmt.Errorf("unsupported floating tensor width")
	}
	b, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(b)%width != 0 {
		return nil, fmt.Errorf("invalid %d-byte tensor encoding", width)
	}
	out := make([]float64, len(b)/width)
	for i := range out {
		if width == 4 {
			out[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:])))
		} else {
			out[i] = math.Float64frombits(binary.LittleEndian.Uint64(b[i*8:]))
		}
		if !finiteNumber(out[i]) {
			return nil, fmt.Errorf("non-finite tensor element %d", i)
		}
	}
	return out, nil
}

func decodeV6Tensor(raw any, field string) (*v6Tensor, error) {
	n := &v6Tensor{}
	switch v := raw.(type) {
	case float64:
		if !finiteNumber(v) {
			return nil, fmt.Errorf("non-finite %s", field)
		}
		n.number = v
	case string:
		if field == "schema" || field == "present_sources" {
			n.text = v
			return n, nil
		}
		if field == "wi" {
			b, err := base64.StdEncoding.Strict().DecodeString(v)
			if err != nil || len(b)%4 != 0 {
				return nil, fmt.Errorf("invalid integer tensor")
			}
			n.vector = make([]float64, len(b)/4)
			for i := range n.vector {
				n.vector[i] = float64(int32(binary.LittleEndian.Uint32(b[4*i:])))
			}
		} else {
			var err error
			n.vector, err = decodeTensorFloats(v, 8)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", field, err)
			}
		}
	case []any:
		n.items = make([]*v6Tensor, len(v))
		for i, x := range v {
			var err error
			n.items[i], err = decodeV6Tensor(x, field)
			if err != nil {
				return nil, err
			}
		}
	case map[string]any:
		if f32, ok := v["f32"]; ok {
			s, ok := f32.(string)
			if !ok || len(v) != 1 {
				return nil, fmt.Errorf("invalid float32 tensor")
			}
			var err error
			n.vector, err = decodeTensorFloats(s, 4)
			return n, err
		}
		if _, ok := v["shape"]; ok {
			return decodeV6Quantized(v)
		}
		n.fields = make(map[string]*v6Tensor, len(v))
		for k, x := range v {
			var err error
			n.fields[k], err = decodeV6Tensor(x, k)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
		}
	default:
		return nil, fmt.Errorf("invalid portable field %s", field)
	}
	return n, nil
}

func decodeV6Quantized(v map[string]any) (*v6Tensor, error) {
	shape, ok := v["shape"].([]any)
	if !ok || len(shape) != 2 {
		return nil, fmt.Errorf("invalid matrix shape")
	}
	dims := [2]int{}
	for i, x := range shape {
		f, ok := x.(float64)
		if !ok || !finiteNumber(f) || f < 0 || f > 200000 || f != math.Trunc(f) {
			return nil, fmt.Errorf("invalid matrix dimension")
		}
		dims[i] = int(f)
	}
	rows, cols := dims[0], dims[1]
	if rows > 1000000/max(cols, 1) {
		return nil, fmt.Errorf("matrix exceeds pinned allocation bound")
	}
	s, ok := v["scales"].(string)
	if !ok {
		return nil, fmt.Errorf("missing row scales")
	}
	scales, err := decodeTensorFloats(s, 4)
	if err != nil || len(scales) != rows {
		return nil, fmt.Errorf("row scales mismatch")
	}
	bits := 16
	if b, exists := v["bits"]; exists {
		x, ok := b.(float64)
		if !ok || (x != 8 && x != 16) {
			return nil, fmt.Errorf("invalid quantization width")
		}
		bits = int(x)
	}
	s, ok = v["data"].(string)
	if !ok {
		return nil, fmt.Errorf("missing matrix data")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(data) != rows*cols*(bits/8) {
		return nil, fmt.Errorf("matrix payload mismatch")
	}
	out := &v6Tensor{matrix: make([][]float64, rows)}
	for r := range rows {
		if scales[r] < 0 {
			return nil, fmt.Errorf("negative quantization scale")
		}
		out.matrix[r] = make([]float64, cols)
		for c := range cols {
			p := r*cols + c
			q := float64(int8(data[p]))
			if bits == 16 {
				q = float64(int16(binary.LittleEndian.Uint16(data[2*p:])))
			}
			if scales[r] == 0 && q != 0 {
				return nil, fmt.Errorf("nonzero zero-scale row")
			}
			out.matrix[r][c] = q * scales[r]
		}
	}
	return out, nil
}

func parseV6Portable(raw json.RawMessage) (*v6Tensor, error) {
	var source any
	if err := json.Unmarshal(raw, &source); err != nil {
		return nil, err
	}
	if _, ok := source.(map[string]any); !ok {
		return nil, fmt.Errorf("portable bank must be an object")
	}
	return decodeV6Tensor(source, "portable")
}
