package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"testing"
	"time"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	"github.com/kvitrvn/go-saas/internal/core/auth/port/driven"
	authservice "github.com/kvitrvn/go-saas/internal/core/auth/service"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/service"
)

// localeUsers stores what the auth service hands persistence, so the test
// runs the real member normalization behind the handler.
type localeUsers struct {
	driven.UserStore
	calls   int
	account authdomain.AccountProvisioning
}

func (u *localeUsers) EnsureUser(_ context.Context, _ authdomain.ProvisioningActor, account authdomain.AccountProvisioning, _ *authdomain.WriteCondition) (authdomain.User, error) {
	u.calls++
	u.account = account
	return authdomain.User{ID: account.UserID, TenantID: account.TenantID, Email: account.Email, DisplayName: account.DisplayName, Locale: account.Locale, TenantRole: account.TenantRole, UpdatedAt: time.UnixMicro(1790812800123456)}, nil
}

type localeSessions struct{ driven.HostSessionStore }
type localeAuthRequests struct{ driven.AuthRequestStore }
type localeHandoffs struct{ driven.HandoffStore }

func localeMemberHandler(t *testing.T, users *localeUsers) http.Handler {
	t.Helper()
	members, err := authservice.New(authservice.Dependencies{Users: users, Sessions: localeSessions{}, AuthRequests: localeAuthRequests{}, Handoffs: localeHandoffs{}}, time.Hour, time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Members: members, AllowedClientURIs: []string{allowedURI}})
}

func TestMemberPutNormalizesAndReturnsTheLocale(t *testing.T) {
	for _, tc := range []struct{ name, field, stored string }{
		{name: "omitted"},
		{name: "empty", field: `,"locale":""`},
		{name: "blank", field: `,"locale":" "`},
		{name: "supported", field: `,"locale":"fr"`, stored: "fr"},
		{name: "trimmed", field: `,"locale":" es-419 "`, stored: "es-419"},
		{name: "unsupported kept", field: `,"locale":"pt-BR"`, stored: "pt-BR"},
		{name: "script and region", field: `,"locale":"zh-Hant-TW"`, stored: "zh-Hant-TW"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			users := &localeUsers{}
			body := `{"email":"fixture@example.test","tenant_role":"member","status":"active"` + tc.field + `}`
			response := authorizedRequest(t, localeMemberHandler(t, users), http.MethodPut, "/v1/tenants/"+provisionTenant+"/members/"+provisionMember, body, "application/json", allowedURI)
			if response.Code != http.StatusOK || users.calls != 1 || users.account.Locale != tc.stored {
				t.Fatalf("status=%d calls=%d stored=%q", response.Code, users.calls, users.account.Locale)
			}
			want := map[string]string{"email": "fixture@example.test", "tenant_role": "member", "status": "active"}
			if tc.stored != "" {
				want["locale"] = tc.stored
			}
			var got map[string]string
			if json.Unmarshal(response.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("representation=%s", response.Body.String())
			}
		})
	}
}

func TestMemberPutRejectsANonCanonicalLocale(t *testing.T) {
	for _, field := range []string{`null`, `42`, `"FR"`, `"fr-fr"`, `"fr_FR"`, `"en-us"`, `"english"`, `"e"`, `"fr-Latn-fr"`, `"en-US-x-test"`, `"zh-hant-TW"`, `"de-CH-1996"`, `"abcd-Hant-419"`} {
		t.Run(field, func(t *testing.T) {
			users := &localeUsers{}
			body := `{"email":"fixture@example.test","tenant_role":"member","status":"active","locale":` + field + `}`
			response := authorizedRequest(t, localeMemberHandler(t, users), http.MethodPut, "/v1/tenants/"+provisionTenant+"/members/"+provisionMember, body, "application/json", allowedURI)
			if response.Code != http.StatusBadRequest || users.calls != 0 {
				t.Fatalf("status=%d calls=%d body=%s", response.Code, users.calls, response.Body.String())
			}
		})
	}
}

type localeReads struct {
	service.ProvisioningReadStore
	account domain.Account
}

func (r localeReads) ReadMember(context.Context, string, string) (domain.Account, error) {
	return r.account, nil
}
func (r localeReads) ListProvisioningMembers(context.Context, string, domain.ReadPage) ([]domain.Account, error) {
	return []domain.Account{r.account}, nil
}

func TestMemberGetReturnsTheStoredLocale(t *testing.T) {
	for _, locale := range []string{"", "pt-BR"} {
		account := domain.Account{TenantID: provisionTenant, UserID: provisionMember, Email: "fixture@example.test", Locale: locale, TenantRole: domain.TenantRoleMember, Status: domain.StatusActive, UpdatedAt: time.UnixMicro(1790812800123456)}
		h := NewHandler(Options{Reads: service.NewProvisioningReader(localeReads{account: account}), CursorKey: bytes.Repeat([]byte{1}, 32), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), AllowedClientURIs: []string{allowedURI}})
		want := map[string]any{"email": "fixture@example.test", "tenant_role": "member", "status": "active"}
		if locale != "" {
			want["locale"] = locale
		}
		unit := authorizedRequest(t, h, http.MethodGet, "/v1/tenants/"+provisionTenant+"/members/"+provisionMember, "", "", allowedURI)
		var got map[string]any
		if unit.Code != http.StatusOK || json.Unmarshal(unit.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("locale %q: status=%d body=%s", locale, unit.Code, unit.Body.String())
		}
		list := authorizedRequest(t, h, http.MethodGet, "/v1/tenants/"+provisionTenant+"/members", "", "", allowedURI)
		var page struct {
			Items []struct {
				Representation map[string]any `json:"representation"`
			} `json:"items"`
		}
		if list.Code != http.StatusOK || json.Unmarshal(list.Body.Bytes(), &page) != nil || len(page.Items) != 1 || !reflect.DeepEqual(page.Items[0].Representation, want) {
			t.Fatalf("locale %q: list status=%d body=%s", locale, list.Code, list.Body.String())
		}
	}
}
