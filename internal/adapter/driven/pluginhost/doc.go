// Package pluginhost is the driven adapter that runs plugins: executables
// found in one directory, each started as a child process that talks gRPC
// through hashicorp/go-plugin and the plugin SDK.
//
// The package targets Unix-like systems: the checks below follow POSIX paths
// and modes.
//
// Start scans the directory once, without recursion. The configured path is
// resolved one component at a time, following each link and applying ".."
// to the directory reached, as the kernel does, and that directory is the
// one scanned. A candidate is a regular
// executable file, not writable by group or others, whose name has at most 63
// bytes and matches ^[a-z](-?[a-z0-9])*$; a symbolic link must point straight at a regular
// file directly in the directory, with no other link on the way. A missing or empty directory is only a warning, and a candidate that fails
// any check or the handshake is skipped with a warning. The plugin name in
// Describe must equal the file name, so names are unique.
//
// The manifest of the descriptor is validated before the Host service starts
// for the plugin: an unspecified scope is TENANT, every enum must hold a
// defined value, a TENANT plugin declares on the base host anonymous routes
// only, and no command,
// a member or administration route names a declared permission and an
// anonymous one none, and prefixes, permissions, navigation, slots, event
// types, origins (https and a lower-case DNS name, never an IP address) and
// commands follow their grammar. The host then refuses what it does not
// serve: a route off the plugin's host (tenant host for a tenant plugin,
// whose anonymous routes may also be on the base host, base host for a
// platform plugin), a principal route of a tenant plugin, a member
// route of a platform plugin, an anonymous route that is not a whole
// document, a navigation entry that leads to no signed-in route, a slot of
// a platform plugin or one the host does not render (tenant.home and
// tenant.console.overview only), and any command other than the five
// tenancy commands. Extension services are full gRPC service names, unique,
// outside the packages the connection reserves. A data schema version is
// accepted for information: the plugin migrates its own schema. After
// Initialize, a plugin that declares routes must report a UI port. A process
// whose manifest is accepted records the default roles of its permissions
// through Options.Grants, which never removes a grant, before it is served;
// a failure leaves it unserved. Plugins returns a copy of each manifest, so
// a caller never changes the accepted one; a refused restart keeps it.
//
// Each child runs with go-plugin's own variables, LogLevelEnv, GOMEMLIMIT when
// configured, and its own variables only: SkipHostEnv keeps the database URLs
// and keys of the host out of it. Options.Env holds the variables of each
// plugin by plugin name; Start logs, by plugin name only, those of a plugin
// it did not find. The handshake allows gRPC only, with AutoMTLS, and
// accepts pluginsdk.ProtocolVersion alone (VersionedPlugins): go-plugin
// refuses a plugin built for another version before Describe. On Linux
// the kernel kills the child when the host dies. Plugin log lines reach the
// injected logger at their level; the package never uses slog.Default.
//
// After Describe, the host serves the Host service on the broker connection
// of that plugin, so a call is bound to the plugin that makes it, and passes
// its broker ID with a random UI token, regenerated on every start, to
// Initialize. The Host service validates each request (canonical tenant UUID,
// secret key format, 64 KiB payloads) before Settings sees it, and refuses
// secret calls with FailedPrecondition when no key is configured. Store errors
// map to NotFound for an unknown tenant, FailedPrecondition for a tenant
// pending deletion and Internal, logged without values, otherwise. Every
// plugin is trusted with the data of every tenant; the operator controls the
// directory.
//
// Every directory relied on and every plugin must be owned by root or by the
// account running the host. The plugins directory itself must not be
// writable by group or others,
// since replacing a file needs write access to the directory only, nor any
// parent without the sticky bit, which could swap the whole directory.
//
// UITarget returns the UI of a plugin of the scope the caller mounts it for,
// with the display name and a copy of the manifest of the serving process;
// another scope is ErrNotFound, checked on the live process and again on a
// restarted one, so a request never reaches a plugin of another scope. The
// Host service serves tenant and instance settings to a plugin of either
// scope, bound to its connection.
//
// A tenant plugin reaches through the Host service only the tenants
// Options.Activations reports it active for, read on every call:
// FailedPrecondition otherwise, Unavailable when the read fails. OnEnable,
// OnDisable and OnTenantPurge call the lifecycle hooks of a running plugin,
// each bounded to 20 seconds, within the write deadline of a request that
// waits on one, an unimplemented hook counting as success and
// an exited process as ErrUnavailable, without a restart; OnTenantPurge logs
// each failure and returns nothing. Uninstall starts one plugin alone with
// PLUGIN_LIFECYCLE=uninstall, calls OnUninstall and stops it, without Start.
//
// The Host service serves the tenancy commands through Options.Tenancy, which
// serve alone sets, and checks each call in order before reaching it: a
// platform plugin (PermissionDenied otherwise), the command in the manifest
// of the process the connection belongs to (PermissionDenied), and every
// resource the command writes owned locally in Options.Ownership
// (FailedPrecondition), the whole bootstrap set for CreateTenant. The actor
// is urn:rag:actor:plugin:<verified name> with a fresh request ID. Without
// Options.Tenancy a call that passes these checks answers Unimplemented.
//
// HandleEvent hands a plugin one change, identifiers only, if the process
// has the scope the caller checked the tenant for (ErrNotFound otherwise)
// and declares its type (ErrUndeclared otherwise); Subscription reads the
// event types of the live process, and the manifest refuses collection
// grant types. RenderSlot asks a running tenant plugin for a slot it
// declares, if the caller's permissions hold the one the live slot
// requires, under the caller's deadline, and never restarts an exited one
// (ErrUnavailable): a page cannot wait for a start. Extension returns
// the connection on which the live process serves an extension service its
// manifest declares (ErrUndeclared otherwise); the connection dies with the
// process, so a caller asks again for every call, and the adapter of a
// tenant plugin's extension point checks the activation first. HandleEvent
// and Extension restart an exited process as UITarget does;
// RunningExtension is Extension for a page: an exited process or a restart
// in progress is ErrUnavailable at once, and the exited process is restarted
// behind the call, one restart at a time, for a later call.
//
// UITarget restarts a dead plugin on demand, at most once per restart
// cooldown counted from its previous start attempt, under a per-plugin
// restart lock. The request that starts a restart cannot cancel it, since the
// others wait on it and the cooldown is spent. Start runs once and stops
// launching when its context is done; when it fails after launching plugins,
// it stops them first.
// Shutdown stops every plugin concurrently, without waiting for a restart in
// progress, and refuses later starts and restarts.
package pluginhost
