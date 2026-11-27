// Package appshell renders the application shell of RAG, the same as the
// shells of Console and Chat in the Apps BeeWii v2 design system: the side
// navigation with the application and organization switcher on top, the
// navigation groups, and the account menu at the bottom, with the theme and
// language switches, and a top bar with the sidebar trigger, the breadcrumb,
// the search, and the source code link (the AGPLv3 section 13 source offer).
//
// It composes shadcn-templ primitives and receives translated copy and
// navigation already filtered by permission from its caller, so it depends on
// no catalog, decides no access, and holds no state. The sidebar and the menus
// need the shadcn-templ bundle; without JavaScript, a fallback navigation
// keeps every navigation destination, the organization chooser, the
// switches, and the sign-out reachable.
package appshell
