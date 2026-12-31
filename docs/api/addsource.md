# Adding a new Source to the list of entities to crawl

To add a new entity to the list of entities, the CROWler requires such an entity to be presented with a RESTFul request to the following end-point:

For email-specific create and update payloads, connector URL schemes, authentication references, listener modes, status fields, validation failures, and defaults, see [Email source API payloads](email-sources.md).

```http
http(s)://<crowler-api-ip>:8080/v1/source/add
```

The GET request should be in the following format:

```http
GET /v1/source/add?q=https://example.com
```

Given that the above may be a bit hard to handle in a GET request, the CROWler also accepts POST requests to the same end-point.

The POST request should be in the following format:

```json
{
  "url": "https://example.com",                     // (required) The URL to crawl (which is also the starting point, hence it's called "source")
  "category_id": "uint64",                          // (optional) This is the category_id (a reference to the categories table)
  "usr_id": "uint64",                               // (ignored when API authentication is enabled; the authenticated user owns the source)
  "status": "string",                               // (optional) This field can be used to specify an initial status for the source, normally it's not used
  "restricted": "int",                              // (optional) See the GET/POST default note below.
                                                    //  0 - When we want to specify that the CROWler should only crawl the specific source and no other related and found links
                                                    //  1 - When we want to specify that the CROWler should crawl the source and all the discovered sub-links (aka http://example.com/* for a source that is http://example.com)
                                                    //  2 - When we want to specify that the CROWler should crawl the source and all the discovered links within the source domain (aka http://*.example.com/* for a source that is http://example.com)
                                                    //  3 - When we want to specify that the CROWler should crawl every possible link discovered for the provided source within the TLD domain (for example *.com/* for a source that is http://example.com)
                                                    //  4 - When we want to specify that the CROWler should crawl every possible link discovered without any boundaries
  "disabled": "bool"                                // (optional) true is we want to add the source as disabled (so do nothing about it) or false if the CROWler should consider it for crawling
  "flags": "uint32"                                 // (optional) specific flags that can be used by plugins to enable/disable things (user-defined)
  "config": {                                       // (optional) This is the configuration
    "format_version": "1.0.0",                      //            This is the version of the configuration format (1.0.0 is currently the only one supported)
    "source_name": "Example",                       //            This is a general label, for example "https://example.com" or just "Example"
    "custom": {                                     //            This object is where the custom crawling is specified
      "crawler": {                                  //
        "browsing_mode": "recursive",               //            Browsing mode, so far recursive seems to work best for most sources
        "max_depth": 2,                             //            Maximum depth of crawling for this source
        "max_links": 15                             //            Maximum successfully collected pages for this source crawl attempt, including the initial page (0 = unlimited)
                                                    // ... more options, check the "crawler" documentation for more details
      }
    }
  }
}
```

## Final-document scope

`config.crawling_config.enforce_final_url_scope` is an optional, source-only
boolean, default `false`. When `true`, the URL the browser actually reached
after navigation, redirects, alternative links or click/right-click must still
satisfy the source's `restricted` level, `url_patterns` and `unwanted_urls`
before the page is collected or indexed. This is acceptance, not request
interception: the browser may already have requested the final URL. The
default preserves the historical redirect behaviour. See
[Sources](../sources.md#enforce_final_url_scope) for the full contract.

## Load validation

`config.crawling_config.load_validation` is preserved as a typed source
configuration field on create, update, storage and readback. It defines
URL-scoped DOM checks and their `on_fail` actions. A failed DOM assertion is a
normal validation failure; only a genuine evaluation error may use the
historical fail-open behaviour, and a lost crawl fence or unavailable WebDriver
session is never treated as valid. Human and right-click modes apply the same
validation to clicked documents without replaying the click for validation
retries. See [Sources](../sources.md#load-validation-and-document-outcomes) for
the supported structure and mode-specific limitations.

## Per-source browser proxy and sticky sessions

`crawling_config.proxy` selects an optional per-source downstream browser proxy
listener or the exact lowercase sentinel `no_proxy` for an explicit direct
connection. It is resolved once at the source-crawl boundary and the same value
is used by Chromium or Firefox, regardless of which VDI is assigned. The
deprecated nested `crawling_config.proxy_url` alias and the historical root-level
`proxy_url` are accepted for compatibility; new payloads should use
`crawling_config.proxy`. `crawling_config.sticky_session` is a strict
optional boolean. When omitted, the effective decision is inherited: a VDI
whose ordinary `proxy_url` selects its sticky listener rotates automatically,
while a standby profile requires an explicit opt-in. `true` requires one
rotation using the effective profile; `false` disables inherited sticky mode and
fails if the effective proxy is still a known sticky listener. A source may also
select a complete operator-approved profile through positional
`custom.vdi[].sticky_session`, even when the global VDI has no sticky default.
The source profile must exactly match `vdi[].sticky_session` or an entry in
`vdi[].approved_sticky_profiles`; the runtime rechecks this for stored sources,
so a source cannot introduce a new management origin or `token_env`.

The source may change its downstream proxy and approved sticky profile, but it
cannot redirect the pipeline to another Selenium VDI. The leased VDI's `name`,
`host`, `port`, effective `sslmode` scheme and browser `type` are authoritative;
a conflicting `custom.vdi[]` value is rejected before rotation or browser
creation. Equivalent hostname case/whitespace is accepted for the crawl and
replaced by the leased value in the effective session; the stored source
document is not rewritten. Source add and update compare the override with the
API service's VDI snapshot and return HTTP `400` when they can prove a conflict.
The engine always revalidates the stored source against its own snapshot, so an
API/engine configuration divergence still fails closed at crawl time.

For Chrome/Chromium the rotation is attempted first through a disposable
VDI-local management browser; eligible CDP failures fall back to the engine-direct
client with the same key. Firefox uses the engine-direct client. Both source
fields are rejected when malformed, and explicit sticky mode is rejected for
email and network-only sources. See [Sources](../sources.md) and
[Sticky sessions and per-source proxies](../sticky-sessions.md).

## Ownership and authentication

When `api.auth.enabled` is true, source mutations require a valid bearer token
and a local `Users.user_id` mapping:

- The source owner is always the authenticated user's numeric `Users.user_id`.
  A body or query parameter named `usr_id` is ignored.
- External token subjects that cannot be mapped to a numeric local user ID are
  rejected. CROWler does not infer an identity mapping.
- Disabled or deleted users are rejected even when the token itself is valid.
- Adding a URL that already belongs to another user is rejected. Adding an
  existing URL owned by the caller (or by an administrator) updates non-owner
  fields but never transfers ownership.
- `/v1/source/update`, `/v1/source/remove`, and `/v1/source/vacuum` require
  verified source ownership (`SourceOwnership`) or the `admin`/`superadmin`
  role. A zero, unknown or legacy-unverified `Sources.usr_id` fails closed for
  ordinary users.
- Send mutations as POST. `/v1/source/remove` and `/v1/source/vacuum` accept
  a JSON body containing `url` or `source_id` (for example
  `{"url":"https://example.com"}`). They still accept deprecated GET requests
  (`?q=...`) with `Deprecation` and `Warning` response headers; POST is
  preferred. Other HTTP methods return 405 with an `Allow` header.
- Source ownership cannot be changed through add or update. Reassignment or
  legacy-ownership verification requires
  `POST /v1/console/source/ownership/verify` by an administrator, which records
  the verifier and reason.
- Source add, update and remove lock and recheck ownership in the same
  transaction as the mutation, so a concurrent ownership transfer cannot be
  bypassed by an earlier authorization check.

When API authentication is disabled, the legacy unauthenticated console
workflow is preserved and a newly created source may still carry the
request-supplied `usr_id`. That value is **not** considered an authenticated
principal for agent-originated scheduling. An agent scheduling principal is
only produced from an authenticated user; historical or caller-supplied
`usr_id` values therefore do not automatically become eligible for agent
mutations. Deployments that enable agents with mutation capability must enable
API authentication and populate source ownership accordingly.

Additional status codes for authenticated source mutations:

- **401** — missing, invalid, disabled, deleted or externally-unmapped identity.
- **403** — the authenticated user is not the source owner and lacks an
  administrative role.
- **409** — the source is soft-deleted or a concurrent state conflict prevents
  the mutation.
- **503** — the authoritative identity or ownership lookup could not be
  completed, or the backend cannot enforce the authenticated mutation contract.

Upon success (or failure) insertion the CROWler will return a status JSON document:

```json
{
  "message": "website inserted successfully"
}
```

On success the response is additive and backward compatible. `message` is
unchanged for existing clients; `source_id` is the canonical persisted numeric
row identity and `source_uid` is the stable 64-hex source identifier derived
from the persisted name and normalized URL. Both identifiers are returned only
after the mutation commits. Error responses keep the existing shape and omit
the identifier fields.

```json
{
  "message": "Website inserted successfully with ID: 42",
  "source_id": 42,
  "source_uid": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
}
```

Both identifiers are read from the committed source row. If a duplicate URL
belongs to the caller (or an administrator) and the existing non-empty name is
preserved by the conflict policy, `source_uid` is the existing stored UID, not
the UID that would have been calculated from the console's empty name. The
`source.added` WebSocket broadcast carries the same persisted values.

`source_id` is a PostgreSQL BIGINT. Clients using JavaScript numbers should
treat values beyond 2^53-1 as strings or use a big-integer decoder.

GET and POST do not currently share the same `restricted` default: a GET-only
request uses `restricted=2`, while a POST body that omits `restricted` (or
supplies a value outside 0..4) currently stores `0`; the CLI defaults to `1`.
Set `restricted` explicitly in integration code. The GET form uses the standard
`q` query parameter for the source URL; it does not accept a `url` parameter.
This documentation records the existing behaviour and does not change those
defaults.

The returned JSON document is returned also with an HTTP Status:

**201** - HTTP Created Successfully (when insertion completes correctly)

**400** - HTTP Bad Request in case of problems with the request

**500** - HTTP Internal Server error in case of issues processing the request
