# anthropic-relay-compat

[中文](README.md) | English

`anthropic-relay-compat` (`v0.3.6` Experimental) is a cross-protocol thought-signature capture and replay plugin for [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) `v8.1.27+` (Plugin SDK Schema v13; not compatible with CPA v7).

When downstream clients strip original Anthropic `thinking` signatures during multi-turn tool calls, this plugin matches CPA's scheduled `selected_auth_index` and upstream model name, caches signed thinking blocks strictly in memory, and restores them on subsequent turns. As long as the upstream target format is Anthropic Messages (`claude`), it works seamlessly across **Claude, OpenAI Chat Completions, OpenAI Responses, and Gemini** downstream clients (both streaming and non-streaming). Non-Anthropic upstreams are bypassed untouched.

> [!IMPORTANT]
> Experimental plugin — validate in an isolated environment before production rollout. Assign separate CPA client API keys to distinct callers; shared keys cannot isolate end-user signature contexts.

## UI Previews

### 1. Overview & Live Diagnostics

Displays signature restoration hit rate, LRU signature cache and active capture memory budgets (32 MiB each), no-op hot-reload count, cumulative diagnostic counters, and a paginated, searchable table of redacted diagnostic events.

![Overview and live diagnostics](assets/previews/overview-en.png)

### 2. Rules, Credentials & Match Simulator

Merges Claude OAuth and API Key credentials from CPA (redacted in browser memory only), supports All / Enabled / Disabled filtering, allows pre-configuring disabled credentials, and includes an instant Rule Match Simulator.

![Rules editor and match simulator](assets/previews/rules-en.png)

### 3. Capture & Cache Parameters (Dark Theme)

Provides one-click presets (Default / Long Agent / Compact) with form validation, and inherits CPAMC's native host theme (Parchment / Pure White / Dark) and locale (Simplified Chinese / Traditional Chinese / English) automatically.

![Capture and cache settings in dark theme](assets/previews/settings-dark-en.png)

## Key Features

- **Cross-Protocol Downstream Support**: Works for sequential and parallel tool calls from Claude, OpenAI Chat Completions, OpenAI Responses, and Gemini clients (streaming and non-streaming) targeting upstream Anthropic Messages.
- **Two-Tier Matching & Sliding TTL**:
  - Primary exact-prefix lookup (`cache_hit`) scoped by caller scope, source format, auth index, model, `system`, `tools`, visible history, and full prefix.
  - Turn-level fallback (`cache_hit_turn`) when dynamic `system`/`tools` updates, context trimming, or CPA-derived `metadata.user_id` drift break the exact prefix — still isolated by caller, credential, model, protocol, and caller `metadata`, verifying complete `tool_use` / `tool_result` integrity and failing closed on conflicts (`ambiguous`).
  - Verified replay hits slide the cache entry expiration to `now + cache-ttl`, preventing active long-running agent sessions from expiring mid-conversation.
- **Embedded Single-File Management Console**: Automatically registers an **Anthropic Relay Compat** entry in the CPAMC sidebar (`/v0/resource/plugins/anthropic-relay-compat/app`), reusing the host management session (`enc::v2::` / `enc::v1::`) with optional memory-only manual key entry.
- **Rich Credential Metadata & Disabled Pre-Configuration (v0.3.5)**: Combines Go-side `host.auth.list` ∪ `host.auth.models` with read-only browser-redacted `GET /v0/management/claude-api-key` to show key masks, base URLs, priority, disable reasons, and model lists while letting admins pre-wire rules for disabled credentials.
- **No-Op Hot Reload Preservation (v0.3.2)**: Skips state resets when unrelated `config.yaml` changes trigger `reconfigure` (`reconfigure_noop`), and prunes only removed rules when configuration actually changes.
- **Low-Overhead Hot Path (v0.3.0)**: Enables Schema v13 request-body omission flags, zero-copy atomic fast-skip in CGO entry points, incremental streaming state machine with first-chunk early exit for plain-text turns, lock-free JSON/hashing, 512-entry / 32 MiB LRU cache, and up to 64 concurrent in-flight captures.

## Management Endpoints

| Feature | Path | Notes |
|---------|------|-------|
| Management UI | `GET /v0/resource/plugins/anthropic-relay-compat/app` | Embedded single-file console (same-origin iframe) |
| Status & Diagnostics | `GET /v0/management/plugins/anthropic-relay-compat/status` | CPA management auth required; returns config, memory budgets, counters, paginated events, and redacted credentials |
| Clear Signature Cache | `POST /v0/management/plugins/anthropic-relay-compat/cache/clear` | CPA management auth required; clears in-memory signature entries |
| Reset Diagnostics | `POST /v0/management/plugins/anthropic-relay-compat/diagnostics/reset` | CPA management auth required; resets counters and event ring buffer |

## Installation

Requires CPA `v8.1.27+` (Plugin SDK Schema v13 with registry-v2 direct install).

### Recommended: Plugin Store (CDN v2 registry)

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://cdn.jsdelivr.net/gh/xinghaix/CLIProxyAPI-Plugins-Store@cdn/registry-v2.json"
```

### Fallback: GitHub raw registry

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://raw.githubusercontent.com/xinghaix/CLIProxyAPI-Plugins-Store/main/registry-v2.json"
```

Install via Management API:

```bash
curl -X POST http://localhost:8317/v0/management/plugin-store/anthropic-relay-compat/install \
  -H "Authorization: Bearer ***"
```

### Manual Installation

Download the platform ZIP archive from [GitHub Releases](https://github.com/xinghaix/CLIProxyAPI-Plugins-Store/releases) and place the dynamic library into CPA's plugin directory:

```text
plugins/<os>/<arch>/anthropic-relay-compat-v0.3.6.{so|dylib|dll}
```

Restart CPA after installing or upgrading; already loaded dynamic libraries are not hot-swapped.

## Configuration Example

```yaml
plugins:
  enabled: true
  configs:
    anthropic-relay-compat:
      enabled: true
      diagnostics: false
      capture-timeout: 15m    # 1s to 1h, counted from matched request start
      max-response-kib: 2048  # integer 1 to 4096 (default 2 MiB)
      cache-ttl: 30m          # 1s to 24h, slides on active replay hits
      rules:
        - auth-indexes: ["auth-claude-01", "auth-claude-02"]
          models: ["claude-sonnet-4-6", "claude-*"]
        - auth-indexes: ["auth-claude-03"]
          models: ["*"]
```

### Field Reference

| Field | Type | Default | Description |
|-------|------|---------|-------------|
| `enabled` | boolean | controlled by CPA | CPA plugin enable switch. |
| `diagnostics` | boolean | `false` | Emits redacted diagnostic events (no bodies, keys, or signatures) to CPA stderr logs. |
| `capture-timeout` | duration | `15m` | Maximum capture duration per response (`1s`–`1h`), measured from request match. |
| `cache-ttl` | duration | `30m` | Signature cache TTL (`1s`–`24h`); slides on verified replay hits. |
| `max-response-kib` | integer | `2048` | Max captured response size (`1`–`4096` KiB). |
| `rules` | array | `[]` | Matching rules; each combines exact `auth-indexes` and case-sensitive `models` (`*` wildcard). |

Rules are unioned; within a rule, both auth index and model pattern must match. Signatures are never reused across different actual credentials or models, even within the same rule. Update rules whenever an `auth-index` changes. All defaults are exposed via `ConfigFields` for editing in CPA's modal or the embedded console.

> Legacy v0.1.0 `auth-index` and `model` single-value fields remain supported. Remove legacy fields when migrating to `rules` (saving in the embedded UI migrates cleanly); do not mix both non-empty forms. Empty rules keep the plugin in bypass standby; invalid configs are rejected on load.

## Mechanism & Boundaries

- Signed thinking blocks are kept strictly in RAM — **never logged or written to disk**.
- Non-Claude downstream requests use CPA's native protocol translation hooks to capture and restore signatures on the Anthropic side (requires usable non-deferred function tool definitions; skips requests containing only custom or `defer_loading` tools and strips internal correlation tags automatically; drain in-flight requests before disabling or replacing the library).
- Handles assistant turns with leading signed `thinking`, text, and one or more `tool_use` blocks followed by a user message containing all matching `tool_result` blocks (in any order). Ignores top-level `cache_control` placement changes, default `caller: {type: direct}` differences, whitespace-only `text` drops, or adjacent `text` merges across protocol translation while strictly validating tool inputs, IDs, non-empty text, and caller metadata.
- Clients such as Gemini must preserve tool call IDs; missing or rewritten IDs skip replay. Plain-text turns, `redacted_thinking`, and rewritten histories are not replayed; summary-less signature-only `thinking` blocks and zero-argument `tool_use` without `input` are supported.
- Defaults: 4 MiB max request body, 32 MiB streaming capture buffer budget + 32 MiB signature cache budget (not total process RAM), 512 LRU entries, and 64 concurrent in-flight captures.

## Diagnostic Events

Inspect the latest 120 redacted events in the embedded UI (paginated at 20/page by default) or enable `diagnostics` and search CPA stderr for `anthropic-relay-compat`. Logs include only 12-character request digests and constant event names:

- **Normal flow**: Turn 1 `rule_hit` → `captured`; Turn 2 `rule_hit` → `cache_hit` (or `cache_hit_turn` on prefix drift) → `restored`.
- **Skips & eligibility**: `rule_miss` applies only to unmatched `claude` targets (unmatched Codex / OpenAI / Gemini and `count_tokens` requests skip quietly); `ineligible_target_format`, `ineligible_request_id`, `ineligible_caller_scope`, `ineligible_body_size`, and `ineligible_count_tokens` indicate misconfigured non-Claude credentials or ineligible requests.
- **Misses & integrity**: `no_function_tool`, `no_signed_tool` (plain text exits on first chunk), `cache_miss`, `cache_miss_empty`, `result_mismatch`, and `ambiguous` (fail-closed conflict guard).
- **Budgets & lifecycle**: `capture_timeout`, `capture_oversize`, `capture_expired`, `capture_budget`, `cache_expired`, `cache_evicted`, `cache_full`, `inflight_limit`, `reconfigured`, and `reconfigure_noop`.

## Build & Test

Run inside `plugins/anthropic-relay-compat/go/`:

```bash
go test -race ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o anthropic-relay-compat-v0.3.6.so .
```

## License & Attribution

- License: MIT
- ABI bridge adapted from CLIProxyAPI's `request-lifecycle` example; see [LICENSE.upstream](LICENSE.upstream).
