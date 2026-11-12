package s3

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
)

const (
	testBucket = "rag-test-bucket"
	testKeyID  = "AKIDRAGTEST"
	testSecret = "rag-test-secret-value"
)

var testModified = time.Date(2026, 11, 2, 9, 30, 0, 0, time.UTC)

// loopback is the policy of the tests: development, with the loopback
// networks listed, as an operator lists them to reach a local server.
var loopback = netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}

type fakeObject struct {
	body        string
	contentType string
	etag        string
	version     string
}

// scripted is the answer a fake operation gives instead of its own. An
// empty body sends no body, as S3 does for HEAD.
type scripted struct {
	status   int
	body     string
	location string
	// hang holds the answer until the request ends.
	hang bool
}

// request is what the fake saw of one request.
type request struct {
	host          string
	method        string
	path          string
	query         string
	authorization string
}

// fakeS3 serves one bucket of path-style S3 from memory: ListObjectsV2,
// HeadObject and GetObject. It checks no signature; the integration tests do,
// against a real server.
type fakeS3 struct {
	server *httptest.Server

	mu       sync.Mutex
	objects  map[string]fakeObject
	answers  map[string]scripted
	requests []request
	// raw makes the listing ignore encoding-type, as some services do.
	raw bool
	// stream, when set, makes GetObject send the first half of the object,
	// close stream, and hold the rest until the request ends.
	stream chan struct{}
}

func newFakeS3(t *testing.T) *fakeS3 {
	t.Helper()
	fake := &fakeS3{objects: map[string]fakeObject{}, answers: map[string]scripted{}}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeS3) put(key string, object fakeObject) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if object.etag == "" {
		object.etag = `"` + strconv.Itoa(len(object.body)) + `-etag"`
	}
	f.objects[key] = object
}

// answer scripts operation, one of list, head and get.
func (f *fakeS3) answer(operation string, answer scripted) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[operation] = answer
}

func (f *fakeS3) seen() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *fakeS3) source(prefix string) domain.Source {
	return domain.Source{
		ID:       "11111111-2222-4333-8444-555555555555",
		Provider: domain.ProviderS3,
		Name:     "Archive",
		S3:       &domain.S3Location{Endpoint: f.server.URL, Bucket: testBucket, Prefix: prefix},
		State:    domain.StateActive,
	}
}

func testCredential() domain.Credential {
	return domain.Credential{Provider: domain.ProviderS3, S3: &domain.S3Credential{AccessKeyID: testKeyID, SecretAccessKey: testSecret}}
}

func (f *fakeS3) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, request{r.Host, r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")})
	f.mu.Unlock()

	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	operation := "get"
	switch {
	case key == "" && r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
		operation = "list"
	case r.Method == http.MethodHead:
		operation = "head"
	case key == "" || r.Method != http.MethodGet:
		http.Error(w, "unexpected request", http.StatusNotImplemented)
		return
	}
	f.mu.Lock()
	answer, scriptedAnswer := f.answers[operation]
	object, found := f.objects[key]
	f.mu.Unlock()
	switch {
	case scriptedAnswer && answer.hang:
		<-r.Context().Done()
	case scriptedAnswer:
		if answer.location != "" {
			w.Header().Set("Location", answer.location)
		}
		w.WriteHeader(answer.status)
		_, _ = w.Write([]byte(answer.body))
	case bucket != testBucket:
		f.fail(w, r, http.StatusNotFound, "NoSuchBucket")
	case operation == "list":
		f.list(w, r)
	case !found:
		f.fail(w, r, http.StatusNotFound, "NoSuchKey")
	default:
		f.object(w, r, object)
	}
}

func (f *fakeS3) fail(w http.ResponseWriter, r *http.Request, status int, code string) {
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(s3Error(code, "The fake refused the request.")))
	}
}

func s3Error(code, message string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><Error><Code>` + code + `</Code><Message>` + message + `</Message><RequestId>REQ</RequestId></Error>`
}

type listContent struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int    `xml:"Size"`
}

type listResult struct {
	XMLName               xml.Name      `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
	Name                  string        `xml:"Name"`
	Prefix                string        `xml:"Prefix"`
	KeyCount              int           `xml:"KeyCount"`
	MaxKeys               int           `xml:"MaxKeys"`
	EncodingType          string        `xml:"EncodingType,omitempty"`
	IsTruncated           bool          `xml:"IsTruncated"`
	NextContinuationToken string        `xml:"NextContinuationToken,omitempty"`
	Contents              []listContent `xml:"Contents"`
}

// list serves the keys in order; the continuation token is the last key of
// the previous page, behind a marker so that it stays opaque to the tests.
func (f *fakeS3) list(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	prefix := query.Get("prefix")
	maxKeys, err := strconv.Atoi(query.Get("max-keys"))
	if err != nil || maxKeys < 1 {
		maxKeys = 1000
	}
	after, _ := strings.CutPrefix(query.Get("continuation-token"), "token:")
	f.mu.Lock()
	var keys []string
	for key := range f.objects {
		if strings.HasPrefix(key, prefix) && key > after {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	result := listResult{Name: testBucket, Prefix: prefix, MaxKeys: maxKeys}
	encode := query.Get("encoding-type") == "url" && !f.raw
	if encode {
		result.EncodingType, result.Prefix = "url", url.QueryEscape(prefix)
	}
	if len(keys) > maxKeys {
		keys = keys[:maxKeys]
		result.IsTruncated, result.NextContinuationToken = true, "token:"+keys[maxKeys-1]
	}
	for _, key := range keys {
		object := f.objects[key]
		listed := key
		if encode {
			listed = url.QueryEscape(key)
		}
		result.Contents = append(result.Contents, listContent{Key: listed, LastModified: testModified.Format(time.RFC3339), ETag: object.etag, Size: len(object.body)})
	}
	f.mu.Unlock()
	result.KeyCount = len(result.Contents)
	w.Header().Set("Content-Type", "application/xml")
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(result)
}

func (f *fakeS3) object(w http.ResponseWriter, r *http.Request, object fakeObject) {
	header := w.Header()
	header.Set("Content-Length", strconv.Itoa(len(object.body)))
	header.Set("Last-Modified", testModified.Format(http.TimeFormat))
	header.Set("ETag", object.etag)
	// A checksum the writer supplied: never a fingerprint.
	header.Set("x-amz-checksum-crc32", "AAAAAA==")
	if object.contentType != "" {
		header.Set("Content-Type", object.contentType)
	}
	if object.version != "" {
		header.Set("x-amz-version-id", object.version)
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	f.mu.Lock()
	stream := f.stream
	f.mu.Unlock()
	if stream == nil {
		_, _ = w.Write([]byte(object.body))
		return
	}
	half := len(object.body) / 2
	_, _ = w.Write([]byte(object.body[:half]))
	w.(http.Flusher).Flush()
	close(stream)
	<-r.Context().Done()
}
