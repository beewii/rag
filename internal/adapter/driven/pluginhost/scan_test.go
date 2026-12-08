package pluginhost

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeExecutable(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestScanKeepsOnlyEligibleExecutables(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "plugins")
	sibling := filepath.Join(parent, "plugins-evil")
	for _, path := range []string{dir, sibling, filepath.Join(dir, "subdir")} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExecutable(t, filepath.Join(dir, "good"), 0o755)
	writeExecutable(t, filepath.Join(dir, "versioned-1"), 0o755)
	writeExecutable(t, filepath.Join(dir, "data"), 0o644)
	writeExecutable(t, filepath.Join(dir, "group-writable"), 0o775)
	writeExecutable(t, filepath.Join(dir, "other-writable"), 0o757)
	writeExecutable(t, filepath.Join(dir, "Bad_Name"), 0o755)
	writeExecutable(t, filepath.Join(sibling, "outside"), 0o755)
	writeExecutable(t, filepath.Join(dir, "subdir", "nested"), 0o755)
	for link, target := range map[string]string{
		"inside":         filepath.Join(dir, "versioned-1"),
		"outside":        filepath.Join(sibling, "outside"),
		"outside-parent": filepath.Join(parent, "plugins-evil", "outside"),
		"nested":         filepath.Join(dir, "subdir", "nested"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}

	var logs bytes.Buffer
	root, candidates, err := scan(dir, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if root != dir {
		t.Fatalf("root = %q, want %q", root, dir)
	}
	got := map[string]string{}
	for _, found := range candidates {
		got[found.name] = found.path
	}
	want := map[string]string{
		"good":        filepath.Join(dir, "good"),
		"inside":      filepath.Join(dir, "versioned-1"),
		"versioned-1": filepath.Join(dir, "versioned-1"),
	}
	if len(got) != len(want) {
		t.Fatalf("candidates = %v, want %v\n%s", got, want, logs.String())
	}
	for name, path := range want {
		if got[name] != path {
			t.Fatalf("candidate %q = %q, want %q", name, got[name], path)
		}
	}
	for _, skipped := range []string{"subdir", "data", "group-writable", "other-writable", "Bad_Name", "outside", "outside-parent", "nested"} {
		if !bytes.Contains(logs.Bytes(), []byte("file="+skipped+" ")) {
			t.Errorf("no warning for %q:\n%s", skipped, logs.String())
		}
	}
}

func TestScanMissingDirectory(t *testing.T) {
	_, _, err := scan(filepath.Join(t.TempDir(), "missing"), slog.New(slog.DiscardHandler))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error = %v, want fs.ErrNotExist", err)
	}
}

func TestCheckDirectoryRefusesAWritableAncestor(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "plugins")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkDirectory(dir); err != nil {
		t.Fatalf("private ancestors: %v", err)
	}
	for mode, refused := range map[os.FileMode]bool{0o777: true, 0o777 | os.ModeSticky: false} {
		if err := os.Chmod(parent, mode); err != nil {
			t.Fatal(err)
		}
		if err := checkDirectory(dir); (err != nil) != refused {
			t.Fatalf("ancestor mode %v: error = %v, want refused=%v", mode, err, refused)
		}
	}
	_ = os.Chmod(parent, 0o700)
}

func TestScanRefusesALinkInAParentOthersCanWrite(t *testing.T) {
	trusted := filepath.Join(t.TempDir(), "plugins")
	if err := os.Mkdir(trusted, 0o755); err != nil {
		t.Fatal(err)
	}
	shared := t.TempDir()
	link := filepath.Join(shared, "plugins")
	if err := os.Symlink(trusted, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := scan(link, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("private parent: %v", err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(shared, 0o700) }()
	if _, _, err := scan(link, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("a link in a parent others can write was followed")
	}
}

func TestScanRefusesALinkHopInADirectoryOthersCanWrite(t *testing.T) {
	trusted := filepath.Join(t.TempDir(), "plugins")
	if err := os.Mkdir(trusted, 0o755); err != nil {
		t.Fatal(err)
	}
	shared := t.TempDir()
	if err := os.Symlink(trusted, filepath.Join(shared, "middle")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "plugins")
	if err := os.Symlink(filepath.Join(shared, "middle"), link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := scan(link, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("private chain: %v", err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(shared, 0o700) }()
	if _, _, err := scan(link, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("a link hop in a directory others can write was followed")
	}
}

// A link target with ".." resolves its links first: "shared/d/../plugins"
// is the parent of where shared/d points, not shared/plugins.
func TestScanResolvesDotDotAfterTheLink(t *testing.T) {
	base := t.TempDir()
	shared := filepath.Join(base, "shared")
	elsewhere := filepath.Join(base, "elsewhere")
	for _, dir := range []string{shared, filepath.Join(shared, "plugins"), filepath.Join(elsewhere, "inner"), filepath.Join(elsewhere, "plugins")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExecutable(t, filepath.Join(elsewhere, "plugins", "real"), 0o755)
	if err := os.Symlink(filepath.Join(elsewhere, "inner"), filepath.Join(shared, "d")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "configured")
	if err := os.Symlink("shared/d/../plugins", link); err != nil {
		t.Fatal(err)
	}
	root, candidates, err := scan(link, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if root != filepath.Join(elsewhere, "plugins") || len(candidates) != 1 || candidates[0].name != "real" {
		t.Fatalf("root=%q candidates=%v", root, candidates)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(shared, 0o755) }()
	if _, _, err := scan(link, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("a link held by a directory others can write was followed")
	}
}

func TestResolveRefusesAFileFollowedByDotDot(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(base, "file"), 0o644)
	if _, err := resolveChecked(filepath.Join(base, "file") + "/../plugins"); err == nil {
		t.Fatal("file/../plugins resolved")
	}
}

func TestTrustedOwner(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !trustedOwner(info) {
		t.Fatal("a directory of the running account is not trusted")
	}
	if root, err := os.Stat("/"); err != nil || !trustedOwner(root) {
		t.Fatalf("the root directory is not trusted: %v", err)
	}
}

func TestTrustedOwnerOfALink(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("/", link); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if !trustedOwner(info) {
		t.Fatal("a link of the running account is not trusted")
	}
}

// A link must point straight at a file in the directory: a hop elsewhere
// could be repointed by another account at a plugin that would then receive
// the variables of the link's name.
func TestInspectAcceptsOnlyADirectLink(t *testing.T) {
	dir := t.TempDir()
	elsewhere := t.TempDir()
	writeExecutable(t, filepath.Join(dir, "billing"), 0o755)
	for link, target := range map[string]string{
		"relative": "billing",
		"absolute": filepath.Join(dir, "billing"),
		"through":  filepath.Join(elsewhere, "hop"),
		"chained":  "relative",
		// The kernel stops at missing, so the link dangles; cleaning it
		// first would name billing.
		"unclean": "missing/../billing",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "billing"), filepath.Join(elsewhere, "hop")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"relative", "absolute"} {
		if found, err := inspect(dir, name); err != nil || found.path != filepath.Join(dir, "billing") {
			t.Errorf("inspect(%q) = %+v, %v", name, found, err)
		}
	}
	for name, want := range map[string]string{"through": "outside the plugins directory", "chained": "points at another link", "unclean": "not a clean path"} {
		if _, err := inspect(dir, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("inspect(%q) error = %v, want %q", name, err, want)
		}
	}
}
