package smb

import (
	"context"
	"io"
	"io/fs"
	"net/netip"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// loopback is the policy of the tests: development, with the loopback
// networks listed, as an operator lists them to reach a local server.
var loopback = netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}

var testModified = time.Date(2026, 11, 2, 9, 30, 0, 123456789, time.UTC)

func newConnector(t *testing.T, policy netguard.Policy) *Connector {
	t.Helper()
	connector, err := New(policy, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return connector
}

// fakeInfo is the metadata of one fake entry.
type fakeInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (i fakeInfo) Name() string       { return i.name }
func (i fakeInfo) Size() int64        { return i.size }
func (i fakeInfo) Mode() fs.FileMode  { return i.mode }
func (i fakeInfo) ModTime() time.Time { return testModified }
func (i fakeInfo) IsDir() bool        { return i.mode.IsDir() }
func (i fakeInfo) Sys() any           { return nil }

// fakeShare is an in-memory share: files and their content, directories
// implied by the paths, entries of other types, and scripted errors per
// operation and path.
type fakeShare struct {
	mu     sync.Mutex
	files  map[string]string
	others map[string]fs.FileMode
	errs   map[string]error
	mounts int
	closes int
	listed []string
	// block, when set, makes a read of a file return its first half, then
	// wait for the context of its mount.
	block bool
	ctx   context.Context
}

func newFakeShare() *fakeShare {
	return &fakeShare{files: map[string]string{}, others: map[string]fs.FileMode{}, errs: map[string]error{}}
}

// connector returns a connector that mounts this share.
func (f *fakeShare) connector(t *testing.T) *Connector {
	connector := newConnector(t, loopback)
	connector.mount = func(ctx context.Context, _ domain.SMBLocation, _ domain.SMBCredential) (share, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.mounts++
		f.ctx = ctx
		if err := f.errs["mount"]; err != nil {
			return nil, err
		}
		return f, nil
	}
	return connector
}

func (f *fakeShare) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closes++
}

func (f *fakeShare) ReadDir(name string) ([]fs.FileInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed = append(f.listed, name)
	if err := f.errs["list "+name]; err != nil {
		return nil, err
	}
	children := map[string]fs.FileInfo{}
	found := name == ""
	add := func(full string, info func(child string, nested bool) fs.FileInfo) {
		rest, ok := strings.CutPrefix(full, name+"/")
		if name == "" {
			rest, ok = full, true
		}
		if !ok {
			return
		}
		found = true
		child, _, nested := strings.Cut(rest, "/")
		children[child] = info(child, nested)
	}
	for full, content := range f.files {
		add(full, func(child string, nested bool) fs.FileInfo {
			if nested {
				return fakeInfo{name: child, mode: fs.ModeDir | 0o755}
			}
			return fakeInfo{name: child, size: int64(len(content)), mode: 0o644}
		})
	}
	for full, mode := range f.others {
		add(full, func(child string, nested bool) fs.FileInfo {
			if nested {
				return fakeInfo{name: child, mode: fs.ModeDir | 0o755}
			}
			return fakeInfo{name: child, mode: mode}
		})
	}
	if !found {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	var entries []fs.FileInfo
	for _, info := range children {
		entries = append(entries, info)
	}
	return entries, nil
}

func (f *fakeShare) Open(name string) (file, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errs["open "+name]; err != nil {
		return nil, err
	}
	if mode, ok := f.others[name]; ok {
		return &fakeFile{info: fakeInfo{name: path.Base(name), mode: mode}, Reader: strings.NewReader("")}, nil
	}
	content, ok := f.files[name]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	opened := &fakeFile{info: fakeInfo{name: path.Base(name), size: int64(len(content)), mode: 0o644}, Reader: strings.NewReader(content), readErr: f.errs["read "+name]}
	if f.block {
		opened.Reader = strings.NewReader(content[:len(content)/2])
		opened.ctx = f.ctx
	}
	return opened, nil
}

type fakeFile struct {
	*strings.Reader
	info    fakeInfo
	readErr error
	ctx     context.Context
	closed  int
}

func (f *fakeFile) Read(p []byte) (int, error) {
	if f.readErr != nil {
		return 0, f.readErr
	}
	n, err := f.Reader.Read(p)
	if err == io.EOF && f.ctx != nil {
		<-f.ctx.Done()
		return n, f.ctx.Err()
	}
	return n, err
}

func (f *fakeFile) Close() error {
	f.closed++
	return nil
}

func (f *fakeFile) Stat() (fs.FileInfo, error) { return f.info, nil }
