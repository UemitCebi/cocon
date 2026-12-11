// Command base is the binary-size baseline: JSON + context, no JS engine.
package main

import (
	"context"
	"encoding/json"
	"fmt"
)

func main() {
	b, _ := json.Marshal(map[string]any{"ctx": context.Background() != nil})
	fmt.Println(string(b))
}
