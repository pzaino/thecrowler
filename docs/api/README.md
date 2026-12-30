# The CROWler API

The CROWler API is a RESTful interface that allows users to interact with the CROWler system programmatically. It provides endpoints for searches, events, system information, and more.

The API is self documented and can be explored using the OpenAPI specification available at `/v1/openapi.json`. The API is versioned, and the current version is `v1`.

Alternatively the APIs can be accessed via WebSocket streams for real-time updates. See the [WebSocket API documentation](./websockets.md) for more details.

There are 2 major types of API in the CROWLer:

1) General API, which is offered by the crowler-api docket container, and is used for:
- Searching for data
- Retrieving system information
- Managing system configuration
- Add Sources, Information Seeds
- Do Data Analysis via [Timeseries](./api/timeseries.md) and Searches
- Use user's custom endpoints which can be added via the plugin system (check `api plugins` for more details)

2) Event API, which is offered by the crowler-events docket container, and is used for:
- Receiving real-time events about the system, such as new data being added, sources being updated
- Creating real-time events on the CROWler system, such as adding new data, updating sources, etc.
- Scheduling Events to be executed at a later time, such as running a search or a data analysis task
- Trigger Agents via the event system, which can be used to automate tasks and workflows

The General API is usually a Synchronous API and supports also `event-streaming` on the RESTful side (as well as the WebSockets side).

The Event API is usually an Asynchronous API.

As mentioned the General API can be customized via the plugin system, which allows users to add their own endpoints and functionality to the API.

The Event API can also be customized via the plugin system, however, given that events are always events, the customization is more focused on allowing users to add their own event types and handlers. So, the API itself is always the same, but the events can be handled by custom plugins. Not only that but the event type is fundamentally a string and so the user can creates all types of event types and therefore all kinds of events handlers too.

## API plugins

API plugin routes are registered only when `api.plugins.enabled` is true and
the plugin is authorized by `api.plugins.allow`. An omitted or empty allowlist
denies all API plugin routes. Use the literal `"*"` to explicitly authorize all
installed, otherwise eligible API plugins without enumerating each name:

```yaml
api:
  plugins:
    enabled: true
    timeout: 30
    allow: ["*"]
```

Matching is exact, so partial wildcard strings such as `"plugin_*"` are
literal plugin names, not globs or regular expressions. Whitespace around
entries is trimmed, duplicate entries do not register the same plugin twice,
and named allowlists continue to work. Disabled plugins remain disabled, and
wildcard authorization does not bypass plugin loading or endpoint metadata
validation, authentication, authorization, CIDR restrictions, HTTP method
checks, rate limiting, execution timeouts or recovery middleware. API plugin
routes still pass through the normal API security middleware; synthetic
sensitive-path routes remain available only when actually installed from an
authorized plugin, and unregistered sensitive paths remain HTTP 404.

The canonical configuration property is `allow`. The legacy `allowed` alias
remains accepted for backward compatibility; when both are present, `allowed`
takes precedence (including an explicit empty list), the lists are never
merged, and a configuration warning is logged. Wildcard authorization applies
only to API plugin route registration and does not extend to unrelated
allowlists such as Information Seed providers.

API plugin endpoints must be concrete exact paths starting with `/`; root or
trailing-slash catch-all patterns, invalid route patterns, colliding endpoints
(including built-in API routes) and explicit non-`api_plugin` plugin types are
skipped with a diagnostic instead of replacing existing routes or panicking.
SIGHUP reloads rebuild the active API router from the reloaded configuration
and plugin registry, so added plugins become routable and removed plugins, an
empty allowlist or disabled plugins stop being routable without a restart.
The live WebSocket hub is retained across reloads so connected clients are not
dropped; changes to `api.websocket` settings (`enabled`, `allowed_origins`,
heartbeat/queue settings, or timeouts) require a process restart.

## Operational and documentation endpoints

| Method | Endpoint | Purpose |
| --- | --- | --- |
| GET | `/v1/health` | Liveness check. The `/v1/health/` form is also registered for compatibility. |
| GET | `/v1/ready` | Readiness check. The `/v1/ready/` form is also registered for compatibility. |
| GET | `/v1/openapi.json` | Runtime-generated OpenAPI 3.0.3 document when API docs are enabled. |
| GET | `/v1/docs` | JSON endpoint index when API docs are enabled. |

## Search endpoints

Search endpoints are enabled unless `api.disable_default` is true. Collection
endpoints are bounded by default and accept `limit` and `offset` parameters for
deterministic offset pagination. Only the singular source-status lookup by UID
is not a collection; it does not accept pagination parameters.

| Method | Endpoint | Result focus |
| --- | --- | --- |
| GET/POST | `/v1/search/general` | General search results from the CROWler index. |
| GET/POST | `/v1/search/netinfo` | Network information for matching sites. |
| GET/POST | `/v1/search/httpinfo` | HTTP information, detected technologies, and SSL information. |
| GET/POST | `/v1/search/screenshot` | Screenshot search results; `items` contains every selected screenshot row. |
| GET/POST | `/v1/search/webobject` | Web object search results. |
| GET/POST | `/v1/search/webobjects_by_source` | Web objects associated with an indexed page of one source, selected by `source_id`. |
| GET/POST | `/v1/search/webobjects_by_source_uid` | Equivalent source web-object associations selected by stable `source_uid`. |
| GET/POST | `/v1/search/correlated_sites` | Sites correlated with the requested terms. |
| GET/POST | `/v1/search/collected_data` | Collected/scraped data related to the requested terms. |
| GET/POST | `/v1/search/correlated_sources` | Typed PostgreSQL correlated-source search. |
| GET/POST | `/v1/search/pages` | Typed PostgreSQL page search. |
| GET/POST | `/v1/search/source_status_by_uid` | Singular source-status lookup by unique `source_uid` (no pagination). |
| GET/POST | `/v1/search/source_uid_by_name` | Paginated source UID lookup by name. |
| GET/POST | `/v1/search/source_uid_by_url` | Paginated source UID lookup by URL. |
| GET/POST | `/v1/search/scraped_data` | Typed PostgreSQL scraped-data search. |
| GET/POST | `/v1/search/scraped_data_field` | Typed PostgreSQL scraped-data field search. |
| GET/POST | `/v1/search/artifacts` | Typed PostgreSQL artifact search. |
| GET/POST | `/v1/search/artifacts_field` | Typed PostgreSQL artifact field search. |
| GET/POST | `/v1/search/artifacts_fields` | Typed PostgreSQL multi-field artifact search. |
| GET/POST | `/v1/search/artifacts_attribute` | Typed PostgreSQL artifact-attribute search. |
| GET/POST | `/v1/search/objects_attribute` | Typed PostgreSQL object-attribute search. |
| GET/POST | `/v1/search/objects_attributes` | Typed PostgreSQL multi-attribute object search. |

### Search pagination contract

Ordinary collection endpoints use a bounded default page size of **10**:

| Collection | Default page size |
| --- | ---: |
| General search | 10 |
| WebObjects, WebObjects by source ID/UID | 10 |
| NetInfo | 10 |
| HTTPInfo | 10 |
| Screenshots | 10 |
| Correlated sites | 10 |
| Collected data | 10 |
| Typed PostgreSQL search functions | 10 |
| Source UID lookups by name/URL | 10 |
| Source status collections | 10 |

Pagination parameters have the same semantics across these endpoints:

- `limit` omitted or `limit=0` uses the endpoint default (10 for ordinary
  collections).
- A positive `limit` is honoured as requested. There is no arbitrary hard-coded
  maximum page size; explicitly large pages are limited only by integer
  representation, ordinary database/server resources, cancellation and the
  configured request/database timeouts.
- `offset` omitted or `offset=0` starts at the beginning. Positive offsets are
  zero-based and skip that many matching results.
- Negative, non-numeric, overflowing and non-representable values return HTTP
  `400`. A value that would overflow the internal `limit + 1` continuation
  look-ahead or `offset + count` next-offset calculation (for example
  `limit=9223372036854775807`) is rejected with a clear validation error rather
  than truncating the requested page.
- Empty result pages return `"items": []`, never a missing or null collection.
- Pagination is applied at the database level using bound parameters before
  payload transfer where applicable. The database fetches at most one
  lightweight/bounded look-ahead result to determine continuation.
- Offset pagination operates on the current live collection, not an immutable
  historical snapshot. Concurrent crawls or object changes between requests may
  shift, add or remove rows across pages.

Search response envelopes report the effective pagination values in
`queries`:

- `queries.limit` and `queries.offset` are the normalized values used.
- `queries.has_more` is `true` only when additional matching results exist.
- `queries.next_offset`, when present, equals `offset + count` for the next
  request. It is omitted on the final page, including when the collection size
  is an exact multiple of `limit` and when the result is empty.
- `queries.request[0].count` and the existing
  `queries.request[0].totalResults` report the number of items returned in
  this page; they are not a full-result database count. `startIndex` is the
  effective offset.
- Search GET URL templates reference the actual registered endpoint path and
  its typed selector(s) (for example `q`, `source_id`, `source_uid`, `domain`,
  `field_name`, `field_value` or `filters`) together with `{limit}` and
  `{offset}`. POST templates identify the POST endpoint path.

### GET, POST and CROWler dorking syntax

Legacy search endpoints support GET query parameters and structured JSON POST
bodies:

| Endpoint | GET selector | POST JSON selector and pagination |
| --- | --- | --- |
| `/v1/search/general` | `q` | `{"q":"...","limit":10,"offset":0}`; a raw dorking-expression string POST body is also accepted for legacy clients |
| `/v1/search/netinfo`, `/v1/search/httpinfo` | `q` | `{"title":"...","limit":10,"offset":0}` |
| `/v1/search/screenshot` | `q` | `{"url":"...","limit":10,"offset":0}` plus existing screenshot options |
| `/v1/search/webobject` | `q` | `{"url":"...","limit":10,"offset":0}` |
| `/v1/search/correlated_sites` | `q` | `{"url":"...","limit":10,"offset":0}` |
| `/v1/search/collected_data` | `q` | `{"url":"...","limit":10,"offset":0}` |

Typed search-function endpoints accept the parameters documented by their
OpenAPI schema as GET query parameters or as an equivalent JSON POST body. For
example, `{"title":"example.com","limit":5,"offset":20}` on POST to NetInfo
uses limit 5 and offset 20. Malformed or invalid pagination values return HTTP
`400` for both GET and POST.

The general search expression supports CROWler dorking operators such as
`title:admin`, quoted phrases and logical OR/AND expressions. Embedded
pagination modifiers (`&limit:25`, `&limit=25`, `&offset:5`, `&offset=5`) remain
supported. Explicit API `limit`/`offset` parameters take precedence per
parameter over embedded modifiers and parser defaults; explicit `limit=0` or
`offset=0` overrides an embedded modifier with the endpoint default or zero.
A `limit` or `offset` query parameter that is part of a literal URL is treated
as part of that literal search value, not as a CROWler pagination control.
Percent-encoded search values are decoded once and preserved.

Example GET requests:

```text
GET /v1/search/webobject?q=example.com&offset=1
GET /v1/search/netinfo?q=example.com&limit=10&offset=20
GET /v1/search/httpinfo?q=example.com&limit=1000&offset=0
GET /v1/search/webobjects_by_source?source_id=123&limit=1000&offset=0
GET /v1/search/source_uid_by_name?source_name=Example&limit=10&offset=0
```

### Deterministic ordering

All paginated collection queries preserve their existing primary ordering and
add deterministic identifier/result tie-breakers:

- Source web-object associations: `created_at DESC`, `object_id DESC`,
  `index_id DESC`.
- Generic WebObjects: `created_at DESC`, `object_id DESC`, `source_uid ASC`,
  `object_hash ASC`.
- NetInfo and HTTPInfo: `created_at DESC`, record ID (`netinfo_id` or
  `httpinfo_id`) `DESC`, `source_uid ASC`, `last_updated_at DESC`.
- Screenshots: `created_at DESC` followed by the remaining selected
  screenshot fields as stable tie-breakers.
- General search: `created_at DESC`, `index_id DESC`, `source_uid ASC`,
  `page_url ASC`, followed for content-enabled searches by the aggregated
  `MIN(WebObjects.object_id) DESC`. This internal ordering value is not exposed
  as a response field; content-disabled searches keep their existing
  single-row-per-page deduplication.
- Correlated sites: `created_at DESC`, `source_id DESC`, `url ASC`, followed by
  the aggregated NetInfo and HTTPInfo identifiers
  (`order_netinfo_id DESC NULLS LAST`, `order_httpinfo_id DESC NULLS LAST`).
  Grouped minima preserve the existing `DISTINCT` WHOIS/SSL projection
  semantics, including duplicate combinations and nullable associations.
- Collected data: `collected_at DESC`, `source_id DESC`, `source_uid ASC`,
  `url ASC`, with the aggregated object identifier as the final tie-breaker.
- Typed PostgreSQL search functions preserve relevance `rank DESC` and use
  endpoint-specific identifiers/fields as tie-breakers.
- Source UID lookups and source status collections use `source_id ASC`.

### Source web object results

`GET/POST /v1/search/webobjects_by_source?source_id=<BIGINT>` and
`GET/POST /v1/search/webobjects_by_source_uid?source_uid=<uid>` return bounded
pages of the web objects linked to the indexed pages of one source. The two
endpoints expose equivalent associations and semantics. `source_id` accepts
the full signed PostgreSQL BIGINT range.

Pagination follows the shared contract above: default limit 10, default offset
0, `limit=0` uses the default, and explicit positive limits are honoured
without an arbitrary maximum. Negative, malformed, overflowing or
non-representable values return HTTP `400`. Without parameters the response is
bounded to at most 10 associations rather than returning every object in the
source.

The response keeps the `kind`, `url`, `queries` and `items` envelope and
reports effective `queries.limit`, `queries.offset`, `queries.has_more` and
`queries.next_offset` (omitted on the last/empty page). Continuation is checked
with at most one lightweight look-ahead association without loading or
returning its large payload. `queries.request[0].count` and `totalResults`
report only the returned page count.

Results are distinct source/page/web-object associations ordered
deterministically by `WebObjects.created_at DESC`, `WebObjects.object_id DESC`
and `SearchIndex.index_id DESC`. Each item preserves the existing web-object
fields (`source_uid`, `link`, `created_at`, `last_updated_at`, `type`, `hash`,
`content`, `html` and `details`) and adds `page_url`:

- `page_url` is the associated indexed page URL from `SearchIndex.page_url`.
  It is not the source seed URL, the object storage link, or a URL copied from
  the object's network log.
- `link` remains `WebObjects.object_link`, the object's storage location (for
  example `db`).

If two indexed pages of the same source reference the same deduplicated web
object, both page associations are returned with their respective `page_url`
values. A web object shared across sources is attributed only through each
source's own page associations, and objects belonging exclusively to another
source are not returned.

```json
{
  "kind": "webobjects_by_source#search",
  "url": {
    "type": "application/json",
    "template": "GET http(s)://127.0.0.1:8080/v1/search/webobjects_by_source?source_id={source_id}&limit={limit}&offset={offset}"
  },
  "queries": {
    "request": [
      {
        "title": "search",
        "totalResults": 2,
        "searchTerms": "123",
        "count": 2,
        "startIndex": 10,
        "inputEncoding": "utf8",
        "outputEncoding": "utf8",
        "safe": "off",
        "cx": "0"
      }
    ],
    "limit": 2,
    "offset": 10,
    "has_more": true,
    "next_offset": 12
  },
  "items": [
    {
      "source_uid": "source-uid",
      "page_url": "https://example.com/about",
      "link": "db",
      "created_at": "2026-12-18T00:00:00Z",
      "last_updated_at": "2026-12-18T00:00:00Z",
      "type": "text/html",
      "hash": "object-hash-1",
      "content": "page content",
      "html": "<html>...</html>",
      "details": {}
    },
    {
      "source_uid": "source-uid",
      "page_url": "https://example.com/contact",
      "link": "db",
      "created_at": "2026-12-18T00:00:00Z",
      "last_updated_at": "2026-12-18T00:00:00Z",
      "type": "text/html",
      "hash": "object-hash-2",
      "content": "other content",
      "html": "<html>...</html>",
      "details": {}
    }
  ]
}
```

Object payloads are never silently truncated. A page limit bounds the number
of associations, not the byte size of each object: a single unusually large
web object can still produce a large response or approach client/server
limits. Clients that need to handle very large objects can request
`limit=1`. Byte-budgeted responses or a dedicated individual-object retrieval
endpoint are separate follow-up work, not part of this pagination change.

### Generic WebObject page URL semantics

The generic `/v1/search/webobject` endpoint retains its existing object model
and search result cardinality without selecting a single arbitrary page URL for
a deduplicated object that may be linked to multiple pages. Its response omits
`page_url` when no page association is part of that query; use the
source-specific `/v1/search/webobjects_by_source` or
`/v1/search/webobjects_by_source_uid` endpoints when page-associated results
are required.

### Screenshot search results

`GET/POST /v1/search/screenshot` returns every selected screenshot row in the
`items` array in deterministic order. Pagination follows the shared contract
(default limit 10, default offset 0) and `limit`/`offset` apply to the returned
rows. The response reports pagination metadata both in `queries` and in the
legacy top-level `limit`, `offset`, `count`, `has_more` and `next_offset`
fields. The previous top-level screenshot fields (`source_uid`,
`screenshot_link`, `created_at`, `updated_at`, `type`, `format`, `width`,
`height` and `byte_size`) remain for compatibility and mirror the first item
on the current page (or zero values for an empty page). Empty results are
detected from `items` and returned as `"items": []`.

### Source UID lookups and singular source status

`GET/POST /v1/search/source_uid_by_name?source_name=<name>&limit=10&offset=0`
and `GET/POST /v1/search/source_uid_by_url?source_url=<url>&limit=10&offset=0`
perform case-insensitive exact source name/URL matching and return a bounded,
`source_id`-ordered page of matching source UIDs. Both endpoints support
structured POST JSON bodies with the same fields, default to limit 10, honour
explicit positive limits without an arbitrary maximum, and report accurate
`has_more`/`next_offset` metadata.

`GET/POST /v1/search/source_status_by_uid?source_uid=<uid>` is a singular lookup
for a unique source UID. It does not support pagination: OpenAPI does not
advertise `limit` or `offset`, and explicitly supplying either parameter over
GET or POST returns HTTP `400` instead of being silently ignored.

### Typed PostgreSQL search functions

Typed PostgreSQL search endpoints use the shared bounded default of 10 at the
public API boundary and honour explicitly requested positive limits without an
arbitrary maximum. The shared database helper's zero-limit semantics remain
unchanged for internal callers. Each endpoint applies source filters before
pagination, preserves relevance `rank` ordering with deterministic
endpoint-specific tie-breakers, uses LIMIT+1 look-ahead for accurate
`has_more`/`next_offset` metadata, and returns empty JSON arrays for empty
pages. Public request schemas document each endpoint's actual selector fields
and supported GET/POST methods.

## Console source administration

Console endpoints are registered only when `api.enable_console` is true. Treat
all console endpoints as privileged operations: authenticate them at the edge,
restrict network access, and avoid exposing them directly to the public
Internet.

| Method | Endpoint | Purpose |
| --- | --- | --- |
| GET/POST | `/v1/source/add` | Add a new source. See [addsource](./api/addsource.md) and [email source payloads](./api/email-sources.md). |
| GET/POST | `/v1/source/remove` | Remove a source and related crawled data. POST is preferred; GET is deprecated and returns `Deprecation` and `Warning` headers. |
| POST | `/v1/source/update` | Update a source. Email payloads are documented in [email source payloads](./api/email-sources.md). |
| GET/POST | `/v1/source/vacuum` | Delete crawled/collected data for a source without removing the source row. POST is preferred; GET is deprecated and returns `Deprecation` and `Warning` headers. |
| GET | `/v1/source/status` | Return a bounded, paginated status collection matching one URL using the existing LIKE lookup. |
| GET | `/v1/source/statuses` | Return a bounded, paginated collection of statuses for all known URLs/sources. |
| GET | `/v1/source/statuses/filter` | Return a bounded, paginated status collection whose URL contains the literal `q` filter. |
| GET | `/v1/console/source/pages` | Bounded source-wide current page results. |

### Source status collections

`GET /v1/source/status?q=<url>&limit=10&offset=0`,
`GET /v1/source/statuses?limit=10&offset=0` and
`GET /v1/source/statuses/filter?q=<url-fragment>&limit=10&offset=0` return
bounded, deterministic status collections ordered by `source_id ASC`. They use
the shared pagination validation contract: default limit 10, default offset 0,
`limit=0` uses the default, explicit positive limits are honoured without an
arbitrary maximum, and negative, malformed, overflowing or non-representable
values return HTTP `400`.

Pagination is parsed and validated separately from the URL or URL filter.
`limit` and `offset` are never appended to the literal SQL LIKE filter, and a
URL supplied through `q` that contains its own query parameters named `limit`
or `offset` is matched literally. Pagination is applied in SQL before email
status enrichment; the look-ahead row is not enriched, and the enrichment query
is restricted to the selected page's source IDs. Responses include the existing
`message` and `items` fields plus effective `limit`, `offset`, `count`,
`has_more` and `next_offset` metadata. `/v1/source/status` retains its actual
multi-row LIKE semantics and therefore supports pagination even though its
historical name describes a single URL lookup. Source status queries preserve
portable SQL placeholder conventions for PostgreSQL, MySQL and SQLite
backends.

When `api.auth.enabled` is true, the status routes require a valid bearer
token. `/v1/source/status` is readable by the verified source owner or an
`admin`/`superadmin`; `/v1/source/statuses` and
`/v1/source/statuses/filter` are administrator-only because they enumerate
multiple sources. Missing authentication returns 401 and unauthorized callers
receive 403. Authentication-disabled deployments retain the trusted-console
behavior and must be restricted to a trusted network. Owner/category console
mutations, VDI configuration inspection endpoints and local authentication
administration also require an administrative role when authentication is
enabled.

### Source page results

`GET /v1/console/source/pages` returns a bounded, deterministic page view for
one source. Query parameters are `source_id` (required positive BIGINT),
`limit` (default 100, maximum 500) and `offset` (non-negative). The response
contains `source_id`, `source_uid`, `view: "source_current"`, `items` and
`pagination` (`limit`, `offset`, `count`, `has_more`).

Each item contains the actual indexed `SearchIndex.page_url`, `index_id`,
source identity, title, detected type/language, timestamps, the page-associated
WebObject `links` and `technologies` arrays (empty when not stored). Links are
discovered values and are not proof that a linked page was crawled; a technology
entry is a stored detection observation, not a guess. WebObject content
deduplication can share one stored object across pages, so these arrays describe
the page-associated object details, not a per-attempt snapshot.

This is a mutable source-wide current view, not an immutable per-attempt
snapshot. A recrawl can change the page set while a caller paginates. The
endpoint uses the Postgres search path; SQLite deployments do not expose the
typed search-function routes.

The route accepts `GET` only; other methods return `405 Method Not Allowed` with
`Allow: GET`. `source_id` is parsed as a positive signed PostgreSQL BIGINT, so
values above `9223372036854775807` are rejected with `400` rather than reaching
the database. `limit` defaults to 100 and is capped at 500; `offset` must be
non-negative.

Links and technologies are bounded per page: at most 500 distinct string links
and 128 distinct technology observations. The response does not claim that a
truncated collection was complete. A stored `links` value that is SQL NULL,
JSON null, a scalar or an object is treated as an empty collection; only string
elements of an array are exposed. Non-array/non-object `detected_tech` shapes
are omitted. These rules protect the endpoint from malformed historical data
without rewriting or migrating stored WebObject details.

When `api.auth.enabled` is true, the caller must own the source with verified
ownership or hold `admin`/`superadmin`. Authorization is checked before the
source is loaded, so an authenticated caller cannot use the endpoint to
distinguish an existing-but-unauthorized source from a missing one.
Authentication-disabled deployments keep the legacy trusted-console behaviour.
Protect the console routes with network policy and authentication.

Source mutations (`add`, `update`, `remove`, `vacuum`) use the authenticated
principal when `api.auth.enabled` is true. The authenticated local
`Users.user_id` owns newly created sources; caller-supplied `usr_id` is ignored.
Updates, removals and vacuum operations require verified source ownership or
the `admin`/`superadmin` role. Historical sources without `SourceOwnership`
provenance are legacy/unverified until an administrator explicitly verifies
them. See [addsource](./api/addsource.md) for the ownership rules.

| Method | Endpoint | Purpose |
| --- | --- | --- |
| POST | `/v1/console/source/ownership/verify` | Explicitly verify or transfer source ownership (administrator). |

The verification body is `{"source_id":42,"user_id":7,"reason":"audit"}`. The
verifier is derived from the authenticated request; model or request-body
claims cannot grant administrative authority.

## Crawl-approval administration

Durable operator approvals are registered only when `api.enable_console` is
true and require enabled API authentication. Schema 1.18 is the runtime
contract; a deployment that has not applied the base migrations through v1.18
receives a fail-closed 503 rather than an unpersisted approval.

| Method | Endpoint | Purpose |
| --- | --- | --- |
| POST | `/v1/console/crawl/approvals/issue` | Issue a bounded approval for an agent, run, source and proposal. |
| POST | `/v1/console/crawl/approvals/revoke` | Revoke an approval by ID. |
| GET | `/v1/console/crawl/approvals/status` | Read an approval visible to the authenticated source owner or an administrator. |
| POST | `/v1/console/crawl/approvals/submit` | Submit an approved durable proposal through the existing scheduler. |

The issue body contains only the proposal identity, source, agent, run and
expiry timestamps. The approver, owner, principal user ID and issuer are derived
from the authenticated request. The model never supplies these fields.

## Information seed administration

The canonical namespace is `/v1/information_seed/*` (underscore).

All information seed responses include seed identity and lifecycle fields such
as `information_seed_id`, `status`, `has_error`, `last_error`,
`last_error_at`, `attempts`, `disabled`, `priority`, `engine`, timestamps,
`config`, and `discovered_source_count` where source relationship counts are
applicable. `priority` is a JSON string because database claims match it to the
engine's configured source-priority string.

When `api.auth.enabled` is true, every information-seed endpoint requires a
valid bearer token. Mutations and seed-scoped reads additionally require the
seed owner or an `admin`/`superadmin`. Ordinary users cannot create a seed owned
by another user, transfer seed ownership, list another tenant's seeds, or use
path/body/query ID variants to bypass the check. Authentication-disabled
installations retain the legacy trusted-console behavior. Provider configuration
inspection under the `/v1/config/information_seed/providers` endpoints is administrator-only
when authentication is enabled.

| Method | Endpoint | Purpose |
| --- | --- | --- |
| POST | `/v1/information_seed/add` | Add an information seed. The request body accepts `information_seed`, `category_id`, `usr_id`/`user_id`, `status`, `priority`, `engine`, `disabled`, and seed-level `config`. When authentication is enabled the trusted owner is the authenticated user; ordinary users cannot submit another owner. Provider credentials belong in global `information_seed.providers`, not in this request. |
| GET | `/v1/information_seed/status` | Return status for one seed. Supply `information_seed_id`, `id`, or `q`. |
| GET | `/v1/information_seed/list` | List seeds with filters (`status`, `priority`, `disabled`, `category`/`category_id`, `user`/`user_id`/`usr_id`) plus `limit` and `offset`. Non-administrators are always constrained to their own seeds. |
| GET | `/v1/information_seed/sources` | List sources linked to one seed. Supply `information_seed_id`; response items include `source_information_seed_index` provenance. |
| GET | `/v1/information_seed/candidates` | List persisted accepted/rejected candidate decisions for one seed. Supply `information_seed_id`, plus optional pagination. |
| POST | `/v1/information_seed/retry` | Reset a seed for retry after correcting credentials/configuration. Body: `{"information_seed_id":123}`. This resets automatic attempt accounting for an `exhausted` seed. |
| POST | `/v1/information_seed/disable` | Set the seed's `disabled` flag by request body without changing its status. Body: `{"information_seed_id":123}`. |
| POST | `/v1/information_seed/{id}/rerun` | Path-ID rerun helper for a seed. |
| POST | `/v1/information_seed/{id}/disable` | Set the path-ID seed's `disabled` flag without changing its status. |
| POST | `/v1/information_seed/{id}/enable` | Clear the path-ID seed's `disabled` flag. An optional `{"queue_pending":true}` body also changes status to `pending`; otherwise status is preserved. |
| GET | `/v1/information_seed/{id}/events` | List information-seed discovery events. |
| GET | `/v1/information_seed/{id}/diagnostics` | Return the latest redacted run diagnostics payload. |
| GET | `/v1/config/information_seed/providers` | List configured provider names (administrator when auth is enabled). |
| GET | `/v1/config/information_seed/providers/{name}` | Return one redacted provider configuration (administrator when auth is enabled). |

Seed-level `config` can include `query_templates`, literal `queries`, selected
provider names, request-bounding candidate filters, source defaults, and
`candidate_plugins`. Put the default crawler instructions for newly created
sources in `config.source_config`; the runner validates and stores that object in
`Sources.config`. Because this default is copied unchanged to every accepted
candidate, use a candidate plugin's `source_overrides.source_config` when fields
such as `crawling_config.site` must be based on the individual candidate URL.
A per-candidate override replaces the complete default source config for that
candidate; it is not a partial merge. The built-in runner executes provider
discovery,
normalization/de-duplication, built-in filters, plugin processing, source
override validation, source persistence/linking, event emission, and lifecycle
finalization in a deterministic order. Custom candidate plugins/agents can only
participate in the documented user/plugin phases; they do not replace built-in
persistence, linking, final status, or redaction behavior. See
[information_seed_lifecycle.md](information_seed_lifecycle.md) and
[plugins.md](plugins.md#information-seed-candidate-plugins).

## Owner and category console endpoints

| Method | Endpoint | Purpose |
| --- | --- | --- |
| POST | `/v1/owner/add` | Add an owner. |
| POST | `/v1/owner/update` | Update an owner. |
| POST | `/v1/owner/remove` | Remove an owner. |
| POST | `/v1/category/add` | Add a category. |
| POST | `/v1/category/update` | Update a category. |
| POST | `/v1/category/remove` | Remove a category. |

## Provider recipes for information seeds

Prefer lower-risk and lower-friction providers first, then add paid or custom
providers only when operator review is complete. Every provider example in this
repository is either backed by deterministic fixtures in
`pkg/infoseed/searchproviders/testdata` or explicitly marked as a template that
requires operator validation before production use.

### Free/public providers first

Use free/public providers before paid integrations and keep their request budgets
small. RSS/Atom and Common Crawl examples are fixture-backed by provider tests;
live hosts and collection IDs are still examples and should be validated by the
operator.

```yaml
information_seed:
  provider_allow_list:
    - rss_public_news
    - common_crawl_latest
    - gdelt_doc
  providers:
    rss_public_news:
      provider: rss_feed
      host: https://www.cisa.gov
      endpoint: /news.xml
      timeout: 10
      rate_limit: 30s
      max_requests: 1
      page_size: 10
      max_pages: 1
    gdelt_doc:
      provider: gdelt_doc
      host: https://api.gdeltproject.org
      endpoint: /api/v2/doc/doc
      parameters:
        mode: artlist
        format: json
        sort: datedesc
      timeout: 20
      rate_limit: 10s
      max_requests: 1
      page_size: 10
      max_pages: 1
    common_crawl_latest:
      provider: common_crawl_index
      host: https://index.commoncrawl.org
      endpoint: /CC-MAIN-2026-43-index
      parameters:
        output: json
        filter: status:200
        collapse: urlkey
      timeout: 15
      rate_limit: 10s
      max_requests: 1
      page_size: 10
      max_pages: 1
```

### Paid/provider API integrations

Official provider APIs are preferred over scraping public result pages when the
provider offers a compliant API. The adapter behavior for Brave, Bing, and
generic `http_json` is fixture-backed, but the following live credentials,
subscriptions, quotas, and contractual terms are templates requiring operator
validation.

```yaml
information_seed:
  provider_allow_list:
    - brave_search_api
    - bing_web_search_api
  providers:
    brave_search_api:
      provider: brave_search
      host: https://api.search.brave.com
      endpoint: /res/v1/web/search
      api_key: ${INFORMATION_SEED_BRAVE_SEARCH_API_KEY}
      timeout: 30
      rate_limit: "1"
      max_requests: 3
      page_size: 10
      max_pages: 1
    bing_web_search_api:
      provider: bing_web_search
      host: https://api.bing.microsoft.com
      endpoint: /v7.0/search
      api_key: ${INFORMATION_SEED_BING_WEB_SEARCH_API_KEY}
      timeout: 30
      rate_limit: "1"
      max_requests: 3
      page_size: 10
      max_pages: 1
```

### CROWler federation provider

A CROWler node can query another CROWler Search API through the generic
`http_json` adapter because `/v1/search/general` returns an `items` array with
`link`, `title`, and `summary` fields. The parser shape is fixture-backed; the
remote deployment, trust relationship, authentication header, and data-sharing
policy are templates requiring operator validation.

```yaml
information_seed:
  provider_allow_list:
    - crowler_federation_peer
  providers:
    crowler_federation_peer:
      provider: http_json
      host: https://peer-crowler.example.invalid
      endpoint: /v1/search/general
      token: ${INFORMATION_SEED_CROWLER_FEDERATION_TOKEN}
      headers:
        User-Agent: CROWler federation information-seed example (+https://example.invalid/contact)
      parameters:
        federation_scope: public-index
      timeout: 15
      rate_limit: "0.2" # one request every five seconds
      max_requests: 2
      page_size: 10
      max_pages: 1
```

### `browser_search` HTTP and WebDriver transports

`browser_search` is an explicit opt-in HTML adapter for controlled fixtures or
policy-approved pages. Its default `transport: http` performs bounded HTTP GETs,
adds the query as `q` when the endpoint does not already contain `q` or `query`,
parses result/title/snippet selectors from `parameters`, follows the configured
next-page selector, and fails closed when the consent-page selector is present.
It does not execute JavaScript or click consent, query, or pagination controls.

`transport: webdriver` instead leases one application-owned VDI session for the
provider/query operation. It resolves read-only action-rule references for the
`initial`, `consent`, `query`, and `pagination` phases, and scraping-rule
references for candidate extraction. Navigation and every action phase, scrape,
and HBS-to-Selenium retry consume the shared `browser.max_requests` operation
budget. The session is closed and its VDI lease is released on success, error,
timeout, or cancellation.

VDI capacity is shared with subsequent crawling: `max_concurrent_seeds` is not a
VDI reservation, and each active WebDriver discovery can wait for one matching
entry from `browser.vdi_allow_list`. Operators should size the pool for discovery
plus normal crawler demand, or isolate fixture/discovery VDIs by name. An empty
pool leaves WebDriver dependencies unavailable; an exhausted pool can consume
the provider timeout while waiting for a lease. HTTP transport does not require
VDI capacity.

When `browser.hbs_enabled` is true, action phases first request HBS (the Rbee
path used by the browser action runtime). If Rbee/HBS is unavailable or an HBS
phase fails, `browser.selenium_fallback: true` permits one retry of the same
phase with Selenium; that retry consumes another operation-budget unit. With
fallback disabled, the HBS failure ends the provider call. The built-in
Information Seed action adapter does not configure a provider-specific Rbee URL,
so keep HBS disabled unless an HBS-capable action dependency is injected; when
using the built-in adapter, enable Selenium fallback if HBS is selected.

The disabled, credential-free companion examples show consent handling, literal
fixture-query submission, result extraction, and pagination without naming a
live public search engine:

- [`examples/information-seed-browser-search-fixture.yaml`](../examples/information-seed-browser-search-fixture.yaml)
- [`examples/information-seed-browser-search-fixture-ruleset.yaml`](../examples/information-seed-browser-search-fixture-ruleset.yaml)

The HTTP adapter caps each request at 10 seconds and caps a provider call at 3
requests, 2 pages, and 20 results per page. WebDriver is additionally bounded by
the provider timeout, `navigation_timeout`, `page_readiness_timeout`, the global
processing timeout, 2 pages, 64 browser operations at runtime, and 40 returned
candidates; config
normalization may impose lower global/provider caps. Diagnostics expose only
bounded counts and durations for lease wait, navigation, actions, scraping,
pages, raw records, accepted candidates, URL rejections, HBS fallbacks, cleanup
failures, and budget exhaustion. They never include URLs, headers, page HTML,
screenshots, credentials, or error text. `screenshot_on_error` is a validated,
redacted configuration flag, but the Information Seed diagnostic payload remains
count-and-duration only.

Browser results are *discovery candidates*, not crawled content. The built-in
runner normalizes, filters, de-duplicates, scores, persists, and links accepted
candidate URLs as Sources. The crawler later schedules those Sources under their
own source configuration, robots policy, crawl budget, and VDI capacity; a
successful search-page interaction does not authorize or immediately crawl a
candidate destination.

`browser_search` is not a mechanism for bypassing consent flows, robots
directives, anti-abuse controls, access restrictions, or provider terms. Before
enabling any target, the operator is responsible for confirming that provider
terms permit the use, honoring robots directives for both discovery and later
crawling, setting sustainable rate/request/page limits, minimizing and protecting
personal data, restricting API/console and diagnostic access, and complying with
applicable contracts and law. Prefer official APIs. Automated tests must remain
credential-free and use controlled fixtures rather than live public search
engines.

## Numerical precision

Unstructured JSON persisted and returned by the API (WebObject `details`,
XHR/scraped data, collected-data details, attribute indexing and time-series
selectors) follows the shared numerical compatibility policy. Ordinary
representable numbers remain JSON numbers. Integral values must pass both exact
binary64 equality and decimal serialization equivalence, so exact integers
whose shortest decimal spelling differs are preserved as strings; there is no
fixed `MAX_SAFE_INTEGER` cutoff. High-precision fractions, overflow/underflow
tokens and tokens that PostgreSQL JSONB numeric storage cannot represent
safely (for example `0e9999999999`, `0e-20000`, fractional scales above 16,383
digits or canceling long representations) are preserved as their exact original
strings. See [JSON numerical precision policy](../json_numerical_precision.md).

API plugin request data is normalized with the same policy before it reaches
the JavaScript runtime: unsafe identifiers arrive in `params.jsonData` as
strings, ordinary safe numbers as JavaScript numbers, and existing strings are
never reparsed. Events keep their typed envelope while arbitrary event
`details` are normalized across create, schedule, update and status/list
readback; ordinary details remain numeric for existing consumers and unsafe
details become exact strings. Existing response structures, pagination fields
and typed application metrics/configuration are unchanged.

## HTTP security boundaries

- Sensitive paths containing dotfiles, secret-bearing filenames or traversal
  segments return a generic HTTP 404 at the dispatch boundary, before
  authentication, rate limiting, CORS, plugins, docs/console handlers or
  `api.return_404` handling. This includes unregistered dotfile environment
  paths such as /.env and the /v1/.env, /v1/api/.env and /v1/event/.env
  variants, plus repeatedly encoded or normalized secret/traversal variants.
  As a deliberate extension point, an explicitly
  configured, enabled and allowlisted API plugin (including when authorized by
  the literal `"*"` wildcard) may register an exact sensitive-looking endpoint
  for a synthetic response; that endpoint still runs the normal
  authentication/authorization, CIDR, rate-limit, method and recovery
  middleware. Unknown paths still return 404. Health and readiness endpoints
  retain their `/v1/health/` and `/v1/ready/` trailing-slash aliases but return
  404 for arbitrary descendants.
- Unsupported methods return HTTP 405 with an `Allow` header. Request bodies
  are bounded (`api.max_request_body_size`; structured JSON and upload bodies
  use bounded defaults), and internal 5xx error details are redacted from
  responses.
- API and Events authentication accepts HS256 bearer tokens whose `iss`,
  `aud`, `sub`, `jti`, `exp` and `iat` claims are validated. Revocation checks
  are fail-closed against `AuthRevokedTokens`, and active users/grants are
  reloaded from the database. Deliberately disabled authentication deployments
  must be restricted to a trusted network.
- Events operations require the `events:*` operator scope (manual agent runs
  also accept `events:agent:run`). Reserved control-plane event types/actions
  are restricted to authenticated administrators and rejected when
  authentication is disabled. Updates are authorized against both the existing
  and submitted event type/action; deletion and bulk `remove_before` protect
  existing reserved events transactionally. Reserved-type matching uses the
  same lower/trim literal prefix semantics in SQL and Go, so underscores are
  not treated as SQL `LIKE` wildcards and lookalikes such as
  `crowlerXheartbeat` remain ordinary events. Event remove and remove-before
  mutations prefer POST while GET remains supported with `Deprecation` and
  `Warning` headers. Oversized event bodies, including oversized trailing
  content after a valid JSON document, return HTTP 413. Event list queries are
  paginated with a default limit of 100 and maximum of 1000. See the Events API
  and agent reference guides for endpoint details.
- Events ruleset, plugin and agent uploads are bounded to 1 MiB file payloads,
  accept only bare filenames with allow-listed extensions (`.yaml`/`.yml`/`.json`
  for rulesets and agents, `.js` for plugins), reject traversal, hidden names,
  symlinks and destination collisions, validate rulesets/plugins/agent
  manifests before installation, and install atomically with a no-replace
  hard-link operation and rollback on registration or event failure. The
  installation fails safely when the filesystem cannot provide atomic
  no-replace semantics and is safe across independent Events processes sharing
  storage. Upload announcements never contain the full file content.
- CORS preflight is handled before method/authentication/rate limiting.
  WebSocket upgrades require an explicitly allowed origin when one is present
  and fail closed when allowed origins are not configured. Events per-client
  rate-limit state is bounded and idle entries are pruned.

## Security, rate-limit, robots, and terms considerations

- Store provider secrets in environment variables or a secret manager; never put
  API keys in seed request bodies or committed examples.
- Console endpoints can create, update, delete, or disable sources and seeds.
  Put them behind authentication, network policy, and audit logging.
- Configure `rate_limit`, `max_requests`, `max_pages`, `page_size`, `timeout`,
  global `max_concurrent_seeds`, and `max_queries_per_seed` before enabling a
  provider. Treat provider `429`, `Retry-After`, and quota errors as signals to
  slow down.
- Review robots.txt, published API policies, acceptable-use policies, and terms
  of service before crawling or scraping. Do not bypass login walls, consent
  prompts, CAPTCHAs, or anti-automation controls.
- Use a clear User-Agent and contact URL where the provider permits automated
  access. Avoid sending credentials to HTML result pages; `browser_search`
  strips credential fields by design.
- Redaction is defense-in-depth, not a substitute for secret hygiene. Events and
  diagnostics redact configured keys, tokens, sensitive headers, and common
  sensitive parameter names before persistence.

## Aggregate-first time-series API

The versioned time-series API reads materialized aggregate buckets by default. It never silently falls back to raw observations.

* `GET /v1/timeseries/metrics` lists public metric definitions.
* `GET /v1/timeseries/capabilities` describes selector-free query capabilities and effective public limits for clients and the Web UI.
* `GET /v1/timeseries` returns aggregate chart buckets.
* `GET /v1/timeseries/observations` returns explicitly requested, bounded raw observations.
* `GET /v1/timeseries/drilldown` resolves an aggregate hash (preferred) or a complete aggregate scope to matching observations.
* `GET /v1/timeseries/dimensions` compares aggregate buckets grouped by one configured dimension.

See [Time-series observations and aggregates](timeseries.md#aggregate-first-http-api) for exact date formats, filters, response fields, pagination, privacy limits, aggregate-first queries, and drill-down examples.

## Specialized CROWler APIs

See the following specialized APIs for more advanced interactions:

* [WebSocket API](websockets.md) for real-time updates.
* [Time-series API](timeseries.md) for aggregate-first time-series data.
* [Add sources API](addsource.md) for managing sources and seeds.
* [Email-sources API](email-sources.md) for managing email sources.


Crawl approval submission is an authenticated operator action. It verifies the
recorded proposal, the exact durable approval, the caller's current source
authority and the scheduler's transactional approval/ownership checks. A
successful `accepted` result means scheduling was committed; it is not proof
that the crawl completed. A result with state `uncertain` and reason
`crawl_commit_uncertain` means the commit outcome could not be determined:
retry the same request, and the durable operation will be reconciled rather
than duplicated. A `409 Conflict` for `crawl_operation_conflict`,
`crawl_operation_metadata_invalid` or `crawl_operation_state_invalid` means the
durable `Status` record does not match the proposal or cannot be read safely;
it is never reported as successful reuse. A `503 Service Unavailable` for
`crawl_operation_store_unavailable` means absence was not proven and the
request may be retried after the store recovers.
