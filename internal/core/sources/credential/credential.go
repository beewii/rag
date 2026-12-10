package credential

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/beewii/rag/internal/core/sources/domain"
)

// FormatVersion is the version of the sealed record and of its plaintext
// encoding. It is bound into the additional authenticated data.
const FormatVersion = 1

const (
	keyLength   = 32
	nonceLength = 12
	// maxPlaintext bounds the encoded credential; the fields of a credential
	// are bounded much lower.
	maxPlaintext = 4096
)

var keyIdentifier = regexp.MustCompile(`^[a-z0-9._-]{1,32}$`)

// ValidKeyID reports whether id can name a key: 1 to 32 lower-case letters,
// digits, dots, underscores and hyphens.
func ValidKeyID(id string) bool { return keyIdentifier.MatchString(id) }

// Sealed is a credential encrypted for one source. The key identifier names
// the key that opens it; the key itself never leaves the process.
type Sealed struct {
	Version    int
	KeyID      string
	Nonce      []byte
	Ciphertext []byte
}

// Keyring holds the current key, which seals, and the retired keys, which
// only open, during a rotation. A nil Keyring is a deployment without a key:
// it seals and opens nothing.
type Keyring struct {
	current string
	aeads   map[string]cipher.AEAD
}

// NewKeyring builds a keyring from keys by identifier, sealing with the key
// named current. Each key is 32 bytes for AES-256. The keyring keeps no copy
// of the key bytes, only the cipher built from them.
func NewKeyring(current string, keys map[string][]byte) (*Keyring, error) {
	if _, ok := keys[current]; !ok {
		return nil, errors.New("credential keyring: the current key is missing")
	}
	aeads := make(map[string]cipher.AEAD, len(keys))
	for id, key := range keys {
		if !ValidKeyID(id) {
			return nil, errors.New("credential keyring: a key identifier is not valid")
		}
		if len(key) != keyLength {
			return nil, fmt.Errorf("credential keyring: key %s is not %d bytes", id, keyLength)
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, fmt.Errorf("credential keyring: key %s: %w", id, err)
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, fmt.Errorf("credential keyring: key %s: %w", id, err)
		}
		aeads[id] = aead
	}
	return &Keyring{current: current, aeads: aeads}, nil
}

// CurrentKeyID names the key that seals; it is empty for a nil keyring.
func (k *Keyring) CurrentKeyID() string {
	if k == nil {
		return ""
	}
	return k.current
}

// payload is the encoding of a credential inside the ciphertext.
type payload struct {
	Provider        string `json:"provider"`
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"`
	Username        string `json:"username,omitempty"`
	Password        string `json:"password,omitempty"`
	Domain          string `json:"domain,omitempty"`
}

// Seal encrypts a credential for the source id of scope under the current
// key and a fresh random nonce.
func (k *Keyring) Seal(scope domain.Scope, sourceID string, item domain.Credential) (Sealed, error) {
	if k == nil {
		return Sealed{}, domain.ErrCredentialUnavailable
	}
	if err := bound(scope, sourceID); err != nil {
		return Sealed{}, err
	}
	// A record that would open as another provider is refused here rather
	// than found unreadable at its first use.
	if _, err := domain.NormalizeCredential(item.Provider, item); err != nil {
		return Sealed{}, err
	}
	encoded := payload{Provider: string(item.Provider)}
	switch {
	case item.S3 != nil:
		encoded.AccessKeyID, encoded.SecretAccessKey = item.S3.AccessKeyID, item.S3.SecretAccessKey
	case item.SMB != nil:
		encoded.Username, encoded.Password, encoded.Domain = item.SMB.Username, item.SMB.Password, item.SMB.Domain
	}
	plaintext, err := json.Marshal(encoded)
	if err != nil || len(plaintext) > maxPlaintext {
		return Sealed{}, domain.ErrInvalidCredential
	}
	nonce := make([]byte, nonceLength)
	if _, err := rand.Read(nonce); err != nil {
		return Sealed{}, fmt.Errorf("draw a credential nonce: %w", err)
	}
	aead := k.aeads[k.current]
	return Sealed{
		Version:    FormatVersion,
		KeyID:      k.current,
		Nonce:      nonce,
		Ciphertext: aead.Seal(nil, nonce, plaintext, additionalData(scope, sourceID, FormatVersion)),
	}, nil
}

// Open decrypts a credential sealed for the source id of scope. A record of
// another source, tenant or organization, a changed record, an unknown
// version and a key the keyring lacks are all ErrCredentialUnreadable.
func (k *Keyring) Open(scope domain.Scope, sourceID string, sealed Sealed) (domain.Credential, error) {
	if k == nil {
		return domain.Credential{}, domain.ErrCredentialUnavailable
	}
	if err := bound(scope, sourceID); err != nil {
		return domain.Credential{}, err
	}
	aead, ok := k.aeads[sealed.KeyID]
	if !ok || sealed.Version != FormatVersion || len(sealed.Nonce) != nonceLength {
		return domain.Credential{}, domain.ErrCredentialUnreadable
	}
	plaintext, err := aead.Open(nil, sealed.Nonce, sealed.Ciphertext, additionalData(scope, sourceID, sealed.Version))
	if err != nil {
		return domain.Credential{}, domain.ErrCredentialUnreadable
	}
	var decoded payload
	if err := json.Unmarshal(plaintext, &decoded); err != nil {
		return domain.Credential{}, domain.ErrCredentialUnreadable
	}
	item := domain.Credential{Provider: domain.Provider(decoded.Provider)}
	switch item.Provider {
	case domain.ProviderS3:
		item.S3 = &domain.S3Credential{AccessKeyID: decoded.AccessKeyID, SecretAccessKey: decoded.SecretAccessKey}
	case domain.ProviderSMB:
		item.SMB = &domain.SMBCredential{Username: decoded.Username, Password: decoded.Password, Domain: decoded.Domain}
	default:
		return domain.Credential{}, domain.ErrCredentialUnreadable
	}
	return item, nil
}

// Loader loads the sealed credential of a source.
type Loader interface {
	LoadCredential(ctx context.Context, scope domain.Scope, id string) (Sealed, error)
}

// OpenFor opens the credential of a source for one connector call. A nil
// keyring is domain.ErrCredentialUnavailable, a source without a credential
// the error of loader, and a credential that does not fit the provider of
// the source domain.ErrCredentialUnreadable. A plugin source has no
// credential here: its connector gets an empty one, with or without a
// keyring.
func (k *Keyring) OpenFor(ctx context.Context, loader Loader, scope domain.Scope, item domain.Source) (domain.Credential, error) {
	if item.Provider == domain.ProviderPlugin {
		return domain.Credential{Provider: domain.ProviderPlugin}, nil
	}
	if k == nil {
		return domain.Credential{}, domain.ErrCredentialUnavailable
	}
	sealed, err := loader.LoadCredential(ctx, scope, item.ID)
	if err != nil {
		return domain.Credential{}, fmt.Errorf("load source credential: %w", err)
	}
	secret, err := k.Open(scope, item.ID, sealed)
	if err != nil {
		return domain.Credential{}, err
	}
	if _, err := domain.NormalizeCredential(item.Provider, secret); err != nil {
		return domain.Credential{}, domain.ErrCredentialUnreadable
	}
	return secret, nil
}

// Reseal moves a record under the current key, for the same source. A record
// already under the current key is returned unchanged.
func (k *Keyring) Reseal(scope domain.Scope, sourceID string, sealed Sealed) (Sealed, error) {
	if k == nil {
		return Sealed{}, domain.ErrCredentialUnavailable
	}
	if sealed.KeyID == k.current && sealed.Version == FormatVersion {
		return sealed, nil
	}
	item, err := k.Open(scope, sourceID, sealed)
	if err != nil {
		return Sealed{}, err
	}
	return k.Seal(scope, sourceID, item)
}

func bound(scope domain.Scope, sourceID string) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return domain.ValidateID(sourceID)
}

// additionalData binds a record to its tenant, organization, source and
// format version. Each field is length-prefixed, so no two different
// bindings encode alike.
func additionalData(scope domain.Scope, sourceID string, version int) []byte {
	data := binary.BigEndian.AppendUint16([]byte("rag-source-credential"), uint16(version))
	for _, field := range []string{scope.TenantID(), scope.OrganizationID(), sourceID} {
		data = binary.BigEndian.AppendUint16(data, uint16(len(field)))
		data = append(data, field...)
	}
	return data
}
