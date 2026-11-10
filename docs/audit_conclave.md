# Conclave codebase audit

- Date: 2026-10-21
- Revision: `bcd87d2` (`main`, branch `feature/audit-conclave`)
- Tool: conclave v0.8.2, run `20261021T080255Z-ask-2df8a6c0` (artifacts in `.git/conclave/runs/20261021T080255Z-ask-2df8a6c0/`, local only)

## Method

`conclave review` only reviews a forge pull request, so the audit used `conclave ask --project .`: every agent got its own worktree at `bcd87d2`, read the whole repository and answered the same audit question with a structured list of findings. The lead then merged the answers, re-checked them in the code and published the points the agents disagreed on.

| Agent | Role | Model | Priority areas | Duration |
|---|---|---|---|---|
| pi-reviewer | reviewer | minimax/MiniMax-M3 | authentication, sessions, CSRF, headers, authorization, tenant isolation, injection, secrets, rate limiting | 20m30s |
| codex-reviewer | reviewer | gpt-6.1-sol | personal data and GDPR, migrations, transactions, concurrency, correctness | 29m17s |
| opencode-reviewer | reviewer | openrouter/~deepseek/deepseek-pro-latest | RGAA 4.1 / WCAG 2.1 AA, tests, CI, Docker, dependencies | 8m32s |
| claude-lead | lead | claude-opus-5-5 | consolidation and verification | 7m49s |

The priority areas were priorities, not boundaries: each agent audited the whole repository. The agents returned 70 raw findings (pi-reviewer 31, codex-reviewer 32, opencode-reviewer 7). After the lead's consolidation, every kept finding was verified again against the code at the cited lines, in a separate pass. This pass corrected line numbers, rejected or downgraded several claims, and set the final priority from the verified impact rather than from the label the agent chose.

Scope: every tracked file except `.agents/`, `.claude/`, `assets/vendor/`, `package-lock.json` and `go.sum`. Generated `*_templ.go` files and compiled CSS are not tracked; the `.templ` sources were audited instead. The audit is static: nothing was built, tested, run against PostgreSQL, rendered in a browser or tried with a screen reader.

### Priorities

| Priority | Meaning |
|---|---|
| P0 | Critical: exploitable vulnerability, data loss or blocking failure in the intended production setup. |
| P1 | High: real defect or exposure on a main path, or a compliance gap that affects every user of a feature. |
| P2 | Medium: hardening gap, edge case with real impact, or a defect limited to some deployments. |
| P3 | Low: minor defect, defense in depth, tooling, documentation, documented trade-off. |

## Summary

| Category | P0 | P1 | P2 | P3 | Total |
|---|---|---|---|---|---|
| security | 0 | 2 | 0 | 3 | 5 |
| privacy-gdpr | 0 | 1 | 2 | 2 | 5 |
| accessibility-rgaa | 0 | 2 | 2 | 0 | 4 |
| data-integrity | 1 | 0 | 0 | 0 | 1 |
| concurrency | 0 | 0 | 1 | 2 | 3 |
| correctness | 0 | 1 | 1 | 4 | 6 |
| reliability | 0 | 0 | 0 | 2 | 2 |
| performance | 0 | 0 | 0 | 3 | 3 |
| ci-devops | 0 | 0 | 1 | 0 | 1 |
| tooling | 0 | 0 | 0 | 4 | 4 |
| documentation | 0 | 0 | 0 | 1 | 1 |
| Total | 1 | 6 | 7 | 21 | 35 |

P0 and P1 items:

- AC-001 (P0, data-integrity): forced RLS on `users` blinds the SECURITY DEFINER principal functions when the migration owner is not a superuser. Sign-in fails and the orphan purge can delete linked principals. Fixed by migration 000018.
- AC-002 (P1, security): the Docker image runs in development mode unless `RAG_ENVIRONMENT` is set: non-Secure cookies, production checks skipped.
- AC-003 (P1, security): OIDC sign-in accepts an empty `sub`, which can merge different people into one principal.
- AC-004 (P1, privacy-gdpr): standalone mode offers no supported way to start the implemented erasure lifecycle.
- AC-005 (P1, accessibility-rgaa): boosted navigation drops the skip link and leaves focus unmanaged.
- AC-006 (P1, accessibility-rgaa): server-side validation errors are generic and discard the form.
- AC-007 (P1, correctness): the provisioning export emits `display_name: null`, which PUT rejects, breaking the adoption flow.

No reviewer found an injection, a missing CSRF defense, a tenant isolation bypass in the request path or a leak of personal data into logs. The claim that CSRF protection is missing was checked and rejected (see Rejected claims).

## Findings

### P0

#### AC-001 - Forced RLS on `users` blinds the SECURITY DEFINER principal functions under a non-superuser owner

- Priority: P0
- Category: data-integrity
- Location: `internal/adapter/driven/persistence/migrations/000006_global_principals_and_access_mail.up.sql:6-10, 168-189, 193-211, 215-236, 240-257, 274`; `internal/adapter/driven/persistence/migrations/000004_tenants_organizations.up.sql:170, 186-188`; `internal/adapter/driven/persistence/migrations/000012_provisioned_identities.up.sql:54-73`; `compose.yaml:8-9`; `Makefile:108-114`
- Reported by: codex-reviewer (high), lead (high)
- Verification: confirmed
- Status: fixed by migration 000018 (owner-only unscoped `users` policies; attachment and orphan deletion refuse a tenant context) and covered by the restricted-owner integration cluster.
- Description: migration 000006 ends with `ALTER TABLE users FORCE ROW LEVEL SECURITY`, and the only policy on `users` is `tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid`. The functions `list_active_principal_tenants`, `resolve_active_principal_account`, `attach_principal_accounts` and `delete_orphan_principals` are `SECURITY DEFINER`, `OWNER TO rag`, and read `public.users` without setting `app.tenant_id` (unlike the 000016 purge functions, which call `set_config`). No later migration adds a policy or changes these owners. The migration comment says "The production migration owner is deliberately NOBYPASSRLS". In dev and CI, `rag` is the compose `POSTGRES_USER`, hence a superuser, so `ALTER ROLE rag NOBYPASSRLS` in `scripts/postgres/ensure-roles.dev.sql:22` has no effect and the integration tests never exercise this case.
- Impact: PostgreSQL applies forced RLS to a table owner that is neither superuser nor BYPASSRLS. With the owner described by the migration comment, `list_active_principal_tenants` returns nothing, so every sign-in ends in `ErrAccountNotProvisioned`, and session resolution fails too. `delete_orphan_principals` sees no linked users, so its `NOT EXISTS` is always true: it deletes stale principals that do have accounts (nulling `users.principal_id` and cascading identities and sessions), or aborts the whole purge transaction when a `users.identity_issuer/subject` foreign key blocks the cascade.
- Recommendation: give the definer functions an explicit cross-tenant path, for example a dedicated function-owner role with BYPASSRLS used only by these functions, or a policy scoped to that role, through a new numbered migration pair. Add an integration fixture whose migration owner is `NOSUPERUSER NOBYPASSRLS`, covering sign-in, session resolution and an orphan purge that preserves linked principals. Document the required attributes of the production migration owner.

### P1

#### AC-002 - The Docker image runs in development mode unless `RAG_ENVIRONMENT` is set

- Priority: P1
- Category: security
- Location: `Dockerfile:39-43`; `internal/config/config.go:50, 214, 240, 293, 421`; `internal/cli/serve.go:92`; `internal/adapter/driving/http/handler.go:102, 119, 146-150, 259-262`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed
- Description: the runtime stage sets only `ENV GO_ENV=production`, which templui reads. `RAG_ENVIRONMENT` defaults to `development`. In development the handler serves `http.FileServer(http.Dir("assets"))`, which is absent from the image, sets `secureCookies: !options.Development`, enables the GitHub and Google callback routes, and configuration validation skips the production checks: `sslmode=verify-full`, HTTPS base URL, distinct database usernames and OIDC-only providers.
- Impact: an image deployed without the variable issues non-Secure session cookies and accepts insecure database URLs and dev-only providers without failing. The missing assets make the mistake visible, but the security checks fail open silently. `docs/security-maintenance.md:8` relies on the operator remembering the variable.
- Recommendation: add `ENV RAG_ENVIRONMENT=production` to the runtime stage so that missing production settings fail closed.

#### AC-003 - OIDC sign-in accepts an empty or missing `sub`

- Priority: P1
- Category: security
- Location: `internal/adapter/driven/oidc/provider.go:148-205` (return at 198-205); `internal/adapter/driven/persistence/user_store.go:37-42, 66-73`; `internal/core/auth/service/service.go:194-205, 377`
- Reported by: codex-reviewer (high), lead (medium)
- Verification: confirmed
- Description: `Exchange` checks the nonce, the audience and `azp`, then returns `Subject: idToken.Subject` without checking it. The pinned go-oidc v3.21.0 verifier does not require `sub`, and `external_identities.subject` is only `text NOT NULL`, so `''` is accepted. `ResolvePrincipal` looks up `WHERE i.issuer = $1 AND i.subject = $2` and then rewrites the principal email. The back-channel logout validator and the provisioning path (service.go:377) reject an empty subject; sign-in does not.
- Impact: with a non-compliant or misconfigured generic OIDC provider that signs tokens without `sub`, the first user creates the identity `(issuer, '')`, and every later user of that provider lands on the same principal, takes over its tenant accounts and rewrites its email. Compliant providers always send `sub`, which is why this is not P0; the check is a one-line guard on an authentication path.
- Recommendation: in `Exchange`, reject empty, whitespace-only, oversized or control-character subjects, reusing the rules of service.go:377. Add a signed-token test with a missing and an empty `sub`.

#### AC-004 - Standalone mode cannot start the implemented erasure lifecycle

- Priority: P1
- Category: privacy-gdpr
- Location: `internal/config/ownership.go:14-27`; `internal/adapter/driving/provisioning/ownership.go:5-15`; `internal/adapter/driving/provisioning/lifecycle.go:29-41`; `docs/resource-lifecycle.md:9, 28`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed
- Description: in standalone mode every resource defaults to `local` ownership. The provisioning `DELETE` and `purge-confirmation` routes are wrapped in `requireResourceOwner`, which returns 409 `resource_owned_locally` for locally owned resources. `ScheduleDeletion` and `ConfirmExport` have no other caller, the console has delete routes only for teams and team memberships, and the CLI has no schedule or confirm command. The limitation is documented.
- Impact: a standalone operator cannot erase a member, an organization or a tenant (GDPR article 17 requests) without hand-written privileged SQL or an ownership reconfiguration, and the purge worker never receives anything to purge.
- Recommendation: add an authorized local schedule-and-confirm path (CLI or console) that reuses the existing lifecycle functions and the export gate.

#### AC-005 - Boosted navigation drops the skip link and leaves focus unmanaged

- Priority: P1
- Category: accessibility-rgaa
- Location: `internal/adapter/driving/http/views.templ:23-24, 52-56`; `internal/adapter/driving/http/handler.go:303-316`
- Reported by: codex-reviewer (medium), opencode-reviewer (medium), lead (medium)
- Verification: confirmed
- Description: `<body hx-boost="true">` swaps page fragments into the body. The `Skip to content` link lives only in `layout`, and the `*Main` fragments do not include it. There is no focus, `htmx:afterSwap` or `aria-live` code outside the vendored library.
- Impact: from the second page on, keyboard and screen-reader users lose the skip link (RGAA 12.7). Focus stays on a removed element and the page change is not announced (WCAG 2.4.3, 4.1.3). This affects every boosted navigation.
- Recommendation: render the skip link in every fragment, or swap an inner container that excludes it. After a swap, move focus to `#main-content` or its `h1` from an external script allowed by the CSP.

#### AC-006 - Server-side validation errors are generic and discard the form

- Priority: P1
- Category: accessibility-rgaa
- Location: `internal/adapter/driving/http/admin.go:240-256`; `internal/adapter/driving/http/platform.go:100-110`; `internal/adapter/driving/http/views.go:124-129`
- Reported by: codex-reviewer (medium), opencode-reviewer (low), lead (medium)
- Verification: confirmed
- Description: a typed `ValidationError` is replaced by `noticeMain` with the text `The submitted values are not valid.`, dropping its `Field` and `Message`. Nothing re-renders the form, no template uses `aria-invalid`, and the only `aria-describedby` is form-level help text (`platform.templ:20`). Native `required`, `maxlength`, `type=email` and `pattern` attributes catch some cases, not server-only rules.
- Impact: users cannot tell which field failed or why, and must retype everything. This fails RGAA 11.10 and 11.11 and WCAG 3.3.1 and 3.3.3 on every console form.
- Recommendation: re-render the form with the submitted values, an error summary and per-field messages linked through `aria-describedby` and `aria-invalid`. Cover the full document and the HTMX fragment in tests.

#### AC-007 - The provisioning export emits `display_name: null`, which PUT rejects

- Priority: P1
- Category: correctness
- Location: `internal/adapter/driven/persistence/provisioning_export.go:70-72`; `internal/adapter/driven/persistence/user_store.go:216-217`; `internal/adapter/driven/persistence/tenancy_console_store.go:92`; `internal/adapter/driving/provisioning/handler.go:278, 329-339`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed
- Description: the export uses `CASE WHEN display_name='' THEN '{}' ELSE jsonb_build_object('display_name', display_name) END`. NULL is the normal empty value (provisioning writes `NULLIF($4, '')` and console creation omits the column), and `NULL = ''` is NULL, so the ELSE branch emits `{"display_name": null}`. GET omits the field, and PUT returns 400 when `body.DisplayName == nil`.
- Impact: exported members without a display name cannot be replayed through PUT, and the export differs from the GET representation. This breaks the documented adoption flow (`docs/provisioning-adoption.md:51`) deterministically.
- Recommendation: use `COALESCE(display_name, '') = ''` in the CASE, and test the export against GET and PUT for NULL and empty values.

### P2

#### AC-008 - Authenticated pages are cacheable and kept in the HTMX history snapshot after sign-out

- Priority: P2
- Category: privacy-gdpr
- Location: `internal/adapter/driving/http/views.templ:23, 193, 301`; `internal/adapter/driving/http/handler.go:137, 175, 272`; `internal/core/auth/service/logout.go:14`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: plausible, corrected. The lead and codex-reviewer said the snapshots go to `localStorage`. The vendored htmx 2.0.10 stores its `htmx-history-cache` in `sessionStorage` only (no `localStorage` reference in `assets/vendor/htmx.min.js`), so the snapshots last for the tab session, not across browser users.
- Description: history is enabled with the default `historyCacheSize:10`, there is no `hx-history="false"` or htmx config override, and account and member pages render emails. `Cache-Control: no-store` is set only on `/oidc/continue`, back-channel logout and development assets. Sign-out sends no `Clear-Site-Data`.
- Impact: after sign-out, the back button or the bfcache in the same tab can restore pages with personal data, and the HTTP cache may keep authenticated documents.
- Recommendation: send `Cache-Control: no-store` and `Vary: HX-Request` on authenticated responses, mark personal-data pages with `hx-history="false"` (or set `historyCacheSize` to 0), and send `Clear-Site-Data: "cache", "storage"` on sign-out.

#### AC-009 - Expired sessions, auth requests and handoffs are only deleted as a side effect of new sign-ins

- Priority: P2
- Category: privacy-gdpr
- Location: `internal/adapter/driven/persistence/auth_request_store.go:23`; `internal/adapter/driven/persistence/handoff_store.go:23, 49`; `internal/adapter/driven/persistence/access_email_store.go:22-40`; `internal/adapter/driven/persistence/webhook_store.go:216-221`; `internal/cli/purge_worker.go:12-37`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed
- Description: `DELETE FROM auth_requests WHERE expires_at <= now()` runs only in `CreateStart`, handoff cleanup only in `Create`, and expired session cleanup only in `Complete`. The worker maintenance tasks (`Purge`, `Maintain`, `PurgeDue`) never touch these tables, even though `expires_at` indexes exist.
- Impact: on a quiet instance, expired sessions and abandoned PKCE and state material stay stored indefinitely. Expiry blocks their use but does not bound storage, against the storage limitation principle and `docs/security-privacy-checklist.md`. The stored tokens are hashes, which limits the exposure.
- Recommendation: add a bounded expiry sweep for these three tables to the regular worker maintenance, with a persistence test.

#### AC-010 - Focus rings and input borders are below 3:1 contrast

- Priority: P2
- Category: accessibility-rgaa
- Location: `internal/adapter/driving/http/views.templ:33-37, 118, 164-165, 230-231, 322-325`; `internal/adapter/driving/http/platform.templ:21-24`; `assets/css/globals.css:63-65`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed by calculation, not measured in a browser
- Description: header links use `outline-none ... focus-visible:ring-amber-500` on white (about 2.1:1), inputs use `border-zinc-300` on white (about 1.5:1). The theme tokens used by templui primitives are also below 3:1: `--border` and `--input` at `oklch(0.922)` (about 1.26:1) and `--ring` at `oklch(0.708)` (about 2.6:1).
- Impact: focus position and field boundaries are hard to perceive for low-vision users (WCAG 1.4.11, RGAA 3.3), on every page and form.
- Recommendation: darken the tokens in `assets/css/globals.css` and the classes (for example amber-700, zinc-500 or darker) and check 3:1 against the actual backgrounds.

#### AC-011 - The sign-in page has no heading

- Priority: P2
- Category: accessibility-rgaa
- Location: `internal/adapter/driving/http/auth.templ:15-50` (title at 21); templui v2.0.0-beta.1 `components/card/card.templ:99-113`
- Reported by: codex-reviewer (low), lead (low)
- Verification: confirmed. `signInMain` is the only one of the 15 `*Main` templates without an `h1`.
- Description: `@card.Title() { Sign in }` renders a `<div data-slot="card-title">`.
- Impact: heading navigation finds nothing on the entry page of the application (RGAA 9.1).
- Recommendation: wrap the title in a native `<h1>`, or pass heading attributes to the primitive.

#### AC-012 - Access email completion and retry are not fenced against a reclaimed lease

- Priority: P2
- Category: concurrency
- Location: `internal/adapter/driven/persistence/access_email_store.go:57-68, 96, 111`; `internal/config/config.go:98, 379`; `internal/cli/worker.go:72`; `internal/adapter/driven/smtp/sender.go:28-31, 39, 54`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed
- Description: `Claim` returns no lease token, and `Complete` and `Retry` match only `WHERE id=$1 AND status='processing'`. `RAG_WORKER_LEASE` is validated only as `> 0` and `<= 10m`. A send can take about 30s in the worst case (15s dial timeout plus a 15s connection deadline), which equals the default 30s lease.
- Impact: with more than one worker process, a second worker can reclaim a row during a slow send. The first worker then completes or reschedules the second worker's attempt, corrupting attempt counts and retry state, in addition to the documented duplicate-send risk.
- Recommendation: return a lease token from `Claim` and require it, with the expected attempt, in `Complete` and `Retry`. Validate the lease to be greater than the worst-case SMTP send time.

#### AC-013 - The tenant console never offers owner management

- Priority: P2
- Category: correctness
- Location: `internal/adapter/driving/http/admin.go:126-133, 217`; `internal/adapter/driving/http/views.templ:304, 328`; `internal/core/tenancy/service/console.go:180-193`; `internal/adapter/driven/persistence/tenancy_console_store.go:169`
- Reported by: codex-reviewer (low), lead (low)
- Verification: confirmed
- Description: `adminOrganizationMembers` sets `Administrative: true` but not `ManageOwners`, while the organization console sets it from permissions. The template shows the owner option only `if state.ManageOwners`. The service accepts `manageOwners=true`, so a hand-crafted POST with `role=owner` succeeds, and `CreateOrganization` inserts no owner membership.
- Impact: tenant owners cannot appoint or manage organization owners through the UI they are authorized for, and organizations created from the console stay ownerless in the UI.
- Recommendation: set `ManageOwners: true` on the tenant-console path, and add a rendered-view test.

#### AC-014 - CI does not fail on govulncheck findings

- Priority: P2
- Category: ci-devops
- Location: `.github/workflows/ci.yaml:75-83, 118-126`; `Makefile:135`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed, downgraded. The Trivy image scan still fails the build on fixed HIGH or CRITICAL vulnerabilities in the binary's modules.
- Description: the `Scan Go vulnerabilities` step has `continue-on-error: true` and only emits a `::warning`. `make verify` depends on `vuln`, but CI runs targets separately and never runs `verify`.
- Impact: a pull request that pulls in a Go module with a known reachable vulnerability below HIGH, or not yet fixed, can merge green. CI enforces less than the local gate.
- Recommendation: remove `continue-on-error`, and record accepted exceptions explicitly in a reviewed exclusion.

### P3

#### AC-015 - Webhook destinations are not restricted to public addresses

- Priority: P3
- Category: security
- Location: `internal/core/webhook/subscription.go:64-67`; `internal/adapter/driven/webhook/sender.go:26-28, 61-69`; `internal/adapter/driving/provisioning/webhooks.go:44, 68`
- Reported by: opencode-reviewer (medium), lead (low)
- Verification: confirmed. Bounded: HTTPS only with certificate verification, response body discarded, status endpoint exposes only counts and timestamps, destinations set only through the mTLS provisioning API.
- Description: validation checks only `https`, a non-empty host, no userinfo, no fragment and no opaque part. The dialer has no `Control` filter.
- Impact: a trusted or compromised control-plane caller can make the worker POST signed CloudEvents to loopback, link-local or private HTTPS services (blind SSRF).
- Recommendation: reject loopback, private, link-local and metadata ranges at dial time with `net.Dialer.Control` on the resolved IP, behind an explicit opt-out for private deployments.

#### AC-016 - Development PostgreSQL and Mailpit listen on all host interfaces with fixed credentials

- Priority: P3
- Category: security
- Location: `compose.yaml:8-11, 27-31, 47-49`; `scripts/postgres/ensure-roles.dev.sql:7-22`
- Reported by: codex-reviewer (medium), lead (low)
- Verification: confirmed (development only)
- Description: port mappings such as `"${POSTGRES_PORT:-5432}:5432"` have no host IP, the superuser and role passwords are fixed, and Mailpit has no authentication.
- Impact: on a network without a host firewall, other machines can open the development database as superuser and read captured mail.
- Recommendation: bind to `127.0.0.1:` by default and make remote exposure an explicit override.

#### AC-017 - Documented security trade-offs

- Priority: P3
- Category: security
- Location: `internal/adapter/driving/http/middleware.go:53-66`; `docs/security-maintenance.md:15-16`; `internal/config/config.go:39, 53-55, 63, 247-250, 421`; `README.md:166-168`; `internal/adapter/driven/persistence/user_store.go:44-62`; `docs/authentication.md:46`
- Reported by: pi-reviewer (HSTS medium, tenant cache medium, webhook database URL high), opencode-reviewer (email linking info), lead (info)
- Verification: confirmed, all documented
- Description and impact:
  - HSTS is not emitted by the application; the documentation delegates it to the edge. Residual risk only for deployments without that edge.
  - The tenant cache has no invalidation: a suspension takes effect within the TTL (5s default, 1m maximum, 0 disables).
  - The default database URLs embed development passwords. They use `sslmode=disable`, which production rejects, so they cannot start a production instance, but production never checks the passwords themselves.
  - A verified email from any enabled provider links to the existing principal with that email. Every enabled identity provider must therefore assert `email_verified` truthfully.
- Recommendation: optionally emit HSTS when cookies are secure, and refuse the well-known development passwords when `RAG_ENVIRONMENT=production`.

#### AC-018 - Default scopes request `profile` data that is never used

- Priority: P3
- Category: privacy-gdpr
- Location: `internal/config/config.go:72`; `internal/cli/serve.go:194`; `internal/adapter/driven/oidc/provider.go:175-176, 203`
- Reported by: codex-reviewer (low), lead (low)
- Verification: confirmed
- Description: the default OIDC scopes are `openid,profile,email`, and Google is hard-coded to the same three. `Claims.DisplayName` is filled but never read; `users.display_name` comes only from provisioning.
- Impact: broader consent and data transfer without a purpose (data minimization). The generic OIDC scopes are configurable, Google's are not.
- Recommendation: default to `openid,email` and make `profile` opt-in, Google included.

#### AC-019 - The OAuth `state` exposes the tenant UUID to the identity provider

- Priority: P3
- Category: privacy-gdpr
- Location: `internal/core/auth/service/service.go:140, 167, 416-429`; `internal/adapter/driven/persistence/auth_request_store.go:33-47, 49-63`
- Reported by: codex-reviewer (medium), lead (low)
- Verification: confirmed
- Description: `newFlowToken` copies the 16 raw tenant UUID bytes in front of the random bytes, and the token is sent as `state`. The stores look up only by token hash and ignore the tenant argument.
- Impact: the provider can tell which tenant each login targets, which it does not need. The identifier is opaque.
- Recommendation: use a fully random `state` and recover the tenant from the auth-request row.

#### AC-020 - Concurrent team rename and status changes overwrite each other

- Priority: P3
- Category: concurrency
- Location: `internal/core/tenancy/service/teams.go:276-299`; `internal/adapter/driven/persistence/team_store.go:90-108, 402-432`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed, downgraded (needs two administrators editing the same team at the same moment; lost update, no escalation)
- Description: rename and status changes resolve the team outside the transaction and pass the whole object to `SaveTeam`, which rereads the row `FOR UPDATE` but then calls `upsertTeam` with the stale object, writing `slug`, `name` and `disabled_at`.
- Impact: a status change can revert a concurrent rename, a rename can reactivate a team that was just suspended, and a spurious `team.updated` event is recorded.
- Recommendation: apply only the intended field change to the row read under the lock, or add a version condition.

#### AC-021 - Concurrent first sign-ins race on principal creation

- Priority: P3
- Category: concurrency
- Location: `internal/adapter/driven/persistence/user_store.go:44-59`; `internal/core/auth/service/service.go:184, 201-207`; `internal/adapter/driving/http/auth.go:243-253`
- Reported by: codex-reviewer (medium), lead (low)
- Verification: confirmed. The pgconn error text leaves out `Detail`, so no email reaches the log.
- Description: the email lookup `FOR UPDATE` locks nothing when no row exists, and the plain `INSERT INTO principals` hits the `email` unique constraint. The error is wrapped as generic, and `ErrAlreadyExists` is not in `renderProviderError`'s allowlist, after the auth request was already consumed.
- Impact: two simultaneous first logins with the same email: one gets a 500 and must restart the sign-in.
- Recommendation: use `INSERT ... ON CONFLICT DO NOTHING` followed by a reselect, or retry the transaction on unique violation with the already verified claims.

#### AC-022 - Access emails are still sent after the account or tenant is suspended or scheduled for deletion

- Priority: P3
- Category: correctness
- Location: `internal/adapter/driven/persistence/access_email_store.go:82-84`; `internal/core/accessmail/service/worker.go:76-84`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed, downgraded (the window is normally one poll interval, at most 1m, unless SMTP retries stretch it; sign-in is still refused)
- Description: the recipient query `SELECT u.email, t.name FROM users u JOIN tenants t ... WHERE u.tenant_id=$1 AND u.id=$2` has no `disabled_at` or `deleted_at` filter, and the worker sends whatever `Claim` returns.
- Impact: a suspended account, or one scheduled for deletion, can still receive an "access is ready" email naming the tenant.
- Recommendation: filter on account and tenant eligibility at claim time and terminally skip obsolete rows. Test a suspension between enqueue and claim.

#### AC-023 - Boosted navigation silently drops 403 and 404 fragments

- Priority: P3
- Category: correctness
- Location: `internal/adapter/driving/http/views.templ:23`; `internal/adapter/driving/http/handler.go:303-316`; `internal/adapter/driving/http/admin.go:41, 60, 73, 246`; `internal/adapter/driving/http/organizations.go:34, 51`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed, downgraded (forms are `hx-boost="false"`, so only boosted GET links are affected, after access changed between render and click)
- Description: for `HX-Request`, `renderPageOrFragment` writes the fragment with status 403 or 404. The htmx 2.0.10 default `responseHandling` does not swap `4xx` responses, and the repository has no override and no `htmx:beforeSwap` listener.
- Impact: clicking a link to an organization or admin page the user can no longer access leaves the previous page on screen with no message.
- Recommendation: configure `htmx.config.responseHandling` to swap the HTML 4xx statuses the server renders, through a meta config or an external script.

#### AC-024 - A suspended domain cannot be reactivated from the platform console

- Priority: P3
- Category: correctness
- Location: `internal/adapter/driving/http/platform.templ:52-54`; `internal/adapter/driven/persistence/platform_store.go:22-36`
- Reported by: codex-reviewer (low), lead (low)
- Verification: confirmed
- Description: the form always posts `status=suspended` with the label `Suspend domain`, and the projection selects the first hostname without its status, although the service accepts `active`.
- Impact: reactivation requires a hand-crafted request or the provisioning API.
- Recommendation: project the domain status and render the matching action.

#### AC-025 - The tenant audit view shows only the latest 100 events

- Priority: P3
- Category: correctness
- Location: `internal/adapter/driving/http/admin.go:14, 118`; `internal/core/tenancy/service/console.go:106-108`; `internal/adapter/driven/persistence/tenancy_console_store.go:140-146`
- Reported by: codex-reviewer (low), lead (low)
- Verification: confirmed
- Description: `const auditPageSize = 100` is passed without a cursor, and the SQL is `ORDER BY occurred_at DESC, id DESC LIMIT $2`.
- Impact: older retained events are unreachable for tenant owners in the UI.
- Recommendation: add keyset pagination on `(occurred_at, id)`.

#### AC-026 - Lowering `RAG_WORKER_MAX_ATTEMPTS` strands pending emails

- Priority: P3
- Category: reliability
- Location: `internal/adapter/driven/persistence/access_email_store.go:28, 50-54, 57-63`
- Reported by: codex-reviewer (medium), lead (low)
- Verification: confirmed
- Description: finalization matches only `status='processing'`, claim requires `attempts < max`, and retention deletes only `sent` or `failed` rows.
- Impact: after the limit is lowered, pending rows at or above the new limit are never claimed, finalized or purged. They keep the recipient reference forever and show as pending in the platform view.
- Recommendation: also finalize `pending` rows with `attempts >= max`, with a persistence test.

#### AC-027 - The auth rate limiter is per process, and this is not documented

- Priority: P3
- Category: reliability
- Location: `internal/adapter/driving/http/rate_limit.go:13-38`; `.env.dist:48-51`; `README.md:277-278, 449`
- Reported by: opencode-reviewer (low), lead (low)
- Verification: confirmed
- Description: the counters are mutex-guarded in-memory maps. `README.md:449` documents per-replica semantics only for the provisioning limiter, and the comment at `rate_limit.go:15` ("counts per scope rather than per process") is misleading.
- Impact: N replicas multiply the effective sign-in budget by N without the operator knowing.
- Recommendation: document the per-process semantics next to `RAG_AUTH_RATE_LIMIT_*` and fix the comment, or move the counters to a shared store.

#### AC-028 - Console lists are unbounded

- Priority: P3
- Category: performance
- Location: `internal/adapter/driven/persistence/tenancy_console_store.go:42-44, 67-69, 114-120`; `internal/adapter/driven/persistence/team_store.go:344-373`; `internal/adapter/driven/persistence/platform_store.go:22-36`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed, downgraded (administrative views; keyset variants exist at `team_store.go:329, 339` for the provisioning API)
- Description: none of the console organization, account, member, team, team member, candidate or platform tenant queries has a `LIMIT`, and each row is rendered with its own forms.
- Impact: memory use and HTML size grow with the tenant population, up to write timeouts on large tenants.
- Recommendation: add keyset pagination to the read ports, SQL and views, reusing the existing keyset queries.

#### AC-029 - Each purge scans publication and delivery history under the instance-wide lifecycle lock

- Priority: P3
- Category: performance
- Location: `internal/adapter/driven/persistence/migrations/000016_resource_lifecycle.up.sql:178-199`; `internal/adapter/driven/persistence/migrations/000011_webhooks.up.sql:36-38`; `internal/adapter/driven/persistence/migrations/000009_change_journal.up.sql:26-36`; `internal/adapter/driven/persistence/tenant_tx.go:15`
- Reported by: codex-reviewer (medium), lead (medium)
- Verification: confirmed, downgraded (history is capped by the 168h default retention, and purges are infrequent)
- Description: `purge_resource` takes `pg_advisory_xact_lock(1935761755, 2)`, locks `change_publication_state` `FOR UPDATE`, then filters `resource_key @> key` and `convert_from(body, 'UTF8')::jsonb ... @> key`, with no index supporting either.
- Impact: purge time grows with retained history, and every tenant write waits on the shared side of that lock meanwhile.
- Recommendation: store the delivery resource key in an indexed column and add a GIN index on publication keys, through a new numbered migration pair.

#### AC-030 - Verified-email account attachment scans all users

- Priority: P3
- Category: performance
- Location: `internal/adapter/driven/persistence/migrations/000012_provisioned_identities.up.sql:54-73`; `internal/adapter/driven/persistence/migrations/000004_tenants_organizations.up.sql:41-43`; `internal/adapter/driven/persistence/user_store.go:80-84`
- Reported by: codex-reviewer (medium), lead (low)
- Verification: confirmed
- Description: `WHERE lower(btrim(u.email)) = requested_email AND u.identity_issuer IS NULL AND u.principal_id IS NULL` runs on every verified sign-in, and no expression index supports it.
- Impact: sign-in cost grows with the total number of accounts across all tenants. Negligible at small scale.
- Recommendation: add a partial expression index on `lower(btrim(email)) WHERE principal_id IS NULL AND identity_issuer IS NULL` in a new migration pair.

#### AC-031 - `make rename` rewrites the `.git` file of a linked worktree

- Priority: P3
- Category: tooling
- Location: `scripts/rename/repository.go:113-123, 172, 185-196, 284-289`
- Reported by: codex-reviewer (medium), lead (low)
- Verification: confirmed
- Status: obsolete; the rename tool was removed after the rename to RAG.
- Description: `dirEntry.IsDir() && isExcludedDirectory(...)` excludes `.git` only when it is a directory. In a linked worktree `.git` is a file containing a `gitdir:` path, which contains the slug being replaced.
- Impact: after a rename in a worktree, the checkout points at a nonexistent gitdir and git stops working there.
- Recommendation: exclude `.git` whatever its type, and add a worktree fixture.

#### AC-032 - Rename display names containing quotes produce invalid Go

- Priority: P3
- Category: tooling
- Location: `scripts/rename/identity.go:59-78, 245`; `internal/cli/command.go:69`; `internal/adapter/driving/http/views.templ:33`
- Reported by: codex-reviewer (medium), lead (low)
- Verification: confirmed
- Status: obsolete; the rename tool was removed after the rename to RAG.
- Description: `validateDisplayName` rejects only control characters and path separators, and the name is substituted as raw text, including inside the Go literal `Short: "Minimal server-first RAG foundation"` and templ text, where `{` also breaks.
- Impact: the rename reports success and the project no longer compiles.
- Recommendation: restrict display names to a safe character set or escape them per context, and parse the result before applying.

#### AC-033 - Rename accepts PostgreSQL base names whose derived role names exceed 63 bytes

- Priority: P3
- Category: tooling
- Location: `scripts/rename/identity.go:113-121`; `internal/adapter/driven/persistence/migrations/000004_tenants_organizations.up.sql:3-6`
- Reported by: codex-reviewer (medium), lead (low)
- Verification: confirmed
- Status: obsolete; the rename tool was removed after the rename to RAG.
- Description: only `len(value) > 63` is checked, while the roles append `_app`, `_provisioner` and `_webhook`.
- Impact: PostgreSQL truncates the derived role names, and migration 000004 compares the full `rolname` literal, so a base over 51 bytes makes it raise an exception.
- Recommendation: limit the base to 51 bytes, or validate each derived identifier.

#### AC-034 - `make test-integration` ignores `POSTGRES_TEST_PORT` set in `.env`

- Priority: P3
- Category: tooling
- Location: `Makefile:108-114`; `compose.yaml:31`; `.env.dist:116`
- Reported by: codex-reviewer (medium), lead (low)
- Verification: confirmed
- Description: compose interpolates `${POSTGRES_TEST_PORT:-55439}` from `.env`, but the recipe reads `$${POSTGRES_TEST_PORT:-55439}` from the shell environment, and the Makefile neither includes nor exports `.env`.
- Impact: changing the port in `.env` makes the tests connect to 55439, failing or resetting another database listening there.
- Recommendation: read the mapped port with `docker compose port`, or include `.env` in the Makefile.

#### AC-035 - `docs/recipes.md` contradicts the existing mailer and logout revocation

- Priority: P3
- Category: documentation
- Location: `docs/recipes.md:16-18, 57-59`; `internal/core/auth/service/logout.go:10-22`; `internal/cli/worker.go:72`
- Reported by: codex-reviewer (low), lead (low)
- Verification: confirmed
- Description: the recipes say "Nothing revokes existing sessions today" and that the application sends nothing and has no mailer adapter. Back-channel logout calls `RevokePrincipalSessions`, and an SMTP adapter is wired into the worker.
- Impact: contributors may duplicate the mail infrastructure or overlook the existing revocation.
- Recommendation: update both recipes to point at the real components.

## Agent disagreements

| Topic | Positions | Resolution |
|---|---|---|
| CSRF protection | pi-reviewer: high, cross-site form posts pass. opencode-reviewer: low, no Origin or Sec-Fetch-Site check. codex-reviewer: not reported. | Rejected after verification (see below). |
| Existence of high-severity defects | opencode-reviewer: none, code base unusually hardened. codex-reviewer: forced RLS and empty OIDC subject are high. | Both confirmed in the code; AC-001 raised to P0, AC-003 kept at P1. |
| Validation error severity | codex-reviewer: medium. opencode-reviewer: low. | P1: the failure affects every console form (AC-006). |
| Missing application HSTS | pi-reviewer: medium (twice). Others: not reported. | P3: documented delegation to the edge (AC-017). |
| HTMX history storage | lead and codex-reviewer: `localStorage`, shared across browser users. | Corrected: htmx 2.0.10 uses `sessionStorage`; AC-008 kept at P2 for the missing `no-store`. |
| govulncheck fail-open | lead: medium. | P2: the Trivy image scan still blocks fixed HIGH and CRITICAL issues (AC-014). |
| Webhook SSRF | opencode-reviewer: medium. lead: low. | P3: blind, HTTPS-only, certificate-verified, mTLS-operator only (AC-015). |

## Rejected claims

| Claim | Source | Reason |
|---|---|---|
| No CSRF defense beyond SameSite | pi-reviewer F1 (high), opencode-reviewer F3 (low) | `internal/adapter/driving/http/handler.go:157-158` wraps the dispatcher of every mux in `http.NewCrossOriginProtection()`, with no bypass pattern or trusted origin registered. The state-changing GET routes are bound to a token and a host-only cookie, and the provisioning listener is a separate mTLS JSON server. |
| No `h1` on forbidden or notice pages | pi-reviewer F11 | `noticeMain`, `forbiddenMain` and `notFoundMain` render an `h1` (`views.templ:349, 363, 378`); the other error pages go through `noticeMain`. |
| `rand.Read` error ignored | pi-reviewer F15 | Since Go 1.24, `crypto/rand.Read` never returns an error; `go.mod` declares 1.27.1. |
| `Message-ID` may use `localhost` | pi-reviewer F19 | Configuration requires a base URL hostname. |
| Ownership key typos silently disable the console | pi-reviewer F31 | `internal/config/config.go:325-327` rejects unknown keys. |
| Unbounded webhook delivery bodies | pi-reviewer F18 | `maintain_webhook_history` deletes sent and failed deliveries after `RAG_WEBHOOK_DELIVERY_RETENTION`. |
| Empty audit operation for some routes | pi-reviewer F16 | Unknown patterns are logged as `<METHOD>_unknown`. |
| Tenant hostname accepts IP literals | pi-reviewer F14 | `NormalizeHostname` rejects them (`internal/core/tenancy/domain/domain.go:318`). All-numeric labels pass, but hostnames are operator-set and only matched against inbound Host headers. |
| OIDC client without timeout | pi-reviewer F17 | One client with `AuthProviderTimeout` (15s default, at most 1m) serves discovery, token exchange, JWKS and logout (`internal/cli/provider_http.go:12-27`). |
| `EnsureUser` logs the full error chain | pi-reviewer F20 | The provisioning error handler logs only the error type, never the message or personal data. |
| Dependabot group excludes packages from updates | pi-reviewer F30 | The group applies to version updates only; excluded packages still get their own PRs, and security updates are not grouped. |
| SMTP opens one connection per message | opencode-reviewer F7 | No defect at the volume of access emails; noted by the reviewer itself as not required. |
| Other observations | pi-reviewer F5-F9, F12, F21-F29 | Self-described as acceptable or "no change", with no concrete impact. |

## Limits

- Static audit only: no build, `make verify`, test run, Docker build, browser, screen reader, real PostgreSQL with a non-superuser owner, SMTP server or identity provider.
- Contrast ratios (AC-010) were calculated from the compiled palette, not measured on rendered pages. Performance findings (AC-028 to AC-030) were not benchmarked.
- AC-001 depends on the production migration owner being `NOSUPERUSER NOBYPASSRLS`, as the migration comments state; with a superuser or BYPASSRLS owner it does not occur. The actual production role attributes are not recorded anywhere in the repository.
- Areas no agent covered in depth: most `_test.go` bodies, the symmetry of all 17 down migrations, `internal/core/platform`, `tenant_tx.go` and the tenant authorization middleware beyond the cited paths, `scripts/vendor-*.mjs` and `scripts/vendor-templui-assets.sh`, most of `docs/user_teams.md`, `docs/architecture-tenant-orgs.md` and `docs/adding-a-vertical-slice.md`, and the external App Covenant contract harness.
- Dependency vulnerabilities: govulncheck was not run, and `go.sum`, `package-lock.json` and `assets/vendor/` were out of scope.
- opencode-reviewer finished in 8m32s with 7 findings and a confidence of 0.6, so its coverage of accessibility, tests and CI was shallower than its priority areas suggested; the accessibility findings come mostly from codex-reviewer and were all verified.

## Open questions

- Which role owns the tables and the SECURITY DEFINER functions in production, and is it SUPERUSER or BYPASSRLS? (AC-001)
- What procedure is intended for erasing members, organizations and tenants in standalone mode? (AC-004)
- Should webhook destinations be limited to public addresses, or is the mTLS control plane fully trusted? (AC-015)
- Is horizontal scaling expected, which turns the per-process auth rate limiter into a budget multiplier? (AC-027)
