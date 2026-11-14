// Package indecisserve implements the embedding port of indexing over the
// OpenAI-compatible embeddings API of indecis-serve: POST {base}/v1/embeddings
// with the model name of a profile, the texts, and the bearer key of the
// deployment. Another endpoint that speaks the same API can replace it.
//
// Background calls carry no member token: the key of the deployment is their
// identity. Neither the key nor a text ever appears in an error, and the
// adapter logs nothing; its caller logs identifiers, counts and durations.
// Redirects and ambient proxies are refused, and a response is read within a
// bound derived from its batch and its dimension.
//
// Texts are sent in batches of BatchSize, and at most Concurrency requests are
// in flight at once across every caller of one Client. A response must hold
// one vector per text, each placed by its index, for the model asked and of
// exactly its dimension; anything else is ErrEmbeddingMisconfigured, never a
// truncation, and no partial result is returned.
//
// Each attempt of a request lasts at most Timeout. A failure that can clear
// on its own, a transport error, a timeout, a 408, a 429 or a server error,
// is retried up to three times, after 1, 2 and 4 seconds, or after the
// Retry-After it carries, 30 seconds at most; once the retries are spent it
// is ErrEmbeddingUnavailable. A 413 or a 422 refuses the batch for its
// content: ErrEmbeddingRefused, a failure of the document. Every other
// status, a 400 included, which can mean an unknown model as well as a
// malformed request, is ErrEmbeddingMisconfigured. A batch keeps its slot
// through its retry delays, so a failing service takes no more requests
// meanwhile; with the defaults one batch lasts at most four attempts of 60
// seconds and three delays of 30 seconds. A caller that cancels gets the
// error of its context. See docs/implementation/05-indexing.md.
package indecisserve
