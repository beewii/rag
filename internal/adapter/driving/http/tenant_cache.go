package httpadapter

import (
	"context"
	"errors"
	"sync"
	"time"

	tenantdomain "github.com/kvitrvn/go-saas/internal/core/tenancy/domain"
)

// tenantCacheMaxEntries bounds the memory an unauthenticated caller can make
// the cache hold by varying the Host header. Passing the cap clears the map
// instead of evicting one entry: hostnames are few in practice, so the simple
// behavior costs a rare repopulation and no bookkeeping.
const tenantCacheMaxEntries = 1024

type tenantCacheEntry struct {
	tenant  tenantdomain.Tenant
	found   bool
	expires time.Time
}

// cachedTenancyResolver memoizes hostname resolution for a short window.
// Unknown hostnames are cached too, so a flood of invalid hosts costs one query
// per hostname per window rather than one query per request. Every other read
// stays uncached because it is tenant and user scoped.
type cachedTenancyResolver struct {
	tenancyResolver
	ttl     time.Duration
	now     func() time.Time
	mutex   sync.Mutex
	entries map[string]tenantCacheEntry
}

func newCachedTenancyResolver(inner tenancyResolver, ttl time.Duration) *cachedTenancyResolver {
	return &cachedTenancyResolver{
		tenancyResolver: inner,
		ttl:             ttl,
		now:             time.Now,
		entries:         make(map[string]tenantCacheEntry),
	}
}

func (c *cachedTenancyResolver) ResolveActiveTenantByHostname(ctx context.Context, hostname string) (tenantdomain.Tenant, error) {
	if entry, ok := c.lookup(hostname); ok {
		if !entry.found {
			return tenantdomain.Tenant{}, tenantdomain.ErrNotFound
		}
		return entry.tenant, nil
	}
	tenant, err := c.tenancyResolver.ResolveActiveTenantByHostname(ctx, hostname)
	switch {
	case err == nil:
		c.store(hostname, tenantCacheEntry{tenant: tenant, found: true, expires: c.now().Add(c.ttl)})
	case errors.Is(err, tenantdomain.ErrNotFound):
		c.store(hostname, tenantCacheEntry{expires: c.now().Add(c.ttl)})
	}
	return tenant, err
}

// CreateAccount preserves the optional capability hidden by the embedded resolver interface.
func (c *cachedTenancyResolver) CreateAccount(
	ctx context.Context,
	actor tenantdomain.Actor,
	email string,
	role tenantdomain.TenantRole,
) (tenantdomain.Account, error) {
	creator, ok := c.tenancyResolver.(tenantAccountCreator)
	if !ok {
		return tenantdomain.Account{}, errors.New("tenancy resolver does not support account creation")
	}
	return creator.CreateAccount(ctx, actor, email, role)
}

func (c *cachedTenancyResolver) lookup(hostname string) (tenantCacheEntry, bool) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	entry, ok := c.entries[hostname]
	if !ok || !entry.expires.After(c.now()) {
		return tenantCacheEntry{}, false
	}
	return entry, true
}

func (c *cachedTenancyResolver) store(hostname string, entry tenantCacheEntry) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if len(c.entries) >= tenantCacheMaxEntries {
		clear(c.entries)
	}
	c.entries[hostname] = entry
}
