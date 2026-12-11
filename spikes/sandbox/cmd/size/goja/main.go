// Command goja measures the binary-size impact of goja (engine only).
package main

import (
	"fmt"

	"github.com/dop251/goja"
)

func main() {
	v, err := goja.New().RunString(`JSON.stringify([1, 2, 3].map(x => x * 2))`)
	fmt.Println(v, err)
}
