//go:build integration

package smb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path"
	"slices"
	"strconv"
	"testing"
	"time"

	smb2 "github.com/cloudsoda/go-smb2"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// The account and the shares of the smb-test service in compose.yaml and
// scripts/smb/smb.test.conf.
const (
	serverUser     = "rag-test"
	serverPassword = "rag-test-password"
)

// server is the local Samba of make test-integration, with a fresh
// directory of the docs share for the test.
type server struct {
	host string
	port int
	dir  string
	seed *smb2.Share
}

func newServer(t *testing.T) server {
	t.Helper()
	address := os.Getenv("RAG_TEST_SMB_ADDRESS")
	if address == "" {
		t.Skip("RAG_TEST_SMB_ADDRESS is not set")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	number, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dialer := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: serverUser, Password: serverPassword}}
	session, err := dialer.Dial(ctx, address)
	if err != nil {
		t.Fatalf("seed session: %v", err)
	}
	seed, err := session.Mount("docs")
	if err != nil {
		t.Fatalf("seed mount: %v", err)
	}
	t.Cleanup(func() {
		_ = seed.Umount()
		_ = session.Logoff()
	})
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	s := server{host: host, port: number, dir: "run-" + hex.EncodeToString(suffix), seed: seed}
	if err := seed.Mkdir(s.dir, 0o755); err != nil {
		t.Fatalf("seed directory: %v", err)
	}
	return s
}

func (s server) put(t *testing.T, name, content string) {
	t.Helper()
	full := s.dir + "/" + name
	if err := s.seed.MkdirAll(path.Dir(full), 0o755); err != nil {
		t.Fatalf("seed %s: %v", path.Dir(full), err)
	}
	if err := s.seed.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("seed %s: %v", full, err)
	}
}

func (s server) source(share, dir string) domain.Source {
	return domain.Source{Provider: domain.ProviderSMB, SMB: &domain.SMBLocation{Host: s.host, Port: s.port, Share: share, Path: dir}}
}

func account(user, password string) domain.Credential {
	return domain.Credential{Provider: domain.ProviderSMB, SMB: &domain.SMBCredential{Username: user, Password: password}}
}

func discoverAll(t *testing.T, connector *Connector, source domain.Source, limit int) []domain.Item {
	t.Helper()
	var items []domain.Item
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 20 {
			t.Fatal("discovery does not end")
		}
		page, err := connector.Discover(context.Background(), domain.Scope{}, source, account(serverUser, serverPassword), cursor, limit)
		if err != nil {
			t.Fatalf("discover: %v", err)
		}
		if len(page.Items) > limit {
			t.Fatalf("page of %d items, limit %d", len(page.Items), limit)
		}
		items = append(items, page.Items...)
		if cursor = page.Next; cursor == "" {
			return items
		}
	}
}

func TestServerConnectionTest(t *testing.T) {
	s := newServer(t)
	s.put(t, "a.txt", "alpha")
	cases := []struct {
		name   string
		policy netguard.Policy
		source domain.Source
		secret domain.Credential
		want   domain.TestOutcome
	}{
		{"valid account", loopback, s.source("docs", s.dir), account(serverUser, serverPassword), domain.TestSucceeded},
		{"encrypted share", loopback, s.source("encrypted", s.dir), account(serverUser, serverPassword), domain.TestSucceeded},
		{"wrong password", loopback, s.source("docs", s.dir), account(serverUser, "not-the-password"), domain.TestCredentialRefused},
		{"unknown account", loopback, s.source("docs", s.dir), account("nobody-here", serverPassword), domain.TestCredentialRefused},
		{"unknown share", loopback, s.source("missing", ""), account(serverUser, serverPassword), domain.TestLocationMissing},
		{"unknown directory", loopback, s.source("docs", s.dir+"/missing"), account(serverUser, serverPassword), domain.TestLocationMissing},
		{"share of other accounts", loopback, s.source("closed", ""), account(serverUser, serverPassword), domain.TestPermissionMissing},
		{"unreadable file", loopback, s.source("docs", "noread"), account(serverUser, serverPassword), domain.TestPermissionMissing},
		{"unlistable directory", loopback, s.source("docs", "noaccess"), account(serverUser, serverPassword), domain.TestPermissionMissing},
		{"unlisted loopback", netguard.Policy{}, s.source("docs", s.dir), account(serverUser, serverPassword), domain.TestAddressRefused},
	}
	for _, tc := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		got := newConnector(t, tc.policy).Test(ctx, domain.Scope{}, tc.source, tc.secret)
		cancel()
		if got != tc.want {
			t.Errorf("%s: outcome = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestServerDiscoveryAndRead(t *testing.T) {
	s := newServer(t)
	contents := map[string]string{
		"a.txt":              "alpha",
		"b/c.txt":            "charlie",
		"b/d e+f.txt":        "delta",
		"été/ノート.txt":        "echo",
		"g.txt":              "golf",
		"h/i/j/k.txt":        "kilo",
		"empty/nested/.keep": "",
	}
	for name, content := range contents {
		s.put(t, name, content)
	}
	connector := newConnector(t, loopback)
	source := s.source("docs", s.dir)
	items := discoverAll(t, connector, source, 2)
	var paths []string
	for _, item := range items {
		paths = append(paths, item.Path)
		if item.ID != s.dir+"/"+item.Path || item.Size != int64(len(contents[item.Path])) || item.Version == "" ||
			item.Fingerprint != "" || item.ContentType != "" || item.ModifiedAt.IsZero() {
			t.Errorf("item = %+v", item)
		}
		reader, err := connector.Open(context.Background(), domain.Scope{}, source, account(serverUser, serverPassword), item.ID)
		if err != nil {
			t.Fatalf("open %s: %v", item.ID, err)
		}
		content, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil || string(content) != contents[item.Path] {
			t.Errorf("read %s = %q, %v", item.ID, content, err)
		}
	}
	want := make([]string, 0, len(contents))
	for name := range contents {
		want = append(want, name)
	}
	slices.Sort(want)
	slices.Sort(paths)
	if !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
}

func TestServerVersionFollowsTheFile(t *testing.T) {
	s := newServer(t)
	s.put(t, "report.txt", "first")
	connector := newConnector(t, loopback)
	source := s.source("docs", s.dir)
	before := discoverAll(t, connector, source, 10)
	if err := s.seed.Chtimes(s.dir+"/report.txt", time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	after := discoverAll(t, connector, source, 10)
	if len(before) != 1 || len(after) != 1 || before[0].ID != after[0].ID || before[0].Version == after[0].Version {
		t.Fatalf("before = %+v, after = %+v", before, after)
	}
}

func TestServerLinksNeverLeaveTheSource(t *testing.T) {
	s := newServer(t)
	connector := newConnector(t, loopback)
	// The server reports links/escape as a link to ../beyond, which the
	// library follows by opening the target.
	page, err := connector.Discover(context.Background(), domain.Scope{}, s.source("docs", "links"), account(serverUser, serverPassword), "", 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != "links/inside.txt" {
		t.Fatalf("page = %+v, %v", page, err)
	}
	// The library opens the target under another name, which the connector
	// refuses: a failure of the library would read "smb open: failed".
	for _, id := range []string{"links/escape/visible.txt", "links/escape"} {
		if _, err := connector.Open(context.Background(), domain.Scope{}, s.source("docs", "links"), account(serverUser, serverPassword), id); !errors.Is(err, errItem) {
			t.Fatalf("open %s = %v, want errItem", id, err)
		}
	}
	if got := connector.Test(context.Background(), domain.Scope{}, s.source("docs", "links/escape"), account(serverUser, serverPassword)); got != domain.TestFailed {
		t.Fatalf("source directory reached through the link: outcome = %s", got)
	}
}

func TestServerReadEndsWithItsContext(t *testing.T) {
	s := newServer(t)
	s.put(t, "big.bin", string(make([]byte, 4<<20)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, err := newConnector(t, loopback).Open(ctx, domain.Scope{}, s.source("encrypted", s.dir), account(serverUser, serverPassword), s.dir+"/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := io.ReadFull(reader, make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := io.ReadAll(reader); !errors.Is(err, context.Canceled) {
		t.Fatalf("read after cancel = %v, want context.Canceled", err)
	}
}
