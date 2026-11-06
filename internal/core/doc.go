// Package core defines the dependency rules for future product bounded
// contexts. Auth and tenancy are independent contexts composed by adapters;
// neither imports the other.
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
