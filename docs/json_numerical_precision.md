# JSON numerical precision policy

The CROWler persists and returns unstructured JSON documents extracted from
untrusted web content, XHR responses and API/plugin results. Many of those
documents contain identifiers such as account numbers, post IDs or tracking IDs
that are supplied as JSON numbers but are larger than the integer range that an
IEEE-754 binary64 (`float64`, JavaScript `Number`) can represent exactly.

Decoding those documents into Go `float64` values silently rounds the
identifiers. The shared policy in `pkg/common/json_numbers.go` prevents that
rounding while keeping ordinary JSON numbers numeric.

## Policy

Unstructured JSON is decoded with `json.Decoder.UseNumber()` and passed through
the shared normalization functions (`NormalizeJSONNumber`,
`NormalizeJSONNumberToken`, `NormalizeJSONValue`, `DecodeJSONUseNumber`).

- **Ordinary representable numbers stay JSON numbers.** The original token is
  retained in `json.Number`, so values such as `0`, `-0`, `42`, `0.1`, `12.5`
  and `9007199254740992` remain numeric.
- **Exact binary64 representation.** For a value with a non-negative decimal
  exponent (including exponent and decimal notation such as `1.25e2`,
  `9007199254740993e0` and `18119920003820391.0`), the normalized decimal
  integer is compared against the exact rational value of the parsed
  binary64 number. Integral conversion operates on the bounded canonical
  `big.Int` (at most 309 digits), not on the potentially huge original token.
  An integral value that is not exactly representable is stored as its exact
  original token text.
- **Decimal serialization equivalence.** Integral values must also serialize
  unchanged through `strconv.FormatFloat(value, 'f', -1, 64)`. Exact binary64
  equality alone is not sufficient: some integers have a shortest decimal
  serialization that differs from their original digits when formatted or
  persisted by another consumer. Tokens such as `18119920003820392`,
  `1000000000000000128` and `18446744073709549568` are therefore preserved as
  exact strings even when their binary64 value is exact. There is no fixed
  `MAX_SAFE_INTEGER` cutoff: the policy decides per token from exact arithmetic
  and decimal serialization equivalence.
- **Scientific-notation caveat.** The decimal equivalence check uses fixed
  formatting (`'f'`) of the exact integer. Very large values such as `1e21`
  remain numerically exact, but JavaScript `Number` serialization uses
  exponential notation from `1e21` onward (`1e+21`). Consumers must not rely on
  a particular decimal spelling or compare numeric strings textually after a
  value has crossed a JavaScript runtime; the original token is preserved in
  Go `json.Number` storage and by the API whenever it remains numeric.
- **Decimal round-trip equivalence for fractions.** A non-integral value stays
  numeric only when its exact decimal value equals the canonical shortest
  decimal representation of the parsed `float64`. Fractional conversion uses
  the bounded canonical coefficient (at most 17 significant digits) and
  exponent rather than reparsing the original token. This keeps ordinary values
  such as `0.1` and `12.50` numeric, while `0.123456789012345678901` is
  preserved as text because the binary64 conversion changes its decimal value.
- **Overflow and underflow stay text.** Values such as `1e400` and `1e-400`
  cannot be represented as finite non-zero binary64 values without loss, so
  they are preserved as their exact original token text.
- **PostgreSQL JSONB numeric compatibility.** PostgreSQL JSONB stores JSON
  numbers as `numeric` values, which reject or overflow representations that
  are mathematically harmless. Before canonical zero stripping, the shared
  policy checks the original token against PostgreSQL JSONB limits: at most
  16,383 fractional digits (scale), at most 131,072 integral digits after
  exponent application, and a zero-token positive exponent limit of
  1,073,741,823. Exponent parsing saturates at a bounded magnitude of
  `2,000,000,000`. Tokens that exceed these limits are preserved as exact
  JSON strings so they can be persisted safely on both PostgreSQL and SQLite.
  Ordinary zeros and decimals such as `0`, `-0`, `0.0`, `0e10` and `0.1`
  remain numeric. Examples preserved as strings include `0e9999999999`,
  `0e-20000`, a fractional token with more than 16,383 digits, and a
  canceling representation such as `1` followed by 20,000 zeroes and `e-20000`.
  The check always applies to the original input representation before
  canonicalization, so a token one digit above a scale boundary stays an
  exact string.
- **Original token text is preserved on conversion.** A token converted to
  text keeps its exact spelling: `18119920003820391.0` becomes the string
  `"18119920003820391.0"`, not a reformatted equivalent. Mathematical value
  preservation and original spelling preservation are distinct guarantees:
  unsafe values stay exact strings, and compatible safe values keep their
  original `json.Number` spelling, but the narrow canonical wire exception
  below may change the spelling of an extreme safe exponent representation in
  normalized values and serialized JSON.
- **Canonical JSON wire spelling exception.** Some otherwise safe tokens use
  very long integer coefficients whose exponent cancels the trailing zeroes.
  For example, `1` followed by 16,383 zeroes and `e-16383` has mathematical
  value `1`, and `15` followed by 16,382 zeroes and `e-16383` has value `1.5`.
  Ordinary Go JSON decoders using the legacy 800-digit decimal conversion
  buffer can truncate such a token and decode `1` as `0`, even though the
  token is within PostgreSQL numeric limits. `NormalizeJSONNumberToken`
  retains the original `json.Number` token spelling when classifying a single
  token, while value/document normalization (`NormalizeJSONNumber`,
  `NormalizeJSONValue`, `DecodeJSONUseNumber`) and JSON serialization paths
  (`JSONNumberForEncoding`, `PrepareJSONValueForEncoding`,
  `NormalizeJSONDocument`, `ConvertMapToJSON`, scraper/plugin/XHR output, API
  and Event responses, and persistence boundaries) emit the equivalent
  bounded canonical number (`1`, `-1`, `1.5`, `0.1`) when the original integer
  coefficient exceeds 800 digits. This exception is intentionally narrow:
  ordinary safe tokens and compatible long fraction/zero tokens such as
  `12.50`, `1.25e2`, `1.` plus 16,383 zeroes, and `0.` plus 16,383 zeroes
  keep their original spelling. Tokens above the PostgreSQL limits remain
  exact strings as described below.
- **Strings are untouched.** Existing JSON string values, quoted identifiers
  and leading-zero identifiers stored as strings (for example `"0012345"`)
  remain strings. Valid JSON encoded inside an already-decoded string is not
  reparsed by the numerical normalizer or runtime adapters.
- **Native Go numbers use the same rule.** Safe `json.Number` and native Go
  integer values stay numeric; unsafe native integers become their exact
  decimal string. Floats that are already rounded cannot be recovered.
- **Invalid numerical tokens are rejected.** Callers receive an error for
  syntax that is not a valid JSON number.

## Resource bounds

Exponent parsing is saturated at a bounded magnitude (`2e9` in this
implementation). Fraction comparison is textual after canonical decimal
normalization. Fractional conversion parses only a short scientific token
built from at most 17 canonical significant digits and its bounded exponent.
A `big.Int` is only constructed when a canonical integral value has at most 309
decimal digits (the largest finite binary64 magnitude), and that bounded
integer is converted to `float64` without reparsing the original long token.
Hostile exponents and very long digit strings therefore cannot trigger
unbounded integer allocation or expansion; they are classified and preserved
as text. PostgreSQL compatibility checks use the original token representation
without allocating expanded decimal strings.

## JavaScript and plugin runtime boundaries

Go values passed to the embedded JavaScript (Otto) runtime are adapted through
`NormalizeJSONValueForRuntime` before Otto can convert them into JavaScript
`Number` values. Safe numbers are converted through their bounded canonical
representation via `JSONNumberFloat64`, never by reparsing an original extreme
token; unsafe identifiers and native `int64`/`uint64` values become exact
strings. This applies to:

- plugin `params` and nested plugin/agent parameters;
- `fetch(...).json()` decoded responses;
- `runQuery(...)` and `externalDBQuery(...)` result rows (including native
  SQLite/PostgreSQL/MySQL integer driver values);
- plugin VM exports, nested `callPlugin(...)` calls and KVStore `getKV`/`setKV`
  paths;
- API plugin request data extracted from JSON bodies and crawler scraper
  runtime parameters.

Existing string values are never reparsed as JSON. Mutable `params` updates
and `crowler_meta` synchronization keep working, and special Go runtime objects
(such as callbacks, structs, pointers and named map/slice types where values
remain assignable) are preserved rather than converted into plain objects.

## Structured arrays and legacy coercion

Already-structured arrays preserve scalar strings. For example an array
`["1234","true","null"]` stays an array of three strings; it is not coerced into
`[1234,true,null]`. When a scraping rule's post-processing has decoded a
structured JSON document, that result is no longer passed through the legacy
coercive string pass.

Legacy JSON-in-string expansion is intentionally retained where raw extracted
text previously relied on it: a raw extracted string whose entire value is a
JSON object or array is still decoded, including container strings inside raw
extracted arrays. Scalar string entries in structured arrays remain strings,
which is a deliberate coercion change from older builds.

## Events, API and persistence boundaries

- Typed Event envelopes (`event_type`, `event_severity`, timestamps,
  `source_id`) keep their existing Go types while arbitrary `Event.Details`
  JSON is decoded with the shared numerical policy. Unsafe details become exact
  strings and ordinary details remain numeric for existing consumers. The same
  normalization is applied on create, schedule, update, query/status/list
  readback and plugin/agent event metadata before persistence. Authentication,
  request body limits and error behavior are unchanged.
- WebObject `details`, XHR bodies, scraper rule/group post-processing, plugin
  and agent results, attribute indexing and time-series selectors use the
  shared policy.
- Collected-data API readback and other arbitrary-JSON response paths avoid a
  second lossy `float64` conversion. Existing response envelopes, pagination
  fields and typed application metrics/configuration are unchanged. Raw stored
  `json.RawMessage` details are passed through
  `CanonicalizeJSONDocumentForEncoding` at API readback so the narrow extreme
  canonical spelling exception applies without converting legacy numeric
  identifiers to strings. Event details decoded for consumers use
  `JSONNumberFloat64`, preserving the correct mathematical value for extreme
  safe tokens as well as ordinary numbers.
- Newly persisted documents whose identifiers were previously rounded now store
  exact string tokens. Because the WebObject content hash is calculated from
  normalized `details`/scraped data, hashes for newly corrected data change;
  existing historical objects are not rewritten automatically.
- Data that was already rounded by JavaScript `Number` execution, a browser
  DOM numeric API or a Go `float64` decode before reaching this policy cannot
  be recovered. The policy prevents new loss at structured JSON decoding and
  persistence boundaries, not rounding that already happened upstream.

## Reserved event type matching

The Go predicate and the SQL predicate used by transactional bulk event
removal apply the same lower/trim/literal-prefix semantics for reserved
control-plane event types. SQL `LIKE` is not used for the `crowler_heartbeat`
prefix, so underscores are literal characters and lookalikes such as
`crowlerXheartbeat` are not misclassified as reserved. Reserved-event updates,
individual removals and bulk removals remain administrator-only when
authentication is enabled and remain closed when authentication is disabled.
