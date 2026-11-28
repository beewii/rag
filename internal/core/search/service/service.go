// Package service holds the use cases of search: the catalog search by
// metadata, and by keywords with snippets, within the effective access of
// the member.
package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/beewii/rag/internal/core/search/domain"
	"github.com/beewii/rag/internal/core/search/port/driven"
)

// Catalog searches the catalog metadata a member may read. It checks no
// permission: every member searches, and finds only what they may read.
type Catalog struct {
	access   driven.Access
	store    driven.Store
	keywords driven.Keywords
}

func New(access driven.Access, store driven.Store, keywords driven.Keywords) (*Catalog, error) {
	if access == nil || store == nil || keywords == nil {
		return nil, errors.New("catalog search needs access, a store and a keyword index")
	}
	return &Catalog{access: access, store: store, keywords: keywords}, nil
}

// Search returns one page of the readable entries that match the request.
// The readable set is read once, with the collection the filter names; a
// member who reads nothing gets an empty page without the catalog being
// queried. A cursor whose entry left the catalog starts again from the
// first page.
func (c *Catalog) Search(ctx context.Context, scope domain.Scope, accountID string, request domain.Request) (domain.Page, error) {
	if err := validate(scope, accountID); err != nil {
		return domain.Page{}, err
	}
	request, err := request.Validate()
	if err != nil {
		return domain.Page{}, err
	}
	entries, collections, err := c.access.ReadableSet(ctx, scope, accountID, request.Filter.CollectionID)
	if err != nil {
		return domain.Page{}, fmt.Errorf("read the readable set: %w", err)
	}
	if len(entries) == 0 {
		return domain.Page{}, nil
	}
	if request.Keywords != "" {
		return c.searchKeywords(ctx, scope, entries, collections, request)
	}
	page, err := c.store.SearchEntries(ctx, scope, entries, collections, request, domain.PageLength)
	if errors.Is(err, domain.ErrStaleCursor) {
		request.After = ""
		page, err = c.store.SearchEntries(ctx, scope, entries, collections, request, domain.PageLength)
	}
	if err != nil {
		return domain.Page{}, fmt.Errorf("search the catalog: %w", err)
	}
	return page, nil
}

// searchKeywords narrows the readable set by the filter in the catalog,
// searches the index among what remains, before ranking and the limit, and
// describes the best documents in the order of the index, each with a
// snippet per matched passage. It is unpaged.
func (c *Catalog) searchKeywords(ctx context.Context, scope domain.Scope, entries, collections []string, request domain.Request) (domain.Page, error) {
	if request.Filter.Filtered() {
		var err error
		if entries, err = c.store.FilterEntries(ctx, scope, entries, request.Filter); err != nil {
			return domain.Page{}, fmt.Errorf("filter the readable set: %w", err)
		}
		if len(entries) == 0 {
			return domain.Page{}, nil
		}
	}
	found, err := c.keywords.SearchKeywords(ctx, scope, entries, request.Keywords)
	if err != nil {
		return domain.Page{}, fmt.Errorf("search the keywords: %w", err)
	}
	matches, truncated := found.Documents, found.Truncated
	if len(matches) > domain.MaxKeywordResults {
		matches, truncated = matches[:domain.MaxKeywordResults], true
	}
	if len(matches) == 0 {
		return domain.Page{Truncated: truncated}, nil
	}
	ids := make([]string, len(matches))
	for i, match := range matches {
		ids[i] = match.EntryID
	}
	described, err := c.store.DescribeEntries(ctx, scope, ids, collections)
	if err != nil {
		return domain.Page{}, fmt.Errorf("describe the matches: %w", err)
	}
	byID := make(map[string]domain.Result, len(described))
	for _, result := range described {
		byID[result.EntryID] = result
	}
	page := domain.Page{Truncated: truncated}
	for _, match := range matches {
		result, ok := byID[match.EntryID]
		if !ok {
			continue
		}
		for _, passage := range match.Passages[:min(len(match.Passages), domain.MaxSnippets)] {
			result.Snippets = append(result.Snippets, domain.NewSnippet(passage, request.Keywords))
		}
		page.Results = append(page.Results, result)
	}
	return page, nil
}

// Choices returns the collections the member may read and the sources of
// their documents, to filter by. It does not read the readable entries, so
// it answers above the bound too, when the member must narrow the search to
// one collection.
func (c *Catalog) Choices(ctx context.Context, scope domain.Scope, accountID string) (domain.Choices, error) {
	if err := validate(scope, accountID); err != nil {
		return domain.Choices{}, err
	}
	collections, err := c.access.ReadableCollectionSet(ctx, scope, accountID)
	if err != nil {
		return domain.Choices{}, fmt.Errorf("read the readable collections: %w", err)
	}
	if len(collections) == 0 {
		return domain.Choices{}, nil
	}
	choices, err := c.store.SearchChoices(ctx, scope, collections)
	if err != nil {
		return domain.Choices{}, fmt.Errorf("list search choices: %w", err)
	}
	return choices, nil
}

func validate(scope domain.Scope, accountID string) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return domain.ValidateAccount(accountID)
}
