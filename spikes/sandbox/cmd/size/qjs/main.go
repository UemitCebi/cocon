// Command qjs measures the binary-size impact of fastschema/qjs (QuickJS-WASM + wazero).
package main

import (
	"fmt"

	"github.com/fastschema/qjs"
)

func main() {
	rt, err := qjs.New()
	if err != nil {
		panic(err)
	}
	defer rt.Close()
	v, err := rt.Eval("m.js", qjs.Code(`JSON.stringify([1, 2, 3].map(x => x * 2))`))
	if err != nil {
		panic(err)
	}
	fmt.Println(v.String())
}
