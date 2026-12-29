# CROWler Agents User Guide

A combined authoring and operations guide for users that need to create, validate, deploy, and maintain CROWler Agents.

## 1. Purpose of this guide

This guide explains CROWler Agents from first principles. It is designed to take a user from zero knowledge to being able to write production-grade agent manifests in YAML or JSON.

It covers:

* what CROWler Agents are,
* how agents fit into the CROWler runtime,
* the v1 and v2 manifest formats,
* how jobs, triggers, steps, actions, memory, delegation, and governance work,
* how to call agents from rulesets,
* how to validate, deploy, operate, and troubleshoot agents,
* how to design agents for cybersecurity, marketing, finance, research, and other domains,
* how AI coding agents should generate safe, schema-aware CROWler agent files.

CROWler Agents are part of The CROWler’s broader content discovery and automation platform. The CROWler crawls, detects, scrapes, indexes, enriches, and exposes data through APIs, rulesets, plugins, events, and storage. Agents sit on top of those capabilities as orchestration units.

## 2. What CROWler Agents are

A CROWler Agent is a YAML or JSON-defined orchestration unit executed by the CROWler  runtime (usually either the CROWler Events Manager, the General API or the Engines). An agent describes one or more jobs. Each job contains ordered steps. Each step performs one action, such as an API call, AI interaction, database query, command execution, plugin execution, event creation, or decision branch.

Agents can be simple deterministic workflows or AI-assisted workflows. They can process data, react to events, call plugins, create new events, query databases, delegate to other agents, integrate with external systems, and even create new agents.

A useful mental model is:

> An agent manifest is a declarative workflow file that tells CROWler what jobs exist, when they run, what steps they execute, what data they pass between steps, and what runtime controls apply.

Agents can be triggered by:

* manual invocation,
* rules,
* events,
* intervals,
* other agents,
* uploaded manifests or runtime event control flows.

Agents are intended to extend CROWler capabilities without writing Go code. They can still use JavaScript plugins through `PluginExecution`, and they can use AI through `AIInteraction`.

A few important notes:

1) The CROWler can perform many tasks natively through rulesets and plugins. Use agents when you need orchestration across multiple steps, complex decision logic, or integration with external systems that is not easily handled in a ruleset or plugin. In other words, you can implement entire systems on top of the CROWler without using Agents, but Agents give you more power and flexibility when you need it.

2) CROWler Agents are not necessarily AI agents. They can be fully deterministic workflows. However, they can include AI steps and can be designed to be generated or modified by AI coding agents.

3) Agents can also be used to improve the possibilities offered by Rulesets. For example, you can have a ruleset that scrapes data and then calls an agent to enrich that data with an AI step before emitting an event. In such a case an Agent doesn't work as a global orchestration layer, but as a microservice that can be called from rulesets to perform specific tasks that are too complex for rules alone. See section 15 for more on ruleset integration.

4) Agents can help reducing the complexity in both Rulesets and Plugins design. For example, if you have a plugin that performs a specific task but requires complex orchestration or error handling, you can design an agent to call that plugin and manage the orchestration and error handling logic. This keeps your plugin focused on its core functionality while the agent manages the workflow around it.

## 3. How agents fit into CROWler

The CROWler is a content discovery and data collection development platform. Its core features include crawling, scraping, action execution, technology detection, network information collection, file and image collection, API integration, rulesets, plugins, data storage, event-driven processing, and AI or traditional agents.

Agents are the orchestration layer across those capabilities.

They can:

* react to crawl lifecycle events,
* enrich scraped data,
* execute AI classification or summarization,
* call external APIs,
* query the CROWler database,
* execute CROWler plugins,
* emit events for downstream workflows,
* make branch decisions,
* delegate work to specialist agents,
* integrate with external agentic systems.

A typical flow looks like this:

1. The CROWler Engine crawls a source.
2. Rulesets scrape, detect, or interact with pages.
3. The runtime emits events, such as a page being crawled, data being extracted, or a security finding being generated.
4. The Events Manager matches those events against registered agents using `trigger_type` and `trigger_name`.
5. Matching jobs execute their steps.
6. Steps pass output forward through `$response` references.
7. Decision steps may branch or delegate to another agent.
8. Agents may emit new events, persist data, or call APIs and plugins.

In short, agents are glue between crawler, database, plugin runtime, events, API, and AI.

## 4. Execution model at a glance

At startup or reload, CROWler loads agent files into an in-memory registry. The registry maps agent names and, in identity-enabled mode, stable agent IDs to executable jobs.

When an incoming event, schedule, manual invocation, or agent call occurs, CROWler evaluates the trigger pair:

```text
trigger_type + trigger_name
```

If a job matches that pair, it is executed according to its `process` field:

* `serial`: execute steps in order,
* `parallel`: execute eligible work in parallel, subject to runtime implementation and action semantics.

Each step has this basic shape:

```yaml
- action: AIInteraction
  params:
    model: gpt-4o-mini
    prompt: "Summarize: $response"
```

The output of a step becomes available to the next step as `$response`. Specific keys can be referenced using paths such as:

```text
$response.status_code
$response.body
$response.severity
$response.user_id
```

Some runtime implementations also support key-value interpolation through:

```text
{{KEY}}
```

This lets authors build dynamic URLs, prompts, commands, event payloads, and decision expressions.

### 4.1 Canonical `$response` contract

The same meaning holds in every action type:

* `$response` is the previous step's payload. `$response.foo.bar` resolves
  only within that payload; array elements use `$response.items[0].id`.
* A parameter that is exactly `$response` or `$response.a.b` keeps its JSON
  type (number, boolean, array, object, null). References embedded in a
  larger string interpolate as text.
* `$event` (with the same path syntax) addresses the triggering
  event/request and is stable across all steps of a run.
* Unknown paths are explicit step errors naming the path; the runtime never
  substitutes `<nil>` or `%!s(...)` placeholders.
* Resolution never mutates the stored manifest, so repeated and parallel
  runs see pristine inputs.
* Deprecated alias: `$response.input.x` / `$response.request.x` fall back to
  `$response.x` when the canonical path does not resolve. New manifests must
  use canonical paths.

## 5. Agent manifest versions

CROWler supports two manifest styles.

### 5.1 v1 legacy jobs-only manifests

v1 is the legacy format. It defines jobs directly and does not require an explicit identity block.

Characteristics:

* `format_version: v1`, or omitted in legacy usage,
* no required `agent_identity`,
* backward-compatible behavior,
* useful for simple jobs and older deployments.

Minimal v1 example:

```yaml
format_version: v1
jobs:
  - name: LegacyDiscoveryJob
    process: serial
    trigger_type: manual
    trigger_name: legacy_discovery
    steps:
      - action: RunCommand
        params:
          command: echo "legacy mode"
```

### 5.2 v2 identity-enabled manifests

v2 adds an explicit identity and governance model. It is the recommended format for all new agents.

Characteristics:

* `format_version: v2`,
* explicit `agent_identity`,
* governance metadata,
* trust level,
* capabilities,
* constraints,
* memory policy,
* self-model,
* contract,
* better delegation and auditability.

Minimal v2 example:

```yaml
format_version: v2
agent_identity:
  agent_id: identity-enabled-agent
  name: IdentityEnabledAgent
  version: 1.0.0
  agent_type: executor
  owner: platform
  trust_level: trusted
  capabilities:
    - command_execution
    - emit_event
  constraints:
    max_steps: 10
    time_budget: 30s
  memory:
    scope: ephemeral
    namespace: identity-enabled-agent
    ttl: 10m
    retention: 100
jobs:
  - name: IdentityEnabledAgent
    process: serial
    trigger_type: event
    trigger_name: page_crawled
    steps:
      - action: RunCommand
        params:
          command: echo "identity mode"
      - action: CreateEvent
        params:
          event_name: agent_completed
          event_type: agent.completed
          source: "0"
```

### 5.3 Compatibility and inference rules

Use this compatibility model when authoring:

* If `agent_identity` is omitted, the runtime treats the manifest as legacy v1 style.
* If `agent_identity` exists, the runtime treats the manifest as v2 or identity-enabled style.
* If `agent_identity` is omitted in a deployment that supports normalization, runtime defaults may be derived from `jobs[0].name`, including generated identity fields and fallback governance defaults.
* For v2, keep `agent_identity.name` exactly aligned with `jobs[0].name` unless the runtime explicitly supports looser binding.

### 5.4 Schema compatibility note

The CROWler agent schema and the prose guides may not always be at the same rollout level. For example, the guide-level v2 identity fields may exist in newer code paths while an older schema may still expose the legacy jobs-focused shape. When there is a conflict, use the schema from the exact CROWler build you deploy and run strict validation before merging or uploading an agent.

The safest authoring strategy is:

1. Write v2 manifests for new work.
2. Keep the job shape compatible with the strict schema.
3. Use canonical action names.
4. Use required action parameters exactly as the schema expects.
5. Run `crowler-agt agents lint` and `crowler-agt agents validate --strict`.

## 6. YAML or JSON

CROWler agents can be authored in YAML or JSON. YAML is recommended for humans because it is easier to read and review. JSON is useful for machine generation, APIs, or tools that already emit JSON.

Use CLI conversion utilities for round trips:

```bash
crowler-agt agents convert json2yaml <input.json> [output.yaml]
crowler-agt agents convert yaml2json <input.yaml> [output.json]
```

For AI agents generating manifests, YAML is usually the better target unless the receiving pipeline requires JSON.

## 7. Top-level manifest anatomy

A CROWler agent manifest has these top-level sections:

```yaml
format_version: v2
agent_identity:
  # identity and governance fields
jobs:
  # executable jobs
```

### 7.1 `format_version`

Accepted guide-level values:

* `v1`: legacy jobs-only format,
* `v2`: identity-enabled format.

Use `v2` for new manifests.

### 7.2 `agent_identity`

Optional in v1 style. Expected for first-class v2 design.

This block describes what the agent is, who owns it, what it is allowed to do, and what constraints apply.

### 7.3 `jobs`

Required. An array of executable jobs. Each job defines a trigger, execution process, and step list.

## 8. The `agent_identity` block

The `agent_identity` block is the governance and identity model for a v2 agent.

Recommended fields:

```yaml
agent_identity:
  agent_id: stable-lowercase-id
  name: HumanReadableName
  version: 1.0.0
  agent_type: executor
  owner: team:platform
  trust_level: restricted
  capabilities:
    - api_request
    - ai_reasoning
    - emit_event
  constraints:
    max_steps: 10
    time_budget: 30s
    resource_limits:
      cpu_percent: 50
      memory_mb: 256
    event_rate_limit: 10
  reasoning_mode: adaptive
  memory:
    scope: ephemeral
    namespace: stable-lowercase-id
    ttl: 10m
    retention: 100
  goal: "Summarize newly crawled pages."
  description: "Extracts structured summaries from crawled page events."
  audit_tags:
    - domain:content
    - pii:none
  self_model:
    can_modify_identity: false
    can_spawn_agents: false
    can_modify_jobs: false
  agent_contract:
    guarantees:
      - "Emits only namespaced event types."
    assumptions:
      - "Input events contain details.url and details.content."
    forbidden_actions:
      - "RunCommand"
      - "call_plugin:system"
    failure_policy: emit_event
```

### 8.1 `agent_id`

A stable runtime identifier. Prefer lowercase hyphenated IDs:

```yaml
agent_id: soc-triage-coordinator
```

Use `agent_id` for durable delegation targets across teams, files, and releases. Do not rename it casually. Treat it as an API contract.

### 8.2 `name`

A human-readable identifier:

```yaml
name: SOCTriageCoordinator
```

For compatibility, keep this equal to the first job name:

```yaml
jobs:
  - name: SOCTriageCoordinator
```

### 8.3 `version`

Semantic version for the manifest:

```yaml
version: 1.0.0
```

Use version bumps when changing behavior, event contracts, or delegation topology.

### 8.4 `agent_type`

A descriptive type marker. Schema values:

* `observer`,
* `executor`,
* `planner`,
* `coordinator`.

### 8.5 `owner`

Ownership tag:

```yaml
owner: platform
owner: team:secops
owner: team:research
```

Use this for audit, lifecycle ownership, incident routing, and CI ownership checks.

### 8.6 `trust_level`

A governance level used by policy gates.

Common values:

* `untrusted`,
* `restricted`,
* `trusted`,
* `system`.

General guidance:

* Use `restricted` for agents that call APIs or AI but do not execute sensitive operations.
* Use `trusted` for agents that query sensitive stores, delegate to important responders, or emit high-impact events.
* Reserve `system` for platform-owned agents.
* Treat `RunCommand` and privileged `DBQuery` as sensitive and pair them with explicit trust and contract controls.

### 8.7 `capabilities`

Capabilities are explicit allow-list entries for runtime gates. They should express what the agent is allowed to do.

Schema capability values are:

```yaml
capabilities:
  - all
  - network_access
  - file_system_access
  - db_read
  - db_write
  - plugin_execution
  - api_request
  - command_execution
  - emit_event
  - schedule_event
  - call_plugin
  - ai_reasoning
  - delegate
  - tool_execution
  - goal_execution
```

Use only these exact strings when validating against `schemas/crowler-agent-schema.json`.

Action-to-capability mapping enforced with identity enforcement on:

| Action | Required capability |
|---|---|
| `APIRequest` | `api_request` |
| `AIInteraction` | `ai_reasoning` |
| `DBQuery` | `db_read` for read-only statements, `db_write` for mutations (PostgreSQL AST classification; ambiguous statements are rejected) |
| `RunCommand` | `command_execution` |
| `PluginExecution` | `plugin_execution` (`call_plugin` accepted) |
| `CreateEvent` | `emit_event` |
| `Decision` local branching | none |
| `Decision` delegation | `delegate` |
| `AgentToolLoop` | `tool_execution` |
| `AgentGoalRun` | `goal_execution` entry; `db_read` for database evidence/resource status; `ai_reasoning` before model execution |

Notes:

* `all` remains a wildcard for known actions; it never authorizes unknown
  actions and never masks unparseable SQL.
* `network_access`, `file_system_access`, and `schedule_event` are
  schema-reserved for future gates and currently grant nothing by
  themselves.
* Legacy runtime spellings `run_command`, `create_event`, `ai_interaction`,
  and `db_query` are still honored where previously accepted; new manifests
  must use the canonical names. `decision` alone never authorizes
  delegation.
* Trust ranks: `system` is top tier with `privileged`; `trusted` is mid;
  `restricted`/`untrusted` are low. `DBQuery`, `RunCommand`,
  `PluginExecution`, `AgentToolLoop` and `AgentGoalRun` need rank 2
  (`trusted`) or higher.

### 8.8 `constraints`

Constraints bound runtime behavior.

Common fields:

```yaml
constraints:
  max_steps: 12
  time_budget: 45s
  resource_limits:
    cpu_percent: 50
    memory_mb: 512
  event_rate_limit: 20
```

Use Go duration strings for time budgets:

* `30s`,
* `10m`,
* `1h`.

Step/time budgets apply independently to each job group, including groups
running in parallel. Every executed attempt counts: the initial attempt,
each retry attempt, and every fallback step consume one unit whether they
succeed or fail; only actions rejected before invocation (capability,
contract, or validation denials) are uncharged. Failed `CreateEvent`
attempts also consume event-rate units. A delegated agent's own groups are
metered separately (only the delegation step charges the caller). There is
no global agent-run budget.

Time-budget limits: the deadline is enforced before each step, before each
retry attempt, and inside context-aware event creation (which caps its own
I/O by the remaining budget and fails fast once exhausted). A blocked
network, database, or browser call cannot be hard-interrupted by the
runtime; driver and HTTP timeouts remain the backstop, and no detached
watchdog goroutines are used.

### 8.9 `reasoning_mode`

A descriptive marker for how the agent reasons or makes decisions. This is useful for audit, review, and AI-generated manifests.

Examples:

```yaml
reasoning_mode: fixed
reasoning_mode: adaptive
reasoning_mode: reflective
```

### 8.10 `memory`

Memory controls how much state the agent may use.

```yaml
memory:
  scope: ephemeral
  namespace: research-paper-triage
  ttl: 24h
  retention: 100
```

Supported guide-level scopes:

* `none`: no memory,
* `ephemeral`: short-lived state,
* `persistent`: cross-run state.

Use ephemeral memory for short loops and persistent memory for cross-run accumulation. Use a namespace that matches the agent ID or domain.

### 8.11 `goal`, `description`, and `audit_tags`

Use these fields to make manifests self-documenting:

```yaml
goal: "Classify crawler-generated security alerts."
description: "Coordinates SOC triage from page-indexed events."
audit_tags:
  - domain:security
  - severity:routing
```

These fields are valuable for human review and AI agents that need to modify manifests safely.

### 8.12 `self_model`

Defines whether the agent can alter itself or spawn more agents.

```yaml
self_model:
  can_modify_identity: false
  can_spawn_agents: false
  can_modify_jobs: false
```

For most production agents, keep all three false.

### 8.13 `agent_contract`

The contract describes guarantees, assumptions, forbidden actions, and failure behavior.

```yaml
agent_contract:
  guarantees:
    - "Never executes shell commands."
    - "Emits only event types under marketing.competitor.*."
  assumptions:
    - "The competitor feed endpoint returns JSON."
  forbidden_actions:
    - "RunCommand"
    - "call_plugin:system"
  failure_policy: emit_event
```

Use contracts to communicate intent, enable policy enforcement, and give AI systems guardrails when editing agents.

Runtime failure-policy mapping: `continue` and `fallback` behave as
declared; every other value (`abort`, `fail_fast`, `retry`, `emit_event`,
`delegate`) aborts the group on step failure. `failure_policy: fallback`
additionally requires `fallback` steps on the failing step.

## 9. Jobs

A job is an executable workflow inside an agent. Each job has a name, trigger, process mode, and step list.

Canonical shape:

```yaml
jobs:
  - name: ExampleJob
    description: "Optional human-readable description."
    process: serial
    trigger_type: event
    # crawl_completed requires crawler.create_event_when_done: true.
    trigger_name: crawl_completed
    steps:
      - action: CreateEvent
        params:
          event_name: example_completed
          event_type: example.completed
          source: "0"
```

Required fields:

* `name`,
* `process`,
* `trigger_type`,
* `trigger_name`,
* `steps`.

Optional fields may include:

* `description`,
* `timeout`,
* `plugins_timeout`,
* runtime-specific settings.

### 9.1 `name`

The job name identifies the workflow. In v2, align the first job name with `agent_identity.name`.

### 9.2 `process`

Valid values:

```yaml
process: serial
process: parallel
```

Use `serial` unless you specifically need parallel behavior and have verified runtime behavior.

### 9.3 `trigger_type`

`trigger_type` values in the current schema are:

* `manual`,
* `event`,
* `interval`,
* `agent`,
* `signal`.

### 9.4 `trigger_name`

The meaning of `trigger_name` depends on `trigger_type`.

For `event`, it should match the event type. The only crawler-emitted
completion event is `crawl_completed`, which requires
`crawler.create_event_when_done: true`:

```yaml
trigger_type: event
trigger_name: crawl_completed
```

Other names (for example a deployment-local `ingest.market_news`) must come
from a real local emitter; the shipped examples mark such cases explicitly.

For `manual`, it is the manual trigger name:

```yaml
trigger_type: manual
trigger_name: risk_refresh
```

For `interval`, common schema-compatible formats include:

```yaml
trigger_type: interval
trigger_name: every 5 minutes
```

or:

```yaml
trigger_type: interval
trigger_name: at 2026-05-12T10:00:00Z
```

Some prose examples use strings like `every 360 minutes`. Keep to the interval format accepted by your validator.

For `agent`, it should identify the internal agent trigger name if your runtime supports that trigger type.

### 9.5 `steps`

Steps are ordered action invocations. Each step has:

* `action`: one built-in action name,
* `params`: action-specific parameters,
* optional `description`.

The output of one step becomes available to the next step through `$response`.

## 10. Step semantics and data chaining

Each step executes one action. The step output becomes the next step input.

Example:

```yaml
steps:
  - action: APIRequest
    params:
      request_type: GET
      url: "https://example.com/feed.json"

  - action: AIInteraction
    params:
      provider: openai
      model: gpt-4o-mini
      prompt: "Extract key facts as JSON from $response.body"

  - action: CreateEvent
    params:
      event_name: feed_summary_ready
      event_type: intelligence.feed.summary_ready
      source: "0"
      details:
        summary: "$response"
```

Use `$response.<key>` when referencing a specific field from the previous step.

Examples:

```text
$response.status_code
$response.body
$response.body.items
$response.severity
$response.user_id
```

If your runtime supports key-value interpolation, you can also use:

```text
{{KEY}}
```

Use interpolation carefully in commands, SQL, and URLs. Validate and sanitize input in the producing step or plugin.

## 11. Built-in action catalog

CROWler registers these built-in actions:

* `APIRequest`,
* `AIInteraction`,
* `DBQuery`,
* `RunCommand`,
* `PluginExecution`,
* `CreateEvent`,
* `Decision`,
* `AgentToolLoop`,
* `AgentGoalRun`.

### 11.1 `APIRequest`

Use `APIRequest` to call HTTP APIs.

Schema-compatible baseline:

```yaml
- action: APIRequest
  params:
    url: "https://example.com/api/feed"
    request_type: GET
    headers:
      Accept: application/json
```

Common parameters:

* `url`,
* `request_type`: `GET`, `POST`, `PUT`, `DELETE`,
* `method`: used in some guide examples, but `request_type` may be required by strict schemas,
* `headers`,
* `body`,
* timeout or retry fields where supported.

Authoring guidance:

* Prefer `request_type` if targeting the uploaded strict schema.
* Prefer stable internal endpoints for production workflows.
* Do not hard-code secrets. Use environment variables or configured secret injection where supported.

### 11.2 `AIInteraction`

Use `AIInteraction` to call an LLM or AI provider.

Minimal prompt-based form:

```yaml
- action: AIInteraction
  params:
    provider: openai
    model: gpt-4o-mini
    prompt: "Return strict JSON summarizing: $response.body"
```

Messages-based form:

```yaml
- action: AIInteraction
  params:
    provider: openai
    url: "https://your-llm-endpoint/v1/chat/completions"
    auth: "Bearer ${LLM_API_KEY}"
    model: gpt-4o-mini
    temperature: 0.1
    max_tokens: 800
    messages:
      - role: system
        content: "Return strict JSON only."
      - role: user
        content: "Analyze: $response"
```

Common parameters:

* `provider`,
* `url`,
* `auth`,
* `model`,
* `prompt`,
* `messages`,
* `temperature`,
* `max_tokens`,
* `top_p`,
* `presence_penalty`,
* `frequency_penalty`,
* `stop`,
* `api_key`,
* user or session metadata where supported.

Strict schema baseline usually requires either:

* `model` + `prompt`, or
* `model` + `messages`.

Authoring guidance:

* Ask for strict JSON when the next step depends on structured output.
* Use low temperature for control-plane decisions.
* Keep prompts explicit about expected keys.
* Treat AI as a bounded decision component, not an unconstrained executor.

#### 11.2.1 Tool calling (inert proposals, no execution)

`AIInteraction` can offer declarative function schemas to the model and read
back structured tool-call proposals as data. At most 16 tools per request and
64 KiB of serialized declarations are accepted.

```yaml
- action: AIInteraction
  params:
    url: "http://OLLAMA_LAN_IP:11434/v1/chat/completions"
    model: "<a locally installed tool-capable model>"
    messages:
      - role: user
        content: "What is the forecast dividend for Oslo?"
    tools:
      - type: function
        function:
          name: get_forecast
          description: "Look up the weather forecast."
          parameters:
            type: object
            properties:
              city:
                type: string
            required:
              - city
    tool_choice: auto
    output_mode: normalized
```

Rules:

* `tools` entries need `type: function`, a unique non-empty `name`, and a
  `parameters` object schema with `type: object`. Step params win over
  `config.ai.tools`; `config.ai.tool_choice` is the lower-priority default.
* `tool_choice` is `auto`, `none`, `required`, or
  `{type: function, function: {name: ...}}`.
* With tools, a legacy `prompt` becomes one explicit `user` chat message;
  explicit `messages` take precedence. Without tools the prompt-only wire
  payload is unchanged.
* `stream: true` with tools is rejected; non-tool streaming is unchanged.

Validation semantics (all checked before any provider HTTP call):

* `tool_choice` consistency: absent choice omits the wire field; with no
  declared tools only `none` is accepted (`auto`, `required`, and named
  selectors are rejected); with tools, a named selector must match a
  declared function name exactly (case-sensitive). A named choice never
  authorizes execution.
* `stream` accepts boolean `true`/`false` and the legacy strings `"true"`,
  `"false"`, `"1"`, `"0"`; absent means unset. Numbers, collections,
  explicit null, unknown strings, and unresolvable `$response` references
  are rejected. One resolved value feeds both the tools/stream gate and
  request serialization.
* Parameter schemas follow JSON Schema Draft-07 (`$defs` tolerated as an
  alias for `definitions`): `properties`/`required`/`items`/combinators are
  recursed; every nonempty `required` entry must be a unique nonempty
  string declared in sibling `properties`; `$ref` must be local (`#/...`)
  and resolve inside the same document — external references are rejected
  without any network fetch. Malformed keyword shapes are rejected at
  compile time by the project's schema validator.
* `output_mode: raw` (default) returns the provider response map untouched.
  `output_mode: normalized` returns `{content, tool_calls, finish_reason,
  model, usage, raw}`. `raw` always carries the untouched provider
  envelope for audit. This is unrelated to OpenAI `response_format`, which
  passes through untouched.
* Normalized `tool_calls` preserve provider order and call IDs. Dialects
  without IDs (or blank IDs) receive run-scoped synthetic IDs
  (`local-r<round>-c<position>`) used identically in the assistant echo,
  the `role:"tool"` response, summaries, and audits; any effective-ID
  collision across the run denies the batch before anything executes.
  Arguments arrive as objects whether the provider encoded them as JSON
  text or objects.
* Downstream steps read `$response.content`,
  `$response.tool_calls[0].name`, and
  `$response.tool_calls[0].arguments.city`. **Nothing executes a returned
  call**: no dispatch, no database access, no plugin or command execution,
  no follow-up model call, no tool-result feedback. A model-supplied
  function name, arguments, URL, or SQL fragment is untrusted input.

Operations:

* One request yields one response over the existing `openai-compatible`
  provider, including LAN Ollama endpoints exposing
  `/v1/chat/completions`. Ollama's native `/api/chat` dialect is not used.
  Auth is optional (LAN Ollama normally needs none); endpoint URLs always
  come from operator configuration — CROWler never discovers endpoints.
* A 30s HTTP timeout bounds in-flight I/O and an 8 MiB cap bounds retained
  provider output; non-2xx provider statuses surface as explicit step
  errors. Provider errors carry only the HTTP status and a fixed category
  (authentication, authorization, rate limit, server error, timeout,
  redirect, TLS, transport failure). They never echo the response body,
  prompt, endpoint URL, hostname, query string, or credentials.
* Identity, contract, budget, and delegation gates run before any transport.

References: <https://docs.ollama.com/api/openai-compatibility>,
<https://docs.ollama.com/capabilities/tool-calling>.

#### 11.2.2 Authorized tool execution (`AgentToolLoop`)

Phase 2 tool proposals are inert data. The opt-in `AgentToolLoop` action
runs a bounded synchronous loop over vetted read-only tools
(`get_source_status`, `search_indexed_pages`, `get_source_crawl_status`,
`find_scraped_field_metadata`, `find_artifact_metadata`): at most 4 model
rounds, 8 tool calls, 16 KiB per observation, 64 KiB aggregate, 30 s elapsed,
with the shorter job-group deadline always prevailing. One `AgentToolLoop`
step is one job-group attempt; internal calls consume independent nested caps.

The default read-only catalog is:

| Tool | Arguments | Safe result |
| --- | --- | --- |
| `get_source_status` | `source_id` | Source metadata; no config or account linkage. |
| `search_indexed_pages` | `query`, optional `source_id`, optional `limit` (1..10) | Bounded page metadata and snippets. |
| `get_source_crawl_status` | `source_id` | Current crawl status, timestamps, engine and safe operational flags; no raw `last_error` text, config or account linkage. Multiple status rows use the latest `last_updated_at`/`last_crawled_at`, matching the resource-status evaluator. |
| `find_scraped_field_metadata` | `source_id`, `field` (1..128), `value` (1..500), optional `limit` (1..10, default 5) | Source UID, index ID, page URL, matched field, timestamps and rank. Raw `json_val` is never returned. |
| `find_artifact_metadata` | `source_id`, `field` (1..128), `value` (1..500), optional `limit` (1..10, default 5) | Artifact ID, source type, source UID, page URL, matched field, timestamps and rank. Artifact content is never returned. |

All five require `db_read`, an explicit run allowlist, trusted standing and the
existing source scope. The `all` capability never satisfies the allowlist or
scope. Source filtering is performed inside the database search function before
`LIMIT`; the Go adapters also reject cross-source rows as defense in depth. A
missing source is reported as `scope_denied`; database failures are generic tool
errors without driver text. The new search tools use bound field/value
parameters and never construct SQL from model input.

Read-only external MCP tools can be admitted alongside the native catalog when
an operator approves a local stdio server or an explicitly approved Streamable
HTTP endpoint and its exact read-only tool pairs. The model-facing tool ID is
namespaced as `mcp_<server>_<tool>`; unapproved, mutation-capable or dynamically
advertised tools never enter the registry. HTTP endpoints, TLS roots,
credentials, network exceptions and redirect policy are operator-only values.
Mutation tools require an explicit `effect: mutation` and proposal opt-in and
are never registered through the read-only path. See
[`mcp-read-only.md`](mcp-read-only.md) and
[`mcp-mutation-authorization.md`](mcp-mutation-authorization.md).

State-changing crawl scheduling is **not** in the default read-only catalog.
WP-03B2C adds an opt-in `request_source_crawl` mutation tool. It is admitted
only through `RegisterMutation()`, a `mutation_policy` with `enabled: true`, an
explicit operation allowlist, a non-empty source scope and a finite quota. The
model may send only `{"source_id": 42}`. The tool persists a durable,
run/tool-call-bound proposal and returns `approval_required`; it never approves
or schedules by itself. An authenticated operator issues the exact approval and
submits it through `/v1/console/crawl/approvals/submit`, which reuses
`ScheduleSourceCrawlRequest()` and its source lock, ownership revalidation,
approval revalidation and idempotency checks.

The internal approved scheduling contract, durable idempotency semantics,
request versus execution states and approval boundary are documented in
[`crawl_scheduling_foundation.md`](crawl_scheduling_foundation.md). WP-03B2A/WP-03B2B
add the trusted principal, authoritative source ownership, durable approval
store, operator approval endpoints, final-mutation revalidation and stable
proposal lifecycle documented in
[`crawl_request_authorization.md`](crawl_request_authorization.md). The
authorizer requires an explicit operation allowlist, trusted source scope,
source ownership, authenticated principal, positive quota, run-bound durable
approval, and verification by a trusted approval authority. A nil verifier or
source authorizer fails closed. Source creation derives `usr_id` from the
authenticated local user when API authentication is enabled. The legacy
`ScheduleSourceCrawl()` path remains unchanged for existing internal callers.

Every proposed call passes, in order: explicit opt-in, valid identity with
enforcement on, trusted registry membership, explicit run allowlist (the
`all` wildcard never satisfies it), required capabilities (or `all`),
trusted standing plus contract (`tools` / `tool:<name>` bans), Draft-07
argument-instance validation, tool resource scope, and time/count budgets.
Denials carry stable reason codes and stop the run after 3 consecutive
denials; failures never print prompts, arguments, or credentials. Tool
results are size-bounded, secret-redacted observations returned as
`role:"tool"` messages with matching `tool_call_id`s; the run ends on final
text, budget exhaustion, cancellation, or provider error.

Policy fields (`allowlist`, `limits`, `allowed_sources`, `mutation_policy`) must be statically
declared — input references there are rejected — and `AgentToolLoop`
requires the `tool_execution` capability plus identity enforcement (`all`
without enforcement still refuses). The inference-endpoint fields
(`provider`, `url`, `auth`, `model`) are equally static: `$response`,
`$event` and `{{...}}` references are rejected before the provider is
resolved. If a provider explicitly reports that its model lacks tool-call
support (see `CROWLER_OLLAMA_TOOL_MODELS`), the loop denies before any HTTP
call; providers that report unknown keep the historical permissive
behaviour. See `agents/examples/tool-loop-reader.agent.yaml`.

#### 11.2.3 Goal-driven verified execution (`AgentGoalRun`)

`AgentGoalRun` is a separate opt-in action for goals that must end only when
machine-checkable acceptance criteria pass. It does **not** change
`AgentToolLoop` or `AIInteraction` semantics. It requires `format_version: v2`,
identity enforcement, trust level `trusted` or above, and the
`goal_execution` capability. The capability is an entry gate, not a blanket
grant: database-backed evidence and source `resource_status` require `db_read`,
and any model invocation requires `ai_reasoning`. A goal whose criteria are
already proven by trusted initial evidence may finish without `ai_reasoning` or
a model call. Tool calls still require their own tool capabilities, the
explicit run allowlist, trust/contract checks and source scope.

The action freezes its authority at manifest load: objective, criteria,
evidence policy, budgets, allowlist, source scope, provider, URL and model are
parsed once into an immutable `AgentGoalSpec`. The action reads that frozen
spec and the engine-provided identity/scope from trusted runtime context; it
never reads policy from model output, runtime params or prior-step config.
Marker rejection remains defense-in-depth, not the provenance guarantee.

Acceptance language:

* composition: `all`, `any` (no `not`);
* evidence checks: `evidence_exists`, `evidence_count`,
  `evidence_field_equals`, `evidence_field_in`, `evidence_field_number`,
  `evidence_scope`;
* direct checks: `resource_status` for a source (the Information Seed variant is disabled in v1 pending an approved seed authorization scope);
* `event_observed` is defined but **disabled in v1** until trusted event
  producer provenance is approved. Crawl completion must be proven from source
  status/indexed-page evidence, not a notification event.

Zero-result criteria require an explicit, verified query-completion record.
An empty set caused by an unavailable provider, a failed query, a truncated
result or a missing completion observation is never treated as proof that the
count is zero. `evidence_count` with `eq: 0` passes only after a completed,
untruncated query returned no matches.

Database-backed providers resolve the source with a context-aware lookup. A
missing source is an invalid evidence request and an operational lookup failure
is unavailable; neither becomes a completed zero-result query. Only a successful
source lookup followed by a successful status/field read can prove zero matching
records.

`any` composition is fail-closed: a passing criterion cannot hide a `denied`
or verification `error` result in another criterion, at top level or inside a
nested `any`. A pass may still satisfy `any` when the other criteria are merely
`unavailable` or not satisfied.

Evidence is trusted only when it comes from a registered read-only provider or
an authorized, pinned tool observation. `source_metadata`, `scraped_field` and
`artifact` selectors require `source_id`; `tool_observation` requires `tool`
and `arguments_sha256`. Page titles, snippets, scraped values and artifact
content are untrusted; field comparisons outside a kind's verified field set
are rejected with `untrusted_path`. Evidence is bound to a
fresh run ID/nonce, agent identity, source scope, goal-spec hash, ledger ID and
expiry; replayed, forged, tampered or cross-run evidence is rejected. Record
integrity is checked in addition to the trust class; a hash alone is not
authority. Model text is recorded as an untrusted claim, never as proof.

The new metadata tools emit `tool_observation` evidence with the tool name,
pinned argument hash, authorized source IDs, observation time, evidence ID and
a bounded payload hash. Verified paths are limited to authoritative metadata
(`source_id`, `source_uid`, `status`, safe timestamps and `count`); raw scraped
values and artifact contents remain untrusted and are not eligible for
deterministic verification. An MCP tool that reports `IsError=true` is a failed
call: its bounded diagnostics are returned to the model, but no successful
`tool_observation` record is created and it cannot satisfy an
`evidence_exists` criterion. A successful MCP call remains ordinary
`tool_observation` evidence and never becomes `system_verified` evidence.

Selector and source binding are enforced: a provider must return the requested
kind, an explicit source identity matching the selector and run scope, and
matching selector fields where applicable. `page_url`, `status`,
`json_field`/selected field and the selected value are checked against the
observation; provider-supplied selector hashes are ignored. Missing,
wrong-kind, wrong-field, wrong-value, wrong-source and mixed-source
observations are rejected before admission. A request for source 7 cannot be
satisfied by source 8.

Freshness applies to both the trusted read time and the underlying data time.
`source_status`, `indexed_page`, `scraped_field` and `artifact` evidence
require a meaningful underlying timestamp when a freshness bound applies; a
missing or malformed timestamp is unavailable/stale, never fresh.
`source_metadata` and `tool_observation` are point-in-time checks of the
current verified read/observation; their read/observation time is authoritative.
A fresh read of an old crawl cannot satisfy a freshness-bound criterion.
Query-completion records are run/ledger/spec bound, timestamped, and must have
consistent kind, selector, count and limit; fabricated, stale, failed or
truncated completion records cannot prove zero matches.

Before any model request, `AgentGoalRun` rejects an explicitly
tool-incompatible provider and applies the agent contract's provider/model
restrictions. Unknown provider capability remains permissive for compatibility;
explicitly unsupported tool calling is denied without an HTTP request.

Terminal states are `criteria_met`, `incomplete`, `budget_exhausted`,
`cancelled`, `denied`, `provider_error`, `tool_error` and
`verification_error`. Only `criteria_met` maps to action-level success; all
other states return an action error with the typed result in `output`.

Default budgets preserve the `AgentToolLoop` posture (4 model rounds, 8 tool
calls, 16 evidence records, 32 KiB evidence bytes, 64 KiB tool-result bytes,
30 s). Explicit values may reach the approved ceilings (8 rounds, 16 calls,
32 records, 64 KiB evidence bytes, 2 min). The inherited job-group deadline
always wins. Direct evidence provider reads consume evidence budgets but not
model tool-call budgets. A final model response with unmet criteria ends as
`incomplete`; there is no automatic repair turn in v1.

Minimal shape:

```yaml
- action: AgentGoalRun
  params:
    provider: ollama
    url: "http://ollama:11434"
    model: "qwen3:8b"
    objective: "Confirm source 7 has indexed pages."
    prompt: "Gather evidence; do not claim success without proof."
    allowlist:
      - get_source_status
      - search_indexed_pages
    allowed_sources:
      - 7
    evidence:
      allow:
        - source_status
        - indexed_page
        - tool_observation
    acceptance:
      mode: all
      criteria:
        - id: pages_indexed
          description: "Source 7 has indexed pages."
          predicate:
            kind: evidence_count
            evidence: indexed_page
            where:
              source_id: 7
            op: gte
            value: 1
```

See `agents/examples/goal-source-reader.agent.yaml`,
`agents/examples/goal-source-any.agent.yaml` and
`agents/examples/goal-crawl-metadata-reader.agent.yaml`. The schema defines the
public field names; the approved design package under `artifacts/agentic/`
documents the full contract, evidence model and test plan.

### 11.3 `DBQuery`

Use `DBQuery` to query a database.

Minimal form:

```yaml
- action: DBQuery
  params:
    query: "SELECT source_id, url, status FROM Sources WHERE status = 'new' LIMIT 10"
```

Optional connection parameters:

```yaml
- action: DBQuery
  params:
    db_type: postgres
    db_host: db.internal
    db_port: 5432
    db_name: SitesIndex
    db_user: crowler
    db_password: ${CROWLER_DB_PASSWORD}
    query: "SELECT ticker, beta, var_95 FROM portfolio_positions"
```

If no external DB connection settings are provided, the runtime may use the current CROWler database.

Authoring guidance:

* Treat `DBQuery` as sensitive.
* Prefer read-only queries unless the agent is explicitly designed for writes.
* Avoid building SQL directly from untrusted `$response` values.
* Use least privilege database credentials.

### 11.4 `RunCommand`

Use `RunCommand` to execute a system command.

Example:

```yaml
- action: RunCommand
  params:
    command: echo "identity mode"
```

Authoring guidance:

* Treat `RunCommand` as highly sensitive.
* Avoid it unless needed.
* Require explicit capability, trust level, constraints, and contract restrictions.
* Never inject untrusted `$response` values into shell commands without validation.
* Prefer `PluginExecution`, `APIRequest`, or `DBQuery` where possible.

### 11.5 `PluginExecution`

Use `PluginExecution` to execute a loaded CROWler plugin.

Example:

```yaml
- action: PluginExecution
  params:
    plugin_name: normalize_advisory_payload
    severity_hint: high
```

Required parameter:

* `plugin_name`.

Authoring guidance:

* Plugins must already be loaded by CROWler.
* Plugins are JavaScript-based in the CROWler plugin model.
* Use plugins for domain-specific transformations, enrichment, integration, or browser/runtime capabilities not directly represented by built-in actions.


#### Information Seed candidate plugin contract

Plugins registered with `event_type: information_seed_candidate` are used by
Information Seed discovery as candidate policy gates. They receive `params.seed`,
`params.candidate`, `params.metadata`, and `params.source_defaults`; they must
return `accepted`, `score`, and `reason`, with optional `source_overrides`,
`tags`, and `metadata`. Source overrides are intentionally limited to `name`,
`priority`, `restricted`, `flags`, and `source_config` so plugins cannot change
candidate URL, category, user ownership, or seed linkage. The seed-level default
comes from `InformationSeed.config.source_config`; a plugin should return a
complete replacement in `source_overrides.source_config` when the crawl config
must use `params.candidate.url` or other candidate-specific values.

The Information Seed runner enforces the configured plugin timeout, maximum JSON
output size, output schema validation, and safe override validation before it
applies either the plugin accept/reject decision or any source overrides. Empty
plugin chains pass candidates through unchanged. `candidate_plugins` is both an
ordered execution list and an allow-list: omitted means all registered candidate
processors run in registration order; present means only matching named
processors run, in the list order, with duplicate or unknown names ignored. Valid
`accepted: false` output rejects only that candidate. Malformed output, timeout,
oversize output, or unsafe overrides reject that candidate and are reported as
processor errors; if no candidates remain, the seed is marked failed. See
[`doc/plugins.md`](plugins.md#information-seed-candidate-plugins) and
[`schemas/crowler-infoseed-candidate-plugin-schema.json`](../schemas/crowler-infoseed-candidate-plugin-schema.json)
for the full contract.

### 11.6 `CreateEvent`

Use `CreateEvent` to emit an event into CROWler.

Example:

```yaml
- action: CreateEvent
  params:
    event_name: competitor_digest_ready
    event_type: marketing.competitor.digest
    source: "0"
    details:
      summary: "$response"
```

Common parameters:

* `event_name`,
* `event_type`,
* `source`,
* `details`,
* payload fields supported by your runtime.

Event authoring guidance:

* Namespace event types, for example `security.finding.generated`.
* Keep event contracts stable.
* Include correlation IDs when possible.
* Emit observability events at important workflow boundaries.

### 11.7 `Decision`

Use `Decision` to branch based on an expression and optionally delegate to another agent.

If/else form:

```yaml
- action: Decision
  params:
    condition:
      condition_type: if
      expression: '$response.severity == "critical"'
      on_true:
        agent_id: soc-incident-responder
      on_false:
        agent_id: soc-lowrisk-enricher
```

Strict legacy-compatible form may require `agent_name` in branches:

```yaml
- action: Decision
  params:
    condition:
      condition_type: if
      expression: '$response.status_code == 200'
      on_true:
        agent_name: SuccessHandler
      on_false:
        agent_name: FailureHandler
```

Switch-style decision is also supported by the current schema using `condition_type: switch` with `cases`:

```yaml
- action: Decision
  params:
    condition:
      condition_type: switch
      expression: "$response.category"
      cases:
        - case: critical
          agent_name: CriticalHandler
        - case: low
          agent_name: LowRiskHandler
```

Branch targets may use:

* `agent_id`, preferred in v2,
* `agent_name`, useful for local or legacy manifests,
* `call_agent`, legacy alias.

When targeting the strict schema, verify which branch target keys are accepted.

## 12. Delegation model

Delegation lets one agent call another agent from a `Decision` branch. This supports coordinator-specialist architectures.

Resolution order in the guide-level model:

1. `agent_id`, if present,
2. `agent_name`, if present,
3. `call_agent`, as legacy fallback.

Example coordinator branch:

```yaml
- action: Decision
  params:
    condition:
      condition_type: if
      expression: '$response.risk_score >= 90'
      on_true:
        agent_id: high-risk-responder
      on_false:
        agent_id: watchlist-enricher
```

Runtime policy gates may enforce:

* caller must have `call_plugin` capability or equivalent,
* caller trust level must be greater than or equal to callee trust level,
* caller and callee contracts must not forbid delegation,
* forbidden action patterns must not match the delegation path,
* delegation cycles must be detected and denied.

Authoring guidance:

* Prefer `agent_id` for durable cross-file delegation.
* Use `agent_name` for local readability and backward compatibility.
* Give coordinator agents `call_plugin` capability.
* Keep specialist agents narrow and domain-specific.
* Avoid deep delegation chains unless necessary.
* Design explicit fallback branches.

## 13. Governance and runtime feature flags

Identity, contract, and memory controls may be guarded by runtime rollout flags in `config.yaml`.

Guide-level example:

```yaml
agent:
  identity_enforcement: false
  contract_enforcement: false
  memory_runtime: false
```

These defaults preserve legacy compatibility. Enable them progressively.

### 13.1 Identity enforcement

When enabled, runtime may enforce:

* action capability gates,
* trust-level gates for sensitive actions,
* constraints such as `max_steps`, `time_budget`, and `event_rate_limit`,
* delegation trust compatibility.

### 13.2 Contract enforcement

When enabled, runtime may check:

* `agent_contract.forbidden_actions`,
* delegation restrictions,
* action restrictions,
* declared failure policy.

### 13.3 Memory runtime

When enabled, steps may receive memory context and optional read/write helpers:

```yaml
memory_read_key: previous_summary
memory_write_key: latest_research_map
memory_write_value: "$response"
memory_ttl: 24h
```

Memory modes:

* `none`,
* `ephemeral`,
* `persistent`.

Authoring guidance:

* Use `none` for stateless workflows.
* Use `ephemeral` for short-lived context.
* Use `persistent` only when there is a clear retention need.
* Always set a namespace.
* Use TTLs for bounded data lifecycle.

## 14. AI provider model

`AIInteraction` and `AgentToolLoop` use a provider abstraction. The built-in
provider is `openai-compatible`; `openai` is a registered alias with identical
transport behaviour (kept for shipped manifests and earlier documentation).
A first-class `ollama` provider reuses the same transport with
Ollama-specific endpoint handling and capability reporting. Additional
providers can register through the Go `RegisterLLMProvider` API (tests use
mock providers this way). See
`docs/crowler-agents/local-llm-providers.md` for the extension contract.

Provider settings may be resolved in this precedence order:

1. Step `params`,
2. `params.config.ai`,
3. `params.config`,
4. runtime default.

Normalized AI inputs may include:

* `provider`,
* `url`,
* `auth`,
* `model`,
* `messages`,
* `prompt`,
* `temperature`,
* `max_tokens`,
* `top_p`,
* `presence_penalty`,
* `frequency_penalty`,
* other provider extras.

Provider endpoints are operator configuration. In `AgentToolLoop`, the
`provider`, `url`, `auth` and `model` fields must be statically declared; any
`$response`, `$event` or `{{...}}` reference in them is rejected before the
provider is resolved, including in the `config.ai` fallback and in a config
inherited from a previous step. A prior model response or event can therefore
never select the inference endpoint or its credential. `AIInteraction` keeps
its legacy dataflow behaviour for compatibility.

### 14.1 Ollama (first-class local provider)

Set `provider: ollama` and point `url` at the Ollama server. A base URL is
enough; the provider appends `/v1/chat/completions`:

```yaml
- action: AgentToolLoop
  params:
    provider: ollama
    url: "http://ollama:11434"
    model: "qwen3:8b"
    prompt: "Summarize source 7."
    allowlist:
      - get_source_status
```

Rules:

* Only `http` and `https` endpoints are accepted. `localhost`,
  single-label container names (`ollama`, `crowler-ollama`) and IP literals
  are valid; embedded credentials and fragments are rejected.
* `/api/chat` is not implemented. The provider rejects it explicitly instead
  of sending an incompatible payload.
* Redirects are capped at five, and a redirect to a different scheme or
  `host:port` is blocked without forwarding `Authorization`.
* Tool support is model-dependent and is **not** inferred from the provider
  name. Operators attest tool-capable models with
  `CROWLER_OLLAMA_TOOL_MODELS` (comma-separated model names, or `*` for all):
  * unset: capability unknown; historical permissive behaviour is preserved;
  * set but empty: tool calls explicitly unsupported; `AgentToolLoop` fails
    before any HTTP call;
  * set with names: only those models are attested; other models fail before
    any HTTP call.
* The opt-in live tests are split by contract:
  `CROWLER_OLLAMA_SMOKE_URL=http://host:11434 CROWLER_OLLAMA_SMOKE_MODEL=qwen3:8b go test ./pkg/agent -run TestOllamaConnectivityOptional -v`
  checks provider connectivity, while
  `... -run TestOllamaToolCallingSmokeOptional -v` requires a valid tool call
  and a correlated follow-up turn. A text-only reply fails the tool-calling
  test when a model is configured. A skipped test is not evidence of live
  Ollama support.
* `TestAgentGoalRunLiveOllamaNativeToolOptional` and its scope-denial
  counterpart additionally require `THECROWLER_POSTGRES_INTEGRATION=1` and
  the `DOCKER_POSTGRES_*` connection variables. They create and remove a
  disposable source, then exercise `get_source_crawl_status` through the real
  model and verifier.

Capability metadata is available through the optional
`ProviderCapabilityReporter` and `ModelCapabilityReporter` interfaces. The
descriptor covers chat, tool calls, structured output, streaming, tool-result
messages, cancellation and optional context/output limits. Providers that do
not implement either interface are reported as unknown for every capability.

### 14.2 OpenAI-compatible endpoint path

Recommended current pattern:

```yaml
- action: AIInteraction
  params:
    provider: openai
    url: "https://your-llm-endpoint/v1/chat/completions"
    auth: "Bearer ${LLM_API_KEY}"
    model: "gpt-4o-mini"
    messages:
      - role: system
        content: "Return strict JSON."
      - role: user
        content: "Analyze: $response"
```

### 14.3 Claude-style or other backend via gateway

If a backend does not natively match the expected request or response shape, use a gateway/proxy:

1. Keep the manifest using `provider: openai`.
2. Point `url` to an internal gateway.
3. Have the gateway translate between CROWler’s expected shape and the backend provider.
4. Preserve stable manifest shape while swapping backends internally.

### 14.4 AI step design rules

For production use:

* request strict JSON,
* include expected output keys,
* set low temperature for decisions,
* keep prompts short but specific,
* do not let AI output directly become shell commands,
* validate AI output before using it in DB queries, commands, or high-impact events.

## 15. Ruleset integration with `agent_call`

CROWler rules can invoke agents directly through `agent_call` blocks. This lets a rules execution phase enrich extraction output by calling an agent at that point in the pipeline.

Guide-level `agent_call` fields:

* `agent_name`: required,
* `params`: object,
* `timeout`: integer seconds, must be at least 1,
* `on_error`: `fail`, `continue`, or `ignore`,
* `store_as`: result key,
* `merge_strategy`: `replace`, `merge`, `append`, or `ignore`.

Defaults when omitted:

```yaml
on_error: fail
merge_strategy: replace
```

Ruleset snippet:

```yaml
selectors:
  - selector: "a.security-advisory"
    agent_call:
      agent_name: CyberIntelSummarizer
      timeout: 30
      on_error: continue
      store_as: advisory_summary
      merge_strategy: merge
      params:
        severity_hint: high
```

Authoring guidance:

* Use `on_error: continue` for enrichment that should not block scraping.
* Use `on_error: fail` for mandatory processing.
* Use `store_as` to keep outputs deterministic.
* Use `merge_strategy: merge` when adding structured enrichment to existing extraction results.

## 16. Events and event contracts

Agents commonly use events as both triggers and outputs.

A CROWler event generally contains:

```yaml
source_id: 0
event_type: crawl_completed
event_severity: low
event_timestamp: "2026-05-12T10:00:00Z"
details:
  url: "https://example.com/page"
  content: "..."
```

Important event fields:

* `source_id`: source identifier, or `0` when no source applies,
* `event_type`: event routing key,
* `event_severity`: severity label,
* `event_timestamp`: timestamp from the generating system,
* `details`: custom JSON passed to plugins and agents.

Design event contracts before writing agents.

Recommended event naming:

```text
domain.subject.verb
```

Examples:

```text
crawl_completed
security.finding.generated
security.incident.recommended
marketing.competitor.digest
finance.risk.signal
research.map.updated
agent.completed
agent.failed
```

## 17. How to create a CROWler Agent

### Step 1: Define the purpose

Write one sentence:

```text
When <trigger> happens, the agent should <collect>, <reason>, and <emit or act>.
```

Example:

```text
When a security alert event is created, classify its severity, delegate critical alerts to an incident responder, and delegate all others to a low-risk enricher.
```

### Step 2: Choose v1 or v2

Use v2 for new work.

Use v1 only for:

* legacy deployments,
* compatibility tests,
* quick local experiments,
* deployments that do not yet support identity blocks.

### Step 3: Choose the trigger strategy

Choose based on source of truth:

* `event`: automatic event-driven workflows,
* `manual`: operator-controlled runs,
* `interval`: scheduled loops,
* `agent`: internal delegation chains where supported,

### Step 4: Design event contracts

Before writing steps, define:

* input event type,
* required `details` fields,
* emitted event types,
* output payload shape,
* error event shape.

### Step 5: Compose steps

A common pattern is:

1. collect: `APIRequest`, `DBQuery`, or `PluginExecution`,
2. reason: `AIInteraction` or `Decision`,
3. act: `CreateEvent`, `PluginExecution`, `RunCommand`, or delegation.

### Step 6: Add governance

For v2, add:

* stable `agent_id`,
* owner,
* trust level,
* narrow capabilities,
* constraints,
* memory policy,
* contract.

### Step 7: Validate

Run:

```bash
crowler-agt agents lint <file>
crowler-agt agents validate --strict <file>
```

Fix schema and semantic errors before deployment.

### Step 8: Deploy

Common deployment options:

* place files under configured `agents.path` glob patterns,
* reload or restart services so the registry refreshes,
* upload at runtime through the events API upload endpoint where available.

### Step 9: Trigger a test

Trigger manually or submit a test event.

Example flow:

1. upload or reload agent,
2. create test event,
3. inspect emitted events,
4. check logs,
5. tighten policy,
6. add CI validation.

## 18. CLI workflow

Use the `crowler-agt agents` workflow:

```bash
crowler-agt agents lint <file>
crowler-agt agents validate --strict <file>
crowler-agt agents convert json2yaml <input.json> [output.yaml]
crowler-agt agents convert yaml2json <input.yaml> [output.json]
```

### 18.1 `lint`

Use for schema and compatibility-oriented checks.

### 18.2 `validate --strict`

Use for semantic validation beyond the schema. Strict validation may check:

* naming quality,
* trigger completeness,
* `trigger_type` and `trigger_name` pairing,
* decision target resolvability,
* memory TTL duration format,
* agent identity and first job name alignment,
* delegation graph errors,
* unsupported action parameters.

### 18.3 CI recommendation

Run strict validation in CI for every manifest:

```bash
for file in agents/**/*.yaml; do
  crowler-agt agents lint "$file"
  crowler-agt agents validate --strict "$file"
done
```

## 19. Deployment and runtime integration

### 19.1 Agent file loading

CROWler configuration can define agent load locations. Agents may be loaded from local or remote paths depending on deployment configuration.

Typical local pattern:

```yaml
agents:
  - type: local
    path:
      - "./agents/*.yaml"
    agents_timeout: 60
    plugins_timeout: 60
```

Common location settings include:

* `path`,
* `type`: `local`, `http`, `s3`, or deployment-supported values,
* `host`,
* `port`,
* `region`,
* `token`,
* `secret`,
* `timeout`,
* `agents_timeout`,
* `plugins_timeout`,
* `sslmode`,
* `refresh` where supported.

### 19.2 Reloading

Depending on deployment mode, agents may be reloaded by:

* service restart,
* service reload,
* configuration/rules reload mechanisms,
* runtime upload endpoint.

Use the deployment method supported by your CROWler version.

## 20. Using agents through `crowler-events` and `crowler-api`

### 20.1 `crowler-events`

`crowler-events` acts as the control plane for events and uploads.

Guide-level endpoints:

```text
POST /v1/event/create
POST /v1/event/schedule
GET  /v1/event/status
POST /v1/event/remove            (GET deprecated)
POST /v1/event/remove_before     (GET deprecated)
GET  /v1/event/list?limit=&offset=
POST /v1/upload/agent
POST /v1/upload/ruleset
POST /v1/upload/plugin
```

When Events authentication is enabled, event and upload endpoints require a
bearer token with the `events:*` scope; `/v1/agent/run` also accepts
`events:agent:run`. Reserved control-plane event types/actions (`system_event`,
`crowler_heartbeat*`, `new_agent`, `new_plugin`, `new_ruleset`,
`db_maintenance`, `update_debug_level`) are restricted to authenticated
administrators and are rejected when authentication is disabled. Updates are
authorized against both the stored event and the submitted replacement;
deletion and bulk `remove_before` protect existing reserved events in the same
transaction as the mutation (mixed bulk removals are rejected atomically for
non-administrators). Reserved-type matching uses lower/trim literal prefix
semantics equivalent to the Go predicate in SQL as well, so underscores are
literal characters and lookalikes such as `crowlerXheartbeat` remain ordinary
events. Arbitrary event `details` follow the shared JSON numerical policy:
unsafe numbers and PostgreSQL-incompatible tokens are preserved as exact
strings across create, schedule, update and status/list readback, while
ordinary details remain numeric. Internal event generation is unaffected
because it does not go through the HTTP mutation handlers. Oversized event
request bodies, including oversized trailing content after a valid JSON
document, return HTTP 413. `GET /v1/event/list` is bounded with a default limit
of 100 and maximum of 1000. `remove` and `remove_before` accept POST; GET
remains available with `Deprecation` and `Warning` headers.

For uploads, use multipart form with the type-specific file field:

```text
agent
ruleset
plugin
```

Uploads enforce a 1 MiB file limit and accept only bare filenames with
allow-listed extensions (`.yaml`, `.yml` or `.json` for agents and rulesets;
`.js` for plugins). Hidden names, path separators, traversal, symlinks and
existing destination collisions are rejected. Agent manifests are strictly
validated, rulesets are schema validated, and plugins are syntax/metadata
validated without executing them. Installation uses an atomic no-replace
hard-link operation (safe across independent Events processes sharing storage
and failing safely if the filesystem lacks the guarantee) and rolls back the
file and registry entry if registration or announcement fails. Announcement
events contain filename/type metadata only, never the full file content.

Operational flow:

1. Submit an event.
2. Event worker routes the event type to plugins and agents.
3. Matching agents execute.
4. Downstream events are emitted and persisted.
5. Event list/status endpoints are used for inspection.

### 20.2 `crowler-api`

`crowler-api` is the data plane for retrieval, search, and console capabilities. Agent workflows can use it through `APIRequest` steps.

Practical pattern:

* Use `crowler-events` for orchestration.
* Use `crowler-api` for discovery, query, and operational data retrieval.

Example:

```yaml
- action: APIRequest
  params:
    request_type: GET
    url: "http://crowler-api:8080/v1/search?q=title:security"
```

## 21. Migration from v1 to v2

To migrate a legacy jobs-only manifest:

1. Keep existing `jobs` unchanged.
2. Add `format_version: v2`.
3. Add `agent_identity`.
4. Set at least:

   * `agent_id`,
   * `name`,
   * `trust_level`,
   * `capabilities`.
5. Ensure `agent_identity.name == jobs[0].name`.
6. Add constraints.
7. Add memory policy.
8. Add contract.
9. Run lint and strict validation.
10. Test with identity enforcement disabled first, then progressively enable enforcement.

Capability migration notes:

* Pre-existing runtime spellings map to canonical names: `run_command` to
  `command_execution`, `create_event` to `emit_event`, `db_query` to
  `db_read`/`db_write` (classified per statement), `ai_interaction` to
  `ai_reasoning`. Old spellings keep working where previously accepted, but
  new manifests must use canonical names.
* Agents that delegate (`Decision` with `call_agent`/`agent_name`) need the
  `delegate` capability, which older manifests predate.
* An explicit v2 identity with no capabilities grants nothing under
  enforcement; only legacy v1 jobs-only manifests derive the `all` grant.

Legacy input:

```yaml
format_version: v1
jobs:
  - name: LegacyDiscoveryJob
    process: serial
    trigger_type: manual
    trigger_name: legacy_discovery
    steps:
      - action: RunCommand
        params:
          command: echo "legacy mode"
```

Migrated v2:

```yaml
format_version: v2
agent_identity:
  agent_id: legacy-discovery-job
  name: LegacyDiscoveryJob
  version: 1.0.0
  agent_type: executor
  owner: platform
  trust_level: restricted
  capabilities:
    - command_execution
  constraints:
    max_steps: 3
    time_budget: 10s
  memory:
    scope: none
    namespace: legacy-discovery-job
  agent_contract:
    guarantees:
      - "Executes only the declared diagnostic command."
    assumptions:
      - "Manual trigger is operator-controlled."
    forbidden_actions:
      - "call_plugin:*"
    failure_policy: fail_fast
jobs:
  - name: LegacyDiscoveryJob
    process: serial
    trigger_type: manual
    trigger_name: legacy_discovery
    steps:
      - action: RunCommand
        params:
          command: echo "legacy mode"
```

## 22. Production checklist

Use this checklist before deploying a new agent.

Identity and naming:

* Use `format_version: v2`.
* Set a stable lowercase-hyphen `agent_id`.
* Ensure `agent_identity.name` matches `jobs[0].name`.
* Set `version`.
* Set `owner`.
* Add `description` and `goal`.

Triggers and events:

* Define trigger pair explicitly.
* Ensure emitted event types are namespaced.
* Define input and output event contracts.
* Include correlation IDs when possible.

Actions:

* Use canonical action names.
* Use schema-compatible parameters.
* Avoid `RunCommand` unless necessary.
* Treat `DBQuery` as sensitive.
* Use `PluginExecution` for reusable domain logic.

Governance:

* Use least privilege capabilities.
* Set conservative trust level.
* Define constraints.
* Define memory policy.
* Define forbidden actions.
* Define failure policy.

AI:

* Ask for strict JSON.
* Include schema hints in prompts.
* Use low temperature for decisions.
* Validate AI output before high-impact actions.

Delegation:

* Prefer `agent_id`.
* Add `call_plugin` capability to coordinators.
* Ensure target agents exist.
* Avoid cycles.
* Keep specialists narrow.

Validation and deployment:

* Run lint.
* Run strict validation.
* Test with sample events.
* Inspect emitted events.
* Add CI checks.
* Roll out enforcement flags gradually.

## 23. Common authoring errors and fixes

### `trigger_type and trigger_name must both be set`

Fix: define both fields on every job.

```yaml
trigger_type: event
trigger_name: crawl_completed
```

### `agent_identity.name must match jobs[0].name`

Fix: align names exactly.

```yaml
agent_identity:
  name: SOCTriageCoordinator
jobs:
  - name: SOCTriageCoordinator
```

### `Decision branch must include one of agent_id, agent_name, or call_agent`

Fix: add a concrete target in each branch.

```yaml
on_true:
  agent_id: high-risk-responder
on_false:
  agent_id: watchlist-enricher
```

If strict schema requires `agent_name`, use:

```yaml
on_true:
  agent_name: HighRiskResponder
on_false:
  agent_name: WatchlistEnricher
```

### `Decision target is not resolvable`

Fix: ensure the target exists locally or in the registered agent registry.

### `agent_identity.memory.ttl must be a valid Go duration`

Fix: use Go duration strings:

```yaml
ttl: 30s
ttl: 10m
ttl: 1h
ttl: 24h
```

### `timeout must be >= 1` in rules `agent_call`

Fix:

```yaml
timeout: 30
```

### `APIRequest missing request_type`

Fix: strict schemas may require `request_type` rather than `method`.

```yaml
params:
  request_type: GET
  url: "https://example.com"
```

### `AIInteraction missing prompt or messages`

Fix: include either `prompt` or `messages` with `model`.

```yaml
params:
  model: gpt-4o-mini
  prompt: "Summarize $response as JSON"
```

### Agent not executing

Check:

* the agent is loaded,
* the trigger pair matches exactly,
* the event type is correct,
* service reload occurred,
* validation passed,
* logs show no policy denial.

### Delegation failing

Check:

* target exists,
* target ID or name matches,
* caller has delegation capability,
* trust level allows the call,
* contract does not forbid delegation,
* no cycle was introduced.

### Memory not present

Check:

* memory runtime flag is enabled,
* memory scope is not `none`,
* namespace is set,
* TTL is valid,
* step memory keys are supported by your runtime.

## 24. Domain examples

### 24.1 Cybersecurity: SOC triage coordinator

Use case: deterministic escalation path with auditable branching.

Illustrative sketch (not directly executable): `security.alert.created` is a
hypothetical deployment-local event, and the delegation targets below stand
in for operator-registered agents.

```yaml
format_version: v2
agent_identity:
  agent_id: soc-triage-coordinator
  name: SOCTriageCoordinator
  version: 1.0.0
  agent_type: coordinator
  owner: team:secops
  trust_level: trusted
  capabilities:
    - call_plugin
    - emit_event
    - ai_reasoning
    - delegate
  constraints:
    max_steps: 8
    time_budget: 30s
  memory:
    scope: persistent
    namespace: soc-triage
    retention: 500
  agent_contract:
    guarantees:
      - "Routes critical alerts to incident response."
      - "Routes non-critical alerts to enrichment."
    assumptions:
      - "Input event details contain alert_payload."
    forbidden_actions:
      - "RunCommand"
    failure_policy: emit_event
jobs:
  - name: SOCTriageCoordinator
    process: serial
    trigger_type: event
    trigger_name: security.alert.created
    steps:
      - action: AIInteraction
        params:
          url: "https://api.openai.com/v1/chat/completions"
          provider: openai
          model: gpt-4o-mini
          temperature: 0.1
          prompt: >
            Classify alert severity from $response.alert_payload.
            Return strict JSON with keys severity and rationale.
      - action: Decision
        params:
          condition:
            condition_type: if
            expression: '$response.severity == "critical"'
            on_true:
              agent_id: soc-incident-responder
            on_false:
              agent_id: soc-lowrisk-enricher
```

Compatibility variant for strict branch schemas:

```yaml
on_true:
  agent_name: SOCIncidentResponder
on_false:
  agent_name: SOCLowRiskEnricher
```

### 24.2 Cybersecurity: surface monitor pattern

Pattern:

1. Trigger on `crawl_completed` (requires `crawler.create_event_when_done: true`).
2. Enrich with threat intelligence through `APIRequest`.
3. Score with `AIInteraction`.
4. Branch with `Decision`.
5. Create incident through plugin or emit `security.incident.recommended`.

Skeleton:

```yaml
format_version: v2
agent_identity:
  agent_id: cybersecurity-surface-monitor
  name: CybersecuritySurfaceMonitor
  version: 1.0.0
  agent_type: coordinator
  owner: team:secops
  trust_level: trusted
  capabilities:
    - api_request
    - ai_reasoning
    - plugin_execution
    - emit_event
    - delegate
  constraints:
    max_steps: 10
    time_budget: 45s
  memory:
    scope: ephemeral
    namespace: cybersecurity-surface-monitor
    ttl: 1h
  agent_contract:
    guarantees:
      - "Emits namespaced security events only."
    assumptions:
      - "Input page events contain URL and extracted content."
    forbidden_actions:
      - "RunCommand"
    failure_policy: emit_event
jobs:
  - name: CybersecuritySurfaceMonitor
    process: serial
    trigger_type: event
    trigger_name: crawl_completed
    steps:
      - action: APIRequest
        params:
          request_type: GET
          url: "https://example-threat-intel.local/lookup?url=$response.url"
      - action: AIInteraction
        params:
          url: "https://api.openai.com/v1/chat/completions"
          provider: openai
          model: gpt-4o-mini
          temperature: 0.1
          prompt: >
            Score risk using page data and threat intel in $response.
            Return strict JSON with keys risk_score and rationale.
      - action: Decision
        params:
          condition:
            condition_type: if
            expression: '$response.risk_score >= 90'
            on_true:
              agent_name: SOCIncidentResponder
            on_false:
              agent_name: SOCLowRiskEnricher
```

## 25. Final notes

Use this guide as an operational and authoring companion, but always validate against the exact schema and runtime version you deploy. In practice:

1. Keep conceptual design in this guide.
2. Keep manifests schema-valid.
3. Run strict validation before deployment.
4. Test with representative events and inspect outcomes.

That balance keeps agents understandable for humans and reliable for production systems.
