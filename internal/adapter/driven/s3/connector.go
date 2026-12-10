package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
)

// defaultRegion signs the requests of a source that names no region, as
// most S3-compatible services expect.
const defaultRegion = "us-east-1"

var (
	errNotS3      = errors.New("not an S3 source with an S3 credential")
	errPlainHTTP  = errors.New("plain HTTP endpoints are refused in production")
	errPageLength = fmt.Errorf("s3 discover: the page length must be between 1 and %d", domain.MaxPageLength)
	errItem       = errors.New("s3 open: the item is not an object below the source prefix")
	// errListing reports a listing that breaks the protocol: a truncated
	// answer without a continuation token, or a key that does not decode.
	errListing = errors.New("malformed listing")
)

// Connector reaches S3-compatible object storage. It holds no credential:
// each call builds its SDK client from the source and the credential it
// receives.
type Connector struct {
	production bool
	client     *http.Client
}

var _ driven.Connector = (*Connector)(nil)

// New builds the connector over the HTTP client of the network policy, with
// redirects refused. dialTimeout bounds each connection attempt.
func New(policy netguard.Policy, dialTimeout time.Duration) (*Connector, error) {
	if dialTimeout <= 0 {
		return nil, errors.New("s3 connector needs a positive dial timeout")
	}
	client := policy.HTTPClient(dialTimeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Connector{production: policy.Production, client: client}, nil
}

// Capabilities declares no optional capability: see the package
// documentation.
func (c *Connector) Capabilities() domain.Capabilities { return domain.Capabilities{} }

// Test lists one key below the prefix and reads its metadata.
func (c *Connector) Test(ctx context.Context, _ domain.Scope, source domain.Source, secret domain.Credential) domain.TestOutcome {
	api, err := c.api(source, secret)
	if err != nil {
		return domain.TestFailed
	}
	keys, _, err := list(ctx, api, source, "", 1)
	if err != nil {
		return classify(err)
	}
	// A folder marker is an object, readable under the same permission. A
	// key outside the prefix is never read.
	if len(keys) == 0 || !strings.HasPrefix(keys[0], source.S3.Prefix) {
		return domain.TestSucceeded
	}
	_, err = api.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: aws.String(source.S3.Bucket), Key: aws.String(keys[0])})
	// The listing proved the credential: a key deleted since proves nothing
	// more.
	if err != nil && !notFound(err) {
		return classify(err)
	}
	return domain.TestSucceeded
}

// Discover returns one page of the objects below the prefix.
func (c *Connector) Discover(ctx context.Context, _ domain.Scope, source domain.Source, secret domain.Credential, cursor string, limit int) (domain.Page, error) {
	if limit < 1 || limit > domain.MaxPageLength {
		return domain.Page{}, errPageLength
	}
	api, err := c.api(source, secret)
	if err != nil {
		return domain.Page{}, fmt.Errorf("s3 discover: %w", err)
	}
	keys, next, err := list(ctx, api, source, cursor, limit)
	if errors.Is(err, errListing) {
		return domain.Page{}, fmt.Errorf("s3 discover: %w", err)
	}
	if cursor != "" && refusedToken(err) {
		return domain.Page{}, fmt.Errorf("s3 discover: %w", domain.ErrCursorRefused)
	}
	if err != nil {
		return domain.Page{}, failure("discover", err)
	}
	page := domain.Page{Next: next}
	for _, key := range keys {
		if !below(source, key) {
			continue
		}
		head, err := api.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: aws.String(source.S3.Bucket), Key: aws.String(key)})
		if notFound(err) {
			continue
		}
		if err != nil {
			return domain.Page{}, failure("discover", err)
		}
		page.Items = append(page.Items, item(source.S3.Prefix, key, head))
	}
	return page, nil
}

// Open streams the current object at itemID.
func (c *Connector) Open(ctx context.Context, _ domain.Scope, source domain.Source, secret domain.Credential, itemID string) (io.ReadCloser, error) {
	api, err := c.api(source, secret)
	if err != nil {
		return nil, fmt.Errorf("s3 open: %w", err)
	}
	if !below(source, itemID) {
		return nil, errItem
	}
	object, err := api.GetObject(ctx, &awss3.GetObjectInput{Bucket: aws.String(source.S3.Bucket), Key: aws.String(itemID)})
	if err != nil {
		return nil, failure("open", err)
	}
	return body{object.Body}, nil
}

// api builds the SDK client of one call, from explicit options only.
func (c *Connector) api(source domain.Source, secret domain.Credential) (*awss3.Client, error) {
	if source.Provider != domain.ProviderS3 || source.S3 == nil || secret.Provider != domain.ProviderS3 || secret.S3 == nil {
		return nil, errNotS3
	}
	endpoint, err := url.Parse(source.S3.Endpoint)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") {
		return nil, errNotS3
	}
	if endpoint.Scheme == "http" && c.production {
		return nil, errPlainHTTP
	}
	region := source.S3.Region
	if region == "" {
		region = defaultRegion
	}
	key := *secret.S3
	return awss3.New(awss3.Options{
		BaseEndpoint: aws.String(source.S3.Endpoint),
		Region:       region,
		UsePathStyle: true,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: key.AccessKeyID, SecretAccessKey: key.SecretAccessKey, Source: "rag"}, nil
		}),
		HTTPClient: c.client,
		Retryer:    aws.NopRetryer{},
		// Many S3-compatible services refuse the checksums the SDK adds by
		// default.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	}), nil
}

// list returns one page of the keys below the prefix and the continuation
// token of the next one. It asks for URL-encoded keys, since S3 accepts keys
// that XML cannot carry, and decodes them only when the answer says it
// encoded them: a service that ignores the request sends them as they are.
func list(ctx context.Context, api *awss3.Client, source domain.Source, cursor string, limit int) ([]string, string, error) {
	input := &awss3.ListObjectsV2Input{
		Bucket:       aws.String(source.S3.Bucket),
		MaxKeys:      aws.Int32(int32(limit)),
		EncodingType: types.EncodingTypeUrl,
	}
	if source.S3.Prefix != "" {
		input.Prefix = aws.String(source.S3.Prefix)
	}
	if cursor != "" {
		input.ContinuationToken = aws.String(cursor)
	}
	listing, err := api.ListObjectsV2(ctx, input)
	if err != nil {
		return nil, "", err
	}
	keys := make([]string, 0, len(listing.Contents))
	for _, object := range listing.Contents {
		key := aws.ToString(object.Key)
		if listing.EncodingType == types.EncodingTypeUrl {
			if key, err = url.QueryUnescape(key); err != nil {
				return nil, "", errListing
			}
		}
		keys = append(keys, key)
	}
	next := ""
	if aws.ToBool(listing.IsTruncated) {
		if next = aws.ToString(listing.NextContinuationToken); next == "" {
			return nil, "", errListing
		}
	}
	return keys, next, nil
}

// below accepts the key of an object below the prefix of the source, and
// refuses a folder marker.
func below(source domain.Source, key string) bool {
	return key != "" && !strings.HasSuffix(key, "/") && strings.HasPrefix(key, source.S3.Prefix)
}

func item(prefix, key string, head *awss3.HeadObjectOutput) domain.Item {
	name := key[strings.LastIndex(key, "/")+1:]
	// The path starts after the folder of the prefix, which every listed key
	// shares, so two keys never share a path.
	path := key[strings.LastIndex(prefix, "/")+1:]
	// A bucket that never kept versions reports none, and one that stopped
	// reports "null" for the objects written since.
	version := aws.ToString(head.VersionId)
	if version == "" || version == "null" {
		version = aws.ToString(head.ETag)
	}
	return domain.Item{
		ID:          key,
		Name:        name,
		Path:        path,
		Size:        aws.ToInt64(head.ContentLength),
		ContentType: aws.ToString(head.ContentType),
		ModifiedAt:  aws.ToTime(head.LastModified).UTC(),
		Version:     version,
	}
}

// body classifies the errors of a read and of its end, which may name the
// endpoint.
type body struct{ io.ReadCloser }

func (b body) Close() error {
	if err := b.ReadCloser.Close(); err != nil {
		return failure("read", err)
	}
	return nil
}

func (b body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = failure("read", err)
	}
	return n, err
}
