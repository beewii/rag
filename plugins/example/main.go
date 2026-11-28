// Command example is the reference plugin bundled with RAG. It is part of
// the AGPL core: it describes itself and serves one page, a greeting stored in
// its tenant configuration and a write-only token stored as a secret.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/beewii/rag/internal/i18n"
	"github.com/beewii/rag/pkg/pluginsdk"
)

type example struct{}

func (example) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{
		Name:        "example",
		Version:     "0.1.0",
		DisplayName: "Example",
		Description: "Reference plugin bundled with RAG.",
	}, nil
}

func main() {
	bundle, err := i18n.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "load catalogs:", err)
		os.Exit(1)
	}
	pluginsdk.ServeWithUI(example{}, newUI(bundle))
}
