// Package pluginconnector is the connector of plugin sources: it implements
// the connector port of the sources context, and the listing of connector
// plugins, over the plugins that serve the connector.v1.Connector extension
// service of the plugin SDK.
//
// A plugin source names its plugin and the reference the plugin issued for
// one of its locations. Every call resolves the plugin among the loaded
// ones that declare the service, checks that a tenant plugin is active for
// the tenant of the scope (a platform plugin serves every tenant), asks the
// plugin host for the connection of the live process, and calls it: the
// connection belongs to one process, so none is kept between calls. The
// process that answers may be a restarted one of another scope than the one
// the activation was checked for: it is checked again before the call.
//
// The plugin receives the tenant, the organization, the reference, a cursor,
// a change token or an item identifier, and nothing else: no source, no credential, no
// document. The plugin keeps the account and the credential of each
// location and dials the external system itself, outside the network policy
// of the host connectors: the operator who installs a plugin trusts it with
// the systems it reaches. Content flows one way, from the plugin to the
// host, as a stream that is never written to a file.
//
// What a plugin answers is untrusted: a page longer than asked fails, as
// does a page with an item that lacks its identifier, name, path or
// modification time, an unknown outcome is a failure, and a location whose
// reference or label breaks the rules of the domain is left out of the
// listing. Errors name
// the operation and a classified reason only, never a plugin message, and
// unwrap to a context error or to domain.ErrProviderUnavailable alone. A
// plugin that was never asked, because it is unknown, inactive for the
// tenant, without the service, because its process cannot start or because
// its activation cannot be read, is domain.ErrProviderUnavailable: nothing
// is known of the source or of a document, so extraction records nothing on
// the document and a test answers domain.TestProviderUnavailable, which is
// never recorded. A run still needs a reason, and such a failure is classed
// unreachable, never failed: failed is an answer of the external system.
// The listing of the connector plugins, which a page waits for, asks them
// together and lasts 5 seconds at most. It neither restarts a plugin nor
// waits for a restart: an exited plugin offers no location until a call that
// can wait, a test or a run, restarts it. A plugin whose activation cannot
// be read is logged and left out of it. PluginLocations asks one plugin, under the same
// bound, for the declaration or the move of a source.
//
// The connector declares the listing of changes, which the contract carries
// and a plugin may serve: the change token of a discovery is kept from its
// last page only, and a plugin that does not serve the call, refuses the
// token or answers a page without a next token is domain.ErrChangesRefused,
// which makes the run a complete discovery. The contract carries no
// fingerprint and no change event.
package pluginconnector
