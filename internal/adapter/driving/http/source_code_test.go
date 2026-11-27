package httpadapter

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/a-h/templ"

	authdomain "github.com/beewii/rag/internal/core/auth/domain"
	tenantdomain "github.com/beewii/rag/internal/core/tenancy/domain"
)

const testSourceCodeURL = "https://git.example.com/rag?ref=v1&x=2"

// testSourceCodeHref is testSourceCodeURL as an attribute renders it.
const testSourceCodeHref = `href="https://git.example.com/rag?ref=v1&amp;x=2"`

func newSourceCodeTestHandler(auth *fakeAuth, tenancy *fakeTenancy, sourceCodeURL string) http.Handler {
	return NewHandler(Options{
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		Readiness:              fakeReadiness{},
		Auth:                   auth,
		Tenancy:                tenancy,
		Platform:               fakePlatform{},
		BaseURL:                "http://app.localhost:8080",
		SourceCodeURL:          sourceCodeURL,
		SessionTTL:             time.Hour,
		AuthRequestTTL:         10 * time.Minute,
		AuthHandoffTTL:         time.Minute,
		AuthRateLimitPerClient: 30,
		AuthRateLimitGlobal:    100,
		TenantConsoleWrites:    true,
		Standalone:             true,
		Development:            true,
	})
}

// expectOneSourceCodeLink checks the link and its label; label is the
// catalog key when the template renders outside the localize middleware.
func expectOneSourceCodeLink(t *testing.T, body, label string) {
	t.Helper()
	if got := strings.Count(body, testSourceCodeHref); got != 1 {
		t.Fatalf("source code links=%d, want 1:\n%s", got, body)
	}
	if !strings.Contains(body, testSourceCodeHref+` rel="noopener" hx-boost="false"`) || !strings.Contains(body, ">"+label+"</a>") {
		t.Fatalf("source code link attributes or label missing:\n%s", body)
	}
}

// Every shell and centered page carries the link in its document and in the
// fragment a boosted navigation swaps in, since the fragment has no layout.
func TestSourceCodeLinkInEveryShellAndEntryPage(t *testing.T) {
	platformAdmin := authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301", PlatformRole: "admin:platform"}
	for _, tt := range []struct {
		name     string
		url      string
		status   int
		identity *authdomain.Identity
		session  bool
		owner    bool
	}{
		{name: "sign-in", url: "http://demo.localhost/sign-in", status: http.StatusOK},
		{name: "tenant choice", url: "http://app.localhost:8080/tenants", status: http.StatusOK, identity: &platformAdmin, session: true},
		{name: "platform", url: "http://app.localhost:8080/platform", status: http.StatusOK, identity: &platformAdmin, session: true},
		{name: "organizations", url: "http://demo.localhost/organizations", status: http.StatusOK, session: true},
		{name: "organization shell", url: "http://demo.localhost/o/main/", status: http.StatusOK, session: true},
		{name: "tenant console shell", url: "http://demo.localhost/admin", status: http.StatusOK, session: true, owner: true},
		{name: "not found", url: "http://demo.localhost/missing", status: http.StatusNotFound, session: true},
	} {
		for _, fragment := range []bool{false, true} {
			name := tt.name + " document"
			if fragment {
				name = tt.name + " fragment"
			}
			t.Run(name, func(t *testing.T) {
				auth, tenancy := defaultFakes()
				if tt.owner {
					auth, tenancy = ownerFakes()
				}
				tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
				if tt.identity != nil {
					auth.identity = *tt.identity
				}
				req := httptest.NewRequest(http.MethodGet, tt.url, nil)
				if tt.session {
					req.AddCookie(session())
				}
				if fragment {
					req.Header.Set("HX-Request", "true")
				}
				rec := httptest.NewRecorder()
				newSourceCodeTestHandler(auth, tenancy, testSourceCodeURL).ServeHTTP(rec, req)
				body := rec.Body.String()
				if rec.Code != tt.status {
					t.Fatalf("status=%d, want %d:\n%s", rec.Code, tt.status, body)
				}
				if isDocument := strings.Contains(body, "<!doctype html>"); isDocument == fragment {
					t.Fatalf("document=%v, want %v", isDocument, !fragment)
				}
				expectOneSourceCodeLink(t, body, "Source code")
			})
		}
	}
}

// The notice and failure pages are reached from many routes; their templates
// are rendered with the context render gives them.
func TestSourceCodeLinkOnNoticePages(t *testing.T) {
	ctx := withSourceCodeURL(t.Context(), testSourceCodeURL)
	for _, tt := range []struct {
		name           string
		page, fragment templ.Component
	}{
		{name: "notice", page: noticePage("sources.notice.title", "sources.notice.title", "sources.error.conflict"), fragment: noticeMain("sources.notice.title", "sources.notice.title", "sources.error.conflict")},
		{name: "forbidden", page: forbiddenPage(), fragment: forbiddenMain()},
		{name: "not found", page: notFoundPage(), fragment: notFoundMain()},
		{name: "authentication failure", page: authFailurePage("auth_failure.title", "/sign-in"), fragment: authFailureMain("auth_failure.title", "/sign-in")},
	} {
		for kind, component := range map[string]templ.Component{"document": tt.page, "fragment": tt.fragment} {
			t.Run(tt.name+" "+kind, func(t *testing.T) {
				var body bytes.Buffer
				if err := component.Render(ctx, &body); err != nil {
					t.Fatal(err)
				}
				expectOneSourceCodeLink(t, body.String(), "layout.source_code")
			})
		}
	}
}

func TestSourceCodeLinkAbsentWithoutURLAndTranslated(t *testing.T) {
	auth, tenancy := defaultFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	signIn := request(t, newSourceCodeTestHandler(auth, tenancy, ""), http.MethodGet, "http://demo.localhost/sign-in", nil)
	if signIn.Code != http.StatusOK || strings.Contains(signIn.Body.String(), "Source code") {
		t.Fatalf("status=%d, source code link rendered without a URL", signIn.Code)
	}
	home := request(t, newSourceCodeTestHandler(auth, tenancy, ""), http.MethodGet, "http://demo.localhost/o/main/", nil, session())
	if home.Code != http.StatusOK || strings.Contains(home.Body.String(), "Source code") {
		t.Fatalf("status=%d, source code link rendered in the shell without a URL", home.Code)
	}

	rec := localizedRequest(t, newSourceCodeTestHandler(auth, tenancy, testSourceCodeURL), "http://demo.localhost/sign-in", "fr", false)
	if !strings.Contains(rec.Body.String(), ">Code source</a>") {
		t.Fatalf("French source code link label missing:\n%s", rec.Body)
	}
}
