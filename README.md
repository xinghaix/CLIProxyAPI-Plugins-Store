# CLIProxyAPI 插件商店

中文 | [English](README.en.md)

这是给 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) 使用的第三方插件商店仓库，要求 CPA `v7.2.46+`。仓库只发布 schema v2 direct-install registry（`registry-v2.json`），并把 registry 与 release 资产镜像到 jsDelivr CDN。**从 2026-09-18 起不再兼容 schema v1。** 每个插件拥有独立的版本线，使用插件级 tag 发布。

## 可用插件

| 插件 | 版本 | 交互形态 | 最低 CPA 版本 | 说明 |
|------|------|----------|---------------|------|
| [relay-signature-compat](plugins/relay-signature-compat/README.md) | `0.3.6` | 内置管理页 | `v8.1.27+` | 双协议思考签名缓存与跨协议兜底：同时支持 Anthropic Messages 与 Gemini/Vertex 上游，跨任意下游协议缓存恢复签名，并在跨渠道/跨协议切换时自动清洗外源签名与注入 Gemini 跳过哨兵（含滑动 TTL、LRU 缓存与内置管理页）。 |
| [anthropic-relay-compat](plugins/anthropic-relay-compat/README.md) | `0.3.5` | 内置管理页 | `v8.1.27+` | 实验版：跨下游协议（Claude / OpenAI Chat & Responses / Gemini）恢复上游 Anthropic Messages 工具调用的签名思考块，支持滑动 TTL、LRU 缓存、禁用凭证预配与内置管理控制台。 |
| [cpa-manager-plus](plugins/cpa-manager-plus/README.md) | `0.5.51` | 内置管理页（Vue） | `v7.2.103+` | 同进程本地 Runtime（SQLite），在 CPA 管理端提供仪表盘、请求监控、OAuth 凭证与配额、模型单价同步、Codex 额度窗口保活、账号处置与巡检（四语 + 浅/暗主题）。 |
| [cursor-oauth](plugins/cursor-oauth/README.md) | `0.6.3` | 内置管理页 + 执行器 | `v7.2.46+` | 将用户授权的 Cursor 订阅账号接入 OpenAI 兼容 `/v1/chat/completions`，支持思考流透传（`reasoning_content`）、纯文本约束注入、会话检查点复用与内置用量/模型管理页。 |
| [cpa-credential-splitter](plugins/cpa-credential-splitter/README.md) | `0.2.0` | 内置管理页 | `v7.2.46+` | 从编号、日志、Markdown 代码块等混杂文本中智能提取 JSON 凭证对象或数组，支持预览核对后批量导入 CPA 本地认证目录。 |
| [codex-oauth-base-url](plugins/codex-oauth-base-url/README.md) | `0.1.1` | CPA 配置表单 | `v7.2.46+` | 改写 Codex OAuth（ChatGPT 订阅账号）凭据的上游 base URL（支持全局与单文件覆盖），仅影响推理端点，登录与刷新保持 `auth.openai.com` 不变。 |
| [developer-role-normalizer](plugins/developer-role-normalizer/README.md) | `0.3.9` | CPA 配置表单 | `v7.2.46+` | 将不兼容上游（如 DeepSeek）的 `developer` 消息角色单遍改写为 `system`，默认保守匹配 `openai/codex` + `deepseek`。 |

## 插件预览速览

| [CPA Manager Plus](plugins/cpa-manager-plus/README.md) · 仪表盘与用量分析 | [CPA Manager Plus](plugins/cpa-manager-plus/README.md) · OAuth 凭证与配额 |
| :---: | :---: |
| ![CPA Manager Plus 仪表盘](plugins/cpa-manager-plus/assets/previews/dashboard-zh.png) | ![CPA Manager Plus OAuth 凭证](plugins/cpa-manager-plus/assets/previews/credentials-zh.png) |

| [Anthropic Relay Compat](plugins/anthropic-relay-compat/README.md) · 运行概览与实时诊断 | [Anthropic Relay Compat](plugins/anthropic-relay-compat/README.md) · 规则编辑与模拟器 |
| :---: | :---: |
| ![Anthropic Relay Compat 运行概览](plugins/anthropic-relay-compat/assets/previews/overview-zh.png) | ![Anthropic Relay Compat 规则与模拟器](plugins/anthropic-relay-compat/assets/previews/rules-zh.png) |

| [Cursor OAuth](plugins/cursor-oauth/README.md) · 内置管理控制台 | [CPA Credential Importer](plugins/cpa-credential-splitter/README.md) · 混杂文本预览拆分 |
| :---: | :---: |
| ![Cursor OAuth 管理页](plugins/cursor-oauth/assets/previews/management-zh.png) | ![CPA Credential Importer 预览拆分](plugins/cpa-credential-splitter/assets/previews/preview-split.png) |

| [Codex OAuth Base URL](plugins/codex-oauth-base-url/README.md) · 上游改写与回落架构 | [Developer Role Normalizer](plugins/developer-role-normalizer/README.md) · 角色规范化流水线 |
| :---: | :---: |
| ![Codex OAuth Base URL 架构图](plugins/codex-oauth-base-url/assets/previews/architecture-zh.png) | ![Developer Role Normalizer 架构图](plugins/developer-role-normalizer/assets/previews/architecture-zh.png) |

## 推荐安装入口

### CPA v7.2.46+：推荐 CDN + schema v2

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://cdn.jsdelivr.net/gh/xinghaix/CLIProxyAPI-Plugins-Store@cdn/registry-v2.json"
```

这是当前主推入口：

- registry 本身走 jsDelivr CDN。
- `registry-v2.json` 使用 `install.type = direct`。
- 每个插件固定到自己的版本和平台资产 URL，不再依赖 GitHub `releases/latest`。
- CDN 分支里的 v2 registry 会把插件 zip 指向 jsDelivr CDN 资产 URL。

### CPA v7.2.46+：GitHub raw 备用入口

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://raw.githubusercontent.com/xinghaix/CLIProxyAPI-Plugins-Store/main/registry-v2.json"
```

这个入口同样是 schema v2 direct install，但 artifact URL 指向 GitHub Release。适合排查 CDN 问题。

### 已停止支持：schema v1

schema v1 入口（`registry.json`）已下线：本仓库既不发布也不再维护 v1，`cdn` 分支上的 `registry.json` 会在下一次发布时移除并 purge。

仍在使用 v1 的 CPA 必须先升级到 `v7.2.46+`，然后改用上面的 v2 入口。

## CPA 版本建议

| CPA 版本 | 支持 | 说明 |
|----------|------|------|
| `< v7.2.46` | 不支持 | 缺少 direct install 或后续 plugin-store 修复。schema v1 已下线，请先升级 CPA。 |
| `>= v7.2.46` | 支持 | 使用 `registry-v2.json`，优先 CDN URL。包含 direct install 及后续 plugin-store 修复。 |

证据：CPA upstream commit `1f16e87` 从 `v7.2.44` 起包含 direct install；`3ea7f18`、`8970873`、`caf7052` 从 `v7.2.46` 起包含后续 plugin-store 修复。

## 架构

```text
CPA
 └─ plugin store registry
     └─ registry-v2.json    schema v2 direct install（唯一发布的 registry）

plugins.json               仓库源清单，仅用于生成 registry-v2.json

GitHub Actions
 ├─ 按 tag 发现目标插件（插件级 tag 对应单个插件）
 ├─ 构建 linux/darwin/windows × amd64/arm64 动态库 zip
 ├─ 发布 GitHub Release
 ├─ 刷新 main 分支 registry-v2.json（GitHub Release URL）
 └─ 发布 cdn 分支
     ├─ registry-v2.json（jsDelivr artifact URL）
     ├─ latest/
     └─ vX.Y.Z/

jsDelivr
 └─ https://cdn.jsdelivr.net/gh/xinghaix/CLIProxyAPI-Plugins-Store@cdn/...
```

## CDN URL 规则

GitHub raw 文件 URL：

```text
https://raw.githubusercontent.com/{owner}/{repo}/{branch}/{path}
```

可转换为 jsDelivr：

```text
https://cdn.jsdelivr.net/gh/{owner}/{repo}@{branch}/{path}
```

本仓库不建议用 `@main` 作为主要 CDN 入口；推荐使用专门生成的 `cdn` 分支：

```text
https://cdn.jsdelivr.net/gh/xinghaix/CLIProxyAPI-Plugins-Store@cdn/registry-v2.json
https://cdn.jsdelivr.net/gh/xinghaix/CLIProxyAPI-Plugins-Store@cdn/v0.3.8/cpa-manager-plus_0.3.8_linux_amd64.zip
https://cdn.jsdelivr.net/gh/xinghaix/CLIProxyAPI-Plugins-Store@cdn/latest/checksums.txt
```

原因：`cdn` 分支只放分发产物和生成后的 registry，结构稳定，适合被 jsDelivr 缓存。

## jsDelivr 缓存与刷新

- 版本路径如 `@cdn/v0.3.8/...` 应视为不可变路径，适合生产使用。
- `@cdn/latest/...` 和 `@cdn/registry-v2.json` 是可变路径，可能存在 CDN 缓存传播延迟。
- workflow 会自动 purge 这些可变路径：
  - `registry-v2.json`
  - `latest/checksums.txt`
  - `latest/*.zip`
  - `registry.json`（仅用于把已下线的 v1 文件清出 jsDelivr 缓存）

手动刷新示例：

```text
https://purge.jsdelivr.net/gh/xinghaix/CLIProxyAPI-Plugins-Store@cdn/registry-v2.json
```

## 发布流程

发布只使用插件级 tag：`<plugin-id>-v<version>`。每个插件拥有独立的版本号序列，版本号不在插件之间复用 —— 即使某个版本号已被别的插件占用（例如 `v0.1.0` 属于 developer-role-normalizer），新插件仍可以从 `0.1.0` 开始。

全局 `v<version>` 发布列车已于 2026-09-18 停用：推送这种 tag 会被 workflow 拒绝，请改用 `<plugin-id>-v<version>`。不要把插件名放在版本号后面（例如 `v0.3.8-cpa-manager-plus`），那种形式 CI 也识别不了。

既有插件（cpa-manager-plus、developer-role-normalizer）保留各自当前版本号，历史 release 与安装入口不受影响；下一个版本起同样使用插件级 tag。

1. 修改插件代码。
2. 选择新版本号，例如 `0.3.9`。
3. 同步版本号：
   - `plugins/<plugin-id>/go/main.go` → `var pluginVersion = "0.3.9"`
   - `plugins.json` → 对应插件的 `"version"`
   - `plugins/<plugin-id>/Makefile` → `VERSION := 0.3.9`（如存在）
4. commit 并 push 到 `main`。
5. 创建并推送 tag：

```bash
git tag -a cpa-manager-plus-v0.3.9 -m "cpa-manager-plus 0.3.9"
git push origin cpa-manager-plus-v0.3.9
```

6. GitHub Actions 自动执行：
   - 只构建该 tag 指定的那一个插件，并校验其源码版本与 tag 一致。
   - 每个插件生成 6 平台 zip。
   - 发布 GitHub Release。
   - 生成 main 分支 `registry-v2.json`。
   - 发布/刷新 `cdn` 分支。
   - purge jsDelivr 可变路径。

## artifact 规范

每个发布版本必须包含 6 个平台：

- `linux/amd64`
- `linux/arm64`
- `darwin/amd64`
- `darwin/arm64`
- `windows/amd64`
- `windows/arm64`

Release asset 名称：

```text
{plugin-id}_{version}_{goos}_{goarch}.zip
```

zip 根目录必须包含动态库：

```text
{plugin-id}-v{version}.{so|dylib|dll}
```

示例：

```text
cpa-manager-plus_0.3.8_linux_amd64.zip
└── cpa-manager-plus-v0.3.8.so
```

## 本地验证

```bash
python3 -m py_compile scripts/generate-registry-v2.py
scripts/generate-registry-v2.py --check
python3 - <<'PY'
import json
manifest = json.load(open('plugins.json'))
print('plugins.json', [(p['id'], p['version']) for p in manifest['plugins']])
registry = json.load(open('registry-v2.json'))
print('registry-v2.json', registry['schema_version'], len(registry['plugins']))
PY
```

## 详细文档

- [registry / CDN 分发策略](docs/registry-schema-strategy.md)（[English](docs/registry-schema-strategy.en.md)）
- [anthropic-relay-compat](plugins/anthropic-relay-compat/README.md)（[English](plugins/anthropic-relay-compat/README.en.md)）
- [cpa-manager-plus](plugins/cpa-manager-plus/README.md)（[English](plugins/cpa-manager-plus/README.en.md)）
- [cursor-oauth](plugins/cursor-oauth/README.md)（[English](plugins/cursor-oauth/README.en.md)）
- [cpa-credential-splitter](plugins/cpa-credential-splitter/README.md)（[English](plugins/cpa-credential-splitter/README.en.md)）
- [codex-oauth-base-url](plugins/codex-oauth-base-url/README.md)（[English](plugins/codex-oauth-base-url/README.en.md)）
- [developer-role-normalizer](plugins/developer-role-normalizer/README.md)（[English](plugins/developer-role-normalizer/README.en.md)）

## License

MIT
