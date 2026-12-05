// Command gen writes the embedded OpenAPI snapshot deterministically.
//
//	XCLI_SPEC_SRC=/path/to/openapi.json go generate ./internal/spec
//	go run ./internal/spec/gen -in openapi.json [-out internal/spec/openapi.json.gz]
//
// The input may be plain JSON or gzip (for example the file `xcli spec
// update` writes). It must parse as an X API spec. The JSON is compacted
// and gzipped with spec.Compress, so the same input always produces the
// same bytes; a test checks the embedded file round-trips.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/omriariav/xcli/internal/spec"
)

func main() {
	in := flag.String("in", "", "source spec (.json or .json.gz)")
	out := flag.String("out", "internal/spec/openapi.json.gz", "destination")
	flag.Parse()
	if *in == "" {
		fmt.Fprintln(os.Stderr, "gen: -in is required (go generate reads it from $XCLI_SPEC_SRC)")
		os.Exit(2)
	}
	raw, err := os.ReadFile(*in)
	if err != nil {
		fail(err)
	}
	data, err := spec.Decompress(raw)
	if err != nil {
		fail(err)
	}
	if data, err = spec.Normalize(data); err != nil {
		fail(err)
	}
	reg, err := spec.Parse(data, *in)
	if err != nil {
		fail(err)
	}
	gz, err := spec.Compress(data)
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(*out, gz, 0o644); err != nil {
		fail(err)
	}
	fmt.Printf("wrote %s: spec %s, %d operations, %d bytes\n", *out, reg.Version(), len(reg.Operations()), len(gz))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "gen:", err)
	os.Exit(1)
}
