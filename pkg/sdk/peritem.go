package sdk

import (
	"context"
	"fmt"
)

// ItemFunc transforms one input item into zero or more output items on port "main".
type ItemFunc func(ctx context.Context, in Input, index int, item Item) ([]Item, error)

// PerItem runs fn for every item on input "main", sets lineage on the
// results, and applies the node's onError setting per item: "stop" fails the
// node, "continue" emits an error item on "main", "errorOutput" emits it on
// "error". Use it for the common one-item-at-a-time node.
func PerItem(ctx context.Context, in Input, out Output, fn ItemFunc) error {
	onError := in.Execution().OnError
	for i, item := range in.Items("main") {
		if err := ctx.Err(); err != nil {
			return err
		}
		results, err := fn(ctx, in, i, item)
		ref := []ItemRef{{Port: "main", Index: i}}
		if err != nil {
			switch onError {
			case "continue":
				out.Emit("main", ErrorItem(err, ref))
				continue
			case "errorOutput":
				out.Emit("error", ErrorItem(err, ref))
				continue
			default:
				return fmt.Errorf("item %d: %w", i, err)
			}
		}
		for _, r := range results {
			if r.Lineage == nil {
				r.Lineage = ref
			}
			out.Emit("main", r)
		}
	}
	return nil
}

// ErrorItem is the item emitted for a failed input item.
func ErrorItem(err error, lineage []ItemRef) Item {
	return Item{JSON: map[string]any{"error": map[string]any{"message": err.Error()}}, Lineage: lineage}
}
