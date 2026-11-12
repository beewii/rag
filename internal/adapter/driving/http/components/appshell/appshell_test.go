package appshell

import (
	"context"
	"strings"
	"testing"

	"github.com/a-h/templ"
)

func TestInitialsStandForTheFirstTwoWords(t *testing.T) {
	for name, want := range map[string]string{
		"Halden Legal":        "HL",
		"main":                "M",
		"ada@example.com":     "A",
		"  équipe  de  Lyon ": "ÉD",
		"":                    "",
	} {
		if got := Initials(name); got != want {
			t.Errorf("Initials(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestTintIsStablePerName(t *testing.T) {
	first, again := Tint("Halden Legal"), Tint("Halden"+" Legal")
	if first != again {
		t.Fatal("the same name got two tints")
	}
	for _, name := range []string{"a", "b", "c", "Main", "Halden Legal"} {
		if !strings.HasPrefix(Tint(name), "bg-tint-") {
			t.Errorf("Tint(%q) = %q", name, Tint(name))
		}
	}
}

func TestShellSkipsEmptyGroups(t *testing.T) {
	var body strings.Builder
	props := Props{SidebarID: "app-sidebar", Product: "RAG", Groups: []Group{{Label: "Empty group"}, {Label: "Organization", Items: []Item{{Href: "/o/main/members", Label: "Members"}}}}}
	if err := Shell(props).Render(templ.WithChildren(context.Background(), templ.Raw("content")), &body); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body.String(), "Empty group") || !strings.Contains(body.String(), "Organization") || !strings.Contains(body.String(), "content") {
		t.Fatal("the shell rendered an empty group or lost its content")
	}
}
