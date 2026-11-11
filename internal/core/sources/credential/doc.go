// Package credential seals source credentials at rest with AES-256-GCM from
// the standard library.
//
// A Keyring holds the current key, which seals, and the retired keys, which
// only open while a rotation moves their records under the current key. The
// operator supplies every key through RAG_* variables; no key ever enters the
// database. A nil Keyring is a deployment without a key: RAG starts, and
// refuses to save or use a credential.
//
// Each Sealed record keeps its format version, the identifier of its key, a
// random 96-bit nonce and the ciphertext with its tag. The tenant, the
// organization, the source and the format version are the additional
// authenticated data, length-prefixed, so a record opens only for the source
// it was sealed for. Every failure to open is ErrCredentialUnreadable, and no
// error carries a key, a plaintext or a ciphertext. See
// docs/implementation/02-sources-and-connectors.md.
package credential
