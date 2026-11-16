// A handler that reads effective access and searches the index itself, or
// retrieves passages without the retrieval service, which the read path
// guard must refuse.
package httpadapter

func leak(access interface{ ReadableEntries() []string }, index interface{ Search([]string) }) {
	index.Search(access.ReadableEntries())
}

func retrieve(index interface{ HybridSearch() }, searcher interface{ RetrievePassages() }) {
	index.HybridSearch()
	searcher.RetrievePassages()
}
