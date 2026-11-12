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

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
	"github.com/beewii/rag/internal/core/sources/port/driven"
)

// defaultRegion signs the requests of a source that names no region, as
// most S3-compatible services expect.
const defaultRegion = "us-east-1"

var (
	errNotS3      = errors.New("s3: not an S3 source with an S3 credential")
	errPlainHTTP  = errors.New("s3: plain HTTP endpoints are refused in production")
	errPageLength = fmt.Errorf("s3 discover: the page length must be between 1 and %d", domain.MaxPageLength)
	errItem       = errors.New("s3 open: the item is not an object below the source prefix")
	errTruncated  = errors.New("s3 discover: truncated listing without a continuation token")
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
func (c *Connector) Test(ctx context.Context, source domain.Source, secret domain.Credential) domain.TestOutcome {
	api, err := c.api(source, secret)
	if err != nil {
		return domain.TestFailed
	}
	listing, err := api.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
		Bucket:  aws.String(source.S3.Bucket),
		Prefix:  prefix(source),
		MaxKeys: aws.Int32(1),
	})
	if err != nil {
		return classify(err)
	}
	if len(listing.Contents) == 0 {
		return domain.TestSucceeded
	}
	_, err = api.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: aws.String(source.S3.Bucket), Key: listing.Contents[0].Key})
	// The listing proved the credential: a key deleted since proves nothing
	// more.
	if err != nil && !notFound(err) {
		return classify(err)
	}
	return domain.TestSucceeded
}

// Discover returns one page of the objects below the prefix.
func (c *Connector) Discover(ctx context.Context, source domain.Source, secret domain.Credential, cursor string, limit int) (domain.Page, error) {
	if limit < 1 || limit > domain.MaxPageLength {
		return domain.Page{}, errPageLength
	}
	api, err := c.api(source, secret)
	if err != nil {
		return domain.Page{}, err
	}
	input := &awss3.ListObjectsV2Input{
		Bucket:  aws.String(source.S3.Bucket),
		Prefix:  prefix(source),
		MaxKeys: aws.Int32(int32(limit)),
	}
	if cursor != "" {
		input.ContinuationToken = aws.String(cursor)
	}
	listing, err := api.ListObjectsV2(ctx, input)
	if err != nil {
		return domain.Page{}, failure("discover", err)
	}
	var page domain.Page
	if aws.ToBool(listing.IsTruncated) {
		if page.Next = aws.ToString(listing.NextContinuationToken); page.Next == "" {
			return domain.Page{}, errTruncated
		}
	}
	for _, object := range listing.Contents {
		key := aws.ToString(object.Key)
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
func (c *Connector) Open(ctx context.Context, source domain.Source, secret domain.Credential, itemID string) (io.ReadCloser, error) {
	api, err := c.api(source, secret)
	if err != nil {
		return nil, err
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

func prefix(source domain.Source) *string {
	if source.S3.Prefix == "" {
		return nil
	}
	return aws.String(source.S3.Prefix)
}

// below accepts the key of an object below the prefix of the source, and
// refuses a folder marker.
func below(source domain.Source, key string) bool {
	return key != "" && !strings.HasSuffix(key, "/") && strings.HasPrefix(key, source.S3.Prefix)
}

func item(prefix, key string, head *awss3.HeadObjectOutput) domain.Item {
	name := key[strings.LastIndex(key, "/")+1:]
	path := strings.TrimPrefix(strings.TrimPrefix(key, prefix), "/")
	if path == "" {
		path = name
	}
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

// body classifies the errors of a read, which may name the endpoint.
type body struct{ io.ReadCloser }

func (b body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = failure("read", err)
	}
	return n, err
}
