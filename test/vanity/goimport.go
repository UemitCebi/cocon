//go:build ignore

// goimport checks HTML files the way the go command reads a vanity import
// page: cmd/go/internal/vcs parseMetaGoImports (Go 1.27), which decodes the
// page as non-strict XML up to </head> or <body> and gives up at the first
// syntax error unless a go-import tag was found before it. An inline script
// before the tag breaks `go get` while browsers and curl see nothing wrong.
//
//	go run test/vanity/goimport.go site/index.html site/go-import/index.html
package main

import (
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: go run test/vanity/goimport.go FILE...")
		os.Exit(2)
	}
	failed := false
	for _, name := range os.Args[1:] {
		f, err := os.Open(name)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		imports, err := parseMetaGoImports(f)
		f.Close()
		switch {
		case err != nil:
			fmt.Printf("FAIL %s: %v\n", name, err)
			failed = true
		case len(imports) == 0:
			fmt.Printf("FAIL %s: no go-import tag before </head>\n", name)
			failed = true
		default:
			fmt.Printf("ok   %s: %s\n", name, strings.Join(imports, " | "))
		}
	}
	if failed {
		os.Exit(1)
	}
}

// parseMetaGoImports follows cmd/go: errors after the first go-import tag
// are ignored, errors before it fail the lookup.
func parseMetaGoImports(r io.Reader) ([]string, error) {
	d := xml.NewDecoder(r)
	d.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		switch strings.ToLower(charset) {
		case "utf-8", "ascii":
			return input, nil
		}
		return nil, fmt.Errorf("can't decode XML document using charset %q", charset)
	}
	d.Strict = false
	var imports []string
	for {
		t, err := d.RawToken()
		if err != nil {
			if err == io.EOF || len(imports) > 0 {
				err = nil
			}
			return imports, err
		}
		if e, ok := t.(xml.StartElement); ok && strings.EqualFold(e.Name.Local, "body") {
			return imports, nil
		}
		if e, ok := t.(xml.EndElement); ok && strings.EqualFold(e.Name.Local, "head") {
			return imports, nil
		}
		e, ok := t.(xml.StartElement)
		if !ok || !strings.EqualFold(e.Name.Local, "meta") {
			continue
		}
		if attr(e, "name") != "go-import" {
			continue
		}
		if f := strings.Fields(attr(e, "content")); len(f) == 3 || len(f) == 4 {
			imports = append(imports, strings.Join(f, " "))
		}
	}
}

func attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if strings.EqualFold(a.Name.Local, name) {
			return a.Value
		}
	}
	return ""
}
