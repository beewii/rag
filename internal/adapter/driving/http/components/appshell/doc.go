// Package appshell renders the application shell of organization pages: the
// side navigation of the MVP design canvas, with the organization switcher on
// top, the navigation groups, and the account menu at the bottom, and a top
// bar with the sidebar trigger, the breadcrumb, and the language selector.
//
// It composes shadcn-templ primitives and receives translated copy and
// navigation already filtered by permission from its caller, so it depends on
// no catalog, decides no access, and holds no state. The sidebar and the menus
// need the shadcn-templ bundle; without JavaScript, a fallback navigation
// keeps every navigation destination, the organization chooser, and the
// sign-out reachable.
package appshell
