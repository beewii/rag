// Package plugins is the bounded context for the activation of tenant plugins.
// The platform offers a tenant plugin to every tenant or to listed tenants,
// under a revision that refuses a change made from a stale view; the owner of
// a tenant the plugin is offered to then enables or disables it. A tenant
// plugin is active for a tenant only while it is both enabled and offered
// there, and it is off by default. Platform plugins serve the platform and
// are never offered. A managed deployment, with no platform console, offers
// each tenant plugin it runs to every tenant through OfferToAllTenants.
//
// The service tells the plugin about every change through its lifecycle
// hooks. OnEnable runs before the activation commits, while the plugin is
// still off for the tenant, and its failure leaves the plugin off. OnDisable
// runs after a disable or a withdrawal commits, and the change holds when it
// fails. A withdrawal turns the plugin off for every live tenant the offer no
// longer covers; a tenant pending deletion is frozen and keeps its rows, off
// through the offer alone. Before a tenant purge, every tenant plugin it
// enabled once is told through OnTenantPurge, which never blocks the purge.
// Activation changes are audited apart from the tenancy audit trail.
//
// The Dispatcher delivers the change feed to the plugins that subscribe to
// it, one loop per plugin in serve: at least once and in order, one event at
// a time, the same event again after a failure with a delay doubling from
// five seconds to fifteen minutes, until the attempt limit records it as
// failed and moves past it. A new subscriber starts at the feed horizon. A
// tenant plugin receives the events of the tenants it is active for when
// the event is delivered, read before every attempt, not when it occurred;
// an inactive tenant's event is skipped, and an activation that cannot be
// read keeps the event waiting without counting an attempt. The deliverer
// calls the plugin only if its running process still has the scope the
// attempt was checked for. The store leases each delivery, so replicas deliver an event once
// unless a lease expires during a call.
//
// The context depends on the standard library only.
package plugins
