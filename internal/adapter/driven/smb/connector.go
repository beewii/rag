package smb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
)

// maxPathLength bounds a path in the share, as SMB does in UTF-16 units.
const maxPathLength = 32767

var (
	errNotSMB     = errors.New("not an SMB source with an SMB credential")
	errPageLength = fmt.Errorf("smb discover: the page length must be between 1 and %d", domain.MaxPageLength)
	errCursor     = errors.New("smb discover: the cursor is not one of this source")
	errItem       = errors.New("smb open: the item is not a file below the source directory")
)

// share is what the connector reads of one mounted share: the SMB session of
// one call, or an in-memory tree in the tests. Paths use "/" and are relative
// to the share.
type share interface {
	ReadDir(name string) ([]fs.FileInfo, error)
	Open(name string) (file, error)
	// close ends the session and its connection.
	close()
}

type file interface {
	io.ReadCloser
	Stat() (fs.FileInfo, error)
}

// Connector reaches SMB file shares. It holds no credential and no session:
// each call mounts the share with the credential it receives.
type Connector struct {
	mount func(ctx context.Context, location domain.SMBLocation, account domain.SMBCredential) (share, error)
}

var _ driven.Connector = (*Connector)(nil)

// New builds the connector over the dialer of the network policy.
// dialTimeout bounds each connection attempt.
func New(policy netguard.Policy, dialTimeout time.Duration) (*Connector, error) {
	if dialTimeout <= 0 {
		return nil, errors.New("smb connector needs a positive dial timeout")
	}
	return &Connector{mount: dialer{policy: policy, timeout: dialTimeout}.mount}, nil
}

// Capabilities declares no optional capability: see the package
// documentation.
func (c *Connector) Capabilities() domain.Capabilities { return domain.Capabilities{} }

// Test lists the source directory and opens the first file below it.
func (c *Connector) Test(ctx context.Context, source domain.Source, secret domain.Credential) domain.TestOutcome {
	location, account, err := smbSource(source, secret)
	if err != nil {
		return domain.TestFailed
	}
	mounted, err := c.mount(ctx, location, account)
	if err != nil {
		return classify(err)
	}
	defer mounted.close()
	files, err := walk(mounted, root(location), "", 1)
	if err != nil {
		return classify(err)
	}
	if len(files) == 0 {
		return domain.TestSucceeded
	}
	opened, err := mounted.Open(files[0].path)
	if err != nil {
		return classify(err)
	}
	_ = opened.Close()
	return domain.TestSucceeded
}

// Discover returns one page of the files below the source directory.
func (c *Connector) Discover(ctx context.Context, source domain.Source, secret domain.Credential, cursor string, limit int) (domain.Page, error) {
	if limit < 1 || limit > domain.MaxPageLength {
		return domain.Page{}, errPageLength
	}
	location, account, err := smbSource(source, secret)
	if err != nil {
		return domain.Page{}, fmt.Errorf("smb discover: %w", err)
	}
	dir := root(location)
	after := ""
	if cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || !below(dir, string(decoded)) {
			return domain.Page{}, errCursor
		}
		after = string(decoded)
	}
	mounted, err := c.mount(ctx, location, account)
	if err != nil {
		return domain.Page{}, failure(ctx, "discover", err)
	}
	defer mounted.close()
	// One file more than the page tells whether another page follows.
	files, err := walk(mounted, dir, after, limit+1)
	if err != nil {
		return domain.Page{}, failure(ctx, "discover", err)
	}
	var page domain.Page
	if len(files) > limit {
		files = files[:limit]
		page.Next = base64.RawURLEncoding.EncodeToString([]byte(files[limit-1].path))
	}
	for _, found := range files {
		page.Items = append(page.Items, item(dir, found))
	}
	return page, nil
}

// Open streams the file at itemID.
func (c *Connector) Open(ctx context.Context, source domain.Source, secret domain.Credential, itemID string) (io.ReadCloser, error) {
	location, account, err := smbSource(source, secret)
	if err != nil {
		return nil, fmt.Errorf("smb open: %w", err)
	}
	if !below(root(location), itemID) {
		return nil, errItem
	}
	mounted, err := c.mount(ctx, location, account)
	if err != nil {
		return nil, failure(ctx, "open", err)
	}
	opened, err := mounted.Open(itemID)
	if err != nil {
		mounted.close()
		return nil, failure(ctx, "open", err)
	}
	info, err := opened.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = opened.Close()
		mounted.close()
		if err != nil {
			return nil, failure(ctx, "open", err)
		}
		return nil, errItem
	}
	return &reader{ctx: ctx, file: opened, share: mounted}, nil
}

func smbSource(source domain.Source, secret domain.Credential) (domain.SMBLocation, domain.SMBCredential, error) {
	if source.Provider != domain.ProviderSMB || source.SMB == nil || secret.Provider != domain.ProviderSMB || secret.SMB == nil {
		return domain.SMBLocation{}, domain.SMBCredential{}, errNotSMB
	}
	return *source.SMB, *secret.SMB, nil
}

// root is the directory of the source in the share, "" for the share root.
func root(location domain.SMBLocation) string {
	if cleaned := path.Clean(location.Path); cleaned != "." {
		return cleaned
	}
	return ""
}

// below accepts the path of a file in the share below dir: relative, made
// of plain names only, and at most maxPathLength long.
func below(dir, name string) bool {
	if name == "" || len(name) > maxPathLength || !utf8.ValidString(name) {
		return false
	}
	for _, segment := range strings.Split(name, "/") {
		if !plainName(segment) {
			return false
		}
	}
	return dir == "" || strings.HasPrefix(name, dir+"/")
}

// plainName refuses a name that is empty, climbs, or carries a separator or
// an alternate data stream.
func plainName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\:`)
}

// found is a regular file a walk returned.
type found struct {
	path string
	info fs.FileInfo
}

// walk returns at most limit regular files below dir, in the order of a
// depth-first walk with each directory sorted by name, after the file at
// after when it is set. It skips every directory the walk has passed, so a
// page costs the directories that lead to its files, not the whole tree.
func walk(mounted share, dir, after string, limit int) ([]found, error) {
	var files []found
	var visit func(dir string) error
	visit = func(dir string) error {
		entries, err := mounted.ReadDir(dir)
		if err != nil {
			return err
		}
		// Sorted here as well, so that the order never depends on the server.
		names := make(map[string]fs.FileInfo, len(entries))
		for _, entry := range entries {
			if plainName(entry.Name()) {
				names[entry.Name()] = entry
			}
		}
		for _, name := range sortedKeys(names) {
			if len(files) == limit {
				return nil
			}
			entry, child := names[name], name
			if dir != "" {
				child = dir + "/" + name
			}
			switch {
			case entry.Mode().Type() == fs.ModeDir:
				if after != "" && order(child, after) < 0 && !strings.HasPrefix(after, child+"/") {
					continue
				}
				if err := visit(child); err != nil {
					return err
				}
			case entry.Mode().IsRegular():
				if after == "" || order(child, after) > 0 {
					files = append(files, found{path: child, info: entry})
				}
			}
		}
		return nil
	}
	if err := visit(dir); err != nil {
		return nil, err
	}
	return files, nil
}

// order compares two paths in the order of the walk: name by name.
func order(a, b string) int {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if c := strings.Compare(as[i], bs[i]); c != 0 {
			return c
		}
	}
	return len(as) - len(bs)
}

func sortedKeys(entries map[string]fs.FileInfo) []string {
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func item(dir string, found found) domain.Item {
	modified := found.info.ModTime().UTC()
	relative := found.path
	if dir != "" {
		relative = strings.TrimPrefix(found.path, dir+"/")
	}
	return domain.Item{
		ID:         found.path,
		Name:       found.info.Name(),
		Path:       relative,
		Size:       found.info.Size(),
		ModifiedAt: modified,
		Version:    fmt.Sprintf("%s %d", modified.Format(time.RFC3339Nano), found.info.Size()),
	}
}

// reader owns the file and the session of one read, and classifies their
// errors, which may name the server or the path.
type reader struct {
	ctx   context.Context
	file  file
	share share
	once  sync.Once
	err   error
}

func (r *reader) Read(p []byte) (int, error) {
	n, err := r.file.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = failure(r.ctx, "read", err)
	}
	return n, err
}

func (r *reader) Close() error {
	r.once.Do(func() {
		if err := r.file.Close(); err != nil {
			r.err = failure(r.ctx, "read", err)
		}
		r.share.close()
	})
	return r.err
}
