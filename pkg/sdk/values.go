package sdk

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

// Value converts a Go value into the SDK value domain (see the package
// documentation): numbers become json.Number, structs and other types go
// through their JSON encoding.
func Value(v any) (any, error) {
	switch t := v.(type) {
	case nil, bool, string, json.Number:
		return t, nil
	case int:
		return json.Number(strconv.Itoa(t)), nil
	case int64:
		return json.Number(strconv.FormatInt(t, 10)), nil
	case float64:
		if math.IsInf(t, 0) || math.IsNaN(t) {
			return nil, fmt.Errorf("sdk: %v has no JSON form", t)
		}
		b, _ := json.Marshal(t)
		return json.Number(b), nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			c, err := Value(x)
			if err != nil {
				return nil, err
			}
			out[k] = c
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			c, err := Value(x)
			if err != nil {
				return nil, err
			}
			out[i] = c
		}
		return out, nil
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("sdk: %T has no JSON form: %w", v, err)
		}
		var out any
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&out); err != nil {
			return nil, err
		}
		return out, nil
	}
}

// Int64 returns v as an int64 if it is an integral number that fits.
func Int64(v any) (int64, bool) {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i, true
		}
		f, err := t.Float64()
		if err == nil && f == math.Trunc(f) && math.Abs(f) < 1<<63 {
			return int64(f), true
		}
	case int:
		return int64(t), true
	case int64:
		return t, true
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1<<63 {
			return int64(t), true
		}
	}
	return 0, false
}

// Float64 returns v as a float64 if it is a number.
func Float64(v any) (float64, bool) {
	switch t := v.(type) {
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case float64:
		return t, true
	}
	return 0, false
}
