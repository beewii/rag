package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/smithy-go"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
)

func newConnector(t *testing.T, policy netguard.Policy) *Connector {
	t.Helper()
	connector, err := New(policy, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return connector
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
	cases := []struct {
		name   string
		object bool
		folder bool
		list   *scripted
		head   *scripted
		want   domain.TestOutcome
		// requests is the number the fake receives.
		requests int
	}{
		{name: "readable object", object: true, want: domain.TestSucceeded, requests: 2},
		{name: "folder marker first", folder: true, want: domain.TestSucceeded, requests: 2},
		{name: "folder marker first, read denied", folder: true, head: &scripted{status: 403}, want: domain.TestPermissionMissing, requests: 2},
		{name: "empty prefix", want: domain.TestSucceeded, requests: 1},
		{name: "unknown access key", list: &scripted{status: 403, body: s3Error("InvalidAccessKeyId", "unknown key")}, want: domain.TestCredentialRefused, requests: 1},
		{name: "wrong secret", list: &scripted{status: 403, body: s3Error("SignatureDoesNotMatch", "bad signature")}, want: domain.TestCredentialRefused, requests: 1},
		{name: "listing denied", list: &scripted{status: 403, body: s3Error("AccessDenied", "denied")}, want: domain.TestPermissionMissing, requests: 1},
		{name: "missing bucket", list: &scripted{status: 404, body: s3Error("NoSuchBucket", "no bucket")}, want: domain.TestLocationMissing, requests: 1},
		{name: "read denied", object: true, head: &scripted{status: 403}, want: domain.TestPermissionMissing, requests: 2},
		{name: "object deleted since the listing", object: true, head: &scripted{status: 404}, want: domain.TestSucceeded, requests: 2},
		{name: "bare unauthorized", list: &scripted{status: 401}, want: domain.TestCredentialRefused, requests: 1},
		{name: "forbidden page of a proxy", list: &scripted{status: 403, body: "<Error><Code"}, want: domain.TestPermissionMissing, requests: 1},
		{name: "server error", list: &scripted{status: 500, body: s3Error("InternalError", "boom")}, want: domain.TestFailed, requests: 1},
		{name: "clock skew", list: &scripted{status: 403, body: s3Error("RequestTimeTooSkewed", "skew")}, want: domain.TestFailed, requests: 1},
		{name: "malformed listing", list: &scripted{status: 200, body: "<ListBucketResult><IsTruncated>maybe"}, want: domain.TestFailed, requests: 1},
		{name: "redirect", list: &scripted{status: 302, location: "http://127.0.0.1:1/elsewhere"}, want: domain.TestFailed, requests: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeS3(t)
			if tc.object {
				fake.put("docs/a.txt", fakeObject{body: "alpha"})
			}
			if tc.folder {
				fake.put("docs/", fakeObject{})
				fake.put("docs/a.txt", fakeObject{body: "alpha"})
			}
			if tc.list != nil {
				fake.answer("list", *tc.list)
			}
			if tc.head != nil {
				fake.answer("head", *tc.head)
			}
			if got := newConnector(t, loopback).Test(context.Background(), domain.Scope{}, fake.source("docs/"), testCredential()); got != tc.want {
				t.Fatalf("outcome = %s, want %s", got, tc.want)
			}
			if got := len(fake.seen()); got != tc.requests {
				t.Fatalf("requests = %d, want %d", got, tc.requests)
			}
		})
	}
}

func TestTestRefusesBeforeAnyRequest(t *testing.T) {
	fake := newFakeS3(t)
	fake.put("docs/a.txt", fakeObject{body: "alpha"})
	smb := domain.Source{Provider: domain.ProviderSMB, SMB: &domain.SMBLocation{Host: "files", Port: 445, Share: "docs"}}
	cases := []struct {
		name   string
		policy netguard.Policy
		source domain.Source
		secret domain.Credential
		want   domain.TestOutcome
	}{
		{name: "unlisted loopback", policy: netguard.Policy{}, source: fake.source(""), secret: testCredential(), want: domain.TestAddressRefused},
		{name: "plain HTTP in production", policy: netguard.Policy{Production: true, Allowed: loopback.Allowed}, source: fake.source(""), secret: testCredential(), want: domain.TestFailed},
		{name: "SMB source", policy: loopback, source: smb, secret: testCredential(), want: domain.TestFailed},
		{name: "SMB credential", policy: loopback, source: fake.source(""), secret: domain.Credential{Provider: domain.ProviderSMB, SMB: &domain.SMBCredential{Username: "u", Password: "p"}}, want: domain.TestFailed},
		{name: "missing credential", policy: loopback, source: fake.source(""), secret: domain.Credential{Provider: domain.ProviderS3}, want: domain.TestFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := newConnector(t, tc.policy).Test(context.Background(), domain.Scope{}, tc.source, tc.secret); got != tc.want {
				t.Fatalf("outcome = %s, want %s", got, tc.want)
			}
		})
	}
	if got := fake.seen(); len(got) != 0 {
		t.Fatalf("the fake received %d requests", len(got))
	}
}

func TestTestReportsAnUnreachableEndpoint(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + listener.Addr().String()
	_ = listener.Close()
	source := newFakeS3(t).source("")
	source.S3.Endpoint = closed
	if got := newConnector(t, loopback).Test(context.Background(), domain.Scope{}, source, testCredential()); got != domain.TestUnreachable {
		t.Fatalf("closed port: outcome = %s, want unreachable", got)
	}

	fake := newFakeS3(t)
	fake.answer("list", scripted{hang: true})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if got := newConnector(t, loopback).Test(ctx, domain.Scope{}, fake.source(""), testCredential()); got != domain.TestUnreachable {
		t.Fatalf("deadline: outcome = %s, want unreachable", got)
	}
}

func TestRequestsIgnoreTheEnvironment(t *testing.T) {
	for _, variable := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "AWS_ENDPOINT_URL", "AWS_ENDPOINT_URL_S3"} {
		t.Setenv(variable, "http://127.0.0.1:1")
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("AWS_REGION", "eu-west-3")
	t.Setenv("AWS_DEFAULT_REGION", "eu-west-3")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDENVIRONMENT")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "environment-secret")
	t.Setenv("AWS_PROFILE", "absent")
	t.Setenv("AWS_CONFIG_FILE", "/nonexistent")

	for _, region := range []string{"", "eu-central-1"} {
		fake := newFakeS3(t)
		fake.put("docs/a.txt", fakeObject{body: "alpha"})
		source := fake.source("docs/")
		source.S3.Region = region
		// A host name, since the SDK always addresses an IP literal by path.
		host := "localhost:" + fake.server.URL[strings.LastIndex(fake.server.URL, ":")+1:]
		source.S3.Endpoint = "http://" + host
		if got := newConnector(t, loopback).Test(context.Background(), domain.Scope{}, source, testCredential()); got != domain.TestSucceeded {
			t.Fatalf("region %q: outcome = %s", region, got)
		}
		want := "us-east-1"
		if region != "" {
			want = region
		}
		for _, seen := range fake.seen() {
			if seen.host != host || (seen.path != "/"+testBucket && !strings.HasPrefix(seen.path, "/"+testBucket+"/")) {
				t.Errorf("request to %s%s is not path-style", seen.host, seen.path)
			}
			if !strings.HasPrefix(seen.authorization, "AWS4-HMAC-SHA256 Credential="+testKeyID+"/") ||
				!strings.Contains(seen.authorization, "/"+want+"/s3/aws4_request") {
				t.Errorf("region %q: authorization %q does not sign for the source", region, seen.authorization)
			}
		}
	}
}

func TestDiscoverAndOpenNameTheirOperation(t *testing.T) {
	fake := newFakeS3(t)
	production := newConnector(t, netguard.Policy{Production: true, Allowed: loopback.Allowed})
	if _, err := production.Discover(context.Background(), domain.Scope{}, fake.source(""), testCredential(), "", 10); !errors.Is(err, errPlainHTTP) || !strings.HasPrefix(err.Error(), "s3 discover: ") {
		t.Errorf("discover = %v", err)
	}
	if _, err := newConnector(t, loopback).Open(context.Background(), domain.Scope{}, fake.source(""), domain.Credential{}, "a.txt"); !errors.Is(err, errNotS3) || !strings.HasPrefix(err.Error(), "s3 open: ") {
		t.Errorf("open = %v", err)
	}
	if got := len(fake.seen()); got != 0 {
		t.Fatalf("the fake received %d requests", got)
	}
}

func TestDiscoverRefusesAPageLengthOutOfBounds(t *testing.T) {
	fake := newFakeS3(t)
	connector := newConnector(t, loopback)
	for _, limit := range []int{-1, 0, domain.MaxPageLength + 1} {
		if _, err := connector.Discover(context.Background(), domain.Scope{}, fake.source(""), testCredential(), "", limit); !errors.Is(err, errPageLength) {
			t.Errorf("limit %d: err = %v", limit, err)
		}
	}
	if got := len(fake.seen()); got != 0 {
		t.Fatalf("the fake received %d requests", got)
	}
	for _, limit := range []int{1, domain.MaxPageLength} {
		if _, err := connector.Discover(context.Background(), domain.Scope{}, fake.source(""), testCredential(), "", limit); err != nil {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}

func TestDiscoverPagesThroughTheObjectsBelowThePrefix(t *testing.T) {
	fake := newFakeS3(t)
	fake.put("docs/a.txt", fakeObject{body: "alpha", contentType: "text/plain"})
	fake.put("docs/b/c.md", fakeObject{body: "charlie", version: "3HL4kqtJlcpXroDTDmJ"})
	fake.put("docs/d.pdf", fakeObject{body: "delta", version: "null", etag: `"5d41402abc4b2a76b9719d911017c592-2"`})
	fake.put("docs/folder/", fakeObject{})
	fake.put("other/x.txt", fakeObject{body: "outside"})
	connector := newConnector(t, loopback)
	source := fake.source("docs/")

	first, err := connector.Discover(context.Background(), domain.Scope{}, source, testCredential(), "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if first.Next == "" || len(first.Items) != 2 {
		t.Fatalf("first page = %+v", first)
	}
	second, err := connector.Discover(context.Background(), domain.Scope{}, source, testCredential(), first.Next, 2)
	if err != nil {
		t.Fatal(err)
	}
	if second.Next != "" {
		t.Fatalf("second page continues: %+v", second)
	}
	items := append(first.Items, second.Items...)
	want := []domain.Item{
		{ID: "docs/a.txt", Name: "a.txt", Path: "a.txt", Size: 5, ContentType: "text/plain", ModifiedAt: testModified, Version: `"5-etag"`},
		{ID: "docs/b/c.md", Name: "c.md", Path: "b/c.md", Size: 7, ModifiedAt: testModified, Version: "3HL4kqtJlcpXroDTDmJ"},
		{ID: "docs/d.pdf", Name: "d.pdf", Path: "d.pdf", Size: 5, ModifiedAt: testModified, Version: `"5d41402abc4b2a76b9719d911017c592-2"`},
	}
	if !slices.Equal(items, want) {
		t.Fatalf("items =\n%+v\nwant\n%+v", items, want)
	}

	requests := fake.seen()
	list, err := url.ParseQuery(requests[0].query)
	if err != nil {
		t.Fatal(err)
	}
	if requests[0].path != "/"+testBucket || list.Get("prefix") != "docs/" || list.Get("max-keys") != "2" || list.Has("continuation-token") {
		t.Fatalf("first listing = %+v", requests[0])
	}
	var nextListing request
	for _, seen := range requests[1:] {
		if seen.method == http.MethodGet && seen.path == "/"+testBucket {
			nextListing = seen
		}
	}
	if next, _ := url.ParseQuery(nextListing.query); next.Get("continuation-token") != first.Next {
		t.Fatalf("second listing = %+v, want the cursor %q", nextListing, first.Next)
	}
}

func TestDiscoverKeepsKeysAsTheyAre(t *testing.T) {
	fake := newFakeS3(t)
	keys := []string{"with space.txt", "plus+sign.txt", "per%cent.txt", "amp&er=1?.txt", "été/ノート.md", "a//b.txt"}
	for _, key := range keys {
		fake.put(key, fakeObject{body: "content of " + key})
	}
	connector := newConnector(t, loopback)
	page, err := connector.Discover(context.Background(), domain.Scope{}, fake.source(""), testCredential(), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, item := range page.Items {
		got = append(got, item.ID)
		reader, err := connector.Open(context.Background(), domain.Scope{}, fake.source(""), testCredential(), item.ID)
		if err != nil {
			t.Fatalf("open %q: %v", item.ID, err)
		}
		content, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil || string(content) != "content of "+item.ID {
			t.Fatalf("read %q = %q, %v", item.ID, content, err)
		}
	}
	slices.Sort(got)
	slices.Sort(keys)
	if !slices.Equal(got, keys) {
		t.Fatalf("keys = %q, want %q", got, keys)
	}
}

func TestDiscoverDecodesOnlyEncodedKeys(t *testing.T) {
	// A control character is a valid key that XML cannot carry, even as a
	// character reference: only an encoded listing returns it.
	keys := []string{"ctl\x01.txt", "plus+sign.txt", "per%41cent.txt", "with space.txt"}
	for _, raw := range []bool{false, true} {
		fake := newFakeS3(t)
		fake.raw = raw
		for _, key := range keys[1:] {
			fake.put(key, fakeObject{body: key})
		}
		if !raw {
			fake.put(keys[0], fakeObject{body: keys[0]})
		}
		connector := newConnector(t, loopback)
		page, err := connector.Discover(context.Background(), domain.Scope{}, fake.source(""), testCredential(), "", 10)
		if err != nil {
			t.Fatalf("raw %v: %v", raw, err)
		}
		var got []string
		for _, item := range page.Items {
			got = append(got, item.ID)
		}
		want := slices.Clone(keys)
		if raw {
			want = want[1:]
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("raw %v: keys = %q, want %q", raw, got, want)
		}
		if !raw {
			reader, err := connector.Open(context.Background(), domain.Scope{}, fake.source(""), testCredential(), keys[0])
			if err != nil {
				t.Fatal(err)
			}
			content, err := io.ReadAll(reader)
			_ = reader.Close()
			if err != nil || string(content) != keys[0] {
				t.Fatalf("read %q = %q, %v", keys[0], content, err)
			}
		}
	}
}

func TestDiscoverPathIsTheKeyBelowThePrefix(t *testing.T) {
	cases := []struct {
		prefix string
		// paths maps each key to its path.
		paths map[string]string
	}{
		{"docs/", map[string]string{"docs/a.txt": "a.txt", "docs//a.txt": "/a.txt", "docs/b/c.txt": "b/c.txt"}},
		{"docs", map[string]string{"docs/a.txt": "docs/a.txt", "docsa.txt": "docsa.txt", "docs2/a.txt": "docs2/a.txt"}},
		{"docs/re", map[string]string{"docs/report.pdf": "report.pdf", "docs/re/a.txt": "re/a.txt"}},
		{"docs/report.pdf", map[string]string{"docs/report.pdf": "report.pdf"}},
		{"", map[string]string{"/a.txt": "/a.txt", "a.txt": "a.txt"}},
	}
	for _, tc := range cases {
		fake := newFakeS3(t)
		for key := range tc.paths {
			fake.put(key, fakeObject{body: "content"})
		}
		page, err := newConnector(t, loopback).Discover(context.Background(), domain.Scope{}, fake.source(tc.prefix), testCredential(), "", 10)
		if err != nil || len(page.Items) != len(tc.paths) {
			t.Fatalf("below %q: page = %+v, %v", tc.prefix, page, err)
		}
		for _, item := range page.Items {
			if want := tc.paths[item.ID]; item.Path != want {
				t.Errorf("%q below %q: path %q, want %q", item.ID, tc.prefix, item.Path, want)
			}
		}
	}
}

func TestDiscoverSkipsAnObjectDeletedSinceTheListing(t *testing.T) {
	fake := newFakeS3(t)
	fake.put("a.txt", fakeObject{body: "alpha"})
	fake.answer("head", scripted{status: 404})
	page, err := newConnector(t, loopback).Discover(context.Background(), domain.Scope{}, fake.source(""), testCredential(), "", 10)
	if err != nil || len(page.Items) != 0 || page.Next != "" {
		t.Fatalf("page = %+v, %v", page, err)
	}
}

func TestDiscoverReturnsNoPartialPage(t *testing.T) {
	cases := []struct {
		name      string
		operation string
		answer    scripted
		want      string
	}{
		{name: "denied listing", operation: "list", answer: scripted{status: 403, body: s3Error("AccessDenied", "denied")}, want: "s3 discover: permission_missing"},
		{name: "failed metadata", operation: "head", answer: scripted{status: 500}, want: "s3 discover: failed"},
		{name: "truncated without a token", operation: "list", answer: scripted{status: 200, body: `<ListBucketResult><IsTruncated>true</IsTruncated><Contents><Key>a.txt</Key></Contents></ListBucketResult>`}, want: "s3 discover: malformed listing"},
		{name: "undecodable key", operation: "list", answer: scripted{status: 200, body: `<ListBucketResult><EncodingType>url</EncodingType><Contents><Key>a%zz</Key></Contents></ListBucketResult>`}, want: "s3 discover: malformed listing"},
		// A service that ignores encoding-type cannot list such a key.
		{name: "key XML cannot carry", operation: "list", answer: scripted{status: 200, body: `<ListBucketResult><Contents><Key>ctl&#x1;.txt</Key></Contents></ListBucketResult>`}, want: "s3 discover: failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeS3(t)
			fake.put("a.txt", fakeObject{body: "alpha"})
			fake.answer(tc.operation, tc.answer)
			page, err := newConnector(t, loopback).Discover(context.Background(), domain.Scope{}, fake.source(""), testCredential(), "", 10)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if len(page.Items) != 0 || page.Next != "" {
				t.Fatalf("page = %+v, want none", page)
			}
		})
	}
}

func TestDiscoverReportsARefusedContinuationToken(t *testing.T) {
	fake := newFakeS3(t)
	fake.put("a.txt", fakeObject{body: "alpha"})
	fake.answer("list", scripted{status: 400, body: s3Error("InvalidArgument", "The continuation token provided is incorrect")})
	connector := newConnector(t, loopback)
	_, err := connector.Discover(context.Background(), domain.Scope{}, fake.source(""), testCredential(), "token:stale", 10)
	if !errors.Is(err, domain.ErrCursorRefused) || strings.Contains(err.Error(), "stale") || strings.Contains(err.Error(), "incorrect") {
		t.Fatalf("err = %v, want a refused cursor that quotes neither the cursor nor the provider", err)
	}
	// Without a cursor, the same answer is a classified failure.
	_, err = connector.Discover(context.Background(), domain.Scope{}, fake.source(""), testCredential(), "", 10)
	var classified domain.Classified
	if errors.Is(err, domain.ErrCursorRefused) || !errors.As(err, &classified) || classified.Outcome() != domain.TestFailed {
		t.Fatalf("err = %v, want a failed outcome", err)
	}
}

func TestDiscoverFailuresCarryTheirClass(t *testing.T) {
	fake := newFakeS3(t)
	fake.answer("list", scripted{status: 403, body: s3Error("AccessDenied", "denied")})
	_, err := newConnector(t, loopback).Discover(context.Background(), domain.Scope{}, fake.source(""), testCredential(), "", 10)
	var classified domain.Classified
	if !errors.As(err, &classified) || classified.Outcome() != domain.TestPermissionMissing {
		t.Fatalf("err = %v, want permission_missing", err)
	}
}

func TestOpenStreamsTheObject(t *testing.T) {
	fake := newFakeS3(t)
	fake.put("docs/a.txt", fakeObject{body: "alpha"})
	fake.put("docs/empty.txt", fakeObject{})
	connector := newConnector(t, loopback)
	for key, want := range map[string]string{"docs/a.txt": "alpha", "docs/empty.txt": ""} {
		reader, err := connector.Open(context.Background(), domain.Scope{}, fake.source("docs/"), testCredential(), key)
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(reader)
		if err != nil || string(content) != want {
			t.Fatalf("%s = %q, %v", key, content, err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenRefusesAnItemOutsideTheSource(t *testing.T) {
	fake := newFakeS3(t)
	fake.put("other/x.txt", fakeObject{body: "outside"})
	connector := newConnector(t, loopback)
	for _, id := range []string{"", "other/x.txt", "docs/", "docs/folder/"} {
		if _, err := connector.Open(context.Background(), domain.Scope{}, fake.source("docs/"), testCredential(), id); !errors.Is(err, errItem) {
			t.Errorf("open %q = %v, want errItem", id, err)
		}
	}
	if got := len(fake.seen()); got != 0 {
		t.Fatalf("the fake received %d requests", got)
	}
}

func TestOpenReportsAMissingObject(t *testing.T) {
	fake := newFakeS3(t)
	if _, err := newConnector(t, loopback).Open(context.Background(), domain.Scope{}, fake.source(""), testCredential(), "gone.txt"); err == nil || err.Error() != "s3 open: location_missing" {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenEndsWithItsContext(t *testing.T) {
	fake := newFakeS3(t)
	fake.put("big.bin", fakeObject{body: strings.Repeat("x", 1<<16)})
	fake.stream = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, err := newConnector(t, loopback).Open(ctx, domain.Scope{}, fake.source(""), testCredential(), "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	<-fake.stream
	first := make([]byte, 1<<15)
	if _, err := io.ReadFull(reader, first); err != nil {
		t.Fatalf("read the first half: %v", err)
	}
	cancel()
	_, err = io.ReadAll(reader)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("read after cancel = %v, want context.Canceled", err)
	}
	if strings.Contains(err.Error(), fake.server.Listener.Addr().String()) {
		t.Fatalf("read error %q names the endpoint", err)
	}
}

func TestErrorsNameNoSecretNorLocation(t *testing.T) {
	fake := newFakeS3(t)
	fake.put("docs/a.txt", fakeObject{body: "alpha"})
	message := "denied for " + testKeyID + " " + testSecret + " on " + testBucket + "/docs/a.txt"
	answer := scripted{status: 403, body: s3Error("AccessDenied", message)}
	fake.answer("list", answer)
	fake.answer("get", answer)
	connector := newConnector(t, loopback)
	_, discoverErr := connector.Discover(context.Background(), domain.Scope{}, fake.source("docs/"), testCredential(), "", 10)
	_, openErr := connector.Open(context.Background(), domain.Scope{}, fake.source("docs/"), testCredential(), "docs/a.txt")
	for _, err := range []error{discoverErr, openErr} {
		if err == nil {
			t.Fatal("the denial was not reported")
		}
		var apiErr smithy.APIError
		if errors.As(err, &apiErr) {
			t.Errorf("%v unwraps to the provider error", err)
		}
		for _, text := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
			for _, canary := range []string{testKeyID, testSecret, testBucket, "docs/a.txt", "denied for", fake.server.Listener.Addr().String()} {
				if strings.Contains(text, canary) {
					t.Errorf("error %q holds %q", text, canary)
				}
			}
		}
	}
}
