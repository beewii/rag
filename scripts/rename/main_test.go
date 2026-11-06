package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var fixtureIdentity = identity{
	DisplayName:        "Alpha API",
	ModulePath:         "example.test/alpha-suite",
	BinarySlug:         "alpha-suite",
	EnvPrefix:          "ALPHA_SUITE_",
	PostgresIdentifier: "alpha_suite",
}

func TestRenameIntegrationSupportsRepeatedRenames(t *testing.T) {
	root := newFixtureRepository(t)
	readmePath := filepath.Join(root, "README.md")
	if err := os.Chmod(readmePath, 0o750); err != nil {
		t.Fatal(err)
	}
	git(t, root, "add", "README.md")
	git(t, root, "commit", "-q", "-m", "preserve executable mode")

	output, errOutput, err := runRename(root, strings.Join([]string{
		"Beta API",
		"example.test/beta-api",
		"beta-api",
		"BETA_API_",
		"beta_api",
		"y",
		"",
	}, "\n"))
	if err != nil {
		t.Fatalf("first rename failed: %v\nstderr: %s\nstdout: %s", err, errOutput, output)
	}
	for _, fragment := range []string{
		"Files rewritten:",
		"cmd/alpha-suite -> cmd/beta-api",
		"docs/AlphaAPI-alpha-suite.md -> docs/BetaAPI-beta-api.md",
	} {
		if !strings.Contains(output, fragment) {
			t.Errorf("preview does not contain %q:\n%s", fragment, output)
		}
	}

	assertFileContains(t, filepath.Join(root, "go.mod"), "module example.test/beta-api")
	assertFileContains(t, filepath.Join(root, ".env"), "BETA_API_DATABASE_URL=postgres://beta_api")
	assertFileContains(t, filepath.Join(root, ".env"), "BETA_API_DATABASE_MIGRATION_URL=postgres://beta_api")
	assertFileContains(t, filepath.Join(root, ".env"), "BETA_API_PROVISIONING_DATABASE_URL=postgres://beta_api_provisioner")
	assertFileContains(t, readmePath, "beta_api_app beta_api_provisioner")
	assertFileContains(t, readmePath, "http://auth.beta-api.localhost:8080")
	assertFileContains(t, filepath.Join(root, "Dockerfile"), "/out/beta-api")
	assertFileContains(t, filepath.Join(root, "package.json"), `"name": "beta-api-assets"`)
	assertFileContains(t, filepath.Join(root, "docs", "BetaAPI-beta-api.md"), "Beta API beta api BETA API betaAPI betaapi BETAAPI")
	assertFileContains(t, filepath.Join(root, "local", "beta-api", "note.txt"), "Beta API beta-api")
	assertMissing(t, filepath.Join(root, "cmd", "alpha-suite"))
	assertFileContains(t, filepath.Join(root, "cmd", "beta-api", "main.go"), "example.test/beta-api")
	if info, statErr := os.Stat(readmePath); statErr != nil {
		t.Fatal(statErr)
	} else if info.Mode().Perm() != 0o750 {
		t.Errorf("README mode = %o, want 750", info.Mode().Perm())
	}

	assertFileEquals(t, filepath.Join(root, "bin", "alpha-suite"), []byte("alpha-suite\x00binary"))
	assertFileEquals(t, filepath.Join(root, "fixtures", "payload.bin"), []byte("alpha-suite\x00binary fixture"))
	assertFileEquals(t, filepath.Join(root, "assets", "css", "output.css"), []byte("alpha-suite compiled css"))
	assertFileEquals(t, filepath.Join(root, "assets", "vendor", "bundle.js"), []byte("alpha-suite compiled js"))
	assertFileEquals(t, filepath.Join(root, "node_modules", "alpha-suite", "data.txt"), []byte("alpha-suite dependency"))
	assertFileEquals(t, filepath.Join(root, ".cache", "identity.txt"), []byte("alpha-suite cache"))
	assertManifest(t, root, identity{
		DisplayName:        "Beta API",
		ModulePath:         "example.test/beta-api",
		BinarySlug:         "beta-api",
		EnvPrefix:          "BETA_API_",
		PostgresIdentifier: "beta_api",
	})
	command := exec.Command("go", "test", "./...")
	command.Dir = root
	command.Env = append(os.Environ(), "GOCACHE="+filepath.Join(t.TempDir(), "go-build"))
	if data, commandErr := command.CombinedOutput(); commandErr != nil {
		t.Fatalf("renamed module does not compile: %v\n%s", commandErr, data)
	}

	git(t, root, "add", "-A")
	git(t, root, "commit", "-q", "-m", "first rename")
	_, errOutput, err = runRename(root, strings.Join([]string{
		"Gamma Ops",
		"example.test/gamma-ops",
		"gamma-ops",
		"GAMMA_OPS_",
		"gamma_ops",
		"yes",
		"",
	}, "\n"))
	if err != nil {
		t.Fatalf("second rename failed: %v\nstderr: %s", err, errOutput)
	}
	assertManifest(t, root, identity{
		DisplayName:        "Gamma Ops",
		ModulePath:         "example.test/gamma-ops",
		BinarySlug:         "gamma-ops",
		EnvPrefix:          "GAMMA_OPS_",
		PostgresIdentifier: "gamma_ops",
	})
	assertFileContains(t, filepath.Join(root, "cmd", "gamma-ops", "main.go"), "example.test/gamma-ops")
	assertFileContains(t, filepath.Join(root, ".env"), "GAMMA_OPS_DATABASE_URL=postgres://gamma_ops")
}

func TestRenameLeavesRepositoryUntouchedWhenCancelled(t *testing.T) {
	root := newFixtureRepository(t)
	before := workspaceSnapshot(t, root)
	_, _, err := runRename(root, "Beta API\nexample.test/beta-api\nbeta-api\nBETA_API_\nbeta_api\nn\n")
	if !errors.Is(err, errCancelled) {
		t.Fatalf("error = %v, want cancellation", err)
	}
	after := workspaceSnapshot(t, root)
	if !reflect.DeepEqual(after, before) {
		t.Fatal("repository changed after cancellation")
	}
}

func TestRenameLeavesRepositoryUntouchedAfterInvalidInputAndEOF(t *testing.T) {
	root := newFixtureRepository(t)
	before := workspaceSnapshot(t, root)
	_, errOutput, err := runRename(root, "Beta API\nexample.test/beta-api\nBad Slug\n")
	if err == nil || !strings.Contains(err.Error(), "input closed") {
		t.Fatalf("error = %v, want closed input", err)
	}
	if !strings.Contains(errOutput, "Invalid binary and cmd directory slug") {
		t.Fatalf("validation error was not reported: %s", errOutput)
	}
	if after := workspaceSnapshot(t, root); !reflect.DeepEqual(after, before) {
		t.Fatal("repository changed after invalid input")
	}
}

func TestRenameRejectsDirtyRepositoryBeforePrompting(t *testing.T) {
	root := newFixtureRepository(t)
	if err := os.WriteFile(filepath.Join(root, "untracked.txt"), []byte("local"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := workspaceSnapshot(t, root)
	output, _, err := runRename(root, "")
	if err == nil || !strings.Contains(err.Error(), "must be clean") {
		t.Fatalf("error = %v, want dirty worktree error", err)
	}
	if output != "" {
		t.Fatalf("command prompted before checking Git status: %q", output)
	}
	if after := workspaceSnapshot(t, root); !reflect.DeepEqual(after, before) {
		t.Fatal("repository changed after dirty worktree rejection")
	}
}

func TestRenameRejectsPathCollisionWithoutChanges(t *testing.T) {
	root := newFixtureRepository(t)
	writeFixtureFile(t, root, "cmd/beta-api/main.go", "package main\n", 0o644)
	git(t, root, "add", "cmd/beta-api/main.go")
	git(t, root, "commit", "-q", "-m", "add collision")
	before := workspaceSnapshot(t, root)
	_, _, err := runRename(root, "Beta API\nexample.test/beta-api\nbeta-api\nBETA_API_\nbeta_api\ny\n")
	if err == nil || !strings.Contains(err.Error(), "path collision") {
		t.Fatalf("error = %v, want path collision", err)
	}
	if after := workspaceSnapshot(t, root); !reflect.DeepEqual(after, before) {
		t.Fatal("repository changed after path collision")
	}
}

func TestRenameRejectsLegacyArgumentsAndAllowsHelp(t *testing.T) {
	var output bytes.Buffer
	err := run(context.Background(), []string{"MODULE=example.test/app"}, strings.NewReader(""), &output, &output, "/does/not/matter")
	if err == nil || !strings.Contains(err.Error(), "arguments are not accepted") {
		t.Fatalf("legacy argument error = %v", err)
	}
	output.Reset()
	if err := run(context.Background(), []string{"--help"}, strings.NewReader(""), &output, &output, "/does/not/matter"); err != nil {
		t.Fatalf("help returned %v", err)
	}
	if !strings.Contains(output.String(), "Usage: make rename") {
		t.Fatalf("help output = %q", output.String())
	}
	output.Reset()
	if err := run(context.Background(), []string{"-h"}, strings.NewReader(""), &output, &output, "/does/not/matter"); err == nil {
		t.Fatal("-h unexpectedly succeeded")
	}
}

func runRename(root, input string) (string, string, error) {
	var output bytes.Buffer
	var errorOutput bytes.Buffer
	err := run(context.Background(), nil, strings.NewReader(input), &output, &errorOutput, root)
	return output.String(), errorOutput.String(), err
}

func newFixtureRepository(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	manifest, err := fixtureIdentity.json()
	if err != nil {
		t.Fatal(err)
	}
	files := []struct {
		path string
		data []byte
		mode fs.FileMode
	}{
		{path: ".gitignore", data: []byte(".env\nbin/\nnode_modules/\n.tmp/\n.cache/\nlocal/\nassets/css/output.css\nassets/vendor/\n"), mode: 0o644},
		{path: manifestName, data: manifest, mode: 0o644},
		{path: "go.mod", data: []byte("module example.test/alpha-suite\n\ngo 1.27.1\n"), mode: 0o644},
		{path: "README.md", data: []byte("# Alpha API\n\nalpha api ALPHA API alpha-suite alpha_suite AlphaAPI alphaAPI alphaapi ALPHAAPI ALPHA_SUITE_\nroles alpha_suite_app alpha_suite_provisioner\nhttp://auth.alpha-suite.localhost:8080\n"), mode: 0o644},
		{path: "Dockerfile", data: []byte("RUN go build -o /out/alpha-suite ./cmd/alpha-suite\n"), mode: 0o644},
		{path: "package.json", data: []byte("{\n  \"name\": \"alpha-suite-assets\"\n}\n"), mode: 0o644},
		{path: "cmd/alpha-suite/main.go", data: []byte("package main\n\nimport \"example.test/alpha-suite/pkg/identity\"\n\nfunc main() { identity.Print() }\n"), mode: 0o644},
		{path: "pkg/identity/identity.go", data: []byte("package identity\n\nimport \"fmt\"\n\nfunc Print() { fmt.Println(\"Alpha API\", \"ALPHA_SUITE_\", \"alpha_suite\", \"AlphaAPI\", \"alphaAPI\", \"alphaapi\", \"ALPHAAPI\") }\n"), mode: 0o644},
		{path: "docs/AlphaAPI-alpha-suite.md", data: []byte("Alpha API alpha api ALPHA API alphaAPI alphaapi ALPHAAPI\n"), mode: 0o644},
		{path: ".env", data: []byte("ALPHA_SUITE_DATABASE_URL=postgres://alpha_suite_app\nALPHA_SUITE_DATABASE_MIGRATION_URL=postgres://alpha_suite\nALPHA_SUITE_PROVISIONING_DATABASE_URL=postgres://alpha_suite_provisioner\nALPHA_SUITE_BASE_URL=http://auth.alpha-suite.localhost:8080\n"), mode: 0o600},
		{path: "local/alpha-suite/note.txt", data: []byte("Alpha API alpha-suite\n"), mode: 0o644},
		{path: "bin/alpha-suite", data: []byte("alpha-suite\x00binary"), mode: 0o755},
		{path: "fixtures/payload.bin", data: []byte("alpha-suite\x00binary fixture"), mode: 0o644},
		{path: "node_modules/alpha-suite/data.txt", data: []byte("alpha-suite dependency"), mode: 0o644},
		{path: ".cache/identity.txt", data: []byte("alpha-suite cache"), mode: 0o644},
		{path: "assets/css/output.css", data: []byte("alpha-suite compiled css"), mode: 0o644},
		{path: "assets/vendor/bundle.js", data: []byte("alpha-suite compiled js"), mode: 0o644},
	}
	for _, file := range files {
		writeFixtureFile(t, root, file.path, string(file.data), file.mode)
	}
	git(t, root, "init", "-q")
	git(t, root, "config", "user.name", "Rename Test")
	git(t, root, "config", "user.email", "rename@example.test")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-q", "-m", "fixture")
	return root
}

func writeFixtureFile(t *testing.T, root, relative, data string, mode fs.FileMode) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, root string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, args...)...)
	if data, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, data)
	}
}

func assertFileContains(t *testing.T, path, value string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), value) {
		t.Errorf("%s does not contain %q:\n%s", path, value, data)
	}
}

func assertFileEquals(t *testing.T, path string, want []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, want) {
		t.Errorf("%s = %q, want %q", path, data, want)
	}
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s still exists (error %v)", path, err)
	}
}

func assertManifest(t *testing.T, root string, want identity) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, manifestName))
	if err != nil {
		t.Fatal(err)
	}
	var got identity
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("manifest = %#v, want %#v", got, want)
	}
}

func workspaceSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snapshot := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == filepath.Join(root, ".git") {
			return filepath.SkipDir
		}
		if path == root || entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		snapshot[filepath.ToSlash(relative)] = fmt.Sprintf("%o:%s", info.Mode().Perm(), data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}
