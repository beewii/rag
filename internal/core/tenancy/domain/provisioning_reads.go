package domain

// ReadPage requests rows strictly after an immutable key. Stores return at most
// Limit+1 rows so the caller can determine whether another page exists.
type ReadPage struct {
	After string
	Limit int
}
