package synchronization

import (
	"github.com/beewii/rag/internal/core/sources/catalog"
	"github.com/beewii/rag/internal/core/sources/domain"
)

// Decide gives the content state of an item discovery reported, given the
// entry the catalog stored for it, if any. It also says whether the content
// changed.
//
// An unknown item is new. A known one changed when its version or its size
// differs: the version is what the connector reports as its change
// indicator, the S3 version identifier or entity tag, the SMB last write
// time. A fingerprint takes part only for a connector that declares
// ContentFingerprint, and only when both sides have one. The name and the
// path never do: a rename alone changes no content.
//
// A changed entry becomes changed, unless it is still new: it was never
// processed, so it stays new. An identical item keeps the stored state, so a
// pending new, changed or failed entry is never lost.
func Decide(item catalog.Entry, stored *catalog.Entry, capabilities domain.Capabilities) (catalog.ContentState, bool) {
	if stored == nil {
		return catalog.ContentNew, false
	}
	changed := item.Version != stored.Version || item.Size != stored.Size
	if capabilities.ContentFingerprint && item.Fingerprint != "" && stored.Fingerprint != "" && item.Fingerprint != stored.Fingerprint {
		changed = true
	}
	switch {
	case !changed:
		return stored.State, false
	case stored.State == catalog.ContentNew:
		return catalog.ContentNew, true
	default:
		return catalog.ContentChanged, true
	}
}
