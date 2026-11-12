package appshell

import (
	"hash/fnv"
	"strings"
	"unicode"

	"github.com/a-h/templ"

	"github.com/axadrn/shadcn-templ/v2/components/icon"
	"github.com/beewii/rag/internal/adapter/driving/http/components/localeswitch"
)

// Props is everything one page of the shell renders. Every string is already
// translated.
type Props struct {
	// SidebarID names the sidebar, so its trigger and its state stay stable
	// across renders.
	SidebarID string
	// Collapsed renders the sidebar collapsed to icons, as the viewer left it.
	Collapsed bool
	Product   string
	Switcher  Switcher
	Groups    []Group
	Crumbs    []Crumb
	Account   Account
	Locale    localeswitch.Props
	Labels    Labels
}

// Switcher lists the organizations the viewer can open.
type Switcher struct {
	Current       string
	Organizations []Organization
	AllHref       string
}

type Organization struct {
	Name    string
	Href    string
	Current bool
}

// Group is one navigation group. A group without items is not rendered.
type Group struct {
	Label string
	Items []Item
}

type Item struct {
	Href    string
	Label   string
	Icon    func(...icon.Props) templ.Component
	Current bool
}

// Crumb is one breadcrumb step. The last one is the current page.
type Crumb struct {
	Label string
	Href  string
}

type Account struct {
	Name  string
	Email string
}

// Labels are the accessible names and fixed copy of the shell.
type Labels struct {
	Navigation          string
	Switcher            string
	SwitcherHeading     string
	AllOrganizations    string
	CurrentOrganization string
	Account             string
	SignOut             string
	ToggleSidebar       string
	Breadcrumb          string
	Fallback            string
}

// Initials returns up to two letters that stand for a name in a tile.
func Initials(name string) string {
	var letters []rune
	for _, word := range strings.Fields(name) {
		for _, r := range word {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				letters = append(letters, unicode.ToUpper(r))
				break
			}
		}
		if len(letters) == 2 {
			break
		}
	}
	return string(letters)
}

// Tint picks the tile colors of a name, the same for the same name.
func Tint(name string) string {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(name))
	return tints[sum.Sum32()%uint32(len(tints))]
}
