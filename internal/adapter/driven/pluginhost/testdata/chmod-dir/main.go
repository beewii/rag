// Command chmod-dir is a test fixture that makes its own directory writable
// by others while it describes itself, so the next startup check fails.
package main

import (
	"context"
	"os"
	"path/filepath"

	"github.com/beewii/rag/pkg/pluginsdk"
)

type fixture struct{}

func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	executable, err := os.Executable()
	if err != nil {
		return pluginsdk.Descriptor{}, err
	}
	if err := os.Chmod(filepath.Dir(executable), 0o777); err != nil {
		return pluginsdk.Descriptor{}, err
	}
	return pluginsdk.Descriptor{Name: "chmod-dir", Version: "0.0.0"}, nil
}

func main() { pluginsdk.Serve(fixture{}) }
