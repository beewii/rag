// Package preferences renders the theme and language switches of the HTTP
// adapter as segmented controls, the same in the account menu of the shell
// and on the pages outside it.
//
// Each switch is one form whose options are submit buttons, so it works
// without JavaScript; the current option is pressed. The forms opt out of
// hx-boost so the redirect reloads the whole document in the new theme or
// language. The components receive translated copy and render no text of
// their own.
package preferences
