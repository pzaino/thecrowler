# TheCROWler Sources

TheCROWler use the concept of "sources" to define a website "entry-point" from
where to start the crawling, scrapping and interaction process.

A source is a combination of:

- a URL
- a crawling scope
- a flagset
- a configuration file (which is expressed in YAML format and has a well defined
  schema).

The configuration file is used to define the rulesets to be used for the source
and the interactions to be performed.

The flagset is used to define the flags to be used for the source.

The URL is the entry-point of the source.

A source can also be "enabled" or "disabled". If a source is "enabled", then it
will be used by TheCROWler. If a source is "disabled", then it will be ignored.

The crawling scope is used to define the scope of the crawling. The crawling
scope has 4 possible values:

- `page`: The crawling will be limited to the current page only (aka just the
  source entry-point).
- `FQDN`: The crawling will be limited to the current FQDN only (aka all the
  pages of the current FQDN, which includes the hostname, for example
  "www.example.com").
- `domain`: The crawling will be limited to the current domain only (aka all the
  pages of the current domain, which includes ALL found hostnames within the
  domain, for example "example.com").
- `l1 domain`: The crawling will be limited to the current l1 domain only (aka
  all the pages of the current l1 domain, which includes ALL found hostnames and
  ALL found subdomains within the l1 domain, for example ".com").
- `global`: The crawling will be global (aka all the pages of the current source
  and everything else on the entire internet that is linked from the source and
  then recursively crawled as well).

## Per-source crawling options

Some crawl behaviour can be overridden for a single source without touching the
global `config.yaml`. These options live directly under `crawling_config` in the
source configuration document and are validated by
`schemas/crowler-source-config-schema.json`. Existing crawler-policy overrides
that are not part of `crawling_config` live under `custom.crawler`; see
[Per-source browser setup and User-Agent policy](#per-source-browser-setup-and-user-agent-policy).

```yaml
crawling_config:
  site: "https://example.com/"
  source_type: website
  incognito: false        # optional; overrides private browsing for this source
  follow_redirects: true  # optional; overrides http_headers.follow_redirects
  enforce_final_url_scope: false  # optional opt-in; re-check the final URL against source scope
  accept_insecure_certs: false    # optional; accept untrusted TLS certs in this source's browser session only
```

### `incognito`

| Source value | Behaviour |
| --- | --- |
| omitted | Preserve the historical default: Chrome and Chromium launch in private mode |
| `true` | Launch a private/incognito browser session |
| `false` | Launch a normal browser session |

This option is honoured by Chrome and Chromium. Firefox has no equivalent launch
flag, so the setting is ignored there and no Chrome-specific argument is ever
passed to a Firefox session.

The value is a strict JSON boolean. `"false"` (a string), `0`, `{}`, `[]` and an
explicit JSON `null` are all rejected when the source is created or updated; a
rejected document never falls back to a different browsing mode. Only omitting
the key means "inherit the default". This matches the JSON schema, which declares
the property as `type: boolean`.

There is deliberately no global `crawler.incognito` key: private browsing can
only be changed per source, so one source can never alter the process-wide
default for others.

Sessions stay isolated in both modes. The VDI gives every browser session its own
profile, and source-specific cookies, local storage, cache and credentials are
never shared between sources, whether or not `incognito` is enabled.

### `follow_redirects`

| Global `http_headers.follow_redirects` | Source value | Effective |
| --- | --- | --- |
| `false` | omitted | `false` |
| `false` | `true` | `true` |
| `true` | `false` | `false` |
| `true` | omitted | `true` |

The source value is a strict JSON boolean and participates in the same
reject-malformed-document rules as `incognito`: omit the key to inherit, use
`true` or `false` to override, and expect an explicit `null` to be rejected. The
global configuration is never rewritten by a source override.

What the option actually controls:

- **HTTP metadata collection** (`httpinfo`) uses the effective value directly.
- **Browser navigation** always lets the browser perform the HTTP redirect,
  because Selenium cannot stop at a `3xx` and a cross-origin redirect has already
  happened by the time the page is inspectable. When the effective value is
  `false`, a navigation that lands on a different resource is **refused**: it is
  retried up to `retries_on_redirect` times and then fails the page instead of
  being indexed as the requested URL. When the effective value is `true`, the
  redirect is accepted and the final URL is used for indexing and metadata,
  unless `enforce_final_url_scope` refuses that final document.

  "Different resource" is deliberately strict. Only standards-equivalent
  spellings of the same destination are treated as the same resource: case in the
  scheme and host, the scheme's default port, and an empty path versus `/` at the
  origin root. Everything else is a redirect, including `/hotel` versus
  `/hotel/`, repeated slashes, `%2F` versus `/`, path case, a different query or
  query order, and any non-default port. A destination that is not an absolute
  `http(s)` URL (for example `file:`, `about:` or a browser error page) always
  fails closed.

Redirect acceptance is not a way to bypass policy. Enable
`crawling_config.enforce_final_url_scope` to apply the source's restrictions,
`url_patterns` and `unwanted_urls` to the final URL before collection and
indexing. Without that opt-in, the historical behaviour is preserved: the
browser may accept a redirect that leaves the source scope, and the final URL is
used for indexing. Redirect chains in the Go HTTP client are bounded and loops
produce an error. MCP Streamable HTTP keeps its own stricter rule and never
follows redirects; this source option does not affect it.

### `retries_on_redirect`

`crawling_config.retries_on_redirect` is a non-negative integer controlling how
many times one page-load attempt may be restarted after it is refused or does
not satisfy the configured acceptance checks. It is the retry budget of the
browser page-load loop, not an HTTP client redirect limit.

When the key is omitted, the engine keeps the historical retry budget of `5`
for that loop. An explicit value of `0` performs a single navigation attempt
with no retries. A positive value `N` allows at most `N` additional attempts.

The budget is consumed by:

- a refused browser-managed redirect when the effective `follow_redirects`
  policy is `false`;
- a landed URL matching `unwanted_urls`;
- browser-setup retries, general `load_validation` retry requests and
  validation failures that fall back to the general retry path.

On redirect refusal or an `unwanted_urls` match, the crawler navigates to the
originally requested URL again. Redirect refusal, unwanted-URL refusal and
exhausted validation retries are reported as distinct typed page failures
(`forbidden_redirect`, `unwanted_url_redirect`,
`load_validation_retry_exhausted`, or the validation action's own kind) rather
than as a WebDriver navigation failure. `enforce_final_url_scope`,
`check_for_robots` and `follow_redirects` acceptance all still apply on every
attempt. The HTTP metadata client and robots-policy retrieval do not use this
browser-loop budget.

### `enforce_final_url_scope`

`crawling_config.enforce_final_url_scope` is an opt-in, source-only strict
boolean. It defaults to `false` so existing deployments keep their historical
redirect acceptance behaviour. When set to `true`, the URL the browser actually
reached after navigation, a redirect, an alternative link, or a
click/right-click must still satisfy the source's `restricted` level, its
`url_patterns` and its `unwanted_urls` before the page is
collected or indexed. A standards-equivalent spelling of the requested resource
(scheme/host case, default port, origin-root path, fragment) is still accepted.

- Level `0` accepts only the source resource; a redirect to a child path or
  another host is refused.
- Levels `1`–`3` apply the existing numeric scope to the final URL.
- Level `4` relies on `url_patterns` and `unwanted_urls`; use an anchored
  positive pattern for a strict host policy.
- The check is acceptance, not request interception: the browser may already
  have requested the final URL before the crawler can inspect it.
  `follow_redirects: false` remains the stricter policy that refuses every
  non-equivalent redirect after the request.

An explicit `null`, string, number, array or object is rejected; omit the key to
keep the historical behaviour. This option is only meaningful for
browser-backed sources. It does not replace robots.txt policy, which is a
separate final admission check.

### `accept_insecure_certs`

`crawling_config.accept_insecure_certs` is an optional, source-specific strict
boolean that controls whether the browser session for this source may accept
untrusted TLS certificates. It is **disabled by default**; omitting the key and
setting it to `false` both preserve normal browser certificate enforcement.

```yaml
crawling_config:
  site: "https://self-signed.example.test/"
  source_type: website
  accept_insecure_certs: true
```

| Source value | Behaviour |
| --- | --- |
| omitted | Secure default: browser certificate validation is enforced |
| `false` | Explicitly enforce browser certificate validation |
| `true` | Request the standard W3C WebDriver `acceptInsecureCerts` capability for this source's browser session |

The value is a strict JSON boolean: `"true"` (a string), `1`, `{}`, `[]` and an
explicit JSON `null` are rejected on source creation, update, CLI ingestion and
stored-document decoding. Only an actual boolean is accepted. There is no global
`crawler.accept_insecure_certs` option, so one source cannot change the process
default for another source.

Supported browser families are Chrome, Chromium and Firefox through the
standard WebDriver capability. If a source requests `accept_insecure_certs: true`
for an unsupported browser family, or the browser/driver rejects the capability,
CROWler reports a clear configuration/session diagnostic instead of pretending
the policy was applied. CROWler does not simulate certificate-warning clicks,
does not rely on browser-specific secret keyboard sequences, does not modify
system-wide trust stores, does not disable TLS verification globally and does
not add unconditional certificate-ignore command-line options.

#### Browser-session scope and isolation

`acceptInsecureCerts` is a browser-session capability, not a per-hostname
exception. When enabled for a source, it can apply to **any destination visited
within that source's browser session**, including destinations reached through
redirects, discovered links, Action Rules or plugins. Use it only for a source
where accepting untrusted certificates is an intentional trust decision.

The policy is resolved before the source's WebDriver session is created. A
browser session created for a permissive source is never silently reused for a
source requiring certificate enforcement: reconnects and resets recreate the
session with the source's resolved policy, and a tracked session with a
conflicting policy is terminated before replacement. Consecutive and concurrent
sources on the same VDI remain isolated. Browser sessions are still terminated
through the existing verified VDI lease lifecycle.

#### Expected behaviour

| Situation | Omitted or explicit `false` | Explicit `true` |
| --- | --- | --- |
| Valid trusted certificate | Normal collection | Normal collection |
| Self-signed untrusted certificate | Browser error document rejected; navigation failure recorded | Collect the target document if the browser retrieves it |
| Expired certificate | Reject navigation if the browser blocks it | Collect if the browser permits the exception |
| Certificate hostname mismatch | Reject navigation if the browser blocks it | Collect if the browser permits the exception |
| DNS failure | Record navigation failure | Record navigation failure |
| Connection refused | Record navigation failure | Record navigation failure |
| Unrecoverable TLS protocol failure | Record navigation failure | Record navigation failure |
| Browser-generated error document | Never indexed | Never indexed |
| Genuine HTTP 404 or 503 | Existing collection policy | Existing collection policy |

Accepting an untrusted certificate does not erase certificate evidence. When a
document is successfully retrieved under this policy, `document_outcome`
remains a successful outcome (`transport_failure` stays empty), while observed
browser evidence such as `security_state: "insecure"` is preserved. Existing
HTTP metadata TLS discovery and certificate validation remain enabled and record
their findings separately. `transport_failure: "tls"` is reported only when the
navigation actually failed with a TLS error, and `transport_error` distinguishes
a certificate trust failure (for example `net::ERR_CERT_AUTHORITY_INVALID`) from
an unrecoverable TLS protocol failure. No extra network probes are performed to
manufacture certificate evidence.

The `acceptUntrustedCertificate.js` and `rejectUntrustedCertificate.js` plugin
behaviours proposed in the original report are represented by this core
source-specific policy; neither plugin is required. Existing plugin hooks remain
compatible and are not replaced by a second JavaScript navigation-validation
system.

Complete schema-valid source configuration examples are provided in
[`examples/source-accept-insecure-certs.json`](../examples/source-accept-insecure-certs.json)
and
[`examples/source-reject-insecure-certs.json`](../examples/source-reject-insecure-certs.json):

```json
{
  "version": "1.0.0",
  "format_version": "1.0.0",
  "author": "TheCROWler",
  "description": "Complete example source configuration that explicitly opts into the browser session acceptInsecureCerts capability. The exception is session-wide for this source only and never changes certificate enforcement for other sources.",
  "source_name": "Example source accepting untrusted TLS certificates",
  "crawling_config": {
    "site": "https://self-signed.example.test/",
    "source_type": "website",
    "accept_insecure_certs": true
  },
  "rule_parameters": {
    "crawling": {
      "browsing_mode": "recursive",
      "max_depth": 1,
      "max_links": 10
    }
  },
  "custom": {
    "created_by": "operator-example"
  }
}
```

```json
{
  "version": "1.0.0",
  "format_version": "1.0.0",
  "author": "TheCROWler",
  "description": "Complete example source configuration that explicitly enforces TLS certificate validation. Omitting accept_insecure_certs has the same secure effect; the explicit false documents the intent.",
  "source_name": "Example source enforcing TLS certificate validation",
  "crawling_config": {
    "site": "https://www.example.test/",
    "source_type": "website",
    "accept_insecure_certs": false
  },
  "rule_parameters": {
    "crawling": {
      "browsing_mode": "recursive",
      "max_depth": 1,
      "max_links": 10
    }
  },
  "custom": {
    "created_by": "operator-example"
  }
}
```

### Load validation and document outcomes

`crawling_config.load_validation` is source-scoped and is now preserved through
API create/update, CLI ingestion, stored source documents and readback. It
defines groups of DOM checks that decide whether a loaded document is the
expected page:

```yaml
crawling_config:
  site: "https://example.test/"
  source_type: website
  load_validation:
    groups:
      - url_pattern: ".*/account/.*"
        scope: all_crawled
        validations:
          - dom_checks:
              - selector: "#account"
                conditions:
                  - type: exists
                    min_count: 1
                  - type: text
                    pattern: "Welcome|Sign in"
            all_checks_must_pass: true
        any_validation_satisfies: true
        on_fail: skip
        max_retries: 2
```

A DOM check is evaluated as `true, nil` when it executed and matched,
`false, nil` when it executed and did not match, and `false, error` only when
it could not be evaluated. A missing required element, a non-matching text or
attribute expression, or a count outside its range is therefore an ordinary
validation failure, not a “broken validation” pass. A lookup error may still
use the historical fail-open policy, but the reason is recorded; a lost crawl
fence or an unavailable WebDriver session is fatal to the affected page/crawl
and is never treated as valid.

`on_fail` supports `skip`, `mark_invalid`, `log_only` and `retry` with the
existing retry budgets. Human and right-click modes apply the same validation
to clicked documents. They do not replay a click to satisfy a validation retry:
a retry request from a click path is reported as a page failure. A source that
was created before this release may have had `load_validation` silently
discarded by the API; the operator must restore the original definition from
the source document that was intended to be deployed.

For every navigation, CROWler records a bounded `document_outcome` next to the
page's `WebObjects` details. It contains the requested and effective URLs, the
actual document URL when it can be inspected, the observed main-document HTTP
status when telemetry proves one, redirect count, safe status/content-type/server
metadata, transport-failure category and bounded browser error text, observed
browser security state, error-document flag, evidence source and validation
result. A missing status is represented as unknown, not as HTTP 200. An HTTP
error document may still be collected when the source's existing policies permit
it; it is explicitly marked as an error and is never described as a successful
HTTP retrieval. A failed validation prevents the rejected document from being
indexed as valid data, and does not delete or replace previously valid content
merely because the validation failed.

### Browser-generated error documents, transport failures and diagnostics

A successful WebDriver `Get()` is not proof that the requested target document
was retrieved. CROWler executes a short script reading `document.URL` and
compares it with the WebDriver-reported URL and network telemetry. Browser
internal error documents are recognised by their document URL:
`chrome-error://...` for Chromium/Chrome, `edge-error://...` for Edge, and
`about:neterror` / `about:certerror` for Firefox. Detection does not depend on
page titles, English error messages, HTML size, CSS selectors, missing HTTP
responses or the words "Privacy error"; a legitimate website with those
characteristics remains collectable.

The same core acceptance check is applied to initial source navigation,
recursive and fuzzing navigation, alternative links, browser-managed redirects,
human click and right-click navigation, Action Rules and browser-executed plugin
navigation. The effective document is revalidated after Action Rules. A
browser-generated error document is never indexed as target website content: no
browser HTML, title, description, text, screenshot, links, scraped data,
detected technologies, content fingerprints, keywords or other derived web
object data is attributed to the target. A failed initial source document
reports a navigation failure; a failed child page is recorded and does not stop
unrelated eligible pages. Previously indexed valid content is preserved.

These checks are part of the core crawler and do not depend on optional
JavaScript plugins or user-defined rulesets. They remain active even when
`collect_html`, `collect_events`, screenshots, XHR collection, scraping or
technology detection are disabled. Missing, unreachable, unreadable or malformed
`robots.txt` policies remain best-effort and fail-open: an unsuccessful policy
navigation is not treated as a successful robots document and does not become a
fatal source navigation error.

#### Transport failure classification and missing telemetry

Main-document `Network.loadingFailed` events are correlated through their CDP
`requestId` to the preceding `Network.requestWillBeSent` event, which supplies
the frame ID, loader ID, resource type, requested URLs and redirect
information. `loadingFailed` is not assumed to carry frame or loader IDs, and
`requestId` is not assumed to equal `loaderId`. Subresource and iframe failures
are ignored for main-document classification. A failed navigation that commits
an error document with a new loader ID is correlated only when the live
document URL confirms a browser error document or when a committed
browser-error frame navigation proves the request belongs to the same target
navigation; stale events from previous pages, warm-up navigation or other
attempts are not attributed to the current document. The CDP Page domain is
enabled for CDP-capable browsers during VDI connection, independently of
optional XHR or page-event collection flags, so committed error-document
evidence is available under the default configuration.

| Browser/network evidence | `transport_failure` |
| --- | --- |
| `net::ERR_CERT_AUTHORITY_INVALID`, `net::ERR_CERT_DATE_INVALID`, `net::ERR_CERT_COMMON_NAME_INVALID`, `net::ERR_TLS_CERT_ALTNAME_INVALID` and other certificate trust failures | `tls` |
| Relevant SSL/TLS protocol failures | `tls` |
| `net::ERR_NAME_NOT_RESOLVED` | `dns` |
| `net::ERR_CONNECTION_REFUSED`, `net::ERR_CONNECTION_RESET`, `net::ERR_CONNECTION_FAILED`, `net::ERR_PROXY_CONNECTION_FAILED`, `net::ERR_TUNNEL_CONNECTION_FAILED`, connection timeouts | `connection` |
| Client-blocked requests | `blocked` |
| Aborted or cancelled requests | `canceled` |
| Other confirmed network failures | `network` |

Genuine HTTP responses remain actual responses: 401, 403, 404, 429, 500 and 503
are preserved with their known HTTP status and remain subject to existing
collection and load-validation policies. They are not confused with browser
error documents or transport failures.

Missing performance logs or missing document response events are represented as
unknown (`http_status_known: false`, `evidence: "none"` or
`"performance_log_no_document_response"`); they are never assumed to be HTTP 200,
a successful navigation, a TLS failure or another specific transport failure. A
confirmed browser error document whose underlying cause is unknown is rejected
without inventing a transport category.

Navigation acceptance is fail-closed when document identity is unavailable. If
the `document.URL` probe fails or returns no usable URL and no main-document
HTTP response is confirmed by telemetry, the navigation is rejected with a
`document_identity` failure instead of being accepted as successful. This
ensures that a refused or timed-out probe cannot bypass browser error-document
detection. The same validation applies to the browser navigation performed to
retrieve non-HTML web objects, so a failed download navigation cannot leave an
error document indexed as a successful object. Best-effort `robots.txt`
retrieval failures remain non-fatal and do not emit page `navigation_failed`
events.

#### Inspecting failed navigations

`DocumentOutcome` is preserved on successfully collected web objects and is
also carried by `PageFailureError` for failed navigations. A failed navigation
does not require a web object to exist: CROWler emits a source-associated event
of type `navigation_failed` with bounded failure details and the bounded
`document_outcome`. Event details contain no page HTML, page text, credentials,
cookies or raw headers. Initial source failures also continue to populate the
source status `last_error`.

Consumers such as OWASP Amass can query the Events API (`/v1/event/list` or
`/v1/event/status` with the returned event ID) or the `Events` table filtered by
`source_id` and `event_type = 'navigation_failed'`. Failed-navigation events are
retained for 24 hours; source status `last_error` remains available through the
source-status API for an initial source navigation failure.

Actual `document_outcome` example for a successful document retrieved with
`accept_insecure_certs: true`:

```json
{
  "requested_url": "https://self-signed.example.test/",
  "effective_url": "https://self-signed.example.test/",
  "observed_url": "https://self-signed.example.test/",
  "document_url": "https://self-signed.example.test/",
  "http_status": 200,
  "http_status_known": true,
  "status_text": "OK",
  "content_type": "text/html",
  "server_header": "fixture-edge",
  "security_state": "insecure",
  "evidence": "performance_log"
}
```

Actual certificate-related navigation failure `document_outcome`:

```json
{
  "requested_url": "https://self-signed.example.test/",
  "effective_url": "https://self-signed.example.test/",
  "document_url": "chrome-error://chromewebdata/",
  "http_status_known": false,
  "transport_failure": "tls",
  "transport_error": "net::ERR_CERT_AUTHORITY_INVALID",
  "error_document": true,
  "evidence": "performance_log"
}
```

Actual `navigation_failed` event details for that failure:

```json
{
  "document_outcome": {
    "document_url": "chrome-error://chromewebdata/",
    "effective_url": "https://self-signed.example.test/",
    "error_document": true,
    "evidence": "performance_log",
    "http_status_known": false,
    "requested_url": "https://self-signed.example.test/",
    "transport_error": "net::ERR_CERT_AUTHORITY_INVALID",
    "transport_failure": "tls"
  },
  "error_document": true,
  "final_url": "https://self-signed.example.test/",
  "kind": "navigation_failure",
  "phase": "transport_failure",
  "requested_url": "https://self-signed.example.test/",
  "transport_failure": "tls"
}
```

### `max_links`

`crawler.max_links` (or the per-source override `custom.crawler.max_links`)
limits the number of successfully collected pages for one source crawl attempt.
A positive limit counts the initial collected page. Policy-rejected candidates
(source restriction boundaries, external URLs, unwanted URLs, positive/negative
`url_patterns`, robots policy, final-URL scope and click no-document outcomes),
previously visited destinations and duplicate candidates do not consume the
successful-page budget. `max_links` is not an HTTP request limit and is not a
per-page link-extraction limit; `0` means unlimited. Removing the old
pre-admission frontier slice means the `TotalLinks` counter reflects the
untruncated discovered frontier queued to the next depth and can therefore be
higher than in earlier releases for capped crawls; it is not a count of
successfully collected pages.

Discovered candidates are kept independently from the page budget. A worker
performs local and database duplicate admission checks first, then atomically
reserves one attempt-local page slot (`successful_pages + reserved_slots <
max_links`) before page-producing work. A successful collection commits the
reservation into `TotalPages`; navigation/indexing/policy failures and
no-document outcomes release it so same-depth candidates can use the capacity.
Candidates temporarily blocked by in-flight reservations wait
cancellation-aware; candidates blocked by a genuinely exhausted limit are
retained in the same-depth frontier for accurate completion reporting. Click
modes preserve alternative raw link occurrences when a first occurrence is
refused or produces no document and its claim is rolled back.

Completion diagnostics are emitted as one structured operator-visible log line
per capped crawl attempt (`crawl completion diagnostics: {...}`). Example:

```json
{
  "event": "crawl_completion",
  "source_id": 42,
  "attempt_id": "attempt-42",
  "max_links": 40,
  "successful_pages": 40,
  "max_links_reached": true,
  "truncated_by_max_links": true,
  "eligible_unattempted_destinations": 12,
  "crawl_depth": 2,
  "stop_reason": "max_links_truncated",
  "eligibility_basis": "local_admission_only",
  "prevent_duplicate_urls": false,
  "database_duplicate_eligibility_checked": false
}
```

`eligible_unattempted_destinations` counts distinct normalized destinations in
the unattempted frontier that pass local admission checks and are not already
visited/pending. It is a local-admission count, not a guarantee that every
destination would yield a page; when `prevent_duplicate_urls` is enabled the
report explicitly leaves `database_duplicate_eligibility_checked` false because
no reporting-only database queries are issued. `stop_reason` distinguishes
`frontier_exhausted`, `max_links_reached` (limit reached with no additional
eligible candidates), `max_links_truncated` (eligible candidates were omitted by
the limit), `max_depth_reached`, `policy_exhausted`, `cancelled` and
`terminal_failure`. Links discovered on pages remain in `PageInfo.Links` and
persisted `WebObjects.details.links` regardless of whether they are filtered,
outside the crawl depth or beyond the page limit.

### Relative URLs, redirects and effective document identity

`LinkItem.Link` remains the raw `href` extracted from the document, and the
stored link list continues to contain that raw value. CROWler resolves each
href against the document that actually contained it (including an HTML
`<base href>`) and uses the resulting absolute destination for source-scope
checks, `url_patterns`, `unwanted_urls`, robots decisions, visited/deduplication
keys and navigation. Root-relative, document-relative, parent-relative,
query-only and scheme-relative references are supported. Absolute hrefs are
kept in their original spelling apart from surrounding whitespace.

Human and right-click modes now use the same effective `follow_redirects`
policy as recursive mode. When redirects are allowed, the effective landed URL
is indexed; when they are disallowed, a non-equivalent landing is rejected.
The requested/resolved URL and the effective document URL are distinct:
provenance keeps the former, while search-page identity uses the latter.
Right-click mode indexes the absolute document the browser actually reached,
not the raw or pre-redirect anchor value.

### Browsing-mode collection parity

The three browser-backed modes use different navigation mechanisms but share
the applicable collection contract. Clicked documents now receive load
validation, DOM readiness checks, cookie reporting, keyword extraction,
optional performance/page-event collection under the same flags, XHR hook
installation after navigation, link extraction against the effective URL and
indexing-error propagation. A history return is attempted only when the click
actually changed the document, and it is verified against the parent URL. A
click that does not produce a new document (no-op, intercepted click, download,
new window or a same-document fragment transition) is reported as a skipped
target and is not indexed as a successfully visited child.

Optional page-event collection under `collect_events` uses the same
`collectPageLogs()` ingestion for recursive crawling and click-driven
navigation. Browser `Network.responseReceived` entries persist the native
numeric `status` property (with a deprecated `statusCode` compatibility alias
derived from the same value); missing or malformed statuses remain unknown and
are never defaulted to HTTP 200. Previously stored records that recorded a zero
status are not rewritten, but they receive correctly collected values when the
source is refreshed through subsequent crawling.

There are deliberate limitations. A click cannot be replayed automatically to
satisfy a validation retry. The generic browser setup routine navigates to
`about:blank`, so it is not rerun between a parent page and an anchor click;
session-level setup and configured identity refresh keep their existing
semantics. A hook installed after a click cannot capture requests issued before
it was installed. These limitations are recorded rather than hidden by a second
navigation or a synthetic click.



Two existing crawler policies can be overridden for one source through
`custom.crawler`:

```yaml
custom:
  crawler:
    change_useragent: never
    browser_setup_policy: on_session_start
```

`custom.crawler.change_useragent` overrides the global
`crawler.change_useragent` value (`always`, `never` or `on_start`) for this
source. It exposes the existing rotation/reset semantics; it does not change
what those values mean.

`custom.crawler.browser_setup_policy` overrides
`crawler.browser_setup_policy`:

| Value | Behaviour |
| --- | --- |
| `always` (default) | Historical behaviour: generic browser-session setup before every page. |
| `on_session_start` | Generic setup once for each live WebDriver session; later pages reuse the prepared session. |

Generic setup is the initial blank-page navigation plus the optional GPU patch
and browser reinforcement. `on_session_start` does not skip page-specific
preparation: User-Agent refresh, URL blocking, cookie handling, XHR collection
and the guarded same-origin warm-up continue to run as configured. If the
WebDriver is recreated or replaced, the new session receives fresh generic
setup. A failed setup is retried rather than recorded as complete.

Browser identity updates are registered as a persistent new-document script,
so they remain effective across navigation; the setting does not rely on
document-local JavaScript surviving a page load. Sticky-session rotation and
proxy selection are not affected by this policy.

Omitted values inherit the global configuration. An explicit empty or
unrecognized value preserves the historical `always` behaviour. A source
override is isolated to that source and never mutates the process-global
defaults.

### `proxy`

`crawling_config.proxy` is the canonical, source-wide downstream browser proxy
configuration. It accepts either:

- a valid proxy listener URL: an absolute `http`, `https` or `socks5` URL with a
  host and an explicit port, without credentials, a path, a query or a fragment;
  or
- the exact lowercase sentinel `no_proxy` (surrounding whitespace is trimmed)
  to request an explicit direct browser connection.

Authentication belongs to the proxy itself, not to the browser listener URL.
Chromium/Chrome accept HTTP, HTTPS and SOCKS5; Firefox accepts HTTP and SOCKS5
only, so an HTTPS listener is rejected for a Firefox VDI before the browser
starts.

```yaml
crawling_config:
  site: "https://example.net/"
  proxy: "http://regular-proxy:3128"
```

To disable the configured proxy for one Source without knowing which VDI will
process it:

```yaml
crawling_config:
  site: "https://example.net/"
  proxy: "no_proxy"
```

This decision applies to whichever VDI is assigned to the Source at runtime. It
is scoped to that Source's browser session; it does not modify the global VDI
configuration, and later Sources inherit the VDI default again.

For a source that does not use sticky sessions, the documented precedence is:

1. `crawling_config.proxy`, when non-empty;
2. the deprecated nested compatibility alias `crawling_config.proxy_url`;
3. the historical top-level source `proxy_url`;
4. an explicit `custom.vdi[].proxy_url` for the leased VDI;
5. the global `vdi[].proxy_url`;
6. otherwise a direct connection.

The first applicable non-empty value wins. When that value is `no_proxy`,
resolution terminates with an explicit direct decision and does not continue to
lower-priority layers. Blank or whitespace-only values inherit the next layer.
A malformed value, an unsupported URL scheme, credentials/path/query/fragment
in a listener URL, or the uppercase spelling `NO_PROXY` is rejected rather than
silently treated as direct.

`crawling_config.proxy_url` is accepted as a deprecated compatibility alias for
`crawling_config.proxy` and is normalized to the canonical field when newly
created or updated Sources are serialized. Equivalent canonical and alias
values are accepted; contradictory non-empty values are rejected. The
historical root-level `proxy_url` property remains supported for already
stored and plugin-generated documents and keeps its lower precedence. New
configurations should use `crawling_config.proxy`.

The value is resolved once at the source-crawl boundary and the same value is
used to configure Chromium or Firefox. An explicit `no_proxy` decision launches
Chromium/Chrome with browser proxy disabling (`--no-proxy-server`) and gives
Firefox the W3C `direct` proxy capability, rather than merely omitting CROWler's
proxy flag. Direct mode controls the downstream browser proxy configured by
CROWler; it does not bypass operating-system routing, transparent infrastructure
proxies, administrative browser policies or other external network controls.
Two sources using different proxies on the same VDI pool slot do not share a
proxy decision.

An engine plugin can persist the canonical decision as follows:

```javascript
if (noProxy) {
    config.crawling_config.proxy = "no_proxy";
}

var sourceID = createSource(source, config);
```

### `sticky_session`

`crawling_config.sticky_session` is a strict optional boolean that explicitly
overrides the effective VDI decision for this source:

- omitted: inherit the effective decision. A VDI whose ordinary `proxy_url`
  selects its sticky listener rotates automatically; a standby profile requires
  an explicit opt-in or an approved source profile. A source selecting a known
  sticky listener through an ordinary proxy override also rotates. An explicit
  `crawling_config.proxy: no_proxy` selects direct browsing and suppresses
  inherited sticky mode without contacting the sticky management API.
- `true`: require one rotation using the effective complete profile. A missing
  profile or a conflicting explicit source proxy fails closed.
- `false`: disable inherited sticky mode. This is valid with
  `crawling_config.proxy: no_proxy` and results in direct browsing without
  rotation. If the effective proxy is still a known sticky listener, validation
  fails; choose a conventional or direct proxy for this source.
- `no_proxy` cannot be combined with an explicitly requested sticky session
  (`sticky_session: true`, `custom.vdi[].sticky_session`, or an explicit sticky
  proxy listener); that contradiction is rejected before rotation or browser
  creation.
- an explicit `null`, string, number, array or object is rejected.

```yaml
crawling_config:
  site: "https://example.org/"
  source_type: website
  sticky_session: true
  # Optional. When supplied it must equal the effective profile's proxy_url
  # listener; it is not the rotation API URL.
  proxy: "http://microproxy-vdi1:8081"
```

A source may instead select a complete operator-approved profile through the
positional `custom.vdi` array, even when the global VDI has no sticky default:

```json
{
  "crawling_config": {
    "site": "https://example.org/",
    "source_type": "website"
  },
  "custom": {
    "vdi": [
      {
        "proxy_url": "http://microproxy-vdi1:8091",
        "sticky_session": {
          "proxy_url": "http://microproxy-vdi1:8091",
          "api_url": "http://microproxy-vdi1:8095",
          "vdi_api_url": "http://127.0.0.1:8095",
          "token_env": "MICROPROXY_VDI1_ALT_SESSION_API_KEY",
          "provider": "residential-sticky-alt"
        }
      }
    ]
  }
}
```

The nested profile is a full replacement, not a partial merge. It must exactly
match the VDI's `sticky_session` default or an entry in
`vdi[].approved_sticky_profiles`; otherwise the crawl fails before any rotation
or browser creation. The allowlist is operator-only and is never copied from a
source document. A source cannot introduce a new `token_env` or management
origin.

A source can select the downstream proxy (conventional, rotating or the sticky
listener as documented above) but cannot redirect the pipeline to another
Selenium VDI. The acquired VDI's `name`, `host`, `port`, effective `sslmode`
scheme and browser `type` are authoritative; a differing `custom.vdi[]` value
fails closed before rotation or WebDriver creation. Host comparison is
case-insensitive after trimming, but no DNS alias resolution is performed.
The `sslmode` decision mirrors the launcher: exact-case `enable` means HTTPS
and every other value means HTTP. An accepted equivalent value is replaced by
the leased value in the effective session; the stored source document is not
rewritten.

The legacy `service_type`, `path` and `driver_path` fields still merge for
compatibility (`use_service` is not merged), but none of them is consulted by
the pooled remote WebDriver launch and cannot redirect the acquired VDI.

The trusted microproxy connection is configured per VDI with
`vdi[].sticky_session.{proxy_url,api_url,vdi_api_url,token_env,provider}` and
the optional `vdi[].approved_sticky_profiles` allowlist (see
[Configuration](configuration/config_yaml.md)). `vdi_api_url` is the optional
Chrome/Chromium browser-visible management origin; `api_url` remains the
engine-direct fallback. They must address the same live microproxy process. The
engine bearer token is read from the engine environment variable named by the
selected profile's `token_env`; it is never stored in the source document or the
global YAML.

For Chrome and Chromium, rotation is attempted first through a disposable
management browser on the leased VDI so it works when only the browser can reach
microproxy's management API. If that route is unavailable or uncertain, the
engine retries the same key through the engine-direct `api_url`. Firefox uses
the engine-direct client directly. Definitive API rejections, malformed 200s,
wrong providers, cancellation and temporary-browser cleanup failures do not
fall back.

When a sticky profile is selected, the engine uses that profile's listener even
when `vdi[].proxy_url` points at a different ordinary listener. A conflicting
`crawling_config.proxy`, `custom.vdi[].proxy_url` or legacy top-level override is
a configuration error, not a silent override. Sticky sources fail closed when
the effective profile is missing or unapproved, when the VDI name is ambiguous,
or when the configured token is missing.

Rotation happens **once per new source crawl**, before browser creation. Pages,
refreshes, retries and Selenium reconnects inside that crawl reuse the same
pinned session. Explicit sticky mode is rejected for email and network-only
sources.

This requests a new upstream sticky-session identifier. The upstream provider
may assign a different egress IP, but microproxy does not guarantee a different
public IP. CROWler 2.3.1 does not implement periodic or per-page rotation,
rotation on HTTP 403/429, failed navigation or redirect, per-client identities
behind one microproxy process, IP verification or retry loops, or
provider-control-plane integration. See
[Sticky sessions and per-source proxies](sticky-sessions.md) for the operator
topology, troubleshooting and limitations.

### Robots Exclusion Protocol opt-in

The CROWler supports opt-in Robots Exclusion Protocol (REP) handling for
browser-backed HTTP(S) sources. It is **disabled by default**. Policy handling
is best-effort: valid and usable acquired rules are enforced, while policy
documents that cannot be obtained or interpreted are ignored so normal source
collection continues. Enabling it does not replace the existing restrictions,
`unwanted_urls`, execution-plan URL patterns or ownership checks: those
exclusions are evaluated first, and a REP `Allow` rule can never override them.
Disallowed links remain discoverable as links; they are not navigated to, and
they are not indexed as loaded pages.

Enable it globally:

```yaml
crawler:
  check_for_robots: true
```

Or for one source only:

```json
{
  "crawling_config": {
    "site": "https://www.example.test/",
    "source_type": "website",
    "check_for_robots": true
  }
}
```

`crawling_config.check_for_robots` is optional. Omitted inherits
`crawler.check_for_robots`; an explicit `true` or `false` overrides it. The
value is a strict JSON/YAML boolean: an explicit `null`, string, number, array
or object is rejected rather than silently falling back to the global value.
The per-source value participates in the normal merge, so one source cannot
change the process-wide default for another. Email, network-only and non-HTTP(S)
sources keep their existing behaviour and do not acquire a policy.

#### Acquisition lifecycle

Before the initial source page is requested, while the source's VDI lease is
still active, the engine navigates the same browser session to
`scheme://host[:port]/robots.txt`. It reuses the session's effective proxy,
sticky-session identity, browser identity, normal browser preparation, timing,
cancellation and fencing behaviour. It never makes a separate Engine-side HTTP
request and never acquires a second VDI. The policy request does not run Action
Rules, page-load validation, technology detection, extraction, indexing,
screenshots or ordinary link collection, and its network events are discarded
before the first target page.

The parser selects the group for the stable CROWler product token `theCROWler`
(case-insensitive exact match) and falls back to the `*` group only when no
specific group matches. Repeated matching groups are merged. Only `Allow` and
`Disallow` rules are applied; unknown records (`Sitemap`, `Crawl-delay`, ...)
are ignored. The implementation does not implement sitemaps or crawl-delay.
Rule priority is the length of the full canonical REP pattern, including
wildcard (`*`) and terminal-anchor (`$`) syntax. A literal encoded `%2A` or
`%24` is not syntax. An `Allow` rule wins when two matching rules have equal
priority; directive order does not affect the result.
The parsed document is capped at 512 KiB (RFC 9309 requires at least 500 KiB)
and an incomplete final line at the cap is discarded. The cap applies after the
browser has transferred the response; it bounds parsing and matching, not the
browser's network transfer.

The browser sends its existing identity. The identity pipeline does not append
the `theCROWler` token to the HTTP `User-Agent`, so a server that serves
different `robots.txt` content based on the browser `User-Agent` may return a
file intended for that browser. Group selection still uses the stable token and
the `*` fallback. This is a documented v2.3.2 limitation, not a claim of full
RFC 9309 identification behaviour.

Acquisition uses the same CDP network events and response-body retrieval as the
existing page-response collection. The selected response is correlated to the
top-level frame and current document loader, so a subframe document, XHR, stale
attempt or later script/meta navigation cannot replace the policy response.
Chrome/Chromium is the verified path. On a browser or session that does not
expose those events, or when the main-document response is ambiguous, the
policy is recorded as unavailable in the diagnostic `unreachable` state and
ignored for crawl-target admission; collection continues under the existing
crawl restrictions rather than falling back to a separate Engine-side request.

#### Result semantics

| Outcome | Effective policy for the origin |
| --- | --- |
| Checking disabled | No request, no policy evaluation, existing behaviour |
| 2xx with parseable rules | Apply the parsed rules |
| Empty document, 2xx with no applicable or valid rules | Known empty policy; continue collection normally |
| `204` or `205` | Known empty policy; continue collection normally |
| `401`, `403`, `404`, `410` or another confirmed 4xx except `429` | Known empty policy; continue collection normally |
| `429` | Ignore the unavailable policy and continue collection; the existing target rate-limit/retry/backoff behaviour still applies |
| `5xx`, DNS/network/connection failure, policy-specific timeout | Ignore the unavailable policy and continue collection |
| Missing browser response metadata or failed response capture | Ignore the unavailable policy and continue collection |
| Unusable redirect chain or more than five observed redirects | Ignore the unavailable policy and continue collection |
| Corrupted, unusable, oversized or unparseable document | Ignore the document and continue collection |
| Partially malformed document | Apply the valid rules; malformed lines do not discard the file |
| Valid applicable `Disallow` rule | Skip the prohibited target |
| Cancellation, lost claim, overall processing deadline, returned/quarantined VDI, or uncertain navigation | Stop through the existing lifecycle; never treated as allow-all or as an ignored policy |

A confirmed missing/empty file is represented as a known empty policy, while a
transient or unusable policy cannot be interpreted reliably and is ignored for
the crawl rather than becoming a source collection failure. In particular,
RFC 9309 section 2.3.1.4 specifies conservative denial when `robots.txt` is
unreachable because of server or network errors. The CROWler deliberately
differs from that requirement by using best-effort handling for unavailable or
unusable policy documents, and does not claim full RFC 9309 compliance for
unreachable-policy handling.

The policy file may redirect; browser-managed redirects are followed and the
resulting rules are bound to the **original** origin. Each observed redirect
event in the selected loader chain is counted, including a redirect back to
the original URL. A chain longer than five observed redirects is treated as
unavailable and ignored. The browser has already followed the request by the
time CROWler can inspect it, so the limit is a conservative validation of
observed redirects, not a pre-request cap.

A confirmed `204` or `205` response is treated as a known empty policy even
though the browser does not commit a new document. That narrow fallback accepts
only an empty successful main-frame response; a response that could carry rules
must still match the selected frame and loader.

Policy outcomes are cached for the crawl, including known empty and
unavailable/ignored outcomes, so a failed policy retrieval is not repeated for
every target page in the same collection. Each source collection has its own
source-local policy table and a subsequent collection can acquire a fresh
policy. A successfully acquired policy older than 24 hours stops admitting
targets for that origin until a new crawl acquires a fresh policy; ignored
outcomes remain non-blocking for the current crawl. There is no shared or
persistent cache.

#### Admission and origin scope

The acquisition populates a source-local table keyed by normalized HTTP(S)
origin (scheme, lowercase host and effective port; default ports are
normalized). HTTP and HTTPS, different ports and different subdomains are
distinct origins. In v2.3.2 only the seed origin is populated. If the configured
`restricted` scope admits a link to another origin, that link is skipped and
logged as an unknown-origin policy decision even though its URL remains in the
collected link data; an origin that has never had a policy acquisition attempted
is not made permissive. This is a deliberate conservative release limitation,
not a change to the meaning of restriction levels. An ignored policy for one
origin does not overwrite another origin's valid policy.

The policy is checked as the final local admission step in the existing worker
path, on the actual queued URL (path case, trailing slash, percent-encoding and
query included), and again before direct navigation, parent-page
re-navigation, alternative links, and human/right-click clicks whose resolved
destination differs from the queued href. Worker admission performs only a
local evaluation. For deliberate browser navigation the effective browser
request target is evaluated first: single and double dot segments (including
literal, `%2e`, `.%2e` and `%2e.` forms) are resolved as the browser resolves
them, literal backslashes are path separators for HTTP(S), repeated slashes and
encoded separators are preserved, and the query and explicit empty-query
delimiter are kept. Browser query serialization applies the HTTP(S)
special-query percent-encode set (for example a literal apostrophe becomes
`%27`) while preserving existing escapes without double encoding. The original
discovered URL is retained as data; it is not rewritten to the effective
target. The independent HTTP metadata client keeps the raw request target that
`net/http` actually sends, so browser and client-side decisions are not
conflated.

The browser's final URL is checked before load validation, Action Rules,
detection and indexing, and again after Action Rules. A denied final document is
refused rather than collected. A robots-policy skip does not increment
successful page counters and is not treated as a navigation retry. The optional
same-origin setup warm-up is only performed when the acquired policy permits its
URL, and the policy-resource navigation never performs it.

A target skipped at admission was not requested. A final document rejected
after navigation may already have been requested through a browser-managed
redirect; the crawler records that rejection distinctly and does not count it as
a successful page. It does not claim that the request was prevented.

The optional HTTP metadata collector uses the same local decision for its
initial request and redirect destinations. It is never used to fetch
`robots.txt`.

#### What is not enforced

This is opt-in **crawl-target admission and final-document acceptance**, not a
network security boundary or a request interception engine. The browser itself
still performs HTTP redirects, page scripts, Action Rules, subresource loads,
speculative requests and any requests issued before CROWler can inspect the
destination. A browser-managed redirect can therefore request a denied final
document before the acceptance check refuses it. REP is not access control, and
it is not a substitute for authentication, authorization, rate limiting or other
application controls. A strict pre-request interception layer would be a
separate reviewed design.

Example policy for the fictitious host `www.example.test`:

```text
User-agent: *
Disallow: /private
Allow: /private/public
Disallow: /*.pdf$
```

With this file, `/private/report` and `/brochure.pdf` are skipped, while
`/private/public/guide` and `/about` are admitted. The engine still honours the
source's `restricted` scope, `unwanted_urls` and URL patterns first.

### Choosing values

Most deployments leave these options unset. Use `incognito: false` only when a
site behaves differently in a private session and you accept a normal profile;
the VDI still isolates that session from other sources. Use
`follow_redirects: true` for a single source that must reach its canonical URL
when the global policy is conservative, and `follow_redirects: false` for a
source whose redirects must never be silently accepted. Enable
`crawling_config.enforce_final_url_scope` when the source's numeric scope and
URL patterns must also govern the final document after browser-managed
redirects; it is an acceptance check, not pre-request interception. Use
`crawling_config.proxy` only for a source-specific downstream listener, and
enable `sticky_session` only on a deployment that runs one microproxy data plane
per VDI and has configured the matching trusted profile. Enable
`check_for_robots` only after reviewing the target's REP policy, the
best-effort handling of unavailable or unusable policy documents, and the
documented browser-managed request limitations; it adds one policy navigation
per HTTP(S) source origin per collection. Enable
`crawling_config.accept_insecure_certs` only when a source intentionally
requires accepting untrusted TLS certificates and you accept that the exception
applies to every destination reached in that source's browser session; leave it
omitted or `false` for normal certificate enforcement.

## Using addSource and removeSource commands

The `addSource` and `removeSource` commands are used to add and remove sources
from the source configuration.

To add a configuration with addSource, you have to write the configuration in a
YAML file and then use the `addSource` command to add the source pinpointing the
YAML file.

This will ensure that the source is added (or updated) in the DB and that the
configuration file is uploaded in the config field of the source.

To remove a source, you have to use the `removeSource` command and the URL of
the source you want to remove.

## Adding Sources configuration validation in VSCode

To add Sources configuration validation in VSCode, you can use the
following extension:

Open (or create) your VSCode settings.json file and add the following:

```json
"yaml.schemas": {
   "./schemas/crowler-source-config-schema.json": "*-sourcecfg.y*ml",
}
```

Then, ensure you call all your config files with the `-sourcecfg.yaml` or
`-sourcecfg.yml` extension.

This will allow you to validate your Sources configurations in VSCode
as you type them.
