package credential

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/beewii/rag/internal/core/sources/domain"
)

const (
	tenant       = "0b9f6d1e-5a52-4d0a-9d3e-6f1f0a3c2b10"
	organization = "7c1d2e3f-4a5b-4c6d-8e7f-901a2b3c4d5e"
	source       = "11111111-2222-4333-8444-555555555555"
	secret       = "canary-wJalrXUtnFEMI-K7MDENG"
)

func key(fill byte) []byte { return bytes.Repeat([]byte{fill}, 32) }

func scope(t *testing.T, tenantID, organizationID string) domain.Scope {
	t.Helper()
	s, err := domain.NewScope(tenantID, organizationID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func s3Credential() domain.Credential {
	return domain.Credential{Provider: domain.ProviderS3, S3: &domain.S3Credential{AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: secret}}
}

func keyring(t *testing.T, current string, keys map[string][]byte) *Keyring {
	t.Helper()
	k, err := NewKeyring(current, keys)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestNewKeyringValidatesItsKeys(t *testing.T) {
	for name, build := range map[string]func() (*Keyring, error){
		"missing current key": func() (*Keyring, error) { return NewKeyring("a", map[string][]byte{"b": key(1)}) },
		"short key":           func() (*Keyring, error) { return NewKeyring("a", map[string][]byte{"a": key(1)[:16]}) },
		"long key":            func() (*Keyring, error) { return NewKeyring("a", map[string][]byte{"a": append(key(1), 0)}) },
		"invalid identifier":  func() (*Keyring, error) { return NewKeyring("A B", map[string][]byte{"A B": key(1)}) },
	} {
		if _, err := build(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if !ValidKeyID("2026-11.primary_1") || ValidKeyID("") || ValidKeyID(strings.Repeat("a", 33)) || ValidKeyID("Key") {
		t.Fatal("key identifier rule")
	}
}

func TestSealOpensOnlyForItsSource(t *testing.T) {
	k := keyring(t, "current", map[string][]byte{"current": key(1)})
	home := scope(t, tenant, organization)
	sealed, err := k.Seal(home, source, s3Credential())
	if err != nil {
		t.Fatal(err)
	}
	if sealed.Version != FormatVersion || sealed.KeyID != "current" || len(sealed.Nonce) != 12 || bytes.Contains(sealed.Ciphertext, []byte(secret)) {
		t.Fatalf("sealed = %+v", sealed)
	}
	opened, err := k.Open(home, source, sealed)
	if err != nil || opened.Provider != domain.ProviderS3 || opened.S3.SecretAccessKey != secret || opened.S3.AccessKeyID != "AKIAEXAMPLE" {
		t.Fatalf("opened = %v, %v", opened.S3, err)
	}
	again, err := k.Seal(home, source, s3Credential())
	if err != nil || bytes.Equal(again.Nonce, sealed.Nonce) || bytes.Equal(again.Ciphertext, sealed.Ciphertext) {
		t.Fatal("two seals of one credential must differ")
	}

	other := "22222222-2222-4333-8444-555555555555"
	moved := map[string]func() (domain.Credential, error){
		"another source":       func() (domain.Credential, error) { return k.Open(home, other, sealed) },
		"another organization": func() (domain.Credential, error) { return k.Open(scope(t, tenant, other), source, sealed) },
		"another tenant":       func() (domain.Credential, error) { return k.Open(scope(t, other, organization), source, sealed) },
	}
	for name, open := range moved {
		if _, err := open(); !errors.Is(err, domain.ErrCredentialUnreadable) {
			t.Errorf("record opened for %s: %v", name, err)
		}
	}
}

func TestOpenRefusesAChangedRecordOrAnotherKey(t *testing.T) {
	k := keyring(t, "current", map[string][]byte{"current": key(1)})
	home := scope(t, tenant, organization)
	sealed, err := k.Seal(home, source, s3Credential())
	if err != nil {
		t.Fatal(err)
	}
	changes := map[string]func(*Sealed){
		"flipped ciphertext byte": func(s *Sealed) { s.Ciphertext[0] ^= 1 },
		"flipped tag byte":        func(s *Sealed) { s.Ciphertext[len(s.Ciphertext)-1] ^= 1 },
		"flipped nonce byte":      func(s *Sealed) { s.Nonce[0] ^= 1 },
		"short nonce":             func(s *Sealed) { s.Nonce = s.Nonce[:8] },
		"unknown key":             func(s *Sealed) { s.KeyID = "unknown" },
		"other version":           func(s *Sealed) { s.Version = 2 },
	}
	for name, change := range changes {
		tampered := Sealed{Version: sealed.Version, KeyID: sealed.KeyID, Nonce: bytes.Clone(sealed.Nonce), Ciphertext: bytes.Clone(sealed.Ciphertext)}
		change(&tampered)
		if _, err := k.Open(home, source, tampered); !errors.Is(err, domain.ErrCredentialUnreadable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The same identifier naming another key does not open the record.
	impostor := keyring(t, "current", map[string][]byte{"current": key(2)})
	if _, err := impostor.Open(home, source, sealed); !errors.Is(err, domain.ErrCredentialUnreadable) {
		t.Fatalf("wrong key: %v", err)
	}
}

func TestResealMovesARecordUnderTheCurrentKey(t *testing.T) {
	home := scope(t, tenant, organization)
	smb := domain.Credential{Provider: domain.ProviderSMB, SMB: &domain.SMBCredential{Username: "reader", Password: secret, Domain: "CORP"}}
	old := keyring(t, "old", map[string][]byte{"old": key(1)})
	sealed, err := old.Seal(home, source, smb)
	if err != nil {
		t.Fatal(err)
	}
	rotating := keyring(t, "new", map[string][]byte{"new": key(2), "old": key(1)})
	if opened, err := rotating.Open(home, source, sealed); err != nil || opened.SMB.Password != secret {
		t.Fatalf("a retired key must still open: %v", err)
	}
	moved, err := rotating.Reseal(home, source, sealed)
	if err != nil || moved.KeyID != "new" {
		t.Fatalf("resealed = %+v, %v", moved, err)
	}
	if again, err := rotating.Reseal(home, source, moved); err != nil || !bytes.Equal(again.Ciphertext, moved.Ciphertext) {
		t.Fatal("a record under the current key must stay unchanged")
	}
	current := keyring(t, "new", map[string][]byte{"new": key(2)})
	if opened, err := current.Open(home, source, moved); err != nil || opened.SMB.Username != "reader" || opened.SMB.Domain != "CORP" {
		t.Fatalf("after rotation the current key alone opens: %v", err)
	}
	if _, err := current.Open(home, source, sealed); !errors.Is(err, domain.ErrCredentialUnreadable) {
		t.Fatalf("a record of a removed key: %v", err)
	}
}

func TestNilKeyringIsUnavailable(t *testing.T) {
	var k *Keyring
	home := scope(t, tenant, organization)
	if _, err := k.Seal(home, source, s3Credential()); !errors.Is(err, domain.ErrCredentialUnavailable) {
		t.Fatalf("seal: %v", err)
	}
	if _, err := k.Open(home, source, Sealed{}); !errors.Is(err, domain.ErrCredentialUnavailable) {
		t.Fatalf("open: %v", err)
	}
	if _, err := k.Reseal(home, source, Sealed{}); !errors.Is(err, domain.ErrCredentialUnavailable) || k.CurrentKeyID() != "" {
		t.Fatalf("reseal: %v", err)
	}
}

// Every failure names a rule, never a key, a plaintext or a ciphertext.
func TestErrorsCarryNoSecret(t *testing.T) {
	k := keyring(t, "current", map[string][]byte{"current": key(7)})
	home := scope(t, tenant, organization)
	sealed, err := k.Seal(home, source, s3Credential())
	if err != nil {
		t.Fatal(err)
	}
	sealed.Ciphertext[0] ^= 1
	_, openErr := k.Open(home, source, sealed)
	_, keyErr := NewKeyring("x", map[string][]byte{"x": []byte(secret)})
	for _, err := range []error{openErr, keyErr} {
		if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), string(key(7))) {
			t.Fatalf("error = %v", err)
		}
	}
}

func TestSealRefusesACredentialOfAnotherShape(t *testing.T) {
	k := keyring(t, "current", map[string][]byte{"current": key(1)})
	home := scope(t, tenant, organization)
	for name, item := range map[string]domain.Credential{
		"no part":                  {Provider: domain.ProviderS3},
		"part of another provider": {Provider: domain.ProviderSMB, S3: s3Credential().S3},
		"unknown provider":         {Provider: "ftp"},
	} {
		if _, err := k.Seal(home, source, item); !errors.Is(err, domain.ErrInvalidCredential) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
