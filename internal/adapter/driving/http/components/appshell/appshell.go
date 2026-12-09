package appshell

import (
	"bytes"
	"context"
	"hash/fnv"
	"io"
	"regexp"
	"strings"
	"unicode"

	"github.com/a-h/templ"

	"github.com/axadrn/shadcn-templ/v2/components/icon"
	"github.com/beewii/rag/internal/adapter/driving/http/components/preferences"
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
	// SearchHref, when set, adds the search button to the top bar.
	SearchHref string
	// SourceCodeHref, when set, adds the source code link, the AGPLv3
	// section 13 source offer, to the top bar.
	SourceCodeHref string
	Account        Account
	Theme          preferences.Switch
	Locale         preferences.Switch
	Labels         Labels
}

// Switcher is the head of the sidebar: the other applications of the
// deployment, then the organizations the viewer can open. Current is the
// scope under the product name, an organization or the tenant.
type Switcher struct {
	Current       string
	Apps          []App
	Organizations []Organization
	AllHref       string
}

// App is one application of the deployment. Only the current one has no
// link: the others open in a new tab.
type App struct {
	Kind    AppKind
	Name    string
	Href    string
	Current bool
}

// AppKind picks the tile of an application.
type AppKind string

const (
	AppRAG     AppKind = "rag"
	AppChat    AppKind = "chat"
	AppConsole AppKind = "console"
)

type Organization struct {
	Name    string
	Role    string
	Href    string
	Current bool
}

// Group is one navigation group. A group without items is not rendered, and
// a group without a label renders none.
type Group struct {
	Label string
	Items []Item
}

type Item struct {
	Href    string
	Label   string
	Icon    func(...icon.Props) templ.Component
	Current bool
	// Managed marks a destination the control plane owns, read-only here.
	Managed bool
	// NoBoost loads the destination as a whole document, such as a plugin
	// page that carries its own head.
	NoBoost bool
}

// Crumb is one breadcrumb step. The last one is the current page.
type Crumb struct {
	Label string
	Href  string
}

// Account is the person signed in, with the destinations of the account
// menu. An empty ConsoleHref leaves the tenant console out.
type Account struct {
	Name              string
	Email             string
	OrganizationsHref string
	ConsoleHref       string
}

// Labels are the accessible names and fixed copy of the shell.
type Labels struct {
	Navigation          string
	Switcher            string
	Applications        string
	NewTab              string
	SwitcherHeading     string
	AllOrganizations    string
	CurrentOrganization string
	Account             string
	Organizations       string
	TenantConsole       string
	SignOut             string
	Managed             string
	Search              string
	SourceCode          string
	ToggleSidebar       string
	Breadcrumb          string
	Fallback            string
	// MobileTitle and MobileDescription name the sheet the sidebar opens in
	// below the md breakpoint.
	MobileTitle       string
	MobileDescription string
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

// otherApps reports whether the switcher lists an application besides the
// current one: without one, it shows the organizations only.
func otherApps(apps []App) bool {
	for _, app := range apps {
		if !app.Current {
			return true
		}
	}
	return false
}

// fallbackSwitch gives the switch of the fallback navigation its own ID, so
// its label stays unique beside the one of the account menu.
func fallbackSwitch(s preferences.Switch) preferences.Switch {
	s.ID += "-fallback"
	return s
}

// The sidebar primitive gives its mobile sheet an English title and
// description that no prop replaces. The sheet renders before the children of
// the sidebar, so the first match is always the primitive's own.
var (
	sheetTitle       = regexp.MustCompile(`(data-slot="sheet-title"[^>]*>)Sidebar(</h2>)`)
	sheetDescription = regexp.MustCompile(`(data-slot="sheet-description"[^>]*>)Displays the mobile sidebar\.(</p>)`)
)

// mobileLabels renders its children with the sheet title and description
// replaced by translated ones.
func mobileLabels(title, description string) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		children := templ.GetChildren(ctx)
		var rendered bytes.Buffer
		if err := children.Render(templ.ClearChildren(ctx), &rendered); err != nil {
			return err
		}
		html := replaceFirst(sheetTitle, rendered.String(), templ.EscapeString(title))
		html = replaceFirst(sheetDescription, html, templ.EscapeString(description))
		_, err := io.WriteString(w, html)
		return err
	})
}

// replaceFirst replaces the text between the two groups of the first match.
func replaceFirst(pattern *regexp.Regexp, html, text string) string {
	match := pattern.FindStringSubmatchIndex(html)
	if match == nil {
		return html
	}
	return html[:match[3]] + text + html[match[4]:]
}
