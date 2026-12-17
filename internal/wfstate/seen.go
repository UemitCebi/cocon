package wfstate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// Deduplication (ADR 0040): core.dedupe stages the keys it lets through;
// they are saved with the state writes when the execution succeeds.

// SeenWritesKey is the entry of a run's staged writes that holds seen keys.
// It is not a valid state key, so it cannot clash with one.
const SeenWritesKey = "$seen"

// Limits of deduplication.
const (
	MaxScopeChars  = 64
	MaxSeenPerRun  = 10_000
	DefaultTTLDays = 90
	MaxTTLDays     = 3650
)

// SeenScope is the keys one scope marks as seen, as hex SHA-256 hashes.
type SeenScope struct {
	TTLDays int      `json:"ttlDays"`
	Keys    []string `json:"keys"`
}

// SeenWrites maps scope to the keys staged for it.
type SeenWrites map[string]SeenScope

// Merge adds other: keys are united, the longer TTL wins.
func (s SeenWrites) Merge(other SeenWrites) {
	for scope, o := range other {
		cur, ok := s[scope]
		if !ok {
			s[scope] = SeenScope{TTLDays: o.TTLDays, Keys: slices.Clone(o.Keys)}
			continue
		}
		cur.TTLDays = max(cur.TTLDays, o.TTLDays)
		set := map[string]bool{}
		for _, k := range cur.Keys {
			set[k] = true
		}
		for _, k := range o.Keys {
			if !set[k] {
				set[k] = true
				cur.Keys = append(cur.Keys, k)
			}
		}
		s[scope] = cur
	}
}

// SplitWrites separates seen keys from state changes in a run's staged
// writes (as stored: JSON).
func SplitWrites(raw []byte) (state map[string]any, seen SeenWrites, err error) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, nil, fmt.Errorf("decode staged writes: %w", err)
	}
	if b, ok := all[SeenWritesKey]; ok {
		if err := json.Unmarshal(b, &seen); err != nil {
			return nil, nil, fmt.Errorf("decode seen keys: %w", err)
		}
		delete(all, SeenWritesKey)
	}
	state = make(map[string]any, len(all))
	for _, k := range slices.Sorted(maps.Keys(all)) {
		var v any
		if err := json.Unmarshal(all[k], &v); err != nil {
			return nil, nil, fmt.Errorf("decode state write %s: %w", k, err)
		}
		state[k] = v
	}
	return state, seen, nil
}

// HashKey is the stored form of a deduplication key.
func HashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// SeenReader is implemented by a run's input: which of the hashes were
// seen in the scope (and have not expired). Test executions see none.
type SeenReader interface {
	SeenKeys(ctx context.Context, scope string, hashes []string) (map[string]bool, error)
}

// SeenWriter is implemented by a run's output: keys to save as seen when
// the execution succeeds.
type SeenWriter interface {
	MarkSeen(scope string, hashes []string, ttlDays int)
}
