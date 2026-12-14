// Package wfstate is the contract between the core.setState node and the
// runner for workflow state (ADR 0032): limits, merging, comparison, and the
// interfaces the run's input and output implement.
package wfstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Limits of one workflow's state.
const (
	MaxKeys     = 100
	MaxBytes    = 64 << 10
	MaxKeyChars = 64
)

var keyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CheckKey validates a state key.
func CheckKey(k string) error {
	if len(k) > MaxKeyChars || !keyRe.MatchString(k) {
		return fmt.Errorf("state key %q must match [A-Za-z_][A-Za-z0-9_]* and have at most %d characters", k, MaxKeyChars)
	}
	return nil
}

// Check validates a whole state and returns its JSON encoding.
func Check(state map[string]any) ([]byte, error) {
	if len(state) > MaxKeys {
		return nil, fmt.Errorf("state has %d keys, at most %d are allowed", len(state), MaxKeys)
	}
	for _, k := range slices.Sorted(maps.Keys(state)) {
		if err := CheckKey(k); err != nil {
			return nil, err
		}
	}
	if state == nil {
		state = map[string]any{}
	}
	b, err := json.Marshal(state)
	if err != nil {
		return nil, fmt.Errorf("encode state: %w", err)
	}
	if len(b) > MaxBytes {
		return nil, fmt.Errorf("state is %d bytes, at most %d are allowed", len(b), MaxBytes)
	}
	return b, nil
}

// Apply merges staged writes into state: null removes a key.
func Apply(state, writes map[string]any) {
	for k, v := range writes {
		if v == nil {
			delete(state, k)
		} else {
			state[k] = v
		}
	}
}

// Reader is implemented by a run's input: the state snapshot taken when
// the execution started (numbers as json.Number).
type Reader interface {
	WorkflowState() map[string]any
}

// Writer is implemented by a run's output: the changes the run stages
// (null removes a key). They are saved when the execution succeeds.
type Writer interface {
	SetWorkflowState(writes map[string]any)
}

// ErrMixedKinds reports values that cannot be compared.
var ErrMixedKinds = errors.New("values of different kinds cannot be compared")

// Compare orders two state values: numbers as numbers, two RFC 3339
// timestamps as times, other strings as text. Anything else is an error.
func Compare(a, b any) (int, error) {
	if x, ok := number(a); ok {
		y, ok := number(b)
		if !ok {
			return 0, fmt.Errorf("%w: %v and %v", ErrMixedKinds, a, b)
		}
		return x.Cmp(y), nil
	}
	s, ok := a.(string)
	t, ok2 := b.(string)
	if !ok || !ok2 {
		return 0, fmt.Errorf("%w: %v and %v (only numbers and strings)", ErrMixedKinds, a, b)
	}
	ta, errA := time.Parse(time.RFC3339Nano, s)
	tb, errB := time.Parse(time.RFC3339Nano, t)
	if errA == nil && errB == nil {
		return ta.Compare(tb), nil
	}
	return strings.Compare(s, t), nil
}

// number reads a JSON number exactly.
func number(v any) (*big.Rat, bool) {
	var s string
	switch n := v.(type) {
	case json.Number:
		s = n.String()
	case int, int64, float64:
		s = fmt.Sprint(n)
	default:
		return nil, false
	}
	return new(big.Rat).SetString(s)
}
