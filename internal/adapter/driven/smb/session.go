package smb

import (
	"context"
	"io/fs"
	"net"
	"strconv"
	"strings"
	"time"

	smb2 "github.com/cloudsoda/go-smb2"

	"github.com/beewii/rag/internal/adapter/driven/netguard"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// dialer mounts a share over a connection of the guarded dialer.
type dialer struct {
	policy  netguard.Policy
	timeout time.Duration
}

func (d dialer) mount(ctx context.Context, location domain.SMBLocation, account domain.SMBCredential) (share, error) {
	host := strings.Trim(location.Host, "[]")
	conn, err := d.policy.Dialer(d.timeout).DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(location.Port)))
	if err != nil {
		return nil, err
	}
	// The library honours the context of each request; closing the
	// connection also ends a negotiation or a read the server stalls.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	end := func() {
		stop()
		_ = conn.Close()
	}
	client := &smb2.Dialer{
		Negotiator: smb2.Negotiator{RequireMessageSigning: true},
		Initiator:  &smb2.NTLMInitiator{User: account.Username, Password: account.Password, Domain: account.Domain},
	}
	session, err := client.DialConn(ctx, conn, host)
	if err != nil {
		end()
		return nil, err
	}
	mounted, err := session.WithContext(ctx).Mount(location.Share)
	if err != nil {
		end()
		return nil, err
	}
	return &mountedShare{share: mounted.WithContext(ctx), end: end}, nil
}

// mountedShare is the share of one call and the connection it runs on.
type mountedShare struct {
	share *smb2.Share
	end   func()
}

func (m *mountedShare) ReadDir(name string) ([]fs.FileInfo, error) { return m.share.ReadDir(name) }

func (m *mountedShare) Open(name string) (file, error) {
	opened, err := m.share.Open(name)
	if err != nil {
		return nil, err
	}
	return opened, nil
}

// close closes the connection, which ends the share and the session on the
// server: a log off would be one more request a stalled server could hold.
func (m *mountedShare) close() { m.end() }
