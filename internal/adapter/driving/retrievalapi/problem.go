package retrievalapi

import (
	"net/http"
	"strconv"
)

// problem is an application/problem+json answer: a status, a fixed title and
// a stable code. It never carries a query, a passage, a name, a path or a
// token.
type problem struct {
	Status int    `json:"status"`
	Title  string `json:"title"`
	Code   string `json:"code"`
}

var (
	problemUnauthorized       = problem{http.StatusUnauthorized, "The request carries no valid access token.", "unauthorized"}
	problemForbidden          = problem{http.StatusForbidden, "The access token names no active member of the organization.", "forbidden"}
	problemCollectionNotFound = problem{http.StatusNotFound, "The collection is unknown or not readable.", "collection_not_found"}
	problemInvalidQuery       = problem{http.StatusBadRequest, "The request is not a valid retrieval.", "invalid_query"}
	problemTooManyDocuments   = problem{http.StatusUnprocessableEntity, "The collection holds more readable documents than a retrieval reads.", "too_many_documents"}
	problemRateLimited        = problem{http.StatusTooManyRequests, "Too many requests for this member.", "rate_limited"}
	problemUnavailable        = problem{http.StatusServiceUnavailable, "The retrieval service is unavailable.", "unavailable"}
	problemInternal           = problem{http.StatusInternalServerError, "The request failed.", "internal"}
	// Outside the error table of the contract: a path or method the API does
	// not serve.
	problemNotFound         = problem{http.StatusNotFound, "No such API resource.", "not_found"}
	problemMethodNotAllowed = problem{http.StatusMethodNotAllowed, "The resource does not accept this method.", "method_not_allowed"}
)

func writeProblem(w http.ResponseWriter, p problem) {
	if p.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Del("Content-Length")
	w.WriteHeader(p.Status)
	_, _ = w.Write([]byte(`{"status":` + strconv.Itoa(p.Status) + `,"title":` + strconv.Quote(p.Title) + `,"code":"` + p.Code + `"}` + "\n"))
}
