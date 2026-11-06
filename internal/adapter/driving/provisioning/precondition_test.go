package provisioning

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	authdomain "github.com/kvitrvn/go-saas/internal/core/auth/domain"
	"github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

func TestIfMatchSyntaxAndWeakComparison(t *testing.T) {
	for _, tc := range []struct {
		name    string
		values  []string
		want    *domain.WriteCondition
		invalid bool
	}{
		{"absent", nil, nil, false},
		{"wildcard", []string{" \t*\t "}, &domain.WriteCondition{Any: true}, false},
		{"weak", []string{`W/"u-123456"`}, &domain.WriteCondition{UpdatedAtMicros: []int64{123456}}, false},
		{"strong", []string{`"u-123456"`}, &domain.WriteCondition{UpdatedAtMicros: []int64{123456}}, false},
		{"list", []string{`"other", W/"u-42"`, `"u--7"`}, &domain.WriteCondition{UpdatedAtMicros: []int64{42, -7}}, false},
		{"quoted-comma", []string{`W/"comma,back\slash", "u-42"`}, &domain.WriteCondition{UpdatedAtMicros: []int64{42}}, false},
		{"opaque", []string{`"", "u-00042", "u-+42", "u-9223372036854775808"`}, &domain.WriteCondition{}, false},
		{"empty-members", []string{`, ,"u-42", ,`}, &domain.WriteCondition{UpdatedAtMicros: []int64{42}}, false},
		{"empty", []string{""}, nil, true},
		{"no-tags", []string{", ,"}, nil, true},
		{"unquoted", []string{"u-42"}, nil, true},
		{"mixed-star", []string{`*, "u-42"`}, nil, true},
		{"multiple-stars", []string{"*", "*"}, nil, true},
		{"bad-weak", []string{`w/"u-42"`}, nil, true},
		{"bad-spacing", []string{`W/ "u-42"`}, nil, true},
		{"space-in-tag", []string{`"not valid"`}, nil, true},
		{"control-in-tag", []string{"\"bad\x7f\""}, nil, true},
		{"unclosed", []string{`"bad`}, nil, true},
		{"missing-comma", []string{`"a" "b"`}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseWriteCondition(tc.values)
			if errors.Is(err, errInvalidPrecondition) != tc.invalid || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("condition=%+v error=%v", got, err)
			}
		})
	}
}

func TestPreconditionFailureMapping(t *testing.T) {
	for _, err := range []error{domain.ErrPreconditionFailed, authdomain.ErrPreconditionFailed} {
		h := provisioningHandler(&fakeTenancyStore{err: err}, &fakeMembers{})
		res := authorizedRequest(t, h, http.MethodPut, "/v1/tenants/"+provisionTenant, `{"slug":"demo","name":"Demo","status":"active"}`, "application/json", allowedURI)
		if !json.Valid(res.Body.Bytes()) || strings.Contains(res.Body.String(), "internal_error") {
			t.Fatal("precondition failure must contain exactly one error envelope")
		}
		if res.Code != http.StatusPreconditionFailed {
			t.Fatalf("status=%d", res.Code)
		}
	}
}
