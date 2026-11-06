package main

import (
	"strings"
	"testing"
)

func TestIdentityValidation(t *testing.T) {
	tests := []struct {
		name     string
		value    string
		validate func(string) error
		valid    bool
	}{
		{name: "display name", value: "Orbit API", validate: validateDisplayName, valid: true},
		{name: "display path separator", value: "Orbit/API", validate: validateDisplayName},
		{name: "module", value: "example.com/team/orbit-api", validate: validateModulePath, valid: true},
		{name: "module without domain", value: "team/orbit-api", validate: validateModulePath},
		{name: "slug", value: "orbit-api", validate: validateSlug, valid: true},
		{name: "slug uppercase", value: "Orbit-API", validate: validateSlug},
		{name: "env prefix", value: "ORBIT_API_", validate: validateEnvPrefix, valid: true},
		{name: "env prefix missing underscore", value: "ORBIT_API", validate: validateEnvPrefix},
		{name: "env prefix lowercase", value: "ORBIT_api_", validate: validateEnvPrefix},
		{name: "postgres identifier", value: "orbit_api", validate: validatePostgresIdentifier, valid: true},
		{name: "postgres identifier uppercase", value: "Orbit_API", validate: validatePostgresIdentifier},
		{name: "postgres identifier too long", value: "a" + strings.Repeat("b", 63), validate: validatePostgresIdentifier},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.validate(tt.value)
			if tt.valid && err != nil {
				t.Fatalf("validate(%q) returned %v", tt.value, err)
			}
			if !tt.valid && err == nil {
				t.Fatalf("validate(%q) unexpectedly succeeded", tt.value)
			}
		})
	}
}

func TestSuggestionsFollowDisplayNameAndModule(t *testing.T) {
	modulePath := suggestModule("example.com/team/template", "Orbit API")
	if modulePath != "example.com/team/orbit-api" {
		t.Fatalf("module suggestion = %q", modulePath)
	}
	slug := suggestSlug(modulePath, "Orbit API")
	if slug != "orbit-api" {
		t.Fatalf("slug suggestion = %q", slug)
	}
	if prefix := suggestEnvPrefix(slug); prefix != "ORBIT_API_" {
		t.Fatalf("ENV prefix suggestion = %q", prefix)
	}
	if postgres := suggestPostgresIdentifier(slug); postgres != "orbit_api" {
		t.Fatalf("PostgreSQL suggestion = %q", postgres)
	}
}

func TestDisplayFormsPreserveCapitalizedAcronyms(t *testing.T) {
	forms := formsForDisplay("Go SaaS API")
	wants := nameForms{
		spacedLower: "go saas api",
		spacedUpper: "GO SAAS API",
		pascal:      "GoSaaSAPI",
		camel:       "goSaaSAPI",
		compactLow:  "gosaasapi",
		compactUp:   "GOSAASAPI",
	}
	if forms != wants {
		t.Fatalf("forms = %#v, want %#v", forms, wants)
	}
}

func TestReplacerUsesOnePassForOverlappingVariants(t *testing.T) {
	oldIdentity := identity{
		DisplayName:        "Orbit API",
		ModulePath:         "example.com/orbit-api",
		BinarySlug:         "orbit-api",
		EnvPrefix:          "ORBIT_API_",
		PostgresIdentifier: "orbit_api",
	}
	newIdentity := identity{
		DisplayName:        "Launch API",
		ModulePath:         "example.com/launch-api",
		BinarySlug:         "launch-api",
		EnvPrefix:          "LAUNCH_API_",
		PostgresIdentifier: "launch_api",
	}
	replacer := newStringReplacer(replacementsFor(oldIdentity, newIdentity))
	input := "example.com/orbit-api ORBIT_API_ orbit-api OrbitAPI orbitAPI orbitapi"
	want := "example.com/launch-api LAUNCH_API_ launch-api LaunchAPI launchAPI launchapi"
	if got := replacer.Replace(input); got != want {
		t.Fatalf("replacement = %q, want %q", got, want)
	}
}
