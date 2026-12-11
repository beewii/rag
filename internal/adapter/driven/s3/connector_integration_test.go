//go:build integration

package s3

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/beewii/rag/internal/core/sources/domain"
)

// The root account of the s3-test service in compose.yaml.
const (
	serverKeyID  = "rag-test-access"
	serverSecret = "rag-test-secret"
)

// server is the local S3-compatible server of make test-integration, with a
// fresh bucket for the test, and an SDK client that seeds it.
type server struct {
	endpoint string
	bucket   string
	seed     *awss3.Client
}

func newServer(t *testing.T, versioned bool) server {
	t.Helper()
	endpoint := os.Getenv("RAG_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("RAG_TEST_S3_ENDPOINT is not set")
	}
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	s := server{
		endpoint: endpoint,
		bucket:   "rag-" + hex.EncodeToString(suffix),
		seed: awss3.New(awss3.Options{
			BaseEndpoint: aws.String(endpoint),
			Region:       defaultRegion,
			UsePathStyle: true,
			Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: serverKeyID, SecretAccessKey: serverSecret}, nil
			}),
			RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
			ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		}),
	}
	ctx := context.Background()
	if _, err := s.seed.CreateBucket(ctx, &awss3.CreateBucketInput{Bucket: aws.String(s.bucket)}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	if versioned {
		if _, err := s.seed.PutBucketVersioning(ctx, &awss3.PutBucketVersioningInput{
			Bucket:                  aws.String(s.bucket),
			VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
		}); err != nil {
			t.Fatalf("enable versioning: %v", err)
		}
	}
	return s
}

func (s server) put(t *testing.T, key, content string) {
	t.Helper()
	if _, err := s.seed.PutObject(context.Background(), &awss3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), Body: bytes.NewReader([]byte(content)), ContentType: aws.String("text/plain"),
	}); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func (s server) source(prefix string) domain.Source {
	return domain.Source{Provider: domain.ProviderS3, S3: &domain.S3Location{Endpoint: s.endpoint, Bucket: s.bucket, Prefix: prefix}}
}

func serverCredential(keyID, secret string) domain.Credential {
	return domain.Credential{Provider: domain.ProviderS3, S3: &domain.S3Credential{AccessKeyID: keyID, SecretAccessKey: secret}}
}

func discoverAll(t *testing.T, connector *Connector, source domain.Source, limit int) []domain.Item {
	t.Helper()
	var items []domain.Item
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("discovery does not end")
		}
		page, err := connector.Discover(context.Background(), domain.Scope{}, source, serverCredential(serverKeyID, serverSecret), cursor, limit)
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
	s := newServer(t, false)
	s.put(t, "docs/a.txt", "alpha")
	connector := newConnector(t, loopback)
	missing := s.source("docs/")
	missing.S3.Bucket = s.bucket + "-missing"
	cases := []struct {
		name   string
		source domain.Source
		secret domain.Credential
		want   domain.TestOutcome
	}{
		{"valid credential", s.source("docs/"), serverCredential(serverKeyID, serverSecret), domain.TestSucceeded},
		{"empty prefix", s.source("nothing/"), serverCredential(serverKeyID, serverSecret), domain.TestSucceeded},
		{"wrong secret", s.source("docs/"), serverCredential(serverKeyID, "not-the-secret"), domain.TestCredentialRefused},
		{"unknown access key", s.source("docs/"), serverCredential("unknown-access", serverSecret), domain.TestCredentialRefused},
		{"missing bucket", missing, serverCredential(serverKeyID, serverSecret), domain.TestLocationMissing},
	}
	for _, tc := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		got := connector.Test(ctx, domain.Scope{}, tc.source, tc.secret)
		cancel()
		if got != tc.want {
			t.Errorf("%s: outcome = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestServerDiscoveryAndRead(t *testing.T) {
	s := newServer(t, false)
	contents := map[string]string{
		"docs/a.txt":          "alpha",
		"docs/b/c.txt":        "charlie",
		"docs/d e+f.txt":      "delta",
		"docs/été/ノート.txt":    "echo",
		"docs/ctl\x01%41.txt": "foxtrot",
		"docs/g.txt":          "golf",
		"elsewhere/other.txt": "outside",
	}
	for key, content := range contents {
		s.put(t, key, content)
	}
	connector := newConnector(t, loopback)
	source := s.source("docs/")
	items := discoverAll(t, connector, source, 2)
	var keys []string
	for _, item := range items {
		keys = append(keys, item.ID)
		if item.Path != strings.TrimPrefix(item.ID, "docs/") || item.Size != int64(len(contents[item.ID])) || item.Version == "" ||
			item.Fingerprint != "" || item.ContentType != "text/plain" || item.ModifiedAt.IsZero() {
			t.Errorf("item = %+v", item)
		}
		reader, err := connector.Open(context.Background(), domain.Scope{}, source, serverCredential(serverKeyID, serverSecret), item.ID)
		if err != nil {
			t.Fatalf("open %s: %v", item.ID, err)
		}
		content, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil || string(content) != contents[item.ID] {
			t.Errorf("read %s = %q, %v", item.ID, content, err)
		}
	}
	want := []string{"docs/a.txt", "docs/b/c.txt", "docs/ctl\x01%41.txt", "docs/d e+f.txt", "docs/g.txt", "docs/été/ノート.txt"}
	slices.Sort(keys)
	slices.Sort(want)
	if !slices.Equal(keys, want) {
		t.Fatalf("keys = %q, want %q", keys, want)
	}
}

func TestServerVersionedBucket(t *testing.T) {
	s := newServer(t, true)
	s.put(t, "report.txt", "first")
	connector := newConnector(t, loopback)
	source := s.source("")
	before := discoverAll(t, connector, source, 10)
	s.put(t, "report.txt", "second")
	after := discoverAll(t, connector, source, 10)
	if len(before) != 1 || len(after) != 1 {
		t.Fatalf("before = %+v, after = %+v", before, after)
	}
	if before[0].ID != "report.txt" || after[0].ID != "report.txt" {
		t.Fatalf("the identifier is not the key: %q, %q", before[0].ID, after[0].ID)
	}
	if before[0].Version == after[0].Version || strings.HasPrefix(after[0].Version, `"`) {
		t.Fatalf("version %q then %q, want two version identifiers", before[0].Version, after[0].Version)
	}
	reader, err := connector.Open(context.Background(), domain.Scope{}, source, serverCredential(serverKeyID, serverSecret), "report.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if content, err := io.ReadAll(reader); err != nil || string(content) != "second" {
		t.Fatalf("read = %q, %v, want the current object", content, err)
	}
}
