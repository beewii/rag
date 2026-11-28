// Package s3 is the connector of S3-compatible object storage. It implements
// the connector port of the sources context on the AWS SDK for Go v2, built
// from explicit options only: it reads no AWS environment variable, profile,
// shared file or instance metadata.
//
// Every request goes through the HTTP client of the netguard policy, which
// ignores the proxies of the environment. The connector follows no redirect,
// so a signed request never reaches another location, and it refuses a plain
// HTTP endpoint in production before any request. Requests use path-style
// addressing and sign for the region of the source, us-east-1 when it names
// none. The SDK neither retries nor logs: a retry belongs to the caller.
//
// The connection test lists one key below the prefix of the source, then
// reads the metadata of that key, a folder marker included, which needs the
// read permission. An empty bucket or prefix proves the listing only.
//
// Discovery lists the keys below the prefix, taken literally as S3 does, one
// page per call, and passes the continuation token of the provider through
// as the cursor. A listing asks for URL-encoded keys, since S3 accepts keys
// that XML cannot carry, and decodes them only when the answer says it
// encoded them; a service that ignores the request cannot list such a key,
// and its page fails. Discovery reads the metadata of each key, because only
// that answer carries the version identifier and the content type. A key
// ending in "/" is a folder marker and is skipped, as is a key deleted
// between the listing and its metadata. The item identifier is the full
// object key, its path the key after the last "/" of the prefix, the folder
// every listed key shares, and its name the last segment of the key. Its
// version is the version identifier when the bucket keeps versions, and the
// entity tag otherwise: either one tells that an object changed, never what
// it holds.
//
// No optional capability is declared. S3 offers no listing of changes since
// a point in time, the change notifications of a bucket need infrastructure
// RAG does not run, and object ACLs are not member permissions. An entity tag
// is not a content hash, and the checksum of an object is absent from some
// services and objects, varies in algorithm, and may combine the checksums
// of its parts, so neither fills the fingerprint of an item.
//
// A read streams the current object at a key below the prefix, never writes
// it to a local file, and ends when its context is canceled. Errors name the
// operation and a classified reason only, never a provider message, an
// address, a bucket, a key or a credential, and unwrap to a context error
// alone; their Outcome is that reason. A listing refused with InvalidArgument
// for a continuation token is sources.ErrCursorRefused, so that
// synchronization restarts from the first page. See
// docs/implementation/02-sources-and-connectors.md.
package s3
