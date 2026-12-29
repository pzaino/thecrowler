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
- **Exact integral comparison.** For a value with a non-negative decimal
  exponent (including exponent and decimal notation such as `1.25e2`,
  `9007199254740993e0` and `18119920003820391.0`), the normalized decimal
  integer is compared against the exact rational value of the parsed
  binary64 number. The shortest `strconv.FormatFloat` output is not used as
  proof of representability. An integral value that is not exactly
  representable is stored as its exact original token text.
- **Decimal round-trip equivalence for fractions.** A non-integral value stays
  numeric only when its exact decimal value equals the canonical shortest
  decimal representation of the parsed `float64`. This keeps ordinary values
  such as `0.1` and `12.50` numeric, while `0.123456789012345678901` is
  preserved as text because the binary64 conversion changes its decimal value.
- **Overflow and underflow stay text.** Values such as `1e400` and `1e-400`
  cannot be represented as finite non-zero binary64 values without loss, so
  they are preserved as their exact original token text.
- **Original token text is preserved on conversion.** A token converted to
  text keeps its exact spelling: `18119920003820391.0` becomes the string
  `"18119920003820391.0"`, not a reformatted equivalent.
- **Strings are untouched.** Existing JSON string values, quoted identifiers
  and leading-zero identifiers stored as strings (for example `"0012345"`)
  remain strings. JSON-in-string expansion still happens only at the explicit
  scraper/XHR locations that intentionally performed it before.
- **Native Go numbers use the same rule.** Safe `json.Number` and native Go
  integer values stay numeric; unsafe native integers become their exact
  decimal string. Floats that are already rounded cannot be recovered.
- **Invalid numerical tokens are rejected.** Callers receive an error for
  syntax that is not a valid JSON number.

## Resource bounds

Exponent parsing is saturated at a bounded magnitude (`1e9` in this
implementation). Fraction comparison is textual after canonical decimal
normalization. A `big.Int` is only constructed when a canonical integral value
has at most 309 decimal digits (the largest finite binary64 magnitude).
Hostile exponents and very long digit strings therefore cannot trigger
unbounded integer allocation or expansion; they are classified and preserved
as text.

## Storage and compatibility changes

- WebObject `details`, XHR bodies, scraper rule/group post-processing, plugin
  and agent results, attribute indexing and time-series selectors use the
  shared policy.
- Collected-data API readback and other arbitrary-JSON response paths avoid a
  second lossy `float64` conversion. Existing response envelopes, pagination
  fields and typed application metrics/configuration are unchanged.
- Newly persisted documents whose identifiers were previously rounded now store
  exact string tokens. Because the WebObject content hash is calculated from
  normalized `details`/scraped data, hashes for newly corrected data change;
  existing historical objects are not rewritten automatically.
- Data that was already rounded by JavaScript `Number` execution, a browser
  DOM numeric API or a Go `float64` decode before reaching this policy cannot
  be recovered. The policy prevents new loss at structured JSON decoding and
  persistence boundaries, not rounding that already happened upstream.
