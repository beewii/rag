package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// readPaths names the methods that read effective access, search the index
// or search the catalog, and the only production files that may call them;
// an entry "file:receiver" allows only calls on that receiver in the file.
// The index is read through reindex.Searcher, which asks the effective access
// service of the collections context through the indexing access port; the
// index adapter itself calls amoxtli. The catalog is searched through the
// search service, which asks the same service through the search access
// port and passes the readable set to its store, and the Search screen calls
// that service alone, its Search method sharing the name; for keywords, it
// passes the readable set, narrowed by the catalog filters, to the Searcher
// through the keyword port, and the Searcher alone reads passages back.
// Retrieval goes through the retrieval service, which asks the Searcher for
// passages; the Searcher reads the readable documents of the collection and
// runs the hybrid search of the index adapter, which calls amoxtli. A new
// caller of one of these names fails the test, whatever its receiver:
// widening the list is a reviewed decision.
var readPaths = map[string][]string{
	"ReadableCollections":   {"internal/core/collections/service/access.go", "internal/adapter/driven/collectionaccess/search.go"},
	"ReadableEntries":       {"internal/core/collections/service/access.go", "internal/adapter/driven/collectionaccess/adapter.go", "internal/adapter/driven/collectionaccess/search.go"},
	"ReadableSet":           {"internal/core/search/service/service.go"},
	"ReadableCollectionSet": {"internal/core/search/service/service.go"},
	"SearchEntries":         {"internal/core/search/service/service.go"},
	"SearchChoices":         {"internal/core/search/service/service.go"},
	"FilterEntries":         {"internal/core/search/service/service.go"},
	"DescribeEntries":       {"internal/core/search/service/service.go"},
	"SearchKeywords":        {"internal/core/search/service/service.go"},
	"SearchAmong":           {"internal/adapter/driven/indexsearch/adapter.go"},
	"Passages":              {"internal/core/indexing/reindex/search.go"},
	"ReadableDocuments":     {"internal/core/indexing/reindex/search.go"},
	"Search":                {"internal/core/indexing/reindex/search.go", "internal/adapter/driven/amoxtli/adapter.go", "internal/adapter/driving/http/search.go:h.searchConsole"},
	"SearchFiltered":        {"internal/adapter/driven/amoxtli/adapter.go", "internal/adapter/driven/amoxtli/hybrid.go"},
	"HybridSearch":          {"internal/core/indexing/reindex/search.go"},
	"RetrievePassages":      {"internal/core/indexing/retrieval/service.go"},
}

// bypasses lists the calls of a guarded method outside its allowed files,
// below root/internal, as "path: method". Tests and generated templ files are
// not production read paths.
func bypasses(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" && path != filepath.Join(root, "internal") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, "_templ.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			allowed, guarded := readPaths[selector.Sel.Name]
			if guarded && !slices.Contains(allowed, relative) && !slices.Contains(allowed, relative+":"+receiver(selector.X)) {
				found = append(found, relative+": "+selector.Sel.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(found)
	return found
}

// receiver names the expression a method is called on, such as
// h.searchConsole, so an allowance can name the receiver as well as the file.
func receiver(expression ast.Expr) string {
	switch x := expression.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return receiver(x.X) + "." + x.Sel.Name
	}
	return ""
}

func TestEveryReadPathGoesThroughTheAccessService(t *testing.T) {
	if found := bypasses(t, filepath.Join("..", "..")); len(found) != 0 {
		t.Fatalf("read paths bypass the effective access service or the filtered search:\n%s", strings.Join(found, "\n"))
	}
}

// The guard fails on a handler that reads access or searches the index
// itself.
func TestTheReadPathGuardCatchesABypass(t *testing.T) {
	found := bypasses(t, filepath.Join("testdata", "bypass"))
	want := []string{
		"internal/adapter/driving/http/leak.go: HybridSearch",
		"internal/adapter/driving/http/leak.go: ReadableEntries",
		"internal/adapter/driving/http/leak.go: RetrievePassages",
		"internal/adapter/driving/http/leak.go: Search",
		"internal/adapter/driving/http/search.go: Search",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("bypasses = %v, want %v", found, want)
	}
}
