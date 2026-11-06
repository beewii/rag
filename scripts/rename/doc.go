// Command rename interactively replaces the neutral template identity with an
// application identity supplied by the user.
//
// The command reads .rename.json from the Git repository root, prepares all
// content and path changes before asking for confirmation, and updates the
// manifest only after the prepared changes have been applied successfully.
// It intentionally uses only the Go standard library so it remains available
// before the template dependencies are installed.
package main
