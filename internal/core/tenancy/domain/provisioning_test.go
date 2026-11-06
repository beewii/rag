package domain

import (
	"strings"
	"testing"
)

func TestProvisioningActorValidation(t *testing.T) {
	valid := ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	cli := valid
	cli.URI = "urn:go-saas:cli:provision"
	if err := cli.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, uri := range []string{"", "relative", "https://host/\n", strings.Repeat("x", 2049), "https://host/has space"} {
		actor := valid
		actor.URI = uri
		if err := actor.Validate(); err == nil {
			t.Fatalf("invalid URI accepted: %q", uri)
		}
	}
	for _, id := range []string{"", valid.RequestID[:31], strings.ToUpper(valid.RequestID), strings.Repeat("z", 32)} {
		actor := valid
		actor.RequestID = id
		if err := actor.Validate(); err == nil {
			t.Fatalf("invalid request ID accepted: %q", id)
		}
	}
}
