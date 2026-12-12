package runner

import (
	"encoding/json"

	"cocon.xebi.io/pkg/sdk"
)

// decodeItems decodes persisted items keeping numbers exact (json.Number), so
// large integer IDs survive round trips (ENGINE.md §6.1).
func decodeItems(data json.RawMessage) ([]sdk.Item, error) {
	var items []sdk.Item
	if len(data) == 0 {
		return nil, nil
	}
	if err := sdk.DecodeJSON(data, &items); err != nil {
		return nil, err
	}
	return items, nil
}
