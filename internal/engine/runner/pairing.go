package runner

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/expression"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/pkg/sdk"
)

// maxPairingSteps bounds the walk back through lineage.
const maxPairingSteps = 10_000

// pairing resolves nodes["<id>"] for a run (ADR 0045 step 0): the item of
// an upstream node that the current item came from, found by walking back
// through each run's input references and the items' lineage. Where
// lineage ends (batch nodes without it, Loop iterations), the first item of
// the node's output is used instead. Loaded outputs and inputs are cached
// for the run.
type pairing struct {
	store          *store.Store
	tenant, exec   uuid.UUID
	scope          string           // scope of the current run
	inputs         []store.InputRef // the current run's inputs
	port           string           // item indexes refer to this input port
	mu             sync.Mutex
	outputs        map[outKey][]sdk.Item
	runInputs      map[runKey][]store.InputRef
	runInputLoaded map[runKey]bool
}

type outKey struct{ node, scope, port string }
type runKey struct{ node, scope string }

// env returns the nodes variable for item index (-1: no item) and the
// referenced nodes.
func (p *pairing) env(ctx context.Context, refs []*graph.Node, index int) (map[string]any, error) {
	out := make(map[string]any, len(refs))
	for _, t := range refs {
		v, err := p.value(ctx, t, index)
		if err != nil {
			return nil, err
		}
		out[t.ID] = v
	}
	return out, nil
}

func (p *pairing) value(ctx context.Context, t *graph.Node, index int) (map[string]any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if index >= 0 {
		key, j, found, err := p.walk(ctx, t.ID, index)
		if err != nil {
			return nil, err
		}
		if found {
			items, err := p.output(ctx, key)
			if err != nil {
				return nil, err
			}
			return view(items, j), nil
		}
	}
	// Fallback: the first item of the node's output in its scope, which
	// encloses the current one (checked when the graph is compiled).
	scope := trimScope(p.scope, t.Depth)
	for _, port := range fallbackPorts(t) {
		items, err := p.output(ctx, outKey{t.ID, scope, port})
		if err != nil {
			return nil, err
		}
		if len(items) > 0 {
			return view(items, 0), nil
		}
	}
	return view(nil, 0), nil
}

// walk follows item index of the current run's input back to target. It
// reports the output and the item index where it found it.
func (p *pairing) walk(ctx context.Context, target string, index int) (outKey, int, bool, error) {
	inputs, port := p.inputs, p.port
	for range maxPairingSteps {
		ref, j, ok := locate(inputs, port, index)
		if !ok {
			return outKey{}, 0, false, nil
		}
		key := outKey{ref.FromNode, ref.FromScope, ref.FromPort}
		if ref.FromNode == target {
			return key, j, true, nil
		}
		items, err := p.output(ctx, key)
		if err != nil {
			return outKey{}, 0, false, err
		}
		if j >= len(items) || len(items[j].Lineage) == 0 {
			return outKey{}, 0, false, nil
		}
		l := items[j].Lineage[0]
		if inputs, err = p.inputsOf(ctx, runKey{ref.FromNode, ref.FromScope}); err != nil {
			return outKey{}, 0, false, err
		}
		port, index = l.Port, l.Index
	}
	return outKey{}, 0, false, nil
}

// locate finds the source of item index on port: inputs of a port are the
// referenced outputs concatenated in order.
func locate(inputs []store.InputRef, port string, index int) (store.InputRef, int, bool) {
	if index < 0 {
		return store.InputRef{}, 0, false
	}
	for _, ref := range inputs {
		if ref.Port != port {
			continue
		}
		if index < ref.Items {
			return ref, index, true
		}
		index -= ref.Items
	}
	return store.InputRef{}, 0, false
}

func (p *pairing) output(ctx context.Context, key outKey) ([]sdk.Item, error) {
	if items, ok := p.outputs[key]; ok {
		return items, nil
	}
	raw, err := p.store.LoadOutputItems(ctx, p.tenant, p.exec, store.InputRef{FromNode: key.node, FromScope: key.scope, FromPort: key.port})
	if err != nil {
		return nil, err
	}
	items, err := decodeItems(raw)
	if err != nil {
		return nil, fmt.Errorf("runner: decode output of %s: %w", key.node, err)
	}
	p.outputs[key] = items
	return items, nil
}

func (p *pairing) inputsOf(ctx context.Context, key runKey) ([]store.InputRef, error) {
	if p.runInputLoaded[key] {
		return p.runInputs[key], nil
	}
	refs, err := p.store.RunInputs(ctx, p.tenant, p.exec, key.node, key.scope)
	if err != nil {
		return nil, err
	}
	p.runInputs[key], p.runInputLoaded[key] = refs, true
	return refs, nil
}

// view is what nodes["<id>"] evaluates to: json (item j, or {} if there is
// none) and items (all of the output's items), normalized for expressions.
func view(items []sdk.Item, j int) map[string]any {
	all := make([]any, len(items))
	for i, it := range items {
		all[i] = expression.Normalize(orEmptyJSON(it.JSON))
	}
	cur := any(map[string]any{})
	if j < len(all) {
		cur = all[j]
	}
	return map[string]any{"json": cur, "items": all}
}

func orEmptyJSON(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// trimScope returns the first depth segments of scope ("L1#3/L2#1").
func trimScope(scope string, depth int) string {
	if depth == 0 || scope == "" {
		return ""
	}
	parts := strings.Split(scope, "/")
	return strings.Join(parts[:min(depth, len(parts))], "/")
}

// fallbackPorts lists the ports to take a first item from: main first, then
// the node's other connected ports by name.
func fallbackPorts(t *graph.Node) []string {
	ports := []string{"main"}
	for port := range t.Out {
		if port != "main" {
			ports = append(ports, port)
		}
	}
	slices.Sort(ports[1:])
	return ports
}
