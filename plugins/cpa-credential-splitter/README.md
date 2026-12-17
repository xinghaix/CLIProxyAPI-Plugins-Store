# CPA Credential Importer (`cpa-credential-splitter`)

中文 | [English](README.en.md)

`cpa-credential-splitter`（**CPA Credential Importer**，当前版本 `v0.2.0`）是一个 CPA 管理台插件，用于在 CPAMC 独立插件页面中粘贴混杂文本，由当前 CPA 实例自动提取并拆分其中的 JSON 凭证对象或数组，核对预览后一键导入 CPA 本地认证目录。

## 界面预览

### 1. 混合文本预览拆分（浅色主题）

自动识别夹杂在编号、注释或日志中的 JSON 凭证对象，清晰标注缺少有效 `type` 而跳过的记录序号，并逐条列出提供商类型、邮箱与包含字段供人工复核。

![混合文本预览拆分（浅色主题）](assets/previews/preview-split.png)

### 2. 批量导入结果与自动清密（暗色主题）

导入成功后展示已写入 CPA 认证目录的文件名列表，并默认自动清空输入框与管理密钥；页面自动跟随 CPAMC 宿主浅色/暗色主题切换。

![批量导入完成状态（暗色主题）](assets/previews/import-result-dark.png)

## 核心特性

- **多格式智能提取**：支持单个 JSON 对象、连续拼接 JSON 对象、混合 JSON 数组，以及夹在编号列表、日志输出或 Markdown 代码块中的 JSON 凭据。
- **先预览、再导入**：预览模式仅在内存中解析并返回每条记录的序号、`type`、`email` 与字段键名列表，**不会**写入文件，也不会对外校验凭据有效性；编辑文本后自动重置状态要求重新预览。
- **自动跳过无关对象**：跳过缺少有效 `type` 字段的对象并在提示栏标注跳过序号；数组中的非对象元素不计入对象配额。
- **安全与隐私优先**：
  - 管理密钥仅驻留当前页面内存，不写入 `localStorage` 或 `sessionStorage`，默认导入成功后与页面关闭（`pagehide`）时自动清空（连续导入多批时可手动勾选「仅本页保留密钥」）。
  - 页面启用随机 `nonce` 的严格 CSP 与同源 `fetch` 请求。
- **容错与局部重试提示**：若某条记录保存失败，立即返回失败序号、错误摘要以及此前已保存成功的文件名，避免重复导入。
- **体积与数量护栏**：单批上限 **2 MiB 文本、200 个 JSON 对象**（含被跳过的对象），RPC 请求上限 4 MiB。

## 架构与接口

```text
CPAMC 侧边栏 → 插件 → Credential Import
    │
    ▼ GET /v0/resource/plugins/cpa-credential-splitter/split
内置双语单页 UI（page.html，随机 CSP nonce）
    │
    ▼ POST /v0/management/cpa-credential-splitter/split（Bearer Management Key）
credentials.ExtractJSON() 解析拆分
    ├─ import: false → 返回记录摘要与跳过序号（预览）
    └─ import: true  → 逐条经 CPA 宿主回调保存至本地认证目录
```

| 功能 | 路径 | 说明 |
|------|------|------|
| 插件页面 | `GET /v0/resource/plugins/cpa-credential-splitter/split` | CPA Resource 路由，渲染独立双语导入页 |
| 拆分与导入 API | `POST /v0/management/cpa-credential-splitter/split` | 需 CPA 管理鉴权；接收 `{"text": "...", "import": false\|true}` |

## 使用步骤

1. 安装并启用 `cpa-credential-splitter` 后，在 CPAMC 左侧 **插件** 分组中点击 **Credential Import**。
2. 输入 **CPA 管理密钥**，粘贴包含 JSON 凭据的整段文本。若需连续导入多批，可勾选 **仅本页保留密钥**（默认导入成功后自动清空密钥）。
3. 点击 **预览拆分 / Preview**，核对提取出的提供商类型、邮箱、字段名以及跳过的序号。注意：带有 `type` 字段的普通日志仍可能被识别，请先在预览中核对并移除无关内容。
4. 确认无误后点击 **导入 CPA / Import to CPA**。导入成功后，页面会列出已保存的文件名并清空输入文本；前往 CPAMC **认证文件** 即可查看导入结果。
5. 如导入中途失败，页面会展示失败序号、错误摘要及此前已保存的文件名，请先在 **认证文件** 中核对失败项，再仅重试尚未保存的记录。

## 安装

要求 CPA `v7.2.46+`（仅支持 schema v2 direct-install registry）。

### 推荐：通过插件商店（CDN v2 registry）

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://cdn.jsdelivr.net/gh/xinghaix/CLIProxyAPI-Plugins-Store@cdn/registry-v2.json"
```

### 备用：GitHub raw registry

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://raw.githubusercontent.com/xinghaix/CLIProxyAPI-Plugins-Store/main/registry-v2.json"
```

安装与启用：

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

### 手动安装

从 [GitHub Releases](https://github.com/xinghaix/CLIProxyAPI-Plugins-Store/releases) 下载对应平台 ZIP，将动态库放入 CPA 插件目录后重启 CPA：

```text
plugins/<os>/<arch>/cpa-credential-splitter-v0.2.0.{so|dylib|dll}
```

## 构建与测试

```bash
cd plugins/cpa-credential-splitter/go
go test ./...
go vet ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o cpa-credential-splitter-v0.2.0.dylib .
```

## 发布

使用插件级 tag `cpa-credential-splitter-v<version>` 发布，同步更新 `plugins.json` 与 `go/main.go`（`pluginVersion`）即可由 GitHub Actions 自动构建 6 平台产物并刷新 `registry-v2.json` 与 `cdn` 分支。

## 许可证

[MIT License](LICENSE)
