// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/beewii/rag/pkg/pluginsdk/pluginv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRequireTokenRefusesBeforeTheHandler(t *testing.T) {
	var seen *http.Request
	handler := requireToken(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r }), "s3cret", nil)
	for name, token := range map[string]string{"missing": "", "wrong": "s3cre", "longer": "s3cret!"} {
		seen = nil
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		if token != "" {
			request.Header.Set(HeaderToken, token)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusForbidden || seen != nil {
			t.Fatalf("%s token: status=%d handler ran=%v", name, recorder.Code, seen != nil)
		}
	}
}

func TestRequireTokenPassesTheRequestAndHidesTheToken(t *testing.T) {
	client, _ := newMemoryHostClient(t)
	var request Request
	var host HostClient
	var token string
	handler := requireToken(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		request, host, token = RequestFromContext(r.Context()), HostClientFromContext(r.Context()), r.Header.Get(HeaderToken)
	}), "s3cret", client)
	incoming := httptest.NewRequest(http.MethodGet, "/", nil)
	for header, value := range map[string]string{HeaderToken: "s3cret", HeaderTenantID: "t", HeaderUserID: "u", HeaderLocale: "fr", HeaderBasePath: "/plugins/example/", HeaderRequestID: "r", HeaderSourceURL: "https://git.example.test", HeaderTheme: "dark", HeaderOrigin: "https://acme.example.test", HeaderBaseOrigin: "https://example.test", HeaderPrincipalID: "p", HeaderPlatformRole: "admin:platform", HeaderOrganizationID: "o", HeaderPermissions: "example.read, ,example.write"} {
		incoming.Header.Set(header, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, incoming)
	want := Request{TenantID: "t", UserID: "u", OrganizationID: "o", PrincipalID: "p", PlatformRole: "admin:platform", Permissions: []string{"example.read", "example.write"}, Locale: "fr", BasePath: "/plugins/example/", RequestID: "r", SourceURL: "https://git.example.test", Theme: "dark", Origin: "https://acme.example.test", BaseOrigin: "https://example.test"}
	if recorder.Code != http.StatusOK || !reflect.DeepEqual(request, want) || host != client || token != "" || !request.HasPermission("example.write") || request.HasPermission("example") {
		t.Fatalf("status=%d request=%+v host=%v token=%q", recorder.Code, request, host, token)
	}
}

func TestRequestContextRoundTrip(t *testing.T) {
	if !reflect.DeepEqual(RequestFromContext(t.Context()), Request{}) {
		t.Fatal("empty context carries a request")
	}
	want := Request{TenantID: "t", BasePath: "/plugins/x/"}
	if got := RequestFromContext(ContextWithRequest(t.Context(), want)); !reflect.DeepEqual(got, want) {
		t.Fatalf("request = %+v", got)
	}
}

type uiPlugin struct{ describingPlugin }

func TestInitializeStartsTheUIOnceWithTheHostClient(t *testing.T) {
	var host HostClient
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host = HostClientFromContext(r.Context())
		_, _ = io.WriteString(w, "plugin page "+r.URL.Path)
	})
	client := dispenseUI(t, &uiPlugin{}, ui)
	brokerID := serveHost(client)

	if _, err := client.Plugin.Initialize(t.Context(), &pluginv1.InitializeRequest{HostBrokerId: brokerID}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("Initialize without a UI token error = %v, want InvalidArgument", err)
	}
	response, err := client.Plugin.Initialize(t.Context(), &pluginv1.InitializeRequest{HostBrokerId: brokerID, UiToken: "s3cret"})
	if err != nil || response.GetUiPort() == 0 {
		t.Fatalf("Initialize = %v, %v", response, err)
	}
	if _, err := client.Plugin.Initialize(t.Context(), &pluginv1.InitializeRequest{HostBrokerId: brokerID, UiToken: "other"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("second Initialize error = %v, want FailedPrecondition", err)
	}

	url := fmt.Sprintf("http://127.0.0.1:%d/settings", response.GetUiPort())
	refused, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	_ = refused.Body.Close()
	if refused.StatusCode != http.StatusForbidden {
		t.Fatalf("request without the token: status %d", refused.StatusCode)
	}
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	request.Header.Set(HeaderToken, "s3cret")
	answered, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(answered.Body)
	_ = answered.Body.Close()
	if answered.StatusCode != http.StatusOK || string(body) != "plugin page /settings" || host == nil {
		t.Fatalf("status=%d body=%q host=%v", answered.StatusCode, body, host)
	}
}

func dispenseUI(t *testing.T, impl Plugin, ui http.Handler) *Client {
	t.Helper()
	return dispenseSet(t, &GRPCPlugin{Impl: impl, UI: ui})
}

func serveHost(client *Client) uint32 {
	brokerID := client.Broker.NextId()
	go client.Broker.AcceptAndServe(brokerID, func(options []grpc.ServerOption) *grpc.Server {
		server := grpc.NewServer(options...)
		pluginv1.RegisterHostServer(server, configHost{})
		return server
	})
	return brokerID
}
