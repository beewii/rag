# Localization

The web interface and the access email are available in English, French, and
Spanish. Each request resolves its language once, in this order: the
signed-in member's account locale, the locale cookie set by the language
selector (`POST /locale`), the `Accept-Language` header, then
`RAG_DEFAULT_LOCALE`. An account locale the interface does not offer
(`pt-BR`) is kept and served in the closest supported language, or in
`RAG_DEFAULT_LOCALE` without a close one. Responses carry
`Content-Language` and `Vary: Accept-Language, Cookie`.

Signed out, `POST /locale` sets the cookie only. Signed in, it also writes the
account locale (`users.locale`), whoever owns the `member` family: it is the
one member field a person changes locally, and every other account write stays
refused under control-plane ownership. The write, its `account.updated` audit
fact, and the `member.updated.v1` publication, which carries the browser
request's own request ID, commit together; choosing the stored value again
changes nothing. In a managed deployment the control plane sends the member
`locale` with each member PUT (App Covenant `0.1.0-draft.3`), reads a local
choice back from the event feed and adopts it, then forwards it to the other
applications; its next PUT replaces the value like any member field. A
standalone deployment behaves the same without the control plane.

The access email uses `RAG_DEFAULT_LOCALE`. The provisioning API, logs,
and CLI stay in English.

## Adding a language

Templates and handlers reference stable message keys, never literal copy.
English (`internal/i18n/locales/en.json`) is the source catalog. To add a
language, copy it to `internal/i18n/locales/<tag>.json`, named after the
canonical BCP 47 tag, and translate every value. It is discovered, offered in
the selector, and negotiated without code changes; tests fail on a missing
key or a changed formatting verb.
