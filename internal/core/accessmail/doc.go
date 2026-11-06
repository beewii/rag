// Package accessmail processes the PostgreSQL access-email outbox. Messages
// contain tenant and account identifiers only; recipient data is resolved at
// claim time and must never be logged.
package accessmail
