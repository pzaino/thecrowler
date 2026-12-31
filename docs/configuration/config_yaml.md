# Understanding the config.yaml file

* [Introduction](#introduction)
* [The database section](#the-database-section)
* [The crawler section](#the-crawler-section)
* [The image_storage and file_storage sections](#the-image_storage-and-file_storage-sections)
* [Loading the configuration](#loading-the-configuration)
* [Reloading the configuration](#reloading-the-configuration)
* [Adding configuration validation in VSCode](#adding-configuration-validation-in-vscode)
* [Example of working config](#example-of-working-config)

## legend

|  Symbol means choice: a|b means a OR b

[] Means Optional: \[a\] means a is optional

## Introduction

The config.yaml file is used to configure the CROWler and the API. It should be
placed in the root directory of the repository.

The CROWler support a "dynamic" configuration, which means that you can use ENV
variables in the config.yaml file. This is useful when you want to use the same
config.yaml file in different environments or when you don't want to hardcode
sensitive data in the config.yaml file.

The CROWler configuration supports also an `include` directive, which allows you
to include another yaml file in the config.yaml file. This is useful when you
want to split the configuration in multiple files.
**Please note:** if you use multiple configuration files, ensure they all get copied
in the Docker image!

The config.yaml file is divided in sections, each section configures a specific
component of the CROWler.

### Agent rollout guard flags

The top-level `agent` section contains compatibility-preserving rollout flags:

```yaml
agent:
  identity_enforcement: false
  contract_enforcement: false
  memory_runtime: false
```

These defaults are intentionally `false` to avoid breaking existing legacy `jobs`-only agent configs while identity-enabled runtime features are rolled out.

**Please note:** You must create your config.yaml file before building the Docker
image! If you don't do this, the CROWler will not work.

For a detailed and up-to-date reference to the config.yam available options,
please have a look at the [config reference](./config_reference.md), or
you can have a look at the [config schema](../schemas/crowler-config-schema.json).

The config.yaml file should look like this:

```yaml
remote:                      # Optional, this is the remote configuration section, here you can configure the remote CROWler API to be used to download the actual configuration
  type: ""                   # Required, this is the type of the remote configuration API
  host: localhost            # Required, this is the IP of the remote configuration API
  port: 8080                 # Required, this is the port of the remote configuration API
  token: ${TOKEN}            # Optional, this is the token to use to authenticate to the remote configuration API
  secret: ${SECRET}          # Optional, this is the secret to use to authenticate to the remote configuration API
  region: ${REGION}          # Optional, this is the region of the remote configuration API
  timeout: 10                # Optional, this is the timeout for the remote configuration API
  sslmode: "enable|disable"  # Optional, this is the SSL mode for the remote configuration API
```

Or like this:

```yaml
database:
  type: postgres
  host: ${POSTGRES_DB_HOST}
  port: 5432
  user: ${CROWLER_DB_USER}
  password: ${CROWLER_DB_PASSWORD}
  dbname: SitesIndex
  sslmode: disable

crawler:                     # This is the CROWler Engine's crawler configuration section
  workers: 5                 # Required, this is the number of workers the crawler will use
  max_depth: 1               # Optional, this is the maximum depth the crawler will reach (0 for no limit)
  max_links: 0               # Optional, maximum successfully collected pages per source crawl attempt, including the initial page (0 = unlimited)
  delay: "2"                 # Optional, this is the delay between two requests (this is important to avoid being banned by the target website, you can also use remote(x,y) to use a random delay between x and y seconds)
  cdp_delay: 100             # Optional, delay in milliseconds applied before each CDP request
  timeout: 10                # Optional, this is the timeout for a request
  maintenance: 60            # Optional, this is the time between two maintenance operations (in seconds)
  interval: 10               # Optional, this is the time before start executing action rules on a just fetched page (this is useful for slow websites)
  source_screenshot: true    # Optional, this is the flag to enable or disable the source screenshot for the source URL
  full_site_screenshot: true # Optional, this is the flag to enable or disable the screenshots for the entire site (not just the source URL)
  max_sources: 4             # Optional, this is the maximum number of sources to be crawled per engine
  delay: random(random(1,2), random(3,5)) # Optional, this is the delay between two requests (this is important to avoid being banned by the target website, you can also use remote(x,y) to use a random delay between x and y seconds)
  browsing_mode: "headless|normal" # Optional, this is the browsing mode for the crawler (headless or normal)
  max_retries: 3             # Optional, this is the maximum number of retries for a request
  max_requests: 10           # Optional, this is the maximum number of requests for a source
  check_for_robots: false    # Optional and opt-in, retrieve and apply the origin's robots.txt through the leased VDI before crawling
  change_useragent: never    # Optional, existing policy values: always | never | on_start
  browser_setup_policy: always # Optional: always | on_session_start; generic setup once per WebDriver session with on_session_start
  collect_html: true         # Optional, this is the flag to enable or disable the collection of the HTML content
  collect_images: true       # Optional, this is the flag to enable or disable the collection of the images
  collect_files: true        # Optional, this is the flag to enable or disable the collection of the files
  collect_content: true      # Optional, this is the flag to enable or disable the collection of the content
  collect_keywords: true     # Optional, this is the flag to enable or disable the collection of the keywords
  collect_metatags: true     # Optional, this is the flag to enable or disable the collection of the metatags
  control:                   # This section allow you to configure the CROWler's Engine Control API
    host: localhost          # Optional, this is the IP of the control API
    port: 8080               # Optional, this is the port of the control API
    sslmode: disable         # Optional, this is the SSL mode for the control API
    cert_file: ""            # Optional, this is the SSL certificate for the control API
    key_file: ""             # Optional, this is the SSL key for the control API
    timeout: 10              # Optional, this is the timeout for the control API
    rate_limit: 10           # Optional, this is the rate limit for the control API
    readheader_timeout: 10   # Optional, this is the read header timeout for the control API
    write_timeout: 10        # Optional, this is the write timeout for the control API

image_storage:
  type: local                # Required, this is the type of the image storage API
  path: /images              # Required, this is the path of the image storage API
  host: localhost            # Optional, this is the IP of the image storage API
  port: 8080                 # Optional, this is the port of the image storage API
  token: ${TOKEN}            # Optional, this is the token to use to authenticate to the image storage API
  secret: ${SECRET}          # Optional, this is the secret to use to authenticate to the image storage API
  region: ${REGION}          # Optional, this is the region of the image storage API
  timeout: 10                # Optional, this is the timeout for the image storage API

file_storage:
  # This is identical to image_storage, however it applies to files and web objects (not to images!)

api:                         # This is the API configuration (this is the General/Search API)
  port: 8080                 # Required, this is the port of the API
  host: 0.0.0.0              # Required, this is the IP of the API
  timeout: 10                # Optional, this is the timeout for the API
  rate_limit: 10             # Optional, this is the rate limit for the API
  readheader_timeout: 10     # Optional, this is the read header timeout for the API
  write_timeout: 10          # Optional, this is the write timeout for the API
  read_timeout: 10           # Optional, this is the read timeout for the API
  ssl_mode: "enable|disable" # Optional, this is the SSL mode for the API
  cert_file: ""              # Optional, this is the SSL certificate for the API
  key_file: ""               # Optional, this is the SSL key for the API
  enable_console: true       # Optional, this (if set to true) will enable the extra end points for adding and removing sources etc.
  plugins:
    enabled: false           # Optional, enable API plugins and route registration
    timeout: 30              # Optional, per-plugin execution timeout in seconds
    allow: []                # Optional, explicit API plugin allowlist; omitted or empty denies all (use ["*"] to authorize all eligible plugins)

vdi:                         # This is the VDI configuration (Selenium/browser container(s) and optional sticky-session data plane)
  - name: thecrowler_vdi_1   # Optional, This field allow you to specify a name for the VDI container
    location: AWS_EU_WEST_1  # Optional, This field allow you to specify the location of the VDI container
    type: chrome             # Required, this is the type of the Selenium container
    port: 4444               # Required, this is the port of the Selenium container
    headless: true           # Optional, if true the Selenium container will run in headless mode (not recommended)
    host: ${SELENIUM_HOST}   # required, this is the IP of the Selenium container
    proxy_url: ""            # Optional and if populated will configure the proxy for the selenium container
    download_path: /app/data # Optional, this is the download path for the VDI container, this path is used to store temporarily the downloaded files

  - type: chrome             # This configure ANOTHER instance of the Selenium container (useful for parallel crawling)
    port: 4445               # Required, this is the port of the Selenium container
    headless: true           # Optional, if true the Selenium container will run in headless mode (not recommended)
    host: localhost          # required, this is the IP of the Selenium container
    proxy_url: ""            # Optional and if populated will configure the proxy for the selenium container
                             # YES you can use different proxies, the CROWler is not a toy ;)
                             # Note: if you use or need a single Selenium container, you can remove this second section!

network_info:
  dns:
    enabled: true            # Enables DNS information gathering (recursive and authoritative)
    delay: 1                 # Delay between two requests
    timeout: 60              # Timeout for a request
  whois:
    enabled: true            # Enables WHOIS information gathering
    timeout: 60              # Timeout for a request
  httpinfo:
    enabled: true            # Enables HTTP information gathering
    timeout: 60              # Timeout for a request
    ssl_discovery: true      # Enables SSL information gathering
  service_scout:
    enabled: true            # Enables service discovery (this is a network scanner, use with caution!)
    timeout: 60              # Timeout for a request
    idle_scan: true          # Enables idle scan (this is a network scanner, use with caution!)
      host: ""               # The host to use for the idle scan
      port: "80"             # The host port to use for the idle scan
    ping_scan: true          # Enables ping scan (this is a network scanner, use with caution!)
    connect_scan: true       # Enables connect scan (this is a network scanner, use with caution!)
    syn_scan: true           # Enables syn scan (this is a network scanner, use with caution!)
    udp_scan: true           # Enables udp scan (this is a network scanner, use with caution!)
    no_dns_resolution: true  # Disables DNS resolution (this is a network scanner, use with caution!)
    service_detection: true  # Enables service detection (this is a network scanner, use with caution!)
    service_db: ""           # The service database to use for the service detection
    os_finger_print: true    # Enables OS finger print (this is a network scanner, use with caution!)
    aggressive_scan: true    # Enables aggressive scan (this is a network scanner, use with caution!)
    script_scan: true        # Enables script scan (this is a network scanner, use with caution!)
      - default
      - vuln
    excluded_hosts:          # A list of hosts to NEVER scan (the list of host to scan is automatically generated by the DNS, Whois and NetInfo modules, this list here allows to specify IPs that should never be scanned)
      - 192.168.101.1
    timing_template: "T3"    # The timing template to use for the scan
    host_timeout: "60"       # The host timeout for the scan, this is expressed as a string so you can use the expterpreter to specify the time
    min_rate: "10"           # The minimum rate for the scan, this is expressed as a string so you can use the expterpreter to specify the rate
    max_retries: "100"       # The maximum number of retries for the scan, this is expressed as a string so you can use the expterpreter to specify the number
    source_port: "80"        # The source port for the scan, this is expressed as a string so you can use the expterpreter to specify the port
    interface: "eth0"        # The interface to use for the scan
    spoof_ip: "10.10.10.10"  # The IP to spoof for the scan
    randomize_hosts: true    # Randomize the hosts to scan
    data_length: 10          # The data length for the scan, this is expressed as a string so you can use the expterpreter to specify the length
    delay: "1"               # The delay for the scan, this is expressed as a string so you can use the expterpreter to specify the delay
    mtu_discovery: true      # Enable the MTU discovery
    scan_flags: "SYN"        # The scan flags to use for the scan
    ip_fragment: true        # Enable the IP fragment
    max_port_number: 65535   # The maximum port number to scan
    max_parallelism: 10      # The maximum parallelism for the scan
    dns_servers:             # The DNS servers to use for the scan
      - 1.1.1.1
    proxies:                 # The proxies to use for the scan
      - "http://proxy1:8080"
      - "http://proxy2:8080"

  geo_localization:
    enabled: false           # Enables geo localization information gathering
    type: "local|remote"     # The type of the geo localization service (for local it uses maxmind, for remote it uses an IP2Location API)
    path: ""                 # The path to the geo localization database (for maxmind)
    timeout: 60              # Timeout for a request
    host: ""                 # The geo localization service host (if they are remote)
    port: "80"               # The geo localization service port (if they are remote)
    region: ""               # The region of the geo localization service (if they are remote)
    token: ""                # The token to use to authenticate to the geo localization service (if they are remote)
    secret: ""               # The secret to use to authenticate to the geo localization service (if they are remote)

rulesets:
  - type: "local|remote"     # The type of the ruleset distribution (local or remote)
    path: ""                 # The path to the ruleset file
    timeout: 60              # Timeout for a request
    host: ""                 # The ruleset distribution host (if they are remote)
    port: "80"               # The ruleset distribution port (if they are remote)
    region: ""               # The region of the ruleset distribution (if they are remote)
    token: ""                # The token to use to authenticate to the ruleset distribution (if they are remote)
    secret: ""               # The secret to use to authenticate to the ruleset distribution (if they are remote)
  - type: "local|remote"     # YES you can use multiple rulesets, and YES mix of local and remote too!
    path: ""                 # The path to the ruleset file
    timeout: 60              # Timeout for a request
    host: ""                 # The ruleset distribution host (if they are remote)
    port: "80"               # The ruleset distribution port (if they are remote)
    region: ""               # The region of the ruleset distribution (if they are remote)
    token: ""                # The token to use to authenticate to the ruleset distribution (if they are remote)
    secret: ""               # The secret to use to authenticate to the ruleset distribution (if they are remote)

debug_level: 0               # Optional, this is the debug level (0 for no debug, 1 or more for debug, the higher the number the more verbose the output will be)
```

The sections are:

* The remote section configures the remote configuration API
  (if you use the remote section then please do NOT use the other sections!)
  (if you use the other sections, then please do NOT use the remote section!)
* The database section configures the database
* The crawler section configures the crawler
* The image_storage_api section configures the image storage API
* The file_storage_api section configures the file storage API (downloaded files and/or web objects)
* The API section configures the API
* The `vdi` section configures the VDI container(s), including the optional trusted microproxy sticky-session profile
* The network_info section configures the network information gathering
* The rulesets section configures the rulesets that will be loaded on the specific CROWler engine
* The debug_level section configures the debug level

### Browser setup policy

`crawler.browser_setup_policy` controls how often the generic browser-session
setup runs. The generic setup is the initial blank-page navigation plus the
optional GPU patch and browser reinforcement; it is not the whole page
preparation path.

| Value | Behaviour |
| --- | --- |
| `always` (default) | Preserve the historical behaviour: run generic setup before every page. |
| `on_session_start` | Run generic setup once for each live WebDriver session and reuse the prepared session for later pages. A replacement WebDriver session receives fresh setup. |

Omitted, empty or unrecognized values preserve `always`. Failed setup is never
recorded as completed, so the next page retries it.

`on_session_start` does **not** skip page-specific preparation. User-Agent
refresh, URL blocking, cookie reset policy, XHR collection and the guarded
same-origin warm-up keep their existing per-page behaviour. Sticky-session
rotation and proxy selection are independent of this setting.

A source can override both policies through `custom.crawler`:

```yaml
custom:
  crawler:
    change_useragent: never
    browser_setup_policy: on_session_start
```

`custom.crawler.change_useragent` exposes the existing `always` / `never` /
`on_start` policy per source without changing its historical rotation
semantics. The source override does not modify the process-global configuration
or any other source. For `custom.crawler.browser_setup_policy`, omitting the key
inherits the global value; an explicit empty or unrecognized value restores the
historical `always` behaviour.

## The database section

The database section configures the database. It should look like this:

```yaml
database:
  host: localhost
  port: 5432
  user: ${POSTGRES_USER}
  password: ${POSTGRES_PASSWORD}
  dbname: SitesIndex
```

* host is the database host name or IP
* port is the database port
* user is the database user
* password is the database password
* dbname is the database name (by default SitesIndex).
* You can use ENV variables in the config.yaml file as in the example above, you can name the variables as you wish. If you want to use ENV variables remember to put them between `${}` like this `${POSTGRES_USER}`.

## The crawler section

The crawler section configures the crawler. It should look like this:

```yaml
crawler:
  workers: 5
  depth: 1
  delay: 2
  interval: 10
  timeout: 10
  maintenance: 60
```

* workers is the number of workers the crawler engine will use
* depth is the maximum depth the crawler will reach
* delay is the delay between two requests
* interval is the time before start executing action rules on a just fetched page (this is useful for slow websites)
* timeout is the timeout for a request and maintenance is the time
between two maintenance operations.
* maintenance is the time between two maintenance operations (in minutes). Keep in mind that DB maintenance is done only if there aren't active crawling operations. So, if you set maintenance to 1 hour and you have a crawling operation that lasts 2 hours, the DB maintenance will be done after the crawling operation is finished.

### Robots Exclusion Protocol

`check_for_robots` is disabled by default. When enabled, the engine retrieves
`/robots.txt` from each HTTP(S) source origin through the VDI session it already
leased for that source, before the first target navigation. The file is parsed
locally and the resulting valid rules become the final local admission check
for crawl targets (after `restricted`, `unwanted_urls`, execution-plan URL
filters and the other existing exclusions). Deliberate browser navigation is
checked against the effective browser request target, including dot-segment
resolution, while the original discovered URL is retained as data. Disallowed
links remain discoverable; they are simply not navigated to.

Policy retrieval is best-effort. Missing/empty responses, confirmed 4xx
responses (including `401`, `403`, `404` and `410`) and `204`/`205` responses
are treated as a known empty policy; valid applicable `Allow`/`Disallow` rules
are enforced. `429`, `5xx`, DNS/network/connection failures, policy-specific
request timeouts, missing browser response metadata, unusable redirect chains
and corrupted, unusable, oversized or unparseable documents cause the
unavailable policy to be ignored for that crawl, so normal source collection
continues. Failed outcomes are cached per origin for the current collection and
a subsequent source collection can acquire a fresh policy. Actual crawl
cancellation, overall processing deadline exhaustion, lost/fenced ownership,
returned or quarantined VDI sessions and uncertain browser navigation preserve
the existing termination/recovery lifecycle. This best-effort handling
deliberately differs from RFC 9309 section 2.3.1.4 conservative denial for
unreachable `robots.txt` and does not claim full RFC 9309 compliance for
unreachable-policy cases.

```yaml
crawler:
  check_for_robots: true
```

The global value can be overridden per source with
`crawling_config.check_for_robots`; an omitted source key inherits the global
value, while an explicit `true` or `false` overrides it. See
[Sources](../sources.md#robots-exclusion-protocol-opt-in) for the full
operational contract and limitations.

## The image_storage and file_storage sections

The image_storage_api section configures the image storage API. It should look
like this:

```yaml
image_storage_api:
  type: local
  path: /images
  host: localhost
  port: 8080
  token: ${TOKEN}
  secret: ${SECRET}
  region: ${REGION}
  timeout: 10
```

**type:**

is the type of the image storage API.

* local means that we'll use the local disc as images storage. This is the
default value.
* s3 means that we'll use AWS S3 as images storage.
* api means that we'll use an API as images storage.

**path:**

* If we selected local storage then it's the path where the images will
be stored.
* If we selected S3 storage then it's the bucket name.
* If we selected the API storage then it's the API URL.

**token:**

* If we selected the API storage then it's the token to use to authenticate
to the API.
* If we selected the S3 storage then it's the AWS access key.
* If we selected local storage then it's ignored.

**secret:**

* If we selected the API storage then it's the secret to use to
authenticate to the API.
* If we selected the S3 storage then it's the AWS secret key.
* If we selected local storage then it's ignored.

**region:**

* If we selected the API storage then it's ignored.
* If we selected the S3 storage then it's the AWS region.
* If we selected local storage then it's ignored.

**timeout:**

is the timeout for the image storage API. It's expressed in seconds.

## Loading the configuration

The CROWler will load the configuration from the config.yaml file in the
current path if no cli arguments are provided.

If you wish to place your config.yaml file in a different location, you can
then tell the crowler and the API where to find it by using the `--config`
argument.

## Reloading the configuration

Regardless of where you've stored your configuration, locally or remotely, you
can reload the configuration by sending a `SIGHUP` signal to the CROWler.

When a `SIGHUP` signal is received, the CROWler will reload the configuration AFTER
the current crawling operations are completed.

## Per-VDI microproxy sticky sessions

Sticky-session configuration has two layers:

1. **Operator VDI configuration** declares the normal browser listener, an
   optional default/standby sticky profile, and an optional allowlist of
   additional complete profiles that a source may select.
2. **A Source document** may explicitly request sticky rotation, replace the
   profile with an approved complete profile, or choose a conventional/direct
   proxy for its own crawl.

The VDI listener is an ordinary proxy unless configuration explicitly matches a
sticky profile. Do not infer sticky mode from a port number (`8080` is not
automatically rotating and `8081` is not automatically sticky).

```yaml
vdi:
  - name: vdi-1
    type: chrome
    host: selenium-vdi1
    port: 4444
    # Normal sources use this listener. When it equals the sticky listener
    # below, ordinary browser-backed sources inherit sticky mode; when it is
    # different, the sticky profile is a standby opt-in.
    proxy_url: "http://microproxy-vdi1:8080"
    sticky_session:
      # Sticky downstream listener used by the browser.
      proxy_url: "http://microproxy-vdi1:8081"
      # Data-plane API origin used by the engine-direct fallback.
      api_url: "http://microproxy-vdi1:8094"
      # Optional data-plane origin as seen from Chrome inside the VDI.
      vdi_api_url: "http://127.0.0.1:8094"
      # Name of the ENGINE environment variable holding the bearer token.
      token_env: "MICROPROXY_VDI1_SESSION_API_KEY"
      # Exact provider the rotate response must report.
      provider: "residential-sticky"
    # Optional operator-approved profiles a source may select. Each profile
    # must be complete and use a distinct sticky listener.
    approved_sticky_profiles:
      - proxy_url: "http://microproxy-vdi1:8091"
        api_url: "http://microproxy-vdi1:8095"
        vdi_api_url: "http://127.0.0.1:8095"
        token_env: "MICROPROXY_VDI1_ALT_SESSION_API_KEY"
        provider: "residential-sticky-alt"
```

The four original `sticky_session` fields are required together when a profile
is present. An absent profile (or an empty `sticky_session: {}` object, which
the runtime treats as absent) is valid. `vdi_api_url` is optional.
Chrome/Chromium first rotate through a temporary browser using `vdi_api_url`
when set, otherwise `api_url`; Firefox and eligible CDP failures use the
engine-direct `api_url`. `proxy_url`, `api_url` and `vdi_api_url` must be
absolute `http` or `https` origins with a host and explicit port, without
credentials, a path, a query or a fragment. Firefox VDIs support HTTP sticky
listeners but not HTTPS; a Firefox/HTTPS combination is rejected before
rotation.

### Global default, standby and source selection

The effective sticky decision is made once per crawl:

- If `vdi[].proxy_url` selects the same listener as `vdi[].sticky_session`,
  ordinary browser-backed sources inherit sticky mode and rotate once.
- If `vdi[].proxy_url` is a different listener, the profile is a standby. It is
  used only when the source explicitly requests sticky with
  `crawling_config.sticky_session: true` or selects the known sticky listener
  with an explicit proxy.
- `crawling_config.sticky_session: true` requires a complete effective profile
  and rejects a conflicting explicit source proxy.
- `crawling_config.sticky_session: false` disables inherited sticky mode. If the
  effective proxy would still be a known sticky listener, validation fails; use
  a conventional or direct proxy instead.
- Omitted inherits the effective global decision. A source that selects a
  configured sticky listener through an ordinary proxy override rotates rather
  than browsing that listener unrotated.

A source may select a complete approved profile even when the global VDI has no
sticky default:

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

`custom.vdi` is matched positionally against the configured VDI list. A
`sticky_session` object is a **complete replacement**, not a field-level merge.
It must exactly match the VDI's `sticky_session` default or one entry in
`approved_sticky_profiles`; otherwise the source fails before any management
request or browser creation. The allowlist is operator-only and is never copied
from a source document. This prevents a source author from selecting an
arbitrary engine environment variable or sending a bearer token to an
attacker-controlled management origin.

A source may also replace a sticky default with a conventional or direct proxy
for its own crawl. That source does not rotate. The process-wide configuration
and other sources are never mutated.

Proxy and approved sticky-profile overrides do not change the physical VDI
assignment. The pool-leased VDI's `name`, `host`, `port`, effective `sslmode`
scheme and browser `type` remain authoritative; a source-level
`custom.vdi[].host`, `port`, `sslmode` or `type` that differs is rejected before
rotation or WebDriver creation. An equivalent hostname case/whitespace is
accepted for the crawl and replaced by the leased value in the effective
session; the stored source document is not rewritten. The `sslmode` decision
mirrors the launcher: exact-case `enable` means HTTPS and every other value
means HTTP.

The legacy `service_type`, `path` and `driver_path` fields still merge for
compatibility (`use_service` is not merged), but none of them is used by the
pooled remote WebDriver launch and cannot redirect it.

`127.0.0.1` in `vdi_api_url` means the Chrome/VDI network namespace, not the
engine or necessarily the Docker host. When Selenium and microproxy are in
isolated containers, use a private hostname or network mapping reachable from
Chrome. `vdi_api_url` and `api_url` must address the same live microproxy
process; idempotency is process-local.
`token_env` must be a valid environment-variable name; it is not the token
value. Write the literal variable name. Do **not** use `${...}` interpolation
for `token_env`: configuration interpolation would replace it with the secret
itself. The token belongs in the engine's environment (or deployment secret
mechanism), and microproxy has its own independent
`MICROPROXY_SESSION_API_KEY` setting.

Change or remove a `sticky_session` profile or approved profile with a service
restart. The configuration reload path can retain existing VDI pool slots, so a
reload is not a reliable way to retire an old trusted profile.

The browser must be able to reach the sticky listener. The engine must be able
to reach the data-plane API. Publish the API only on a private network and use a
distinct token per VDI. A source cannot add, remove or redirect an operator
profile, and it cannot introduce a new `token_env`; it can only select an
already approved profile or the VDI default.

The supported deployment topology is one microproxy data-plane process per VDI.
Because a VDI lease is exclusive, only one source crawl at a time can rotate and
use that process. Aliasing several VDIs to one microproxy process is not
supported in 2.3.1 because those VDIs would share and rotate one sticky
identity.

Rotation changes the upstream sticky-session identifier. It does not guarantee a
different public IP. See [Sticky sessions and per-source proxies](../sticky-sessions.md)
for the complete operational contract, troubleshooting and limitations.

## VDI slot quarantine and recovery

The VDI pool tracks every slot explicitly as `available`, `leased`,
`quarantined`, `recovering` or `disabled`. Leases carry an owner identity and
generation, so an outdated release, cleanup or compatibility call cannot free a
slot that has already been handed to another crawl.

A browser session is returned to the available pool only when its termination
is proven, or when the remote session is confirmed already ended. If
`Close`/`Quit` fails with an ambiguous transport error, or a navigation timeout
leaves an outstanding remote command, the engine withholds the slot and logs a
quarantine reason. It does not hand that browser to another crawl, and it issues
no further WebDriver or CDP commands to a quarantined or unsettled session
(including deferred robots-policy cleanup, logging and screenshots).

When an outstanding browser command has a completion handle, the pool starts a
bounded single recovery worker per quarantined slot. Recovery waits for that
command to finish before terminating the old session. A slot becomes available
again only after verified termination; a recovery timeout or unverified result
leaves the slot quarantined with the failure reason and never makes it
reusable. If no completion handle exists (for example a worker panicked or an
unverified transport failure), the slot stays quarantined until an operator or
the deployment lifecycle replaces it.

Waiting for a VDI is bounded by the engine acquisition timeout, the source's
processing timeout and any active source-claim expiry, and a fenced or expired
claim is revalidated before and after the wait. Acquisition fails promptly with
a typed reason when no configured VDI matches the engine's `crawler.engine[].vdi_name` allow
list, when every eligible slot is quarantined or disabled, or when the wait
deadline expires. VDIs assigned to other engines are never consumed.

Pipeline reports expose the current `pipeline_stage` and `vdi_state` alongside
the existing status fields, and the heartbeat includes a `vdi_pool` snapshot.
Waiting for a VDI is a normal active stage: stale reporting never marks it as
`Stale-Processing`, never mutates `DetectedState` and never cancels a crawl.
Stale execution detection remains a separate execution-fence decision. The
engine also exports VDI slot and acquisition counters through Prometheus when
metrics are enabled.

For an operator, a persistently quarantined slot reduces capacity until it is
recovered automatically through verified termination or by the deployment's
normal pool/container lifecycle. For a Compose deployment, identify the
affected VDI from the heartbeat `vdi_pool` snapshot or quarantine logs and
restart its container (and any per-VDI microproxy process) during a maintenance
window, then restart the engine worker that owned it. For orchestrated
deployments, replace the affected VDI instance through the orchestrator's
normal reconciliation path. Do not point another engine at the same Selenium
endpoint while the old session may still be alive, and do not reuse a
quarantined slot manually. Quarantine logs and snapshots contain a reason
category and safe ownership metadata, not credentials, sticky tokens or page
content.

## Adding configuration validation in VSCode

To add the CROWler configuration validation in VSCode, you can use the
following extension:

* YAML Language Support by Red Hat

Install the extension above on your Visual Studio Code.

Then open (or create) your VS Code settings.json file (in your .vscode
directory) and add the following:

```json
"yaml.schemas": {
    "./schemas/crowler-config-schema.json": ["config.y*ml", "*-config.y*ml"],
}
```

This will ensure that every file called config.yaml (or .yml), or *-config.yaml
(or .yml) will be validated against the schema file.

This will help you a lot when editing your config.yaml file.

## Example of working config

**Please Note**: The following config.yaml uses few ENV variables, so pay attention to them and set them with your own values before running your docker-rebuild.sh

```yaml
database:
  type: postgres
  host: ${POSTGRES_DB_HOST}
  port: 5432
  user: ${CROWLER_DB_USER}
  password: ${CROWLER_DB_PASSWORD}
  dbname: ${POSTGRES_DB_NAME}
  sslmode: ${POSTGRES_SSL_MODE}

crawler:
  workers: 5
  depth: 1
  delay: random(random(1,2), random(3,5))
  interval: random(1,2)
  timeout: 10
  maintenance: 60
  source_screenshot: true

image_storage:
  type: local
  path: /app/data

api:
  port: 8080
  host: 0.0.0.0
  timeout: 10
  enable_console: true
  return_404: false

vdi:
  - type: chrome
    path: ""
    port: 4444
    headless: false
    host: ${SELENIUM_HOST}
    sslmode: disable
    use_service: false
    # Optional trusted microproxy sticky-session profile (see the section above).
    # sticky_session:
    #   proxy_url: "http://microproxy-vdi1:8081"
    #   api_url: "http://microproxy-vdi1:8094"
    #   vdi_api_url: "http://127.0.0.1:8094"
    #   token_env: "MICROPROXY_VDI1_SESSION_API_KEY"
    #   provider: "residential-sticky"
    # approved_sticky_profiles:
    #   - proxy_url: "http://microproxy-vdi1:8091"
    #     api_url: "http://microproxy-vdi1:8095"
    #     token_env: "MICROPROXY_VDI1_ALT_SESSION_API_KEY"
    #     provider: "residential-sticky-alt"

network_info:
  dns:
    enabled: true
    timeout: 10
  whois:
    enabled: true
    timeout: 10
  netlookup:
    enabled: true
    timeout: 10
  httpinfo:
    enabled: true
    timeout: 10
    ssl_discovery: true
  service_scout:
    enabled: true
    timeout: 600

debug_level: 0
```

The above configuration has been tested with the docker images we provide with this repo.

## Time-series configuration

Time-series metric extraction is configured with the optional top-level
`timeseries` section. The section defaults to `enabled: false` and has no
crawler or database side effects by itself. See the
[configuration reference](./config_reference.md#timeseries) for all source
kinds, enums, validation rules, privacy controls, and cardinality limits.

A minimal deployment-specific metric looks like this:

```yaml
timeseries:
  enabled: false
  metrics:
    - key: example_response_duration
      enabled: true
      source_kind: object_attribute
      object_type: httpinfo
      selector:
        attribute_key: response_duration
      value_type: duration
      aggregates: [count, average, p95]
      time_basis: source_timestamp
      timestamp_selector:
        path: captured_at
      dimensions:
        - key: response_class
          selector:
            path: status_class
```

The example remains globally disabled and is illustrative only; the default
configuration does not seed domain-specific production metrics. If a metric
does not specify `failure_policy`, it inherits `log_skip`. `fail_indexing` propagates an emitter error through the indexing transaction; `log`,
`skip`, and the default `log_skip` keep indexing non-fatal.

Scheduled retention is separately opt-in through `timeseries.retention.enabled`
and defaults to `false`, so upgrading does not delete history. Global raw and
aggregate windows default to `30d` and `365d`; a metric can override either with
`retention.raw` and `retention.aggregated`. `0` keeps a family forever, and
`mo`/`y` use UTC calendar arithmetic. See the
[retention hardening note](../time-series/timeseries-retention-hardening.md) for
the checkpoint, watermark, and aggregate-integrity rules.

For a complete workflow, safe examples, emitter timing, registration boundary, aggregation, reaggregation, retention, and API queries, see [Time-series observations and aggregates](timeseries.md). All files under [`examples/timeseries/`](../examples/timeseries/) are examples rather than built-in behavior.

## API authentication and authorization

Both `api` and `events` support the same `auth` configuration model so horizontally scaled replicas validate the same bearer tokens and consult the shared PostgreSQL revocation table. Leave `enabled: false` to preserve unauthenticated deployments.

```yaml
api:
  auth:
    enabled: true
    mode: hybrid # local, oidc, hybrid, or disabled
    issuer: crowler
    audience: crowler-api
    hmac_secret: ${CROWLER_AUTH_HMAC_SECRET}
    token_ttl: 3600
    local:
      enabled: true
    external:
      enabled: true
      issuer: https://issuer.example.com/
      jwks_url: https://issuer.example.com/.well-known/jwks.json
      audience: crowler-api

events:
  auth:
    enabled: true
    mode: hybrid
    issuer: crowler
    audience: crowler-events
    hmac_secret: ${CROWLER_AUTH_HMAC_SECRET}
    token_ttl: 3600
    local:
      enabled: true
```

Local users, roles, scopes, role-scope grants, user-scope grants, and token revocations are stored in PostgreSQL (`Users`, `AuthRoles`, `AuthScopes`, `UserRoles`, `UserScopes`, `RoleScopes`, and `AuthRevokedTokens`). Local passwords use Argon2id hashes. Clients obtain a local access token with `POST /v1/auth/login` and then send `Authorization: Bearer <token>` for REST requests. WebSocket clients authenticate with the same header or an `access_token` query parameter.

Authentication configuration is validated fail-closed at startup. When
`enabled: true` and `mode` is not `disabled`, the mode must be `local`,
`hybrid` or `oidc`; `issuer`, `audience` and a positive `token_ttl` are
required, and `hmac_secret` must contain at least 32 bytes and must not be a
placeholder such as `change-me` or `test-secret`. There is no built-in
fallback signing secret. Setting `external.enabled: true` additionally
requires `external.issuer`, `external.jwks_url` and `external.audience`.

Bearer tokens are validated as HS256 tokens with mandatory `sub`, `iss`, `jti`,
`exp`, `iat` and matching audience claims. Expired tokens, tokens with an
invalid signature or unsupported algorithm, tokens with `exp <= iat` or an
excessively future `iat`, and revoked tokens are rejected. Revocation checks
use the shared `AuthRevokedTokens` table; a missing or unavailable revocation
store fails closed. The API and Events middleware reload the current active
account and role/scope grants on each request, so disabled or deleted users and
revoked privileges fail closed immediately rather than waiting for token expiry.

Setting `auth.enabled: false` (or using `mode: disabled`) intentionally
preserves unauthenticated compatibility for existing deployments. Such
deployments must restrict the API, Events and console services to a trusted
network; they must not be exposed directly to the public Internet.

## API plugin allowlist

API plugin route registration is disabled by default and remains fail-closed
when `api.plugins.enabled` is true but `api.plugins.allow` is omitted or empty.
Use the literal `"*"` to explicitly authorize all currently installed,
otherwise eligible API plugins without enumerating every name:

```yaml
api:
  plugins:
    enabled: true
    timeout: 30
    allow: ["*"]
```

An empty or omitted `allow` list permits no API plugin routes. The wildcard
authorizes only installed API plugins that pass plugin loading and endpoint
metadata validation; it is matched literally and is not a glob or regular
expression (`"plugin_*"` matches only a plugin literally named `plugin_*`).
Named lists continue to work, entries are whitespace-trimmed, and duplicates
do not register a plugin twice. Adding wildcard authorization does not bypass
authentication, authorization, CIDR restrictions, HTTP method checks,
rate-limiting, execution timeouts or recovery middleware, and disabled plugins
remain disabled.

The canonical property is `allow`. Existing configurations using the legacy
`allowed` property continue to load. If both are present, `allowed` keeps its
historical precedence (including an explicit empty list), the lists are never
merged, and a configuration warning is logged.

API plugin endpoints must be concrete exact paths starting with `/`; root or
trailing-slash catch-all patterns, invalid route patterns, colliding routes and
explicit non-`api_plugin` plugin types are skipped rather than replacing
existing routes or crashing startup. On a `SIGHUP` reload the active API router
is rebuilt from the new configuration and loaded plugin registry, so newly
loaded plugins become routable and removed plugins, an empty allowlist or
`enabled: false` remove old plugin routes on reload. API CIDR restrictions are
also rebuilt from the reloaded configuration. The live WebSocket hub is kept
across reloads so connected clients are not dropped; `api.websocket` setting
changes require a process restart.

## MCP operator mutation policy

The `mcp` section is operator-owned. It is never populated from an agent
manifest, event payload, model output or tool argument. Read-only MCP
configurations do not need a mutation policy and remain unchanged.

The policy is disabled by default:

```yaml
mcp:
  servers: []
  mutation_policy:
    enabled: false
    policy_id: ""
    version: ""
    operations: []
```

An enabled policy must bind exactly to an enabled server and an approved
`effect: mutation` tool with `allow_mutation_proposal: true`. The alias is
derived, not configured. The following example is illustrative and does not
start a server or enable production proposal registration:

```yaml
mcp:
  servers:
    - id: approved-server
      enabled: true
      transport: stdio
      command: /opt/crowler/bin/approved-mcp-server
      allowed_agents: [agent-id]
      allowed_sources: [42]
      approved_tools:
        - name: approved_tool
          effect: mutation
          allow_mutation_proposal: true
          allowed_sources: [42]
          required_capabilities: [tool_execution]
  mutation_policy:
    enabled: true
    policy_id: operator-approved-mutations
    version: "1"
    operations:
      - server_id: approved-server
        tool_name: approved_tool
        allowed_agents: [agent-id]
        required_capabilities: [tool_execution]
        min_trust_level: trusted
        allowed_sources: [42]
        allowed_resources: []
        required_argument_fields: [source_id]
        allowed_argument_fields: [source_id]
        destructive: false
        proposal_ttl: 5m
        max_proposals_per_run: 4
        max_pending_proposals: 8
        max_input_bytes: 65536
        max_output_bytes: 65536
        require_approval: true
        execution_backend: none
        allowed_transports: [stdio]
        audit_required: true
```

`MCPToolAlias("approved-server", "approved_tool")` derives
`mcp_approved-server_approved_tool`. `approved_server` is invalid.

The `mcp.mutation_policy` subtree is strict: unknown keys, duplicate keys
(including duplicate outer `mcp` or `mutation_policy` keys), YAML
anchors/merges, nulls, wrong scalar types, invalid durations, unknown enums,
unsafe transports and non-`none` execution backends fail configuration load.
Unrelated legacy configuration sections keep their existing permissive
behavior.

The policy is frozen at process start. There is no silent hot reload; a change
requires a restart. Disabled, removed or malformed policy grants no new
admission authority. Historical durable proposals retain their stored snapshot.
Approval-time current-policy revalidation and production proposal registration
remain separate future decisions.

## Per-source certificate acceptance

`crawling_config.accept_insecure_certs` is configured in the source document,
not in this global YAML. It is a strict boolean defaulting to `false`; omitted
and explicit `false` both keep certificate enforcement enabled. Setting it to
`true` requests the W3C WebDriver `acceptInsecureCerts` capability for that
source's browser session only. The exception is session-wide for that source and
can apply to any destination reached within its browser session. Supported
browser families are Chrome, Chromium and Firefox. See
[Sources](../sources.md#accept_insecure_certs) for the complete behaviour matrix,
examples, certificate evidence and navigation diagnostics.
