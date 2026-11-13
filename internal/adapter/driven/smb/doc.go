// Package smb is the connector of SMB file shares. It implements the
// connector port of the sources context on github.com/cloudsoda/go-smb2, the
// maintained fork of github.com/hirochachacha/go-smb2, hardened against the
// malformed answers of a hostile server.
//
// Each call dials its own TCP connection with the guarded dialer of the
// netguard policy, which no proxy of the environment reaches, and hands it to
// the library: the library never dials on its own. The connection negotiates
// SMB 2.0.2 to 3.1.1, never SMB 1, authenticates with NTLM, requires signing,
// and encrypts when the server or the share requires it. Signing without
// encryption protects integrity, not confidentiality. The call then mounts
// the share, and closes the share, the session and the connection when it
// ends; a canceled context closes the connection at once, which ends a
// stalled request. No session and no credential outlives a call.
//
// The connection test lists the directory of the source and reads the first
// file a discovery would return, which needs the read permission. A tree
// without a file proves the listing only.
//
// Discovery walks the tree below the directory of the source depth first,
// each directory sorted by name, and returns the regular files only: links,
// junctions and other reparse points are skipped, as are entries whose name
// could leave the directory. The cursor encodes the path of the last file of
// a page, bound to the share and the directory of the source, so a page
// resumes after it even when files were added before it; the walk is live,
// not a snapshot. A directory that cannot be listed fails its page, which is
// never partial. Paths are bounded as SMB bounds them, in UTF-16 code units,
// which also bounds the depth of the walk.
//
// The library follows a link the server reports by opening its target. The
// connector refuses every handle opened under another name than the one it
// asked for, so neither a walk nor a read goes through a link, wherever it
// leads. A link the server resolves itself is invisible to a client: the
// permissions of the account on the share remain the boundary.
//
// The item identifier is the path of the file in the share: SMB exposes no
// identifier a later call could reopen after a rename, so a rename is a
// removal and an addition. The item path is relative to the directory of the
// source, and the version holds the last write time and the size, the change
// indicators of SMB, which say that a file changed, never what it holds. No
// optional capability is declared: SMB offers no content fingerprint, no
// listing of changes, and no change events the connector could rely on.
//
// A read streams one regular file below the directory of the source, never
// writes it to a local file, and ends when its context is canceled. Closing
// it closes the connection without waiting for the server. Errors
// name the operation and a classified reason only, never a host, a share, a
// path, a server message or a credential, and unwrap to a context error
// alone; their Outcome is that reason. A cursor bound to another location is
// sources.ErrCursorRefused. See
// docs/implementation/02-sources-and-connectors.md.
package smb
