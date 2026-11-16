package cli

import (
	"log/slog"
	"time"

	"github.com/beewii/rag/internal/adapter/driven/persistence"
	"github.com/beewii/rag/internal/adapter/driving/retrievalapi"
	"github.com/beewii/rag/internal/config"
	authdriven "github.com/beewii/rag/internal/core/auth/port/driven"
	authservice "github.com/beewii/rag/internal/core/auth/service"
	"github.com/beewii/rag/internal/core/indexing/retrieval"
	searchservice "github.com/beewii/rag/internal/core/search/service"
)

// apiRequestTimeout bounds the work of one retrieval API request below the
// 30-second write timeout of the public server.
const apiRequestTimeout = 25 * time.Second

// newRetrievalAPI composes the retrieval API. Only the generic OpenID Connect
// provider verifies its access tokens: without it, as with the
// development-only GitHub and Google providers alone, every request is
// unauthorized.
func newRetrievalAPI(cfg config.Config, logger *slog.Logger, providers []authdriven.IdentityProvider, users *persistence.UserStore, catalog *searchservice.Catalog, retriever *retrieval.Service) (*retrievalapi.Handler, error) {
	var verifier authdriven.AccessTokenVerifier
	for _, provider := range providers {
		if candidate, ok := provider.(authdriven.AccessTokenVerifier); ok && provider.ID() == "oidc" {
			verifier = candidate
		}
	}
	members, err := authservice.NewAPIMembers(verifier, users)
	if err != nil {
		return nil, err
	}
	return retrievalapi.New(retrievalapi.Options{
		Members: members, Collections: catalog, Retriever: retriever, Logger: logger,
		RateLimit: cfg.APIRateLimitPerMember, RateWindow: cfg.APIRateLimitWindow, MaxBodyBytes: int64(cfg.APIMaxBodyBytes), Timeout: apiRequestTimeout,
	})
}
