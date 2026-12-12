package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// ItemFunc transforms one input item into zero or more output items on port "main".
type ItemFunc func(ctx context.Context, in Input, index int, item Item) ([]Item, error)

// PerItem runs fn for every item on input "main", sets lineage on the
// results, and applies the node's onError setting per item: "stop" fails the
// node, "continue" emits an error item on "main", "errorOutput" emits it on
// "error". Use it for the common one-item-at-a-time node.
func PerItem(ctx context.Context, in Input, out Output, fn ItemFunc) error {
	return perItem(ctx, in, out, "main", func(ctx context.Context, i int, item Item) ([]routed, error) {
		results, err := fn(ctx, in, i, item)
		r := make([]routed, len(results))
		for j, it := range results {
			r[j] = routed{"main", it}
		}
		return r, err
	})
}

// RouteFunc picks the output ports for one input item; none drops the item.
type RouteFunc func(ctx context.Context, in Input, index int, item Item) (ports []string, err error)

// PerItemRoute passes every item on input "main" unchanged to the ports fn
// returns (IF, Filter, Switch), with lineage and per-item onError handling
// like PerItem. With onError "continue", error items go to continuePort.
func PerItemRoute(ctx context.Context, in Input, out Output, continuePort string, fn RouteFunc) error {
	return perItem(ctx, in, out, continuePort, func(ctx context.Context, i int, item Item) ([]routed, error) {
		ports, err := fn(ctx, in, i, item)
		if err != nil {
			return nil, err
		}
		r := make([]routed, len(ports))
		for j, p := range ports {
			it := item // the whole item (JSON and future binary); lineage is set below
			it.Lineage = nil
			r[j] = routed{p, it}
		}
		return r, nil
	})
}

type routed struct {
	port string
	item Item
}

func perItem(ctx context.Context, in Input, out Output, continuePort string, fn func(context.Context, int, Item) ([]routed, error)) error {
	onError := in.Execution().OnError
	for i, item := range in.Items("main") {
		if err := ctx.Err(); err != nil {
			return err
		}
		results, err := fn(ctx, i, item)
		ref := []ItemRef{{Port: "main", Index: i}}
		if err != nil {
			switch onError {
			case "continue":
				out.Emit(continuePort, ErrorItem(err, i, item))
				continue
			case "errorOutput":
				out.Emit("error", ErrorItem(err, i, item))
				continue
			default:
				return fmt.Errorf("item %d: %w", i, err)
			}
		}
		for _, r := range results {
			if r.item.Lineage == nil {
				r.item.Lineage = ref
			}
			out.Emit(r.port, r.item)
		}
	}
	return nil
}

// ErrorItem is the item emitted for a failed input item (onError "continue"
// or "errorOutput"): {"error": {"message", "code", "retryable", "itemIndex"},
// "json": <the input item's JSON>}, with lineage to that item on "main".
func ErrorItem(err error, index int, item Item) Item {
	return Item{JSON: map[string]any{
		"error": map[string]any{"message": err.Error(), "code": ErrorCode(err), "retryable": IsRetryable(err), "itemIndex": json.Number(strconv.Itoa(index))},
		"json":  item.JSON,
	}, Lineage: []ItemRef{{Port: "main", Index: index}}}
}

// RunErrorItem is the item emitted when a whole run fails and the node's
// onError is "continue" or "errorOutput": {"error": {"message", "code",
// "retryable"}}.
func RunErrorItem(err error) Item {
	return Item{JSON: map[string]any{
		"error": map[string]any{"message": err.Error(), "code": ErrorCode(err), "retryable": IsRetryable(err)},
	}}
}
