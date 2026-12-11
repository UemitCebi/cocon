// Command modernc measures the binary-size impact of modernc.org/quickjs.
package main

import (
	"fmt"

	"modernc.org/quickjs"
)

func main() {
	vm, err := quickjs.NewVM()
	if err != nil {
		panic(err)
	}
	defer vm.Close()
	fmt.Println(vm.Eval(`JSON.stringify([1, 2, 3].map(x => x * 2))`, quickjs.EvalGlobal))
}
