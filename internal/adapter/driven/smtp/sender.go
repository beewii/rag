package smtp

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	netsmtp "net/smtp"
	"net/url"
	"strings"
	"time"

	"golang.org/x/text/message"

	"github.com/kvitrvn/go-saas/internal/core/accessmail/domain"
	"github.com/kvitrvn/go-saas/internal/core/accessmail/port/driven"
)

type Config struct {
	Address, From, Username, Password, BaseURL string
	StartTLS                                   bool
	Timeout                                    time.Duration
	// Printer formats the subject and body in the deployment's default
	// language. It is required: New panics without it.
	Printer *message.Printer
}
type Sender struct{ config Config }

var _ driven.Sender = (*Sender)(nil)

func New(config Config) *Sender {
	if config.Printer == nil {
		panic("smtp: Config.Printer is required")
	}
	if config.Timeout <= 0 {
		config.Timeout = 15 * time.Second
	}
	return &Sender{config: config}
}

func (s *Sender) SendAccess(ctx context.Context, message domain.Message) error {
	if strings.ContainsAny(s.config.From, "\r\n") || strings.ContainsAny(message.Recipient, "\r\n") || strings.ContainsAny(message.TenantName, "\r\n") {
		return errors.New("invalid SMTP message fields")
	}
	dialer := net.Dialer{Timeout: s.config.Timeout}
	conn, err := dialer.DialContext(ctx, "tcp", s.config.Address)
	if err != nil {
		return fmt.Errorf("connect SMTP: %w", err)
	}
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(s.config.Timeout))
	host, _, err := net.SplitHostPort(s.config.Address)
	if err != nil {
		return fmt.Errorf("parse SMTP address: %w", err)
	}
	client, err := netsmtp.NewClient(conn, host)
	if err != nil {
		return fmt.Errorf("open SMTP client: %w", err)
	}
	defer client.Close()
	if s.config.StartTLS {
		if err := client.StartTLS(&tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}); err != nil {
			return fmt.Errorf("start SMTP TLS: %w", err)
		}
	}
	if s.config.Username != "" {
		if err := client.Auth(netsmtp.PlainAuth("", s.config.Username, s.config.Password, host)); err != nil {
			return fmt.Errorf("authenticate SMTP: %w", err)
		}
	}
	if err := client.Mail(s.config.From); err != nil {
		return fmt.Errorf("set SMTP sender: %w", err)
	}
	if err := client.Rcpt(message.Recipient); err != nil {
		return fmt.Errorf("set SMTP recipient: %w", err)
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("open SMTP body: %w", err)
	}
	body, err := s.accessMessage(message)
	if err != nil {
		_ = w.Close()
		return err
	}
	bw := bufio.NewWriter(w)
	if _, err := bw.WriteString(body); err != nil {
		_ = w.Close()
		return fmt.Errorf("write SMTP body: %w", err)
	}
	if err := bw.Flush(); err != nil {
		_ = w.Close()
		return fmt.Errorf("flush SMTP body: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("close SMTP body: %w", err)
	}
	if err := client.Quit(); err != nil {
		return fmt.Errorf("quit SMTP: %w", err)
	}
	return nil
}

// accessMessage renders the headers and the quoted-printable body. The
// subject is RFC 2047 encoded because translations are not ASCII.
func (s *Sender) accessMessage(message domain.Message) (string, error) {
	base, _ := url.Parse(s.config.BaseURL)
	link := strings.TrimSuffix(s.config.BaseURL, "/") + "/sign-in"
	messageIDHost := base.Hostname()
	if messageIDHost == "" {
		messageIDHost = "localhost"
	}
	subject := mime.QEncoding.Encode("utf-8", s.config.Printer.Sprintf("email.access.subject", message.TenantName))
	var text strings.Builder
	encoder := quotedprintable.NewWriter(&text)
	if _, err := encoder.Write([]byte(s.config.Printer.Sprintf("email.access.body", message.TenantName) + "\r\n" + link + "\r\n")); err != nil {
		return "", fmt.Errorf("encode SMTP body: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return "", fmt.Errorf("encode SMTP body: %w", err)
	}
	return fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n%s", s.config.From, message.Recipient, subject, message.ID, messageIDHost, text.String()), nil
}
