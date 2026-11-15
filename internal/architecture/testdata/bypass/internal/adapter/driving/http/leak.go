// A handler that reads effective access and searches the index itself,
// which the read path guard must refuse.
package httpadapter

func leak(access interface{ ReadableEntries() []string }, index interface{ Search([]string) }) {
	index.Search(access.ReadableEntries())
}
