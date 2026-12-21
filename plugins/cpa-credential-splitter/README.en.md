# CPA Credential Importer (`cpa-credential-splitter`)

[中文](README.md) | English

`cpa-credential-splitter` (**CPA Credential Importer**, `v0.2.1`) is a CLIProxyAPI management plugin that adds a standalone CPAMC page where you can paste mixed text, let your CPA instance extract and split embedded JSON credential objects or arrays, preview every record, and import them into CPA's local auth directory.

## UI Previews

### 1. Split Preview from Mixed Text (Light Theme)

Extracts JSON credential objects surrounded by numbering, comments, or logs, highlights skipped record indexes missing a valid `type`, and lists each provider, email, and key list for review before saving.

![Split preview in light theme](assets/previews/preview-split.png)

### 2. Batch Import Result & Key Auto-Clear (Dark Theme)

Displays the saved auth filenames upon completion and automatically clears the credential text and management key by default; automatically follows CPAMC's light/dark theme.

![Import completed state in dark theme](assets/previews/import-result-dark.png)

## Key Features

- **Flexible JSON Extraction**: Recognizes single JSON objects, adjacent JSON objects, mixed JSON arrays, and JSON embedded inside numbered lists, logs, or Markdown code fences.
- **Preview Before Import**: Preview parses strictly in memory and returns each record's index, `type`, `email`, and field names without writing files or validating upstream tokens. Editing the input resets the import button until you preview again.
- **Automatic Filtering**: Skips objects without a valid `type` and reports their skipped indexes; non-object array elements do not count against the object limit.
- **Security-First Design**:
  - The management key stays in page memory only (never saved to `localStorage` or `sessionStorage`) and is cleared automatically on successful import and on `pagehide` unless **Keep key on this page** is checked.
  - Serves HTML with a per-response CSP nonce and same-origin `fetch`.
- **Partial Failure Reporting**: If saving stops partway through, the page reports the failed record index, error summary, and filenames already saved so you can retry only unsaved records.
- **Built-in Guardrails**: Up to **2 MiB of text and 200 JSON objects** per batch (including skipped objects), with a 4 MiB HTTP body limit.

## Architecture & Endpoints

```text
CPAMC Sidebar → Plugins → Credential Import
    │
    ▼ GET /v0/resource/plugins/cpa-credential-splitter/split
Embedded Bilingual Page (page.html with per-response CSP nonce)
    │
    ▼ POST /v0/management/cpa-credential-splitter/split (Bearer Management Key)
credentials.ExtractJSON()
    ├─ import: false → Return record summaries & skipped indexes (Preview)
    └─ import: true  → Save each record via CPA host callback into local auth storage
```

| Feature | Path | Notes |
|---------|------|-------|
| Plugin UI | `GET /v0/resource/plugins/cpa-credential-splitter/split` | CPA resource route serving the standalone bilingual page |
| Split & Import API | `POST /v0/management/cpa-credential-splitter/split` | CPA management auth required; accepts `{"text": "...", "import": false\|true}` |

## How to Use

1. Install and enable `cpa-credential-splitter`. In the CPAMC sidebar, click **Credential Import** under **Plugins**.
2. Enter your **CPA management key** and paste the mixed text. For consecutive batches, check **Keep key on this page** (otherwise the key clears automatically after a successful import).
3. Click **Preview** to inspect each provider, email address, field list, and any skipped record numbers. Unrelated log objects carrying a `type` field may still appear — review and remove them before importing.
4. Click **Import to CPA**. On success, the page lists the saved filenames and clears the text input. Open **Auth Files** in CPAMC to view the imported credentials.
5. If an import fails midway, check the reported failed record number and already-saved filenames in **Auth Files**, then retry only the unsaved records.

## Installation

Requires CPA `v7.2.46+` (schema v2 direct-install registry only).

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

Install and enable:

```bash
curl -X POST http://localhost:8317/v0/management/plugin-store/cpa-credential-splitter/install \
  -H "Authorization: Bearer ***"
```

```yaml
plugins:
  enabled: true
  configs:
    cpa-credential-splitter:
      enabled: true
```

### Manual Installation

Download the platform ZIP archive from [GitHub Releases](https://github.com/xinghaix/CLIProxyAPI-Plugins-Store/releases), place the dynamic library in CPA's plugin directory, and restart CPA:

```text
plugins/<os>/<arch>/cpa-credential-splitter-v0.2.1.{so|dylib|dll}
```

## Build & Verification

```bash
cd plugins/cpa-credential-splitter/go
go test ./...
go vet ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o cpa-credential-splitter-v0.2.1.dylib .
```

## Releasing

Releases use the plugin-scoped tag `cpa-credential-splitter-v<version>`. Synchronize `plugins.json` and `go/main.go` (`pluginVersion`), push the tag, and GitHub Actions will build all 6 platform archives and refresh `registry-v2.json` and the `cdn` branch.

## License

[MIT License](LICENSE)
