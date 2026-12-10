package smb

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
)

// maxPathLength bounds a path in the share, in UTF-16 code units as SMB
// counts them.
const maxPathLength = 32767

// cursorTagLength is the length of the tag that binds a cursor to its
// source.
const cursorTagLength = 8

var (
	errNotSMB     = errors.New("not an SMB source with an SMB credential")
	errPageLength = fmt.Errorf("smb discover: the page length must be between 1 and %d", domain.MaxPageLength)
	errCursor     = fmt.Errorf("smb discover: %w: the cursor is not one of this source", domain.ErrCursorRefused)
	errItem       = errors.New("smb open: the item is not a file below the source directory")
	// errLink reports a path reached through a link. The library follows a
	// link the server reports by opening its target, under another name.
	errLink = errors.New("link on the path")
)

// share is what the connector reads of one mounted share: the SMB session of
// one call, or an in-memory tree in the tests. Paths use "/" and are relative
// to the share.
type share interface {
	Open(name string) (file, error)
	// close ends the session and its connection, and every handle with them.
	close()
}

// file is an open file or directory. Name is the path it was opened at, in
// either separator.
type file interface {
	io.ReadCloser
	Name() string
	Stat() (fs.FileInfo, error)
	Readdir(n int) ([]fs.FileInfo, error)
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
func (c *Connector) Test(ctx context.Context, _ domain.Scope, source domain.Source, secret domain.Credential) domain.TestOutcome {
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
	// The end of the session closes the file.
	if _, err := openAt(mounted, files[0].path); err != nil {
		return classify(err)
	}
	return domain.TestSucceeded
}

// Discover returns one page of the files below the source directory.
func (c *Connector) Discover(ctx context.Context, _ domain.Scope, source domain.Source, secret domain.Credential, cursor string, limit int) (domain.Page, error) {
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
		if after, err = decodeCursor(location, cursor); err != nil {
			return domain.Page{}, err
		}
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
		page.Next = encodeCursor(location, files[limit-1].path)
	}
	for _, found := range files {
		page.Items = append(page.Items, item(dir, found))
	}
	return page, nil
}

// Open streams the file at itemID.
func (c *Connector) Open(ctx context.Context, _ domain.Scope, source domain.Source, secret domain.Credential, itemID string) (io.ReadCloser, error) {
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
	opened, err := openAt(mounted, itemID)
	if errors.Is(err, errLink) {
		mounted.close()
		return nil, errItem
	}
	if err != nil {
		mounted.close()
		return nil, failure(ctx, "open", err)
	}
	info, err := opened.Stat()
	if err != nil || !info.Mode().IsRegular() {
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
	if name == "" || !utf8.ValidString(name) || utf16Length(name) > maxPathLength {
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

func utf16Length(value string) int {
	length := 0
	for _, r := range value {
		length += utf16.RuneLen(r)
	}
	return length
}

// openAt opens name, and refuses a handle the library opened under another
// name: it reached name through a link, which may lead anywhere. A refused
// handle is left to the end of the session, which every caller then ends.
func openAt(mounted share, name string) (file, error) {
	opened, err := mounted.Open(name)
	if err != nil {
		return nil, err
	}
	if strings.ReplaceAll(opened.Name(), `\`, "/") != name {
		return nil, errLink
	}
	return opened, nil
}

// encodeCursor binds the path of the last file of a page to the source: the
// share and the directory of the location it was walked in.
func encodeCursor(location domain.SMBLocation, last string) string {
	tag := cursorTag(location)
	return base64.RawURLEncoding.EncodeToString(append(tag[:], last...))
}

func decodeCursor(location domain.SMBLocation, cursor string) (string, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	tag := cursorTag(location)
	if err != nil || len(decoded) <= cursorTagLength || string(decoded[:cursorTagLength]) != string(tag[:]) {
		return "", errCursor
	}
	after := string(decoded[cursorTagLength:])
	if !below(root(location), after) {
		return "", errCursor
	}
	return after, nil
}

func cursorTag(location domain.SMBLocation) [cursorTagLength]byte {
	sum := sha256.Sum256([]byte(strings.Join([]string{location.Host, strconv.Itoa(location.Port), location.Share, root(location)}, "\x00")))
	return [cursorTagLength]byte(sum[:cursorTagLength])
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
// The path bound also bounds its depth.
func walk(mounted share, dir, after string, limit int) ([]found, error) {
	var files []found
	var visit func(dir string) error
	visit = func(dir string) error {
		entries, err := list(mounted, dir)
		if err != nil {
			return err
		}
		names := make(map[string]fs.FileInfo, len(entries))
		for _, entry := range entries {
			if plainName(entry.Name()) {
				names[entry.Name()] = entry
			}
		}
		// Sorted here, so that the order never depends on the server.
		sorted := make([]string, 0, len(names))
		for name := range names {
			sorted = append(sorted, name)
		}
		slices.Sort(sorted)
		for _, name := range sorted {
			if len(files) == limit {
				return nil
			}
			entry, child := names[name], name
			if dir != "" {
				child = dir + "/" + name
			}
			if utf16Length(child) > maxPathLength {
				continue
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

func list(mounted share, dir string) ([]fs.FileInfo, error) {
	opened, err := openAt(mounted, dir)
	if err != nil {
		return nil, err
	}
	defer opened.Close()
	return opened.Readdir(-1)
}

// order compares two paths in the order of the walk: name by name.
func order(a, b string) int {
	return slices.Compare(strings.Split(a, "/"), strings.Split(b, "/"))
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

// reader owns the file and the session of one read, and classifies its
// errors, which may name the server or the path.
type reader struct {
	ctx   context.Context
	file  file
	share share
	once  sync.Once
}

func (r *reader) Read(p []byte) (int, error) {
	n, err := r.file.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = failure(r.ctx, "read", err)
	}
	return n, err
}

// Close ends the session without closing the file first: the end of the
// connection closes the file too, and a stalled server cannot hold it.
func (r *reader) Close() error {
	r.once.Do(r.share.close)
	return nil
}
