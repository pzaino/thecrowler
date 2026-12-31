# Security Policy

## Reporting a Vulnerability

We take the security of our project seriously and appreciate your efforts to responsibly disclose vulnerabilities. If you believe you have found a security vulnerability in the **CROWler** project, please report it by following the steps below.

### What Constitutes a Vulnerability

A security vulnerability in the **CROWler** project is any issue that can potentially allow an attacker to compromise the integrity, availability, or confidentiality of the data and functionalities provided by the application. Examples include but are not limited to:

- Buffer Overflows
- Denial of Service (DoS)
- Improper Handling of User Input
- Insecure Use of Cryptographic Algorithms
- Memory Leaks
- Race Conditions
- Unsafe Concurrency Practices
- SQL Injection
- Cross-Site Scripting (XSS) (for plugins, given they are written in JavaScript and can be executed on a browser)
- Cross-Site Request Forgery (CSRF) (for plugins, given they are written in JavaScript and can be executed on a browser)
- Directory Traversal
- Authentication and Authorization Flaws
- Insecure Deserialization

### How to Report

Please report vulnerabilities by opening a private issue on our GitHub repository:

1. **GitHub Issue Tracker:** Open a private issue [here](https://github.com/pzaino/thecrowler/issues). Make sure the issue is marked as confidential and contains detailed information about the vulnerability and steps to reproduce it.

### Coordinated Vulnerability Disclosure Guidelines

- **Initial Acknowledgment:** We will acknowledge receipt of your report within 2 business days.
- **Assessment:** We will assess the vulnerability and determine its impact. This process may take up to 5 business days.
- **Mitigation:** If the vulnerability is confirmed, we will work on a mitigation plan and provide an estimated timeline for the fix. This typically takes between 15 and 30 days.
- **Disclosure:** We will notify you when the vulnerability is fixed and coordinate a public disclosure, ensuring you receive credit for the discovery if you wish.

## Security Contacts

- **GitHub Issue Tracker:** [Report an issue](https://github.com/pzaino/thecrowler/issues)

## Application Security Controls

The CROWler API and Events services enforce several security boundaries that
operators should keep enabled:

- **Authentication configuration:** enabling API or Events authentication
  requires a non-placeholder HMAC signing secret of at least 32 bytes, a valid
  mode, issuer, audience and positive token TTL. Startup validation fails
  closed and no fallback signing secret exists. HS256 tokens must contain valid
  mandatory claims, issuer/audience and expiry/issued-at bounds; revocation and
  current account/grant state are checked against the database. Deliberately
  disabled authentication deployments are trusted-network deployments only and
  must not be exposed to the public Internet.
- **Sensitive paths:** dotfile, secret-bearing and traversal paths (including
  encoded or normalized variants such as `/.env`, `/v1/.env`,
  `/v1/api/.env`, `/v1/event/.env`, certificate/key files and database files)
  return HTTP 404 at the dispatch boundary before authentication, rate
  limiting, CORS, plugins or docs/console handlers, unless an explicitly
  configured, enabled and allowlisted API plugin (including when authorized by
  the literal `"*"` wildcard) registered that exact sensitive-looking endpoint
  for a synthetic response. Exempted plugin endpoints still run the normal
  auth, authorization, CIDR, rate-limit, method checks and recovery middleware.
  Unknown paths remain 404, and prefix health and readiness routes reject
  arbitrary descendants while retaining their trailing-slash aliases.
- **API plugins:** API plugin route registration is fail-closed. Disabled API
  plugins are never registered, and `api.plugins.allow` must explicitly name
  each plugin or contain the literal `"*"` to authorize all otherwise eligible
  installed plugins; an omitted or empty list denies all API plugin routes.
  Matching is exact, so partial wildcard strings and regular expressions are
  not supported. Wildcard authorization does not bypass plugin loading or
  endpoint metadata validation, authentication, authorization, CIDR
  restrictions, method restrictions, rate limiting, execution timeouts or
  recovery middleware. It does not extend to unrelated allowlists such as
  Information Seed providers. API plugin endpoints must be concrete exact
  paths; root or trailing-slash catch-all patterns, invalid route patterns,
  endpoint collisions and explicit non-`api_plugin` plugin types are skipped
  rather than crashing startup or broadening sensitive-path exemptions. SIGHUP
  reloads rebuild API routes, authorization and CIDR restrictions so removed
  plugins, an emptied allowlist, disabled plugins or removed CIDRs stop being
  active.
- **API and Events surfaces:** unsupported methods return 405, request bodies
  and event lists are bounded, internal error details are redacted from 5xx
  responses, CORS preflight does not bypass authentication/rate controls, and
  WebSocket origins are allow-listed. Console mutations require appropriate
  ownership or administrative roles/scopes.
- **Uploads:** ruleset, plugin and agent uploads are bounded, validate content
  and filenames before installation, refuse traversal, hidden names, symlinks
  and collisions, install atomically with a no-replace hard-link operation
  (failing safely when the filesystem cannot provide that guarantee), roll
  back only files created by the current upload, and never include full
  uploaded content in announcement events.
- **Secrets in responses:** source configuration, information-seed provider
  configuration and diagnostics redact credentials and secret references.
  Plugin parameter interpolation applies only to explicitly configured
  top-level string parameters; collected `json_data` maps, `xhr` slices and
  nested collected strings are never automatically interpolated. Plugin
  parameter-processing diagnostics report counts and safely escaped names, not
  parameter values, resolved KVStore or environment-variable values, collected
  JSON/XHR contents or complete source metadata, and escape control characters
  at the logging boundary without modifying plugin inputs. Report any suspected
  leak according to the vulnerability disclosure process above.
- **KVStore diagnostics:** missing-key errors from `getProperties`, `Get`,
  `GetBySource`, `GetWithCtx` and `Delete` quote keys, context identifiers and
  source identifiers with Go-native `%q` formatting so embedded quotes,
  backslashes, newlines and control characters remain diagnostic data.
  `KVSErrorIsKeyNotFound` classification, key/context/source normalization and
  JSON serialization contracts are unchanged. Consumers treat these messages as
  data; no SQL, shell or executable JavaScript context interpolates them.

## Supported Versions

Use this section to verify if the version of **CROWler** you are using is currently supported and eligible for security updates.

| Version | Supported          |
| ------- | ------------------ |
| 1.x.y   | :white_check_mark: |
| 0.x.y   | :x:                |
