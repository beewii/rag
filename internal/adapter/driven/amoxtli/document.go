package amoxtli

import (
	"errors"
	"net/url"
	"strings"

	"github.com/bornholm/amoxtli/model"

	"github.com/beewii/rag/internal/core/indexing/domain"
)

const sourceScheme = "rag"

// source is the amoxtli document source of one document of one organization.
// The purge hook selects the rows of an organization by this prefix.
func source(organizationID, documentID string) *url.URL {
	return &url.URL{Scheme: sourceScheme, Host: organizationID, Path: "/" + documentID}
}

// documentID reads a source back. It refuses a source of another
// organization, so a result can never cross the organization boundary.
func documentID(organizationID string, source *url.URL) (string, bool) {
	if source == nil || source.Scheme != sourceScheme || source.Host != organizationID {
		return "", false
	}
	id := strings.TrimPrefix(source.Path, "/")
	return id, id != ""
}

// document adapts a core document to the amoxtli model: one flat section per
// passage, and the organization as its only collection.
type document struct {
	source     *url.URL
	collection model.Collection
	sections   []model.Section
	content    []byte
}

func newDocument(scope domain.Scope, item domain.Document) *document {
	doc := &document{
		source:     source(scope.OrganizationID(), item.ID),
		collection: model.NewCollection(model.CollectionID(scope.OrganizationID()), "", ""),
	}
	for _, passage := range item.Passages {
		start := len(doc.content)
		doc.content = append(doc.content, passage.Text...)
		doc.sections = append(doc.sections, &section{
			id:       model.SectionID(passage.ID),
			document: doc,
			start:    start,
			end:      len(doc.content),
		})
		doc.content = append(doc.content, '\n')
	}
	return doc
}

func (d *document) ID() model.DocumentID { return model.DocumentID(d.source.String()) }
func (d *document) Source() *url.URL     { return d.source }
func (d *document) ETag() string         { return "" }
func (d *document) Collections() []model.Collection {
	return []model.Collection{d.collection}
}
func (d *document) Sections() []model.Section { return d.sections }
func (d *document) Content() ([]byte, error)  { return d.content, nil }

func (d *document) Chunk(start, end int) ([]byte, error) {
	if start < 0 || end > len(d.content) || start > end {
		return nil, errors.New("chunk range out of bounds")
	}
	return d.content[start:end], nil
}

type section struct {
	id         model.SectionID
	document   *document
	start, end int
}

func (s *section) ID() model.SectionID       { return s.id }
func (s *section) Branch() []model.SectionID { return []model.SectionID{s.id} }
func (s *section) Level() uint               { return 1 }
func (s *section) Document() model.Document  { return s.document }
func (s *section) Parent() model.Section     { return nil }
func (s *section) Sections() []model.Section { return nil }
func (s *section) Start() int                { return s.start }
func (s *section) End() int                  { return s.end }
func (s *section) Content() ([]byte, error)  { return s.document.Chunk(s.start, s.end) }
