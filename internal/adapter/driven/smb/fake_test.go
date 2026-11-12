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
// implied by the paths, entries of other types, links the share follows as
// the library does, by opening their target under its own name, and
// scripted errors per operation and path.
type fakeShare struct {
	mu     sync.Mutex
	files  map[string]string
	others map[string]fs.FileMode
	links  map[string]string
	errs   map[string]error
	mounts int
	closes int
	listed []string
	// block makes a read return the first half of a file, then wait for the
	// context of the mount.
	block bool
	// stall makes the close of a file wait forever, as a stalled server.
	stall bool
	ctx   context.Context
}

func newFakeShare() *fakeShare {
	return &fakeShare{files: map[string]string{}, others: map[string]fs.FileMode{}, links: map[string]string{}, errs: map[string]error{}}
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

// resolve follows the links on the way to name.
func (f *fakeShare) resolve(name string) string {
	for range 8 {
		segments := strings.Split(name, "/")
		followed := false
		for i := range segments {
			if target, ok := f.links[strings.Join(segments[:i+1], "/")]; ok {
				name = path.Join(append([]string{target}, segments[i+1:]...)...)
				followed = true
				break
			}
		}
		if !followed {
			return name
		}
	}
	return name
}

func (f *fakeShare) isDir(name string) bool {
	for full := range f.files {
		if name == "" || strings.HasPrefix(full, name+"/") {
			return true
		}
	}
	for full := range f.others {
		if strings.HasPrefix(full, name+"/") {
			return true
		}
	}
	return false
}

func (f *fakeShare) Open(name string) (file, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errs["open "+name]; err != nil {
		return nil, err
	}
	name = f.resolve(name)
	opened := &fakeFile{share: f, name: name, Reader: strings.NewReader(""), info: fakeInfo{name: path.Base(name)}}
	if mode, ok := f.others[name]; ok {
		opened.info.mode = mode
		return opened, nil
	}
	if f.isDir(name) {
		opened.info.mode, opened.dir = fs.ModeDir|0o755, true
		return opened, nil
	}
	content, ok := f.files[name]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	opened.info.size, opened.info.mode = int64(len(content)), 0o644
	opened.Reader, opened.readErr = strings.NewReader(content), f.errs["read "+name]
	if f.block {
		opened.Reader, opened.ctx = strings.NewReader(content[:len(content)/2]), f.ctx
	}
	return opened, nil
}

func (f *fakeShare) readdir(name string) ([]fs.FileInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed = append(f.listed, name)
	if err := f.errs["list "+name]; err != nil {
		return nil, err
	}
	children := map[string]fs.FileInfo{}
	add := func(full string, leaf fs.FileInfo) {
		rest := full
		if name != "" {
			var ok bool
			if rest, ok = strings.CutPrefix(full, name+"/"); !ok {
				return
			}
		}
		child, _, nested := strings.Cut(rest, "/")
		if nested {
			children[child] = fakeInfo{name: child, mode: fs.ModeDir | 0o755}
		} else if leaf != nil {
			children[child] = leaf
		}
	}
	for full, content := range f.files {
		add(full, fakeInfo{name: path.Base(full), size: int64(len(content)), mode: 0o644})
	}
	for full, mode := range f.others {
		add(full, fakeInfo{name: path.Base(full), mode: mode})
	}
	for full := range f.links {
		add(full, fakeInfo{name: path.Base(full), mode: fs.ModeSymlink})
	}
	var entries []fs.FileInfo
	for _, info := range children {
		entries = append(entries, info)
	}
	return entries, nil
}

type fakeFile struct {
	*strings.Reader
	share   *fakeShare
	name    string
	dir     bool
	info    fakeInfo
	readErr error
	ctx     context.Context
}

func (f *fakeFile) Name() string { return f.name }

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

func (f *fakeFile) Readdir(int) ([]fs.FileInfo, error) {
	if !f.dir {
		return nil, &fs.PathError{Op: "readdir", Path: f.name, Err: fs.ErrInvalid}
	}
	return f.share.readdir(f.name)
}

func (f *fakeFile) Close() error {
	if !f.dir && f.share.stall {
		select {}
	}
	return nil
}

func (f *fakeFile) Stat() (fs.FileInfo, error) { return f.info, nil }
