package sdk_test

import (
	"encoding/json"
	"testing"

	"github.com/UemitCebi/cocon/pkg/sdk"
)

func TestDecodeJSONKeepsLargeIntegers(t *testing.T) {
	var it sdk.Item
	if err := sdk.DecodeJSON([]byte(`{"json":{"id":9007199254740993}}`), &it); err != nil {
		t.Fatal(err)
	}
	if got := it.JSON["id"].(json.Number).String(); got != "9007199254740993" {
		t.Fatalf("id = %s", got)
	}
}
