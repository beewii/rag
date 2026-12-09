package domain

import (
	"errors"
	"slices"
	"testing"
)

func TestNormalizeOffer(t *testing.T) {
	a, b := "00000000-0000-0000-0000-00000000000a", "00000000-0000-0000-0000-00000000000b"
	offer, err := NormalizeOffer(Offer{Plugin: "reports", TenantIDs: []string{b, " " + a, b}})
	if err != nil || !slices.Equal(offer.TenantIDs, []string{a, b}) {
		t.Fatalf("listed = %+v, %v", offer, err)
	}
	if !offer.Covers(a) || offer.Covers("00000000-0000-0000-0000-00000000000c") {
		t.Fatal("a listed offer covers the wrong tenants")
	}
	offer, err = NormalizeOffer(Offer{Plugin: "reports", AllTenants: true, TenantIDs: []string{"ignored"}})
	if err != nil || offer.TenantIDs != nil || !offer.Covers(a) {
		t.Fatalf("all = %+v, %v", offer, err)
	}
	var invalid *ValidationError
	for _, bad := range []Offer{
		{Plugin: ""},
		{Plugin: "1reports"},
		{Plugin: "reports", Revision: -1},
		{Plugin: "reports", TenantIDs: []string{"00000000-0000-0000-0000-00000000000A"}},
	} {
		if _, err := NormalizeOffer(bad); !errors.As(err, &invalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestActivationIsActiveWhenOfferedAndEnabled(t *testing.T) {
	for _, test := range []struct {
		activation Activation
		want       bool
	}{
		{Activation{Offered: true, Enabled: true}, true},
		{Activation{Offered: true}, false},
		{Activation{Enabled: true}, false},
	} {
		if test.activation.Active() != test.want {
			t.Errorf("%+v active = %v", test.activation, !test.want)
		}
	}
}
