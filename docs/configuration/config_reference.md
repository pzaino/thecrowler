# The CROWler config.yaml reference

## Properties

- **`remote`** *(object)*: (optional) This is the configuration section to tell the CROWler its actual configuration has to be fetched remotely from a distribution server. If you use this section, then do not populate the other configuration sections as they will be ignored. The CROWler will fetch its configuration from the remote server and use it to start the engine.
  - **`host`** *(string)*: This is the host that the CROWler will use to fetch its configuration.
  - **`path`** *(string)*: This is the path that the CROWler will use to fetch its configuration.
  - **`port`** *(integer)*: This is the port that the CROWler will use to fetch its configuration.
  - **`region`** *(string)*: This is the region that the CROWler will use to fetch its configuration. For example in case the distribution server is on an AWS S3 bucket, you can specify the region here.
  - **`token`** *(string)*: This is the token that the CROWler will use to connect to the distribution server to fetch its configuration.
  - **`secret`** *(string)*: This is the secret that the CROWler will use to connect to the distribution server to fetch its configuration.
  - **`timeout`** *(integer)*: This is the timeout for the CROWler to fetch its configuration.
  - **`type`** *(string)*: This is the type of the distribution server that the CROWler will use to fetch its configuration. For example, s3 or http.
  - **`sslmode`** *(string)*: This is the sslmode that the CROWler will use to connect to the distribution server to fetch its configuration.
- **`mcp`** *(object)*: Operator-owned external MCP configuration. It is separate from agent manifests and is never populated from model, event or tool input.
  - **`servers`** *(array)*: Approved MCP server inventory. Existing read-only and mutation-tool classification fields remain operator-owned. A mutation tool is only a discovery classification; it is not proposal authority.
  - **`mutation_policy`** *(object)*: Optional operator policy for inert MCP mutation proposals. It is disabled by default and grants no production proposal or execution authority. A present invalid policy fails configuration loading.
    - **`enabled`** *(boolean)*: Default `false`. When `true`, `policy_id`, `version` and 1..32 operations are required.
    - **`policy_id`** *(string)*: Operator policy identity, required when enabled.
    - **`version`** *(string)*: Operator policy version, required when enabled.
    - **`operations`** *(array)*: Exact server/tool bindings. Each operation requires `server_id`, `tool_name`, a non-empty `allowed_agents` list, `required_capabilities` including `tool_execution`, a trusted-or-higher `min_trust_level`, exactly one of `allowed_sources` or `allowed_resources`, `proposal_ttl` within 1s..1h, bounded quotas and byte limits, `require_approval: true`, `audit_required: true`, `execution_backend: "none"`, and 1..2 transports from `stdio`/`streamable_http`. The model-facing alias is derived with `MCPToolAlias(server_id, tool_name)`; it is not an operator field. For `approved-server` and `approved_tool` it is `mcp_approved-server_approved_tool`.
    - The policy is immutable for the process lifetime. Changes require an explicit restart; there is no silent hot reload. Historical proposals retain their stored policy snapshot. Approval-time revalidation is a separate decision and is not enabled by this policy.
- **`database`** *(object)*: This is the configuration for the database that the CROWler will use to store data.
  - **`type`** *(string)*
  - **`host`** *(string)*
  - **`port`** *(integer)*
  - **`user`** *(string)*
  - **`password`** *(string)*
  - **`dbname`** *(string)*
  - **`retry_time`** *(integer)*
  - **`ping_time`** *(integer)*
  - **`sslmode`** *(string)*
  - **`optimize_for`** *(string)*: This option allows the user to optimize the database for a specific use case. For example, if the user is doing more write operations than query, then use the value "write". If the user is doing more query operations than write, then use the value "query". If unsure leave it empty.
- **`crawler`** *(object)*
  - **`workers`** *(integer)*: This is the number of workers that the CROWler will use to crawl websites. Minimum number is 3 per each Source if you have network discovery enabled or 1 per each source if you are doing crawling only. Increase the number of workers to scale up the CROWler engine vertically.
  - **`interval`** *(string)*: This is the interval at which the CROWler will crawl websites. It is the interval at which the CROWler will crawl websites, values are in seconds, e.g. '3' means 3 seconds. For the interval you can also use the CROWler exprterpreter to generate delay values at runtime, e.g., 'random(1, 3)' or 'random(random(1,3), random(5,8))'.
  - **`timeout`** *(integer)*: This is the timeout for the CROWler. It is the maximum amount of time that the CROWler will wait for a website to respond.
  - **`maintenance`** *(integer)*: This is the maintenance interval for the CROWler. It is the interval at which the CROWler will perform automatic maintenance tasks.
  - **`source_screenshot`** *(boolean)*: This is a flag that tells the CROWler to take a screenshot of the source website. This is useful for debugging purposes.
  - **`full_site_screenshot`** *(boolean)*: This is a flag that tells the CROWler to take a screenshot of the full website. This is useful for debugging purposes.
  - **`max_depth`** *(integer)*: This is the maximum depth that the CROWler will crawl websites.
  - **`max_links`** *(integer)*: Maximum successfully collected pages per source crawl attempt. The initial successfully collected page counts toward the limit; policy-rejected, previously visited and duplicate candidates do not consume it, and `max_links` is neither an HTTP request limit nor a per-page link-extraction limit. `0` means unlimited. A source can override this through `custom.crawler.max_links`. Completion diagnostics report whether the limit genuinely omitted additional locally eligible unattempted destinations.
  - **`max_sources`** *(integer)*: This is the maximum number of sources that a single instance of the CROWler's engine will fetch atomically to enqueue and crawl.
  - **`delay`** *(string)*: This is the delay between requests that the CROWler will use to crawl websites. It is the delay between requests that the CROWler will use to crawl websites. For delay you can also use the CROWler exprterpreter to generate delay values at runtime, e.g., 'random(1, 3)' or 'random(random(1,3), random(5,8))'.
  - **`cdp_delay`** *(integer)*: Delay in milliseconds applied before each CDP request. Useful on low-spec VDIs where very frequent CDP commands can trigger transient Selenium/CDP errors.
  - **`browsing_mode`** *(string)*: This is the browsing mode that the CROWler will use to crawl websites. For example, recursive, human, or fuzzing.
  - **`change_useragent`** *(string)*: This is the policy that controls when the existing User-Agent rotation/reset machinery runs. Values are `always`, `never`, and `on_start`; an omitted or empty value is normalized to `never`. This only exposes the existing policy per source through `custom.crawler.change_useragent`; it does not change the historical rotation semantics.
  - **`browser_setup_policy`** *(string)*: Controls how often generic browser-session setup runs. `always` (the default) preserves the historical behaviour and performs the initial blank navigation, optional GPU patch and browser reinforcement before every page. `on_session_start` performs that generic setup once for each live WebDriver session and skips it while the same session remains valid. Page-specific preparation such as User-Agent refresh, URL blocking, cookie handling, XHR collection and same-origin warm-up still runs on every page. Omitted, empty or unrecognized values preserve `always`. A source may override this setting through `custom.crawler.browser_setup_policy`; omitting the source key inherits the global value, while an explicit empty or unrecognized source value restores `always`.
  - **`max_retries`** *(integer)*: This is the maximum number of times that the CROWler will retry a request to a website. If the CROWler is unable to fetch a website after this number of retries, it will move on to the next website.
  - **`max_requests`** *(integer)*: This is the maximum number of requests that the CROWler will send to a website. If the CROWler sends this number of requests to a website and is unable to fetch the website, it will move on to the next website.
  - **`check_for_robots`** *(boolean)*: Opt-in best-effort Robots Exclusion Protocol (REP) support for browser-backed HTTP(S) sources. The default is `false`, which preserves the existing crawl behaviour exactly. When `true`, the engine retrieves the origin's `/robots.txt` through the already leased VDI session before the first target navigation, parses valid rules locally and uses them as the final admission check for crawl targets. A source can override the global value with `crawling_config.check_for_robots`; omitting the source key inherits the global value. Valid acquired rules are enforced. Missing/empty files, confirmed 4xx responses (including 401, 403, 404 and 410) and 204/205 responses are treated as a known empty policy; 429, 5xx, DNS/network/connection failures, policy-specific request timeouts, missing response metadata, unusable redirect chains and corrupted/unparseable/oversized documents produce a cached unavailable/ignored outcome so collection continues under normal crawl restrictions. Actual crawl cancellation, fencing loss, processing deadline exhaustion and returned/quarantined or uncertain VDI sessions retain existing termination/recovery behaviour. This deliberately differs from RFC 9309 section 2.3.1.4 conservative denial for unreachable `robots.txt` and is not a claim of full RFC 9309 compliance for unreachable-policy handling. Acquisition uses the existing CDP network-event and response-body collection (Chrome/Chromium is the verified path); the response is correlated to the top-level frame and current document loader. Deliberate browser navigation is evaluated on the effective browser request target (dot segments resolved, repeated and escaped separators preserved); the HTTP metadata client evaluates the raw request target it sends. Traversal is limited to origins with a cached policy outcome. This is crawl-target admission and final-document acceptance, not request interception: browser-managed redirects, scripts, Action Rules and subresource loads can still issue requests. See [Sources](../sources.md#robots-exclusion-protocol-opt-in).
  - **`collect_html`** *(boolean)*: This is a flag that tells the CROWler to collect the HTML of a website. This is useful for debugging purposes.
  - **`collect_images`** *(boolean)*: This is a flag that tells the CROWler to collect images from a website. This is useful for debugging purposes.
  - **`collect_files`** *(boolean)*: This is a flag that tells the CROWler to collect files from a website. This is useful for debugging purposes.
  - **`collect_content`** *(boolean)*: This is a flag that tells the CROWler to collect the text content of a website. This is useful for AI datasets creation and knowledge bases.
  - **`collect_keywords`** *(boolean)*: This is a flag that tells the CROWler to collect the keywords of a website. This is useful for AI datasets creation and knowledge bases.
  - **`collect_metatags`** *(boolean)*: This is a flag that tells the CROWler to collect the metatags of a website. This is useful for AI datasets creation and knowledge bases.
- **`information_seed`** *(object)*: Bounded information seed discovery configuration. The section is disabled by default and is designed to keep seed expansion constrained by explicit concurrency, query, candidate, timeout, provider allow-list, plugin timeout, and plugin output-size limits. The scheduler treats `infoseed.Runner` as the built-in Information Seed Agent (`system.infoseed.runner`), so every seed-run event includes a system-agent identity and a phase catalog that distinguishes built-in platform phases from user/plugin phases.
  Per-seed `InformationSeed.config` may also control Source persistence with safe defaults: `create_sources: true`, `link_existing_sources: true`, `update_existing_source_config: false`, `disabled: false`, and `status: "new"`. Put default post-discovery crawler instructions in `InformationSeed.config.source_config`; candidate plugins can replace that complete object for one result through `source_overrides.source_config`. These policy fields are documented in the [Information seed lifecycle](information_seed_lifecycle.md#informationseedconfig-example).
  - **`enabled`** *(boolean)*: Enables or disables information seed discovery.
  - **`query_timer`** *(integer)*: Seconds between seed discovery cycles. Values are clamped to the safe range `1..86400`; invalid or missing values default to `300`.
  - **`max_concurrent_seeds`** *(integer)*: Maximum seed discovery jobs processed concurrently. Values are clamped to `1..32`; invalid or missing values default to `2`.
  - **`max_queries_per_seed`** *(integer)*: Maximum provider queries generated from each seed. Values are clamped to `1..100`; invalid or missing values default to `5`.
  - **`max_candidates_per_seed`** *(integer)*: Maximum candidate Sources accepted from each seed. Values are clamped to `1..1000`; invalid or missing values default to `50`.
  - **`retry_interval`** *(integer)*: Base exponential backoff in seconds for automatic retries. Values are clamped to `1..86400`; invalid or missing values default to `60`.
  - **`retry_backoff_max`** *(integer)*: Maximum exponential retry backoff in seconds. Values are clamped to `1..86400` and never below `retry_interval`; default `3600`.
  - **`max_attempts`** *(integer)*: Maximum automatic claim attempts before a seed is marked `exhausted`. Values are clamped to `1..100`; default `5`. Authorized manual rerun resets the counter.
  - **`heartbeat_interval`** *(integer)*: Seconds between live claim heartbeats. It must be shorter than `lease_duration`; default `20`.
  - **`lease_duration`** *(integer)*: Seconds after the last heartbeat before a processing seed may be reclaimed. Values are clamped to `30..3600`; default `120`.
  - **`processing_timeout`** *(string)*: Maximum wall-clock time to process one seed. Uses duration strings such as `30 minutes` or `1 hour`; empty values default to `30 minutes`. This is separate from the claim lease.
  - **`retention`** *(object)*: Opt-in terminal seed retention. It is disabled by default. When enabled, `completed_days`, `disabled_days`, and `exhausted_days` control deletion cutoffs, `batch_size` bounds each pass (`1..1000`), and `dry_run` reports candidates without deleting. New, pending, error, actively leased processing, and user-disabled pending seeds are never purged. Candidate decisions and source links cascade with the seed row; event history is retained separately.
  - **`providers`** *(object)*: Provider settings and credentials keyed by provider name. Each provider may define `provider`, `transport`, `browser`, `host`, `endpoint`, `api_key_label`, `api_key`, `api_id`, `api_secret`, `api_token`, `token`, `secret`, `username`, `password`, `timeout`, `rate_limit`, `max_requests`, `parameters`, `headers`, `page_size`, and `max_pages`. Provider `timeout` is clamped to `1..300`; provider `max_requests` is capped by `max_queries_per_seed`; `page_size` is clamped to `1..100`; and `max_pages` is clamped to `1..10` and cannot exceed `max_requests`. Use placeholders for sensitive values, list free/public provider blocks before paid/API-key integrations, and label commercial providers clearly. The `rss_feed` provider reads RSS/Atom documents, `common_crawl_index` reads Common Crawl CDX index JSON/JSONL responses, `gdelt_doc` reads GDELT DOC 2.0 article-list JSON, and `http_json` can front custom gateways or trusted CROWler federation peers.
    - **`transport`** *(string)*: Provider transport. It defaults to `http`; `webdriver` must be selected explicitly. Any other value fails configuration validation. A non-empty `browser` block is rejected unless `transport: webdriver` is selected.
    - **`browser_search` with `transport: http`**: Performs bounded HTML GET requests without JavaScript execution. CSS selectors come from `parameters`: `result_container_selector`, `url_selector`, `title_selector`, `snippet_selector`, `next_page_selector`, and `consent_page_selector`. The adapter adds the query as `q` when needed, follows links selected by `next_page_selector`, and returns an error rather than attempting to interact when `consent_page_selector` matches. Runtime caps are 10 seconds, 3 requests, 2 pages, and 20 results per page, even if normalized provider values are higher.
    - **`browser_search` with `transport: webdriver`**: Leases an application-owned VDI session, executes referenced rules, and extracts candidates from rendered pages. The `browser` object accepts only the bounded, non-privileged fields below; browser type, driver paths, download directories, proxies, GPU/browser-reinforcement switches, and WebDriver capabilities cannot be overridden by an Information Seed provider.
      - **`vdi_allow_list`** *(array of strings)*: Optional normalized VDI names eligible for the lease. Capacity remains shared with normal crawling; each active provider/query needs one lease, and waiting for a matching lease consumes the provider timeout.
      - **`navigation_timeout`** *(integer)*: Per-navigation timeout in seconds, default `45`, clamped to `1..300`, and reduced at runtime when it exceeds the provider `timeout`.
      - **`page_readiness_timeout`** *(integer)*: VDI/session readiness timeout in seconds, default `5`, clamped to `1..60`, and reduced at runtime when it exceeds the provider `timeout`.
      - **`hbs_enabled`** *(boolean)*: Requests Human Behavior Simulation through the browser action runtime/Rbee path for each non-empty action phase. The built-in Information Seed action adapter does not configure a provider-specific Rbee URL, so leave this disabled unless an HBS-capable action dependency is injected.
      - **`selenium_fallback`** *(boolean)*: If HBS/Rbee execution fails, retries that complete action phase once with Selenium. The retry consumes another browser operation. It has no effect when HBS is disabled; with the built-in adapter it must be enabled if HBS is selected and execution should continue after the unavailable Rbee path.
      - **`initial_actions`**, **`consent_actions`**, **`query_actions`**, **`pagination_actions`** *(arrays of strings)*: Read-only action-rule references resolved from the loaded rules engine and run in that order. Each non-empty phase consumes one operation, regardless of the number of rules in the phase.
      - **`scraping_rules`** *(array of strings)*: Required read-only scraping-rule references. Every result page scrape consumes one operation; extracted records must contain `url`, and may contain `title`, `snippet`, `rank`, `score`, and `metadata`.
      - **`allowed_navigation_hosts`** *(array of strings)*: Exact DNS hosts or leading-wildcard patterns such as `*.example.invalid`. IP literals, `*`, URL strings, paths, and unsafe patterns fail validation. Initial and post-action navigation must remain on these hosts.
      - **`max_pages`** *(integer)*: Browser result-page cap. It is bounded by provider `max_pages` and `max_requests`; runtime imposes a hard cap of `2`.
      - **`max_requests`** *(integer)*: Shared WebDriver operation budget across initial navigation, action phases, each scrape, pagination, and HBS fallback. It is bounded by provider `max_requests` and global `max_queries_per_seed`; runtime imposes a hard cap of `64`.
      - **`max_candidates`** *(integer)*: Returned browser-candidate cap, bounded by global `max_candidates_per_seed`; runtime imposes a hard cap of `40`.
      - **`screenshot_on_error`** *(boolean)*: Validated and included only as redacted configuration metadata. Information Seed browser diagnostics remain count-and-duration only and do not persist screenshots, page HTML, URLs, headers, credentials, or error text.

    Scraping public search result pages requires site-specific review of provider terms, robots directives, consent flows, anti-abuse controls, rate limits, privacy obligations, access controls, and applicable law. Prefer official APIs, never bypass controls, and keep automated tests credential-free and pointed only at controlled fixtures. The disabled companion files [`examples/information-seed-browser-search-fixture.yaml`](../examples/information-seed-browser-search-fixture.yaml) and [`examples/information-seed-browser-search-fixture-ruleset.yaml`](../examples/information-seed-browser-search-fixture-ruleset.yaml) use validated field names and the reserved `.test` namespace.
  - **`provider_allow_list`** *(array of strings)*: Explicit provider allow-list. Entries are trimmed, lower-cased, and de-duplicated; configured providers are ignored unless their normalized key is present in the allow-list, so an empty allow-list prevents provider execution.
  - **`plugin_limits`** *(object)*: Hard limits for plugins used by seed discovery.
    - **`timeout`** *(integer)*: Plugin execution timeout in seconds. Values are clamped to `1..300`; invalid or missing values default to `30`.
    - **`max_output_size_bytes`** *(integer)*: Maximum plugin output size in bytes. Values are clamped to `1..10485760`; invalid or missing values default to `1048576`.

  Example global provider configuration with placeholder credentials:

  ```yaml
  information_seed:
    enabled: true
    query_timer: 300
    max_concurrent_seeds: 2
    max_queries_per_seed: 5
    max_candidates_per_seed: 50
    retry_interval: 60
    processing_timeout: 30 minutes
    provider_allow_list:
      - rss_public_news
      - common_crawl_latest
      - public_json
      # Paid/API-key providers; enable only with valid subscriptions.
      # - brave_search
      # - bing_web_search
      # CROWler federation peers are templates requiring operator validation.
      # - crowler_federation_peer
      # Add browser_search only after explicit policy review; otherwise the
      # configured browser_search block below remains disabled.
      # - browser_search
    providers:
      # Free/public RSS or Atom feed adapter.
      rss_public_news:
        provider: rss_feed
        host: https://www.cisa.gov
        endpoint: /news.xml
        timeout: 10
        rate_limit: 30s
        max_requests: 1
        page_size: 10
        max_pages: 1

      # Free/public Common Crawl index adapter.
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

      # Generic JSON adapter support is preserved for custom search gateways.
      # Fixture-backed adapter shape; live host is a template requiring operator validation.
      public_json:
        provider: http_json
        host: https://search-adapter.example.invalid
        endpoint: /v1/search
        api_key_label: api_key
        api_key: ${INFORMATION_SEED_PUBLIC_JSON_API_KEY}
        parameters:
          locale: ${INFORMATION_SEED_SEARCH_LOCALE}
          safe_search: ${INFORMATION_SEED_SAFE_SEARCH}
        headers:
          X-Request-ID: ${INFORMATION_SEED_REQUEST_ID}
          X-Client-Token: ${INFORMATION_SEED_PUBLIC_JSON_CLIENT_TOKEN}
        timeout: 30
        rate_limit: "1"
        max_requests: 5
        page_size: 10
        max_pages: 1

      # Paid/API-key Brave Search API adapter. The adapter sends q=<query> and
      # X-Subscription-Token: <api_key>. Host and endpoint are optional when
      # using the public Brave API defaults shown here.
      # Paid/API-key provider; template requiring operator validation.
      brave_search:
        provider: brave_search
        host: https://api.search.brave.com
        endpoint: /res/v1/web/search
        api_key: ${INFORMATION_SEED_BRAVE_SEARCH_API_KEY}
        parameters:
          country: ${INFORMATION_SEED_BRAVE_COUNTRY}
        timeout: 30
        rate_limit: "1"
        max_requests: 5
        page_size: 10
        max_pages: 1

      # Paid/API-key Bing Web Search API adapter. The adapter sends q=<query> and
      # Ocp-Apim-Subscription-Key: <api_key>. Host and endpoint are optional
      # when using the public Bing Web Search API defaults shown here.
      # Paid/API-key provider; template requiring operator validation.
      bing_web_search:
        provider: bing_web_search
        host: https://api.bing.microsoft.com
        endpoint: /v7.0/search
        api_key: ${INFORMATION_SEED_BING_WEB_SEARCH_API_KEY}
        headers:
          X-Search-Trace: ${INFORMATION_SEED_BING_TRACE_ID}
        timeout: 30
        rate_limit: "1"
        max_requests: 5
        page_size: 10
        max_pages: 1

      # CROWler federation provider. The generic http_json parser shape is
      # fixture-backed against CROWler SearchResult JSON, but the peer trust
      # boundary, authentication token, data-sharing scope, and retention policy
      # are templates requiring operator validation before enabling.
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
        rate_limit: "0.2"
        max_requests: 2
        page_size: 10
        max_pages: 1

      # Explicit opt-in browser_search HTML adapter. Prefer Brave, Bing, or a
      # custom http_json API gateway for production. Enable this only after a
      # site-specific robots.txt, terms-of-service, consent, and rate-limit
      # review. It is intended for controlled fixtures or policy-approved pages,
      # not for bypassing search-engine access rules. Credentials are ignored by
      # this adapter, sensitive headers/parameters are stripped, screenshots and
      # debug output stay disabled, and runtime caps are stricter than generic
      # providers (defaults: max_pages=1, max_requests=1, timeout=5s; hard caps:
      # max_pages=2, max_requests=3, timeout=10s, page_size=20).
      browser_search:
        provider: browser_search
        transport: http
        host: https://search.example.invalid
        endpoint: /search
        parameters:
          result_container_selector: article.result
          url_selector: a.result-url
          title_selector: h2.result-title
          snippet_selector: p.result-snippet
          next_page_selector: a[rel='next']
          consent_page_selector: '#consent-wall'
          safe_search: strict
        timeout: 5
        rate_limit: 1s
        max_requests: 1
        page_size: 10
        max_pages: 1
    plugin_limits:
      timeout: 30
      max_output_size_bytes: 1048576
  ```

  Per-seed query templates, selected provider names, Source persistence defaults,
  default `source_config`, and `candidate_plugins` live in
  `InformationSeed.config`; see
  [Information seed lifecycle](information_seed_lifecycle.md#informationseedconfig-example)
  for the complete seed-level contract.
  Supported production provider adapters are selected by the provider block's
  `provider` value. The runner currently recognizes `http_json` (also `json` or
  `generic_json`), `rss_feed`, `common_crawl_index`, `brave_search`
  (including Brave aliases), `bing_web_search` (including Bing aliases), and the
  explicit opt-in `browser_search` HTML adapter. Unknown provider values intentionally fall back
  to the generic JSON adapter so deployments can front additional search systems
  with an internal gateway. Keep request limits conservative in production: set
  `max_requests` no higher than the global `max_queries_per_seed`, keep
  `max_pages` at `1` unless the provider quota has been reviewed, and prefer
  `rate_limit: "1"` (one request per second), duration-based limits such as
  `rate_limit: 30s`, or slower values for external APIs.

  Minimal snippets for each supported provider, using placeholder credentials,
  are shown below. Copy only the provider blocks you intend to enable and add the
  corresponding provider names to `provider_allow_list`.

  ```yaml
  information_seed:
    enabled: true
    max_queries_per_seed: 5
    max_candidates_per_seed: 50
    provider_allow_list:
      - rss_public_news
      - common_crawl_latest
      - public_json
      # Paid/API-key providers; enable only with valid subscriptions.
      # - brave_search
      # - bing_web_search
      # CROWler federation peers are templates requiring operator validation.
      # - crowler_federation_peer
      # browser_search requires an explicit site policy review before enabling.
      # - approved_fixture_search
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

      common_crawl_latest:
        provider: common_crawl_index
        host: https://index.commoncrawl.org
        endpoint: /CC-MAIN-2026-43-index
        parameters:
          output: json
          filter: status:200
        timeout: 15
        rate_limit: 10s
        max_requests: 1
        page_size: 10
        max_pages: 1

      public_json:
        provider: http_json
        host: https://search-adapter.example.invalid
        endpoint: /v1/search
        api_key_label: api_key
        api_key: ${INFORMATION_SEED_PUBLIC_JSON_API_KEY}
        timeout: 30
        rate_limit: "1"
        max_requests: 5
        page_size: 10
        max_pages: 1

      # Paid/API-key provider; template requiring operator validation.
      brave_search:
        provider: brave_search
        host: https://api.search.brave.com
        endpoint: /res/v1/web/search
        api_key: ${INFORMATION_SEED_BRAVE_SEARCH_API_KEY}
        timeout: 30
        rate_limit: "1"
        max_requests: 5
        page_size: 10
        max_pages: 1

      # Paid/API-key provider; template requiring operator validation.
      bing_web_search:
        provider: bing_web_search
        host: https://api.bing.microsoft.com
        endpoint: /v7.0/search
        api_key: ${INFORMATION_SEED_BING_WEB_SEARCH_API_KEY}
        timeout: 30
        rate_limit: "1"
        max_requests: 5
        page_size: 10
        max_pages: 1

      crowler_federation_peer:
        provider: http_json
        host: https://peer-crowler.example.invalid
        endpoint: /v1/search/general
        token: ${INFORMATION_SEED_CROWLER_FEDERATION_TOKEN}
        timeout: 15
        rate_limit: "0.2"
        max_requests: 2
        page_size: 10
        max_pages: 1

      approved_fixture_search:
        provider: browser_search
        transport: http
        host: https://search.example.invalid
        endpoint: /search
        parameters:
          result_container_selector: article.result
          url_selector: a.result-url
          title_selector: h2.result-title
          snippet_selector: p.result-snippet
          next_page_selector: a[rel='next']
          consent_page_selector: '#consent-wall'
          safe_search: strict
        timeout: 5
        rate_limit: 1s
        max_requests: 1
        page_size: 10
        max_pages: 1
  ```

- **`api`** *(object)*: This is the configuration for the API (has no effect on the engine). It is the configuration for the API that the CROWler will use to communicate with the outside world.
  - **`host`** *(string)*: This is the host that the API will use to communicate with the outside world. Use 0.0.0.0 to make the API accessible from any IP address.
  - **`port`** *(integer)*: This is the port that the API will use to communicate with the outside world.
  - **`timeout`** *(integer)*: This is the timeout for the API. It is the maximum amount of time that the CROWler will wait for the API to respond.
  - **`content_search`** *(boolean)*: This is a flag that tells the CROWler to search also in the content field of a web object in the search results. This is useful for searching for every possible details of a web object, however will reduce performance quite a bit.
  - **`return_content`** *(boolean)*: This is a flag that tells the CROWler to return the web object content of a page in the search results. To improve performance, you can disable this option.
  - **`sslmode`** *(string)*: This is the sslmode switch for the API. Use 'enable' to make the API use HTTPS.
  - **`cert_file`** *(string)*: This is the certificate file for the API HTTPS protocol.
  - **`key_file`** *(string)*: This is the key file for the API HTTPS certificates.
  - **`rate_limit`** *(string)*: This is the rate limit for the API. It is the maximum number of requests that the CROWler will accept per second. You can use the ExprTerpreter language to set the rate limit.
  - **`enable_console`** *(boolean)*: This is a flag that tells the CROWler to enable the admin console via the API. In other words, you'll get more endpoints to manage the CROWler via the Search API instead of local commands.
  - **`return_404`** *(boolean)*: This is a flag that tells the CROWler to return 404 status code if a query has no results.
  - **`plugins`** *(object)*: API plugin loading and route-registration policy. API plugin loading and route registration are disabled by default.
    - **`enabled`** *(boolean)*: Enables API plugins and registration of their routes. Disabled plugins remain disabled even when `"*"` is configured.
    - **`timeout`** *(integer)*: Per-plugin execution timeout in seconds.
    - **`allow`** *(array of strings)*: Canonical allowlist of API plugin names. An omitted or empty list denies all API plugin routes unless the list contains the literal `"*"`, which explicitly authorizes all otherwise eligible installed API plugins. Matching is exact: `"plugin_*"` is a literal name, not a glob or regular expression. Entries are whitespace-trimmed and duplicates are ignored. The legacy `allowed` property remains accepted as an alias; when both are present, `allowed` takes precedence, including an explicit empty list, and a configuration warning is logged. The lists are never merged. Wildcard authorization does not bypass plugin loading or endpoint metadata validation, authentication, authorization, CIDR restrictions, HTTP method checks, rate limiting, execution timeouts, or recovery middleware.
- **`vdi`** *(array)*: This is the VDI configuration (the former `selenium` key is no longer supported).
  - **Items** *(object)*: This is the configuration for the VDI browser/driver. It is the configuration that the CROWler will use to crawl websites. To scale the CROWler web crawling capabilities, you can add multiple VDI entries in the array. Cannot contain additional properties.
    - **`name`** *(string)*: This is the name of the VDI image.
    - **`location`** *(string)*: This is the location of the VDI image.
    - **`path`** *(string)*: This is the path to the selenium driver (IF LOCAL). It is the path to the selenium driver that the CROWler will use to crawl websites.
    - **`driver_path`** *(string)*: This is the path to the selenium driver (IF REMOTE). It is the path to the selenium driver that the CROWler will use to crawl websites.
    - **`type`** *(string)*: This is the type of selenium driver that the CROWler will use to crawl websites. For example, chrome or firefox.
    - **`port`** *(integer)*: This is the port that the selenium driver will use to connect to the CROWler. It is the port that the selenium driver will use to connect to the CROWler.
    - **`host`** *(string)*: This is the host that the selenium driver will use to connect to the CROWler. It is the host that the selenium driver will use to connect to the CROWler. For example, localhost. This is also the recommended way to use the Selenium driver with the CROWler.
    - **`headless`** *(boolean)*: This is a flag that tells the selenium driver to run in headless mode. This is useful for running the selenium driver in a headless environment. It's generally NOT recommended to enable headless mode for the selenium driver.
    - **`use_service`** *(boolean)*: This is a flag that tells the CROWler to access Selenium as service.
    - **`sslmode`** *(string)*: This is the sslmode that the selenium driver will use to connect to the CROWler. It is the sslmode that the selenium driver will use to connect to the CROWler.
    - **`proxy_url`** *(string)*: Global downstream browser proxy for this VDI. Normal sources inherit it unless they supply a canonical `crawling_config.proxy` (including the explicit `no_proxy` sentinel), the deprecated nested `crawling_config.proxy_url` alias, a legacy top-level source `proxy_url`, or an explicit `custom.vdi[].proxy_url`. If it equals a configured sticky profile listener, ordinary browser-backed sources inherit sticky mode unless the Source requests explicit direct mode; otherwise the sticky profile is an opt-in standby. Sticky mode is never inferred from a port number.
    - **`sticky_session`** *(object)*: Trusted microproxy sticky-session profile for this VDI. It is the VDI default when `proxy_url` selects the same sticky listener; when `proxy_url` is a different listener it is an opt-in standby profile selected by `crawling_config.sticky_session: true` or an explicit matching source proxy. A source may replace it only with a complete profile approved under `approved_sticky_profiles`. The four original fields are required together when the object is present; `vdi_api_url` is optional. An absent profile is valid.
      - **`proxy_url`** *(string)*: Absolute `http` or `https` URL of the microproxy sticky downstream listener used by the browser, including host and explicit port. It must not contain credentials, a path, a query or a fragment. Firefox supports HTTP but not HTTPS downstream listeners; an HTTPS listener on a Firefox VDI is rejected before rotation.
      - **`api_url`** *(string)*: Absolute `http` or `https` origin of the same microproxy process's data-plane session API, including host and explicit port. It must not contain credentials, a path, a query or a fragment. It is never derived from a source-specified proxy URL. It is always the engine-direct fallback and is the browser-visible CDP origin when `vdi_api_url` is omitted.
      - **`vdi_api_url`** *(string, optional)*: Absolute `http` or `https` origin of the same microproxy data-plane API as resolved from inside the temporary Chrome/Chromium browser on this VDI. It must not contain credentials, a path, a query or a fragment. `127.0.0.1` means the browser's network namespace, not the engine or Docker host. Both origins must address the same live microproxy process because idempotency is process-local.
      - **`token_env`** *(string)*: Name of the engine environment variable containing the data-plane bearer token. The field is a variable name, never the token value. Write the literal name; do not use `${...}` interpolation here. Change or remove a sticky profile with a service restart.
      - **`provider`** *(string)*: Exact sticky provider name that a successful rotate response must report. A 200 response for a different provider is rejected before browser startup.
    - **`approved_sticky_profiles`** *(array, optional)*: Operator-only allowlist of additional complete sticky profiles a source may select for this VDI through `custom.vdi[].sticky_session`. A source profile must exactly match one of these entries or the VDI `sticky_session` default, including `proxy_url`, `api_url`, optional `vdi_api_url`, `token_env` and `provider`. Each entry must be complete and use a distinct sticky listener. The allowlist is never populated from a source document and prevents a source from choosing an arbitrary management origin or engine environment variable.
      - **Items** *(object)*: A complete sticky profile with the same fields and constraints as `sticky_session`. `vdi_api_url` is optional; the other four fields are required.
    - **`download_path`** *(string)*: This is the download path for the selenium driver. It is the path where the selenium driver will download files. This is useful for downloading files from websites. The CROWler will use this path to store the downloaded files.
- **`image_storage`** *(object)*: This is the configuration for the image storage. It is the configuration for the storage that the CROWler will use to store images.
  - **`host`** *(string)*
  - **`path`** *(string)*
  - **`port`** *(integer)*
  - **`region`** *(string)*
  - **`token`** *(string)*
  - **`secret`** *(string)*
  - **`timeout`** *(integer)*
  - **`type`** *(string)*
  - **`sslmode`** *(string)*
- **`file_storage`** *(object)*: This is the configuration for the file storage. File storage will be used for web object content storage.
  - **`host`** *(string)*
  - **`path`** *(string)*
  - **`port`** *(integer)*
  - **`region`** *(string)*
  - **`token`** *(string)*
  - **`secret`** *(string)*
  - **`timeout`** *(integer)*
  - **`type`** *(string)*
  - **`sslmode`** *(string)*
- **`network_info`** *(object)*: This is the configuration for the network information collection.
  - **`dns`** *(object)*
    - **`enabled`** *(boolean)*: This is a flag that tells the CROWler to use DNS techniques. This is useful for detecting the IP address of a domain.
    - **`timeout`** *(integer)*: This is the timeout for the DNS database. It is the maximum amount of time that the CROWler will wait for the DNS database to respond.
    - **`rate_limit`** *(string)*: This is the rate limit for the DNS database. It is the maximum number of requests that the CROWler will send to the DNS database per second. You can use the ExprTerpreter language to set the rate limit.
  - **`whois`** *(object)*
    - **`enabled`** *(boolean)*: This is a flag that tells the CROWler to use whois techniques. This is useful for detecting the owner of a domain.
    - **`timeout`** *(integer)*: This is the timeout for the whois database. It is the maximum amount of time that the CROWler will wait for the whois database to respond.
    - **`rate_limit`** *(string)*: This is the rate limit for the whois database. It is the maximum number of requests that the CROWler will send to the whois database per second. You can use the ExprTerpreter language to set the rate limit.
  - **`netlookup`** *(object)*
    - **`enabled`** *(boolean)*: This is a flag that tells the CROWler to use netlookup techniques. This is useful for detecting the network information of a host.
    - **`timeout`** *(integer)*: This is the timeout for the netlookup database. It is the maximum amount of time that the CROWler will wait for the netlookup database to respond.
    - **`rate_limit`** *(string)*: This is the rate limit for the netlookup database. It is the maximum number of requests that the CROWler will send to the netlookup database per second. You can use the ExprTerpreter language to set the rate limit.
  - **`geo_localization`** *(object)*
    - **`enabled`** *(boolean)*: This is a flag that tells the CROWler to use geolocation techniques. This is useful for detecting the location of a host.
    - **`path`** *(string)*: This is the path to the geolocation database. It is the path to the database that the CROWler will use to determine the location of a host.
    - **`type`** *(string)*: This is the type of geolocation database that the CROWler will use. It is the type of database that the CROWler will use to determine the location of a host. For example maxmind or ip2location.
    - **`timeout`** *(integer)*: This is the timeout for the geolocation database. It is the maximum amount of time that the CROWler will wait for the geolocation database to respond.
    - **`api_key`** *(string)*: This is the API key for the geolocation database. It is the API key that the CROWler will use to connect to the geolocation database.
    - **`sslmode`** *(string)*: This is the sslmode for the geolocation database. It is the sslmode that the CROWler will use to connect to the geolocation database.
  - **`service_scout`** *(object)*
    - **`enabled`** *(boolean)*: This is a flag that tells the CROWler to use service scanning techniques. This is useful for detecting services that are running on a host.
    - **`timeout`** *(integer)*: This is the timeout for the scan. It is the maximum amount of time that the CROWler will wait for a host to respond to a scan.
    - **`idle_scan`** *(object)*: This is the configuration for the idle scan.
      - **`host`** *(string)*: Host FQDN or IP address.
      - **`port`** *(integer)*: Port number.
    - **`ping_scan`** *(boolean)*: This is a flag that tells the CROWler to use ping scanning techniques. This is useful for detecting hosts that are alive.
    - **`connect_scan`** *(boolean)*: This is a flag that tells the CROWler to use connect scanning techniques. This is useful for detecting services that are running on a host.
    - **`syn_scan`** *(boolean)*: This is a flag that tells the CROWler to use SYN scanning techniques. This is useful for detecting services that are running on a host.
    - **`udp_scan`** *(boolean)*: This is a flag that tells the CROWler to use UDP scanning techniques. This is useful for detecting services that are running on a host.
    - **`no_dns_resolution`** *(boolean)*: This is a flag that tells the CROWler not to resolve hostnames to IP addresses. This is useful for avoiding detection by intrusion detection systems.
    - **`service_detection`** *(boolean)*: This is a flag that tells the CROWler to use service detection techniques. This is useful for detecting services that are running on a host.
    - **`service_db`** *(string)*: This is the service detection database.
    - **`os_finger_print`** *(boolean)*: This is a flag that tells the CROWler to use OS fingerprinting techniques. This is useful for detecting the operating system that is running on a host.
    - **`aggressive_scan`** *(boolean)*: This is a flag that tells the CROWler to use aggressive scanning techniques. This is useful for detecting services that are running on a host.
    - **`script_scan`** *(array)*: This is a list of nmap scripts to run. This is particularly important when a user wants to do vulnerability scanning.
      - **Items** *(string)*
    - **`excluded_hosts`** *(array)*: This is a list of hosts to exclude from the scan. The CROWler may encounter such hosts during its crawling activities, so this field makes it easy to define a list of hosts that it should always avoid scanning.
      - **Items** *(string)*
    - **`timing_template`** *(string)*: This allows the user to set the timing template for the scan. The timing template is a string that is passed to nmap to set the timing of the scan. DO not specify values using Tx, where x is a number. Instead, use just the number, e.g., '3'.
    - **`host_timeout`** *(string)*: This is the timeout for the scan. It is the maximum amount of time that the CROWler will wait for a host to respond to a scan.
    - **`min_rate`** *(string)*: This is the minimum rate at which the CROWler will scan hosts. It is the minimum number of packets that the CROWler will send to a host per second.
    - **`max_retries`** *(integer)*: This is the maximum number of times that the CROWler will retry a scan on a host. If the CROWler is unable to scan a host after this number of retries, it will move on to the next host.
    - **`source_port`** *(integer)*: This is the source port that the CROWler will use for scanning. It is the port that the CROWler will use to send packets to hosts.
    - **`interface`** *(string)*: This is the interface that the CROWler will use for scanning. It is the network interface that the CROWler will use to send packets to hosts. Use this option with a port that is behind a VPN or a proxy for better results.
    - **`spoof_ip`** *(string)*: This is the IP address that the CROWler will use to spoof its identity. It is the IP address that the CROWler will use to send packets to hosts. Use this option with a port that is behind a VPN or a proxy for better results.
    - **`randomize_hosts`** *(boolean)*: This is a flag that tells the CROWler to randomize the order in which it scans hosts. This is useful for avoiding detection by intrusion detection systems.
    - **`data_length`** *(integer)*: This is the length of the data that the CROWler will send to hosts. It is the length of the data that the CROWler will use to send packets to hosts. Use this option with a port that is behind a VPN or a proxy for better results.
    - **`delay`** *(string)*: This is the delay between packets that the CROWler will use for scanning. It is the delay between packets that the CROWler will use to send packets to hosts. Use this option with a port that is behind a VPN or a proxy for better results. For the delay you can also use the CROWler exprterpreter to generate delay values at runtime, e.g., 'random(1, 3)' or 'random(random(1,3), random(5,8))'.
    - **`mtu_discovery`** *(boolean)*: This is a flag that tells the CROWler to use MTU discovery when scanning hosts. This is useful for avoiding detection by intrusion detection systems.
    - **`scan_flags`** *(string)*: This is the flags that the CROWler will use for scanning. It is the flags that the CROWler will use to send packets to hosts. Use this option with a port that is behind a VPN or a proxy for better results.
    - **`ip_fragment`** *(boolean)*: This is a flag that tells the CROWler to fragment IP packets. This is useful for avoiding detection by intrusion detection systems.
    - **`max_port_number`** *(integer)*: This is the maximum port number to scan (default is 9000).
    - **`max_parallelism`** *(integer)*: This is the maximum number of parallelism.
    - **`dns_servers`** *(array)*: This is a list of custom DNS servers.
      - **Items** *(string)*
    - **`proxies`** *(array)*: Proxies for the database connection.
      - **Items** *(string)*
- **`rulesets`** *(array)*: This is the configuration for the rulesets that the CROWler will use to crawl, interact, scrape info and detect stuff on the provided Sources to crawl.
  - **Items** *(object)*
    - **`path`** *(array)*
      - **Items** *(string)*
    - **`host`** *(string)*
    - **`port`** *(string)*
    - **`region`** *(string)*
    - **`token`** *(string)*
    - **`secret`** *(string)*
    - **`timeout`** *(integer)*
    - **`type`** *(string)*
    - **`sslmode`** *(string)*
    - **`refresh`** *(integer)*

- **`debug_level`** *(integer)*

## `timeseries`

The optional top-level `timeseries` section declares metric extraction, retention,
aggregation, storage, cardinality, and privacy policy. It is disabled by default;
configuration alone does **not** install or invoke a database/crawler emitter.
Configurations that omit the section continue to receive the safe defaults below.

```yaml
timeseries:
  enabled: false
  defaults:
    value_type: integer          # integer|decimal|duration|count|timestamp|boolean|string|json
    aggregates: [count]          # count|sum|average|min|max|distinct_count|first|last|p50|p75|p90|p95|p99
    bucket_interval: 1h          # none|1m|5m|15m|1h|1d|1w|1mo
    time_basis: observed_at      # observed_at|event_at|source_timestamp
    dedupe_scope: none           # none|source|object|global
    failure_policy: log_skip     # log_skip|log|skip|retry|fail_indexing
  retention:
    enabled: false              # opt-in scheduled deletion
    schedule: 1h
    batch_size: 1000
    max_batches: 10
    max_duration: 1m
    dry_run: false
    raw: 30d                    # 0 keeps raw forever; mo/y are calendar units
    aggregated: 365d            # 0 keeps aggregates forever
  aggregation:
    enabled: false
    schedule: 5m
    batch_size: 1000
    max_batches: 10
    max_duration: 1m
    overlap: 15m
  storage:
    backend: postgres
    table_prefix: timeseries
    partitioning:
      enabled: false
      interval: 1d
      precreate: 7
  cardinality:
    max_series_per_metric: 100000
    max_dimensions: 10
    max_values_per_dimension: 10000
    overflow: drop              # drop|hash|overflow_bucket
  privacy:
    hash_only: false
    store_value_text: false
    max_value_length: 2048
    redact_patterns: []         # Go-compatible regular expressions
  metrics: []
```

Metric `source_kind` accepts `keyword`, `metatag`, `object_attribute`,
`webobject`, `httpinfo`, `netinfo`, `screenshot`, `file`, `information_seed`,
`information_seed_candidate`, `source_discovery`, `entity_membership`,
`object_correlation`, `correlation_rule`, or `custom`. A metatag selector must
contain `metatag_name`. An `object_attribute` selector must contain
`attribute_key` and its `object_type` must be `webobject`, `httpinfo`, or
`netinfo`; `object_type` is rejected for other source kinds.

Selectors, timestamp selectors, and dimension selectors are open JSON/YAML
objects. This keeps extraction paths declarative rather than embedding crawler
domain fields in the configuration model. Every dimension requires a unique,
non-empty `key` and a non-empty `selector`.

A metric may override any default. `event_at` and `source_timestamp` metrics
must provide `timestamp_selector`. Numeric aggregates (`sum`, `average`, `min`,
`max`, and percentiles) require `integer`, `decimal`, `duration`, or `count` values.
Boolean and JSON values support counting/distinct counting only; strings also
support first/last. Metric keys must be non-empty and unique.

Privacy and cardinality can be overridden per metric. Retention can also be
overridden per metric with `retention.raw` and/or `retention.aggregated`; an
omitted or empty value inherits the global window, while `"0"` keeps that family
forever. Retention windows accept `ns`, `us`, `µs`, `ms`, `s`, `m`, `h`, `d`,
`w`, `mo`, and `y`. Fixed windows preserve the Go duration grammar, including
composites (`1h30m`) and fractions (`1.5h`), extended with `d` and `w`. Calendar
windows are integer `y`/`mo` compositions (`1y6mo`) and cannot be mixed with
fixed units; they are capped at 100 years (1200 months). `mo` and `y` use UTC
calendar arithmetic with end-of-month clamping (31 March minus one month is
28 February, or 29 February in a leap year). `hash_only: true` cannot be
combined with `store_value_text: true`; regular expressions are compiled at
configuration validation time. Limits are bounded to prevent unbounded series,
dimension, or value growth.

Automatic retention is disabled by default. When enabled, the Events master
runs a bounded pass on `retention.schedule`. The scheduler captures its
configuration at process startup; change retention settings and restart the
Events service to apply them. Raw deletion participates in the same
transactional cardinality accounting as observation insertion, so expired
observations release series and dimension-value capacity. With aggregation
enabled, raw pruning never advances past the durable aggregation checkpoint
minus `aggregation.overlap`; without an aggregation checkpoint the raw pass is
skipped. Aggregate pruning is independent and never removes unexpired buckets.
A metric that has lost raw history to retention is omitted from an explicit
aggregate rebuild that starts before its retention watermark, preventing
aggregates from being recomputed from incomplete data. The default
`max_dimensions: 0` is treated as "inherit the built-in default (10)" for
configured metrics, not as unlimited.

The aggregation `overlap` duration controls how far an incremental run rewinds its durable checkpoint to include late observations. The events scheduler runs only when both top-level time-series and aggregation switches are enabled. Configuration metrics are declarative runtime input; registration uses `database.UpsertTimeSeriesMetric`, and the crawler startup/reload path calls `database.SyncConfiguredTimeSeriesMetrics` to synchronize YAML metrics into `TimeSeriesMetrics`, including the effective retention and cardinality policy. See [Time-series observations and aggregates](timeseries.md) for the complete delivered workflow and schema-valid examples.

## Per-source certificate acceptance

`crawling_config.accept_insecure_certs` is a source-document option, not a global
`crawler` setting. It is a strict boolean that defaults to `false`: omitting it
or setting it explicitly to `false` keeps browser TLS certificate enforcement
enabled. Setting it to `true` requests the standard W3C WebDriver
`acceptInsecureCerts` capability for that source's browser session only.
Malformed values such as `null`, strings, numbers, arrays or objects are
rejected. The exception is session-wide for that source and can apply to any
destination visited in its browser session, including redirects and discovered
links. Supported browser families are Chrome, Chromium and Firefox. See
[Sources](../sources.md#accept_insecure_certs) for the full behaviour matrix,
browser-session isolation guarantees, certificate evidence and failed-navigation
diagnostics.
