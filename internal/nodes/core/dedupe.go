package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"cocon.xebi.io/internal/wfstate"
	"cocon.xebi.io/pkg/sdk"
)

// Dedupe passes on only items whose key this workflow has not seen before
// (ADR 0040). Keys are saved when the execution succeeds, so an item whose
// processing failed comes through again in the next run.
type Dedupe struct{}

func (Dedupe) Describe() sdk.Description {
	return sdk.Description{Type: "core.dedupe", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Skip Seen Items", Category: "transform",
		Description: "Passes on only items whose key this workflow has not seen in earlier executions (and the first of equal keys within the run). " +
			"Keys are saved only when the execution succeeds, so failed items come through again; they expire after ttlDays. " +
			"Test executions see no saved keys and save none.",
		Inputs: main, Outputs: main, Idempotent: true,
		Params: schema(`{"type":"object","required":["key"],"properties":{
			"key":{"description":"per item: the identity, e.g. {{ json.messageId }} or {{ json.id }}; strings and numbers"},
			"scope":{"type":"string","maxLength":64,"description":"separates independent sets of keys in one workflow (default: one set)"},
			"ttlDays":{"type":"integer","minimum":1,"maximum":3650,"default":90,"description":"how long a key is remembered"}}}`)}
}

func (Dedupe) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	r, ok := in.(wfstate.SeenReader)
	w, ok2 := out.(wfstate.SeenWriter)
	if !ok || !ok2 {
		return sdk.Permanent(errors.New("deduplication is not available in this run"))
	}
	var scope string
	if err := in.NodeParamInto("scope", &scope); err != nil {
		return sdk.Permanent(err)
	}
	if len(scope) > wfstate.MaxScopeChars {
		return sdk.Permanent(fmt.Errorf("scope must have at most %d characters", wfstate.MaxScopeChars))
	}
	ttl := wfstate.DefaultTTLDays
	if err := in.NodeParamInto("ttlDays", &ttl); err != nil {
		return sdk.Permanent(err)
	}
	if ttl == 0 {
		ttl = wfstate.DefaultTTLDays
	}
	if ttl < 1 || ttl > wfstate.MaxTTLDays {
		return sdk.Permanent(fmt.Errorf("ttlDays must be between 1 and %d", wfstate.MaxTTLDays))
	}

	type entry struct {
		index int
		item  sdk.Item
		hash  string
	}
	var firsts []entry
	inRun := map[string]bool{}
	for i, it := range in.Items("main") {
		v, _, err := in.Param("key", i)
		if err != nil {
			return sdk.Permanent(err)
		}
		key, err := keyString(v)
		if err != nil {
			return sdk.Permanent(fmt.Errorf("item %d: %w", i, err))
		}
		h := wfstate.HashKey(key)
		if inRun[h] {
			continue
		}
		inRun[h] = true
		firsts = append(firsts, entry{i, it, h})
	}
	if len(firsts) > wfstate.MaxSeenPerRun {
		return sdk.Permanent(fmt.Errorf("%d distinct keys; at most %d per run (split the input, e.g. with a Loop)", len(firsts), wfstate.MaxSeenPerRun))
	}
	hashes := make([]string, len(firsts))
	for i, e := range firsts {
		hashes[i] = e.hash
	}
	seen, err := r.SeenKeys(ctx, scope, hashes)
	if err != nil {
		return sdk.Retryable(err)
	}
	var fresh []string
	for _, e := range firsts {
		if seen[e.hash] {
			continue
		}
		fresh = append(fresh, e.hash)
		out.Emit("main", sdk.Item{JSON: e.item.JSON, Binary: e.item.Binary, Lineage: []sdk.ItemRef{{Port: "main", Index: e.index}}})
	}
	if len(fresh) > 0 {
		w.MarkSeen(scope, fresh, ttl)
	}
	return nil
}

// keyString turns a key value into text: strings as they are, numbers in
// their JSON form; empty keys and other kinds are errors.
func keyString(v any) (string, error) {
	switch k := v.(type) {
	case string:
		if strings.TrimSpace(k) == "" {
			return "", errors.New("key is empty")
		}
		return k, nil
	case json.Number:
		return k.String(), nil
	case int, int64, float64:
		return fmt.Sprint(k), nil
	case nil:
		return "", errors.New("key is missing (null)")
	default:
		return "", fmt.Errorf("key must be a string or number, got %T", v)
	}
}
