package smb

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	smb2 "github.com/cloudsoda/go-smb2"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
)

const (
	testHost     = "files.canary.example"
	testShare    = "canary-share"
	testUser     = "canary-user"
	testPassword = "canary-password"
)

func source(dir string) domain.Source {
	return domain.Source{
		ID:       "11111111-2222-4333-8444-555555555555",
		Provider: domain.ProviderSMB,
		Name:     "Files",
		SMB:      &domain.SMBLocation{Host: testHost, Port: 445, Share: testShare, Path: dir},
		State:    domain.StateActive,
	}
}

func credential() domain.Credential {
	return domain.Credential{Provider: domain.ProviderSMB, SMB: &domain.SMBCredential{Username: testUser, Password: testPassword}}
}

func TestNewRefusesANonPositiveDialTimeout(t *testing.T) {
	for _, timeout := range []time.Duration{0, -time.Second} {
		if _, err := New(loopback, timeout); err == nil {
			t.Errorf("New(%v) succeeded", timeout)
		}
	}
}

func TestCapabilitiesDeclareNothing(t *testing.T) {
	if got := newConnector(t, loopback).Capabilities(); got != (domain.Capabilities{}) {
		t.Fatalf("capabilities = %+v, want none", got)
	}
}

func TestTestClassifiesTheAnswer(t *testing.T) {
	denied := &fs.PathError{Op: "open", Path: "docs/" + testShare, Err: os.ErrPermission}
	cases := []struct {
		name  string
		files map[string]string
		errs  map[string]error
		want  domain.TestOutcome
		// opened is whether the test opened the first file.
		opened bool
	}{
		{name: "readable file", files: map[string]string{"docs/b/a.txt": "alpha"}, want: domain.TestSucceeded},
		{name: "tree without a file", files: map[string]string{}, errs: map[string]error{}, want: domain.TestSucceeded},
		{name: "logon refused", errs: map[string]error{"mount": &smb2.ResponseError{Code: statusLogonFailure}}, want: domain.TestCredentialRefused},
		{name: "account disabled", errs: map[string]error{"mount": &smb2.ResponseError{Code: statusAccountDisabled}}, want: domain.TestCredentialRefused},
		{name: "missing share", errs: map[string]error{"mount": &smb2.ResponseError{Code: statusBadNetworkName}}, want: domain.TestLocationMissing},
		{name: "share denied", errs: map[string]error{"mount": os.ErrPermission}, want: domain.TestPermissionMissing},
		{name: "listing denied", files: map[string]string{"docs/a.txt": "alpha"}, errs: map[string]error{"list docs": denied}, want: domain.TestPermissionMissing},
		{name: "missing directory", files: map[string]string{"other/a.txt": "alpha"}, want: domain.TestLocationMissing},
		{name: "not a directory", errs: map[string]error{"list docs": &smb2.ResponseError{Code: statusNotADirectory}}, want: domain.TestLocationMissing},
		{name: "read denied", files: map[string]string{"docs/a.txt": "alpha"}, errs: map[string]error{"open docs/a.txt": denied}, want: domain.TestPermissionMissing},
		{name: "connection lost", errs: map[string]error{"mount": &smb2.TransportError{Err: io.EOF}}, want: domain.TestUnreachable},
		{name: "broken answer", errs: map[string]error{"mount": &smb2.InvalidResponseError{Message: "broken"}}, want: domain.TestFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeShare()
			for name, content := range tc.files {
				fake.files[name] = content
			}
			if tc.files == nil {
				fake.files["docs/x.txt"] = "x"
			}
			for key, err := range tc.errs {
				fake.errs[key] = err
			}
			if tc.name == "tree without a file" {
				fake.others["docs/sub/link"] = fs.ModeSymlink
			}
			if got := fake.connector(t).Test(context.Background(), domain.Scope{}, source("docs"), credential()); got != tc.want {
				t.Fatalf("outcome = %s, want %s", got, tc.want)
			}
			if fake.mounts != 1 || (fake.errs["mount"] == nil && fake.closes != 1) {
				t.Fatalf("mounts = %d, closes = %d", fake.mounts, fake.closes)
			}
		})
	}
}

func TestTestRefusesBeforeAnyMount(t *testing.T) {
	s3 := domain.Source{Provider: domain.ProviderS3, S3: &domain.S3Location{Endpoint: "https://s3.example", Bucket: "bucket"}}
	cases := map[string]struct {
		source domain.Source
		secret domain.Credential
	}{
		"S3 source":          {s3, credential()},
		"S3 credential":      {source(""), domain.Credential{Provider: domain.ProviderS3, S3: &domain.S3Credential{AccessKeyID: "a", SecretAccessKey: "b"}}},
		"missing credential": {source(""), domain.Credential{Provider: domain.ProviderSMB}},
	}
	for name, tc := range cases {
		fake := newFakeShare()
		if got := fake.connector(t).Test(context.Background(), domain.Scope{}, tc.source, tc.secret); got != domain.TestFailed || fake.mounts != 0 {
			t.Errorf("%s: outcome = %s, mounts = %d", name, got, fake.mounts)
		}
	}
}

// listen accepts connections on loopback and runs serve on each.
func listen(t *testing.T, serve func(net.Conn)) (host string, port int, accepted func() int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	count := make(chan int, 1)
	count <- 0
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			count <- <-count + 1
			go func() {
				defer conn.Close()
				serve(conn)
			}()
		}
	}()
	address := listener.Addr().(*net.TCPAddr)
	return "127.0.0.1", address.Port, func() int { n := <-count; count <- n; return n }
}

func at(host string, port int) domain.Source {
	item := source("")
	item.SMB.Host, item.SMB.Port = host, port
	return item
}

func TestTestDialsThroughTheGuard(t *testing.T) {
	host, port, accepted := listen(t, func(net.Conn) {})
	if got := newConnector(t, netguard.Policy{}).Test(context.Background(), domain.Scope{}, at(host, port), credential()); got != domain.TestAddressRefused {
		t.Fatalf("unlisted loopback: outcome = %s", got)
	}
	if got := accepted(); got != 0 {
		t.Fatalf("the server accepted %d connections", got)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	if got := newConnector(t, loopback).Test(context.Background(), domain.Scope{}, at("127.0.0.1", closed), credential()); got != domain.TestUnreachable {
		t.Fatalf("closed port: outcome = %s", got)
	}

	host, port, _ = listen(t, func(conn net.Conn) { _, _ = conn.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n")) })
	if got := newConnector(t, loopback).Test(context.Background(), domain.Scope{}, at(host, port), credential()); got != domain.TestUnreachable && got != domain.TestFailed {
		t.Fatalf("not an SMB server: outcome = %s", got)
	}

	// A server that never answers: the deadline closes the connection.
	host, port, _ = listen(t, func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	if got := newConnector(t, loopback).Test(ctx, domain.Scope{}, at(host, port), credential()); got != domain.TestUnreachable {
		t.Fatalf("silent server: outcome = %s", got)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("the test took %v past its deadline", elapsed)
	}
}

func TestDiscoverRefusesBeforeAnyMount(t *testing.T) {
	fake := newFakeShare()
	connector := fake.connector(t)
	for _, limit := range []int{-1, 0, domain.MaxPageLength + 1} {
		if _, err := connector.Discover(context.Background(), domain.Scope{}, source("docs"), credential(), "", limit); !errors.Is(err, errPageLength) {
			t.Errorf("limit %d: err = %v", limit, err)
		}
	}
	location := *source("docs").SMB
	encode := func(value string) string { return encodeCursor(location, value) }
	elsewhere := location
	elsewhere.Share = "other"
	cursors := []string{
		"%%%", base64.RawURLEncoding.EncodeToString([]byte("docs/a.txt")), encode(""),
		encode("other/a.txt"), encode("docs/../a.txt"), encode("docs/a\\b"), encode("docs/a:b"), encode("docs"), encode("docs2/a.txt"),
		encodeCursor(elsewhere, "docs/a.txt"),
	}
	for _, cursor := range cursors {
		if _, err := connector.Discover(context.Background(), domain.Scope{}, source("docs"), credential(), cursor, 10); !errors.Is(err, errCursor) || !errors.Is(err, domain.ErrCursorRefused) {
			t.Errorf("cursor %q: err = %v", cursor, err)
		}
	}
	if _, err := connector.Discover(context.Background(), domain.Scope{}, domain.Source{Provider: domain.ProviderSMB}, credential(), "", 10); !errors.Is(err, errNotSMB) || !strings.HasPrefix(err.Error(), "smb discover: ") {
		t.Errorf("source without a location: err = %v", err)
	}
	if fake.mounts != 0 {
		t.Fatalf("mounts = %d", fake.mounts)
	}
}

// tree is a source directory with files at every depth, entries that are
// not regular files, and names that could leave it.
func tree() *fakeShare {
	fake := newFakeShare()
	for _, name := range []string{
		"docs/a.txt", "docs/b/c.txt", "docs/b/d/e.txt", "docs/b/f.txt", "docs/b.txt",
		"docs/g/h.txt", "docs/été/ノート.md", "docs/with space.txt", "outside.txt", "docs2/x.txt",
	} {
		fake.files[name] = "content of " + name
	}
	fake.others["docs/link"] = fs.ModeSymlink
	fake.others["docs/junction"] = fs.ModeDir | fs.ModeIrregular
	fake.others["docs/pipe"] = fs.ModeNamedPipe
	fake.others["docs/a:stream"] = 0o644
	fake.others[`docs/back\slash`] = 0o644
	fake.others["docs/empty/dir/.."] = 0o644
	return fake
}

// walkOrder is the order of the regular files of tree below docs.
var walkOrder = []string{"docs/a.txt", "docs/b/c.txt", "docs/b/d/e.txt", "docs/b/f.txt", "docs/b.txt", "docs/g/h.txt", "docs/with space.txt", "docs/été/ノート.md"}

func discoverPages(t *testing.T, connector *Connector, dir string, limit int) []domain.Item {
	t.Helper()
	var items []domain.Item
	cursor := ""
	for pages := 0; pages < 100; pages++ {
		page, err := connector.Discover(context.Background(), domain.Scope{}, source(dir), credential(), cursor, limit)
		if err != nil {
			t.Fatalf("limit %d: %v", limit, err)
		}
		if len(page.Items) > limit || (page.Next != "" && len(page.Items) != limit) {
			t.Fatalf("limit %d: page of %d items, next %q", limit, len(page.Items), page.Next)
		}
		items = append(items, page.Items...)
		if cursor = page.Next; cursor == "" {
			return items
		}
	}
	t.Fatal("discovery does not end")
	return nil
}

func ids(items []domain.Item) []string {
	var got []string
	for _, item := range items {
		got = append(got, item.ID)
	}
	return got
}

func TestDiscoverWalksTheRegularFilesInOrder(t *testing.T) {
	for _, limit := range []int{1, 2, 3, len(walkOrder), domain.MaxPageLength} {
		fake := tree()
		items := discoverPages(t, fake.connector(t), "docs", limit)
		if got := ids(items); !slices.Equal(got, walkOrder) {
			t.Fatalf("limit %d: files = %q\nwant %q", limit, got, walkOrder)
		}
		if fake.mounts != fake.closes {
			t.Fatalf("limit %d: mounts = %d, closes = %d", limit, fake.mounts, fake.closes)
		}
	}
	for _, dir := range []string{"docs/", "./docs", "docs//"} {
		if got := ids(discoverPages(t, tree().connector(t), dir, 3)); !slices.Equal(got, walkOrder) {
			t.Fatalf("directory %q: files = %q", dir, got)
		}
	}
	if got := ids(discoverPages(t, tree().connector(t), "", 100)); len(got) != len(walkOrder)+2 {
		t.Fatalf("share root: files = %q", got)
	}
}

func TestDiscoverMapsAFileToAnItem(t *testing.T) {
	page, err := tree().connector(t).Discover(context.Background(), domain.Scope{}, source("docs"), credential(), "", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := domain.Item{
		ID: "docs/b/c.txt", Name: "c.txt", Path: "b/c.txt", Size: int64(len("content of docs/b/c.txt")),
		ModifiedAt: testModified, Version: "2026-11-02T09:30:00.123456789Z 23",
	}
	if len(page.Items) != 2 || page.Items[1] != want {
		t.Fatalf("items = %+v, want second %+v", page.Items, want)
	}
}

func TestDiscoverResumesAfterItsCursor(t *testing.T) {
	fake := tree()
	connector := fake.connector(t)
	first, err := connector.Discover(context.Background(), domain.Scope{}, source("docs"), credential(), "", 3)
	if err != nil {
		t.Fatal(err)
	}
	// Changes between pages: a file before the cursor, the file of the
	// cursor removed, and a file after it.
	fake.files["docs/aa.txt"] = "new"
	delete(fake.files, "docs/b/d/e.txt")
	fake.files["docs/b/e.txt"] = "new"
	second, err := connector.Discover(context.Background(), domain.Scope{}, source("docs"), credential(), first.Next, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"docs/b/e.txt", "docs/b/f.txt", "docs/b.txt", "docs/g/h.txt", "docs/with space.txt", "docs/été/ノート.md"}
	if got := ids(second.Items); !slices.Equal(got, want) || second.Next != "" {
		t.Fatalf("second page = %q, next %q\nwant %q", got, second.Next, want)
	}
	fake.listed = nil
	if _, err := connector.Discover(context.Background(), domain.Scope{}, source("docs"), credential(), first.Next, 1); err != nil {
		t.Fatal(err)
	}
	// The walk lists the directories that lead to the cursor and after it,
	// never one it has passed.
	if slices.Contains(fake.listed, "docs/a") || fake.listed[0] != "docs" || fake.listed[1] != "docs/b" {
		t.Fatalf("listed = %q", fake.listed)
	}
}

func TestDiscoverReturnsNoPartialPage(t *testing.T) {
	fake := tree()
	fake.errs["list docs/g"] = &fs.PathError{Op: "open", Path: "docs/g", Err: os.ErrPermission}
	page, err := fake.connector(t).Discover(context.Background(), domain.Scope{}, source("docs"), credential(), "", 100)
	if err == nil || err.Error() != "smb discover: permission_missing" || len(page.Items) != 0 || page.Next != "" {
		t.Fatalf("page = %+v, err = %v", page, err)
	}
	if fake.closes != 1 {
		t.Fatalf("closes = %d", fake.closes)
	}
}

func TestDiscoverBindsItsCursorToTheSource(t *testing.T) {
	fake := tree()
	connector := fake.connector(t)
	first, err := connector.Discover(context.Background(), domain.Scope{}, source(""), credential(), "", 1)
	if err != nil || first.Next == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	other := source("")
	other.SMB.Share = "other"
	if _, err := connector.Discover(context.Background(), domain.Scope{}, other, credential(), first.Next, 1); !errors.Is(err, errCursor) {
		t.Fatalf("cursor of the share root on another share = %v", err)
	}
	if _, err := connector.Discover(context.Background(), domain.Scope{}, source("docs"), credential(), first.Next, 1); !errors.Is(err, errCursor) {
		t.Fatalf("cursor of the share root on a directory = %v", err)
	}
}

func TestPathsAreBoundedInUTF16Units(t *testing.T) {
	if !below("", strings.Repeat("ノ", maxPathLength)) || below("", strings.Repeat("a", maxPathLength+1)) || below("", strings.Repeat("😀", maxPathLength/2+1)) {
		t.Fatal("the bound does not count UTF-16 code units")
	}
	fake := tree()
	fake.files["docs/"+strings.Repeat("z", maxPathLength)] = "too long"
	if got := ids(discoverPages(t, fake.connector(t), "docs", 100)); !slices.Equal(got, walkOrder) {
		t.Fatalf("files = %q", got)
	}
}

func TestLinksNeverLeaveTheSource(t *testing.T) {
	fake := tree()
	fake.files["private/secret.txt"] = "secret"
	connector := fake.connector(t)
	// After discovery, a file is replaced by a link, and a directory on the
	// way to another file too.
	fake.links["docs/b/c.txt"] = "private/secret.txt"
	fake.links["docs/g"] = "private"
	fake.files["private/h.txt"] = "secret"
	for _, id := range []string{"docs/b/c.txt", "docs/g/h.txt"} {
		if _, err := connector.Open(context.Background(), domain.Scope{}, source("docs"), credential(), id); !errors.Is(err, errItem) {
			t.Errorf("open %q = %v, want errItem", id, err)
		}
	}
	if fake.mounts != fake.closes {
		t.Fatalf("mounts = %d, closes = %d", fake.mounts, fake.closes)
	}
	// Discovery skips links; a source directory reached through one fails.
	if got := ids(discoverPages(t, connector, "docs", 100)); slices.Contains(got, "docs/b/c.txt") || slices.Contains(got, "docs/g/h.txt") {
		t.Fatalf("files = %q", got)
	}
	fake.links["docs"] = "private"
	if got := connector.Test(context.Background(), domain.Scope{}, source("docs"), credential()); got != domain.TestFailed {
		t.Fatalf("linked source directory: outcome = %s", got)
	}
	if _, err := connector.Discover(context.Background(), domain.Scope{}, source("docs"), credential(), "", 10); err == nil || err.Error() != "smb discover: failed" {
		t.Fatalf("linked source directory: discover = %v", err)
	}
}

func TestOpenStreamsAFileBelowTheSource(t *testing.T) {
	fake := tree()
	connector := fake.connector(t)
	reader, err := connector.Open(context.Background(), domain.Scope{}, source("docs"), credential(), "docs/b/c.txt")
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(reader)
	if err != nil || string(content) != "content of docs/b/c.txt" {
		t.Fatalf("read = %q, %v", content, err)
	}
	if err := reader.Close(); err != nil || fake.closes != 1 {
		t.Fatalf("close = %v, closes = %d", err, fake.closes)
	}
	if err := reader.Close(); err != nil || fake.closes != 1 {
		t.Fatalf("second close = %v, closes = %d", err, fake.closes)
	}
}

func TestOpenRefusesAnItemOutsideTheSource(t *testing.T) {
	fake := tree()
	connector := fake.connector(t)
	for _, id := range []string{"", "/docs/a.txt", "docs/../outside.txt", "docs/./a.txt", "docs//a.txt", `docs\a.txt`, "docs/a.txt:stream", "outside.txt", "docs2/x.txt", "docs"} {
		if _, err := connector.Open(context.Background(), domain.Scope{}, source("docs"), credential(), id); !errors.Is(err, errItem) {
			t.Errorf("open %q = %v, want errItem", id, err)
		}
	}
	if fake.mounts != 0 {
		t.Fatalf("mounts = %d", fake.mounts)
	}
	if _, err := connector.Open(context.Background(), domain.Scope{}, source("docs"), credential(), "docs/link"); !errors.Is(err, errItem) || fake.closes != fake.mounts {
		t.Fatalf("open a link = %v, mounts = %d, closes = %d", err, fake.mounts, fake.closes)
	}
	if _, err := connector.Open(context.Background(), domain.Scope{}, source("docs"), credential(), "docs/gone.txt"); err == nil || err.Error() != "smb open: location_missing" {
		t.Fatalf("open a missing file = %v", err)
	}
	if _, err := connector.Open(context.Background(), domain.Scope{}, domain.Source{Provider: domain.ProviderSMB}, credential(), "docs/a.txt"); !errors.Is(err, errNotSMB) || !strings.HasPrefix(err.Error(), "smb open: ") {
		t.Fatalf("source without a location = %v", err)
	}
}

func TestCloseNeverWaitsForTheServer(t *testing.T) {
	fake := tree()
	reader, err := fake.connector(t).Open(context.Background(), domain.Scope{}, source("docs"), credential(), "docs/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	fake.stall = true
	closed := make(chan error, 1)
	go func() { closed <- reader.Close() }()
	select {
	case err := <-closed:
		if err != nil || fake.closes != 1 {
			t.Fatalf("close = %v, closes = %d", err, fake.closes)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("close waits for the server")
	}
}

func TestOpenEndsWithItsContext(t *testing.T) {
	fake := tree()
	fake.block = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, err := fake.connector(t).Open(ctx, domain.Scope{}, source("docs"), credential(), "docs/b/c.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := io.ReadFull(reader, make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := io.ReadAll(reader); !errors.Is(err, context.Canceled) || err.Error() != "smb read: unreachable" {
		t.Fatalf("read after cancel = %v", err)
	}
}

func TestErrorsNameNoSecretNorLocation(t *testing.T) {
	leak := fmt.Sprintf(`\\%s\%s\docs\a.txt for %s with %s`, testHost, testShare, testUser, testPassword)
	fake := tree()
	fake.errs["list docs"] = &fs.PathError{Op: "open", Path: leak, Err: &smb2.ResponseError{Code: statusAccessDenied}}
	fake.errs["read docs/a.txt"] = &smb2.TransportError{Err: errors.New(leak)}
	connector := fake.connector(t)
	_, discoverErr := connector.Discover(context.Background(), domain.Scope{}, source("docs"), credential(), "", 10)
	reader, err := connector.Open(context.Background(), domain.Scope{}, source("docs"), credential(), "docs/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.ReadAll(reader)
	_ = reader.Close()
	fake.errs["mount"] = &smb2.ResponseError{Code: statusLogonFailure}
	_, openErr := connector.Open(context.Background(), domain.Scope{}, source("docs"), credential(), "docs/a.txt")
	for _, err := range []error{discoverErr, readErr, openErr} {
		if err == nil {
			t.Fatal("a failure was not reported")
		}
		var response *smb2.ResponseError
		var transport *smb2.TransportError
		if errors.As(err, &response) || errors.As(err, &transport) {
			t.Errorf("%v unwraps to the library error", err)
		}
		for _, text := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
			for _, canary := range []string{testHost, testShare, testUser, testPassword, "docs", "a.txt"} {
				if strings.Contains(text, canary) {
					t.Errorf("error %q holds %q", text, canary)
				}
			}
		}
	}
}
