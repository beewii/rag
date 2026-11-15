// The Search screen may call the search service only: a Search on another
// receiver in the same file is a bypass.
package httpadapter

func search(h *handler, index interface{ Search() }) {
	h.searchConsole.Search()
	index.Search()
}
