package domain

import (
	"errors"
	"strings"
	"testing"
)

func pluginSource() Source {
	return Source{Provider: ProviderPlugin, Name: "Drive", State: StateActive,
		Plugin: &PluginLocation{Plugin: "drive", Reference: "loc-1", Label: "  Team folder "}}
}

func TestNormalizeAcceptsAPluginSource(t *testing.T) {
	item, err := Normalize(pluginSource())
	if err != nil {
		t.Fatal(err)
	}
	if got := *item.Plugin; got != (PluginLocation{Plugin: "drive", Reference: "loc-1", Label: "Team folder"}) {
		t.Fatalf("location = %+v", got)
	}
}

func TestNormalizeRefusesAnInvalidPluginSource(t *testing.T) {
	for name, change := range map[string]func(*Source){
		"no location":       func(s *Source) { s.Plugin = nil },
		"two locations":     func(s *Source) { s.S3 = &S3Location{} },
		"upper-case plugin": func(s *Source) { s.Plugin.Plugin = "Drive" },
		"long plugin":       func(s *Source) { s.Plugin.Plugin = strings.Repeat("a", 64) },
		"no reference":      func(s *Source) { s.Plugin.Reference = "" },
		"long reference":    func(s *Source) { s.Plugin.Reference = strings.Repeat("r", 257) },
		"control reference": func(s *Source) { s.Plugin.Reference = "loc\n1" },
		"no label":          func(s *Source) { s.Plugin.Label = "  " },
		"long label":        func(s *Source) { s.Plugin.Label = strings.Repeat("l", 201) },
		"plugin on s3": func(s *Source) {
			s.Provider, s.S3 = ProviderS3, &S3Location{Endpoint: "https://s3.example.com", Bucket: "archives"}
		},
	} {
		item := pluginSource()
		change(&item)
		if _, err := Normalize(item); !errors.Is(err, ErrInvalidSource) {
			t.Errorf("%s: error = %v, want ErrInvalidSource", name, err)
		}
	}
}

func TestAPluginSourceTakesNoCredential(t *testing.T) {
	if _, err := NormalizeCredential(ProviderPlugin, Credential{Provider: ProviderPlugin}); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("error = %v, want ErrInvalidCredential", err)
	}
	if provider, err := ParseProvider("plugin"); err != nil || provider != ProviderPlugin {
		t.Fatalf("ParseProvider = %q, %v", provider, err)
	}
}
