// Package core defines the dependency rules for the product bounded contexts.
// Auth and tenancy are independent contexts composed by adapters; neither
// imports the other.
//
// Product contexts serve the document retrieval goal described in
// docs/concepts/product-vision.md: source connections and synchronization, the
// document catalog, content extraction and indexing, collections and their
// access grants, and retrieval. Connector, embedding, and search contracts are
// owned by the consuming context and implemented by adapters, so no provider,
// model, or engine leaks into the core.
//
// A context may add domain packages for real invariants, service packages for
// use-case orchestration, and consumer-owned ports for required dependencies.
// Create only the packages justified by an actual product slice.
//
// Core packages may depend on the Go standard library and other core packages
// in the same bounded context. Adapters, CLI composition, concrete
// configuration and frameworks depend toward the core and are never imported
// by it.
package core
