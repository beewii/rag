package provisioning

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

type fixtureBody struct {
	Value string `json:"value"`
}

func TestResourceRegistrationValidation(t *testing.T) {
	good := func() ResourceDescriptor {
		return ResourceDescriptor{Type: "fixture", UnitPath: "/v1/tenants/{tenantID}/fixtures/{fixtureID}", CollectionPath: "/v1/tenants/{tenantID}/fixtures", Ownership: "control_plane", Keys: []string{"tenant_id", "fixture_id"}, EventTypes: []string{"fixture.created.v1"}}
	}
	ops := ResourceOperations[fixtureBody, fixtureBody]{
		Ensure: func(*http.Request, Actor, fixtureBody, *WriteCondition) (fixtureBody, error) {
			return fixtureBody{}, nil
		},
		Read:      func(*http.Request) (fixtureBody, error) { return fixtureBody{}, nil },
		List:      func(*http.Request, ReadPage) ([]fixtureBody, error) { return nil, nil },
		Represent: func(fixtureBody) (ResourceItem, string) { return ResourceItem{}, "" },
	}
	for _, change := range []func(*ResourceDescriptor){
		func(d *ResourceDescriptor) { d.Type = "member" }, func(d *ResourceDescriptor) { d.Type = "bad.type" },
		func(d *ResourceDescriptor) { d.Ownership = "both" }, func(d *ResourceDescriptor) { d.EventTypes = []string{"other.created.v1"} },
		func(d *ResourceDescriptor) { d.EventTypes = []string{"fixture.created.v1", "fixture.created.v1"} }, func(d *ResourceDescriptor) { d.EventTypes = nil },
		func(d *ResourceDescriptor) { d.Keys = []string{"tenant_id", "tenant_id"} }, func(d *ResourceDescriptor) { d.Keys = []string{"wrong", "fixture_id"} },
		func(d *ResourceDescriptor) { d.UnitPath = d.CollectionPath + "/{all...}" }, func(d *ResourceDescriptor) { d.UnitPath = d.CollectionPath + "/{tenantID}" },
		func(d *ResourceDescriptor) { d.UnitPath = d.CollectionPath + "/{a}/{b}" }, func(d *ResourceDescriptor) { d.CollectionPath = "/v1/events" },
	} {
		d := good()
		change(&d)
		if _, err := NewResource(d, ops); err == nil {
			t.Fatalf("invalid descriptor accepted: %+v", d)
		}
	}
	if _, err := NewResource(good(), ResourceOperations[fixtureBody, fixtureBody]{}); err == nil {
		t.Fatal("missing operations accepted")
	}
	d := good()
	resource, err := NewResource(d, ops)
	if err != nil {
		t.Fatal(err)
	}
	d.Keys[0] = "mutated"
	d.EventTypes[0] = "mutated"
	h := NewHandler(Options{Resources: []Resource{resource}, AllowedClientURIs: []string{allowedURI}})
	res := authorizedRequest(t, h, "GET", "/v1/manifest?profile="+ManifestProfile, "", "", allowedURI)
	if res.Code != 200 || strings.Contains(res.Body.String(), "mutated") {
		t.Fatal("descriptor mutation changed manifest")
	}
}

func TestRegisteredResourceTransportBoundaries(t *testing.T) {
	calls := 0
	failure := errors.New("private service error")
	ops := ResourceOperations[fixtureBody, fixtureBody]{
		Ensure: func(r *http.Request, actor Actor, body fixtureBody, condition *WriteCondition) (fixtureBody, error) {
			calls++
			if actor.URI != allowedURI || !validRequestID(actor.RequestID) || condition == nil || !condition.Any {
				t.Fatal("lost actor or condition")
			}
			return body, failure
		},
		Read: func(*http.Request) (fixtureBody, error) { calls++; return fixtureBody{}, failure },
		List: func(*http.Request, ReadPage) ([]fixtureBody, error) { calls++; return nil, failure },
		Represent: func(body fixtureBody) (ResourceItem, string) {
			return ResourceItem{Representation: body, ETag: `W/"u-1"`}, "id"
		},
		MapError: func(err error) error {
			if errors.Is(err, failure) {
				return ErrConflict
			}
			return err
		},
	}
	d := ResourceDescriptor{Type: "fixture", UnitPath: "/v1/tenants/{tenantID}/fixtures/{fixtureID}", CollectionPath: "/v1/tenants/{tenantID}/fixtures", Ownership: "control_plane", Keys: []string{"tenant_id", "fixture_id"}, EventTypes: []string{"fixture.created.v1"}}
	resource, err := NewResource(d, ops)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(Options{Resources: []Resource{resource}, AllowedClientURIs: []string{allowedURI}, CursorKey: make([]byte, 32)})
	path := "/v1/tenants/" + provisionTenant + "/fixtures/id"
	for _, tc := range []struct {
		body, content, condition string
		status                   int
	}{
		{`{"value":"x"}`, "application/json", "*", 409},
		{`null`, "application/json", "*", 400},
		{`{"value":"x","unknown":1}`, "application/json", "*", 400},
		{`{"value":"x"}`, "application/json", "invalid", 400},
		{`{"value":"x"}`, "text/plain", "*", 415},
		{strings.Repeat(" ", maxRequestBody) + `{}`, "application/json", "*", 400},
	} {
		res := authorizedRequest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("If-Match", tc.condition)
			h.ServeHTTP(w, r)
		}), "PUT", path, tc.body, tc.content, allowedURI)
		if res.Code != tc.status || strings.Contains(res.Body.String(), "private service error") {
			t.Fatalf("status=%d %s", res.Code, res.Body)
		}
	}
	if calls != 1 {
		t.Fatalf("rejected requests reached service: %d", calls)
	}
	limited := NewHandler(Options{Resources: []Resource{resource}, AllowedClientURIs: []string{allowedURI}, RateLimitPerURI: 1})
	for _, status := range []int{409, 429} {
		if res := authorizedRequest(t, limited, "GET", path, "", "", allowedURI); res.Code != status {
			t.Fatalf("limited status=%d", res.Code)
		}
	}
	if calls != 2 {
		t.Fatal("rate-limited request reached service")
	}
}
