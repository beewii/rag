package smtp

import (
	"context"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"

	"golang.org/x/text/language"

	"github.com/kvitrvn/go-saas/internal/core/accessmail/domain"
	"github.com/kvitrvn/go-saas/internal/i18n"
)

func TestSenderRejectsHeaderInjectionBeforeConnecting(t *testing.T) {
	locales, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	sender := New(Config{Address: "invalid:1", From: "no-reply@example.com", BaseURL: "https://app.example.com", Printer: locales.Printer(language.English)})
	err = sender.SendAccess(context.Background(), domain.Message{ID: "message", Recipient: "owner@example.com\r\nBcc:x@example.com", TenantName: "Tenant"})
	if err == nil || !strings.Contains(err.Error(), "invalid SMTP message fields") {
		t.Fatalf("error=%v", err)
	}
}

func TestAccessMessageIsLocalizedAndEncoded(t *testing.T) {
	locales, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	sender := New(Config{From: "no-reply@example.com", BaseURL: "https://app.example.com", Printer: locales.Printer(language.French)})
	raw, err := sender.accessMessage(domain.Message{ID: "message", Recipient: "owner@example.com", TenantName: "Démo"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil || subject != "Accès à Démo" {
		t.Fatalf("subject=%q err=%v", subject, err)
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r > 127 }) {
		t.Fatal("message is not 7-bit")
	}
	body, err := io.ReadAll(quotedprintable.NewReader(parsed.Body))
	if err != nil {
		t.Fatal(err)
	}
	want := "Votre accès à Démo est prêt. Connectez-vous avec l'e-mail vérifié de votre fournisseur d'identité :\r\nhttps://app.example.com/sign-in\r\n"
	if string(body) != want {
		t.Fatalf("body=%q", body)
	}
}

func TestNewRequiresAPrinter(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("New accepted a nil Printer")
		}
	}()
	New(Config{Address: "invalid:1", From: "no-reply@example.com", BaseURL: "https://app.example.com"})
}
