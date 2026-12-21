# anthropic-relay-compat

中文 | [English](README.en.md)

`anthropic-relay-compat`（当前版本 `v0.3.6` 实验版）是一个面向 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) `v8.1.27+`（插件 SDK Schema v13，不适用于 CPA v7）的跨协议思考签名恢复与缓存插件。

针对在工具调用多轮续传时剥离原始 Anthropic `thinking` 签名的下游客户端，本插件按 CPA 调度后的 `selected_auth_index` 与实际上游模型进行精确/通配匹配，在内存中临时采集并自动补回原始签名块。只要上游目标协议为 Anthropic Messages（`claude`），无论下游客户端是 **Claude、OpenAI Chat Completions、OpenAI Responses 还是 Gemini**（流式或非流式），均可无缝生效；非 Anthropic 上游请求将静默旁路。

> [!IMPORTANT]
> 本插件处于实验阶段，建议先在隔离环境验证。请为各调用方分配独立的 CPA 客户端密钥；共享密钥无法隔离不同终端用户的签名上下文。

## 界面预览

### 1. 运行概览与实时诊断

展示签名恢复命中率、LRU 缓存与在途捕获内存预算（各 32 MiB）、热重载保活计数、累计事件统计，以及支持分页与按请求摘要检索的脱敏诊断事件表。

![运行概览与实时诊断](assets/previews/overview-zh.png)

### 2. 规则编辑、凭证筛选与匹配模拟器

自动合并 CPA 宿主中的 Claude OAuth 与 API Key 凭证（仅在浏览器内存脱敏展示），支持「全部 / 启用 / 禁用」筛选、提前勾选禁用凭证预配规则，以及即时规则命中模拟测试。

![规则编辑与匹配模拟器](assets/previews/rules-zh.png)

### 3. 高级参数与暗色主题适配

内置常用档位预设（默认 / 长思考 Agent / 紧凑）与表单校验，自动继承 CPAMC 宿主主题配色（羊毛纸 / 纯白 / 暗色）与当前语言（简体 / 繁体 / 英文）。

![高级参数（暗色主题）](assets/previews/settings-dark-zh.png)

## 核心特性

- **全下游协议覆盖**：支持下游 Claude、OpenAI Chat Completions、OpenAI Responses 与 Gemini 客户端（流式与非流式）发往上游 Anthropic Messages 的串行与并行工具调用。
- **双级匹配与长会话滑动续期**：
  - 优先按 caller scope、源协议、凭证索引、模型、`system`、`tools`、可见历史与完整前缀精确匹配（`cache_hit`）。
  - 长会话发生动态 `system`/`tools` 更新、上下文裁剪或 CPA 派生 `metadata.user_id` 漂移时，自动回退到同调用方/凭证/模型/协议/调用方 `metadata` 隔离的按轮次兜底索引（`cache_hit_turn`），仍严格校验完整 `tool_use` 与紧随的 `tool_result` 完整性，冲突时 fail-closed 拒绝误贴（`ambiguous`）。
  - 每次命中回放并通过校验后，自动滑动续期至 `now + cache-ttl`，避免活跃长会话中途触发 `cache_expired`。
- **内置单文件管理界面**：安装启用后自动在 CPAMC 侧边栏出现 **Anthropic Relay Compat** 入口（`/v0/resource/plugins/anthropic-relay-compat/app`），自动复用管理台登录态（兼容 `enc::v2::` / `enc::v1::`）并支持仅内存态手输管理密钥。
- **凭证元数据合并与禁用预配（v0.3.5）**：合并 Go 后端 `host.auth.list` ∪ `host.auth.models` 与浏览器内存只读脱敏的 `GET /v0/management/claude-api-key`，展示前缀、脱敏 Key、API 地址、优先级、停用原因及模型列表，并允许对禁用凭证提前勾选预配规则。
- **无感热重载保活（v0.3.2）**：CPA 重载无关配置时有效配置未变则直接跳过（`reconfigure_noop`），配置变化时仅定向清理被移除规则对应的缓存与在途记录，不中断活跃会话。
- **低开销热路径（v0.3.0）**：启用 Schema v13 省略非必要请求体特性、CGO 原子快路径零拷贝返回、流式增量状态机首块早退、全局锁外哈希与 JSON 编解码；LRU 上限 512 条 / 32 MiB，最多支持 64 个并发在途捕获。

## 管理接口

| 功能 | 路径 | 说明 |
|------|------|------|
| 管理页面 | `GET /v0/resource/plugins/anthropic-relay-compat/app` | 内置单文件管理控制台（同源 iframe 集成） |
| 运行状态与诊断 | `GET /v0/management/plugins/anthropic-relay-compat/status` | 需 CPA 管理鉴权；返回配置、内存预算、计数、分页事件与脱敏凭证列表 |
| 清空签名缓存 | `POST /v0/management/plugins/anthropic-relay-compat/cache/clear` | 需 CPA 管理鉴权；清空当前内存签名缓存 |
| 重置诊断统计 | `POST /v0/management/plugins/anthropic-relay-compat/diagnostics/reset` | 需 CPA 管理鉴权；清零计数与近期事件缓冲 |

## 安装

要求 CPA `v8.1.27+`（插件 SDK Schema v13，支持 registry-v2 直接安装）。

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

安装命令：

```bash
curl -X POST http://localhost:8317/v0/management/plugin-store/anthropic-relay-compat/install \
  -H "Authorization: Bearer ***"
```

### 手动安装

从 [GitHub Releases](https://github.com/xinghaix/CLIProxyAPI-Plugins-Store/releases) 下载对应平台 ZIP，将动态库放入 CPA 插件目录：

```text
plugins/<os>/<arch>/anthropic-relay-compat-v0.3.6.{so|dylib|dll}
```

安装或升级后请重启 CPA 进程，已加载的动态库不会热替换。

## 配置示例

```yaml
plugins:
  enabled: true
  configs:
    anthropic-relay-compat:
      enabled: true
      diagnostics: false
      capture-timeout: 15m    # 1s 至 1h，从请求命中起算，不按分块续期
      max-response-kib: 2048  # 整数 1 至 4096（默认 2 MiB）
      cache-ttl: 30m          # 1s 至 24h，活跃命中回放时自动滑动续期，空闲超时后清理
      rules:
        - auth-indexes: ["auth-claude-01", "auth-claude-02"]
          models: ["claude-sonnet-4-6", "claude-*"]
        - auth-indexes: ["auth-claude-03"]
          models: ["*"]
```

### 字段说明

| 字段 | 类型 | 默认值 | 说明 |
|------|------|--------|------|
| `enabled` | boolean | 由 CPA 控制 | CPA 插件启用开关。 |
| `diagnostics` | boolean | `false` | 开启后在 CPA 标准错误日志输出不含正文与密钥的脱敏诊断事件。 |
| `capture-timeout` | duration | `15m` | 单次响应采集时限（`1s`–`1h`），从请求命中起算。 |
| `cache-ttl` | duration | `30m` | 签名缓存过期时间（`1s`–`24h`）；命中回放时自动滑动续期。 |
| `max-response-kib` | integer | `2048` | 单次响应采集上限（`1`–`4096` KiB）。 |
| `rules` | array | `[]` | 匹配规则列表；每条规则包含 `auth-indexes`（精确索引）与 `models`（区分大小写，`*` 为通配符）。 |

规则之间取并集；每条规则内的索引与模型需同时命中。即使在同一规则内，签名也不会跨实际凭证或模型复用。索引变化后须同步更新配置。`ConfigFields` 已声明各字段默认值，可直接在管理台弹窗或内置管理页中修改。

> 兼容 v0.1.0 旧字段 `auth-index` 与 `model`（单值精确匹配）。迁移时请删除旧字段后改用 `rules`（在内置管理页保存会自动迁移）；不能同时配置两套非空字段。空规则集处于旁路待命状态；错误配置会拒绝加载。

## 工作机制与边界

- 临时缓存原始签名思考块，**不写日志也不落盘**。
- 非 Claude 下游通过 CPA 原生协议转换钩子在 Anthropic 侧恢复与采集签名（要求请求包含可用的非延迟加载函数工具定义，仅有 custom 或 `defer_loading` 工具时跳过，并在同一插件实例内自动剥离关联标记；替换动态库或停用插件前须排空在途请求）。
- 仅处理前置带签名 `thinking`、文本和一个或多个 `tool_use`，下一条用户消息须包含全部对应 `tool_result`（顺序不限）。匹配时忽略 `system`、工具定义与内容块顶层的 `cache_control` 位置变化、默认 `caller: {type: direct}` 差异，以及跨协议纯空白 `text` 丢弃或相邻纯 `text` 合并；仍严格校验工具输入、ID、非空白文本与调用方元数据。
- Gemini 等客户端必须保留工具调用 ID，缺失或重写时不回放。不支持普通纯文本轮次、`redacted_thinking` 或被重写的历史；兼容无摘要纯签名 `thinking` 块与省略 `input` 的零参 `tool_use`。
- 默认单请求体上限 4 MiB；流式缓冲与已编码签名缓存各限 32 MiB（非进程总内存上限），LRU 条目上限 512 条，并发在途上限 64。未命中规则时完全不干预。

## 诊断事件说明

可在内置管理页查看最近 120 条脱敏事件（默认 20 条/页分页加载）；如需同时输出到 CPA 进程标准错误，开启 `diagnostics` 并检索 `anthropic-relay-compat`。日志仅含 12 位请求 ID 摘要与常量事件名，不含凭证、正文或签名：

- **正常链路**：第一轮 `rule_hit` → `captured`；第二轮 `rule_hit` → `cache_hit`（或前缀漂移兜底 `cache_hit_turn`）→ `restored`。
- **跳过与资格检查**：`rule_miss` 仅针对上游目标协议为 `claude` 但未命中任何规则的请求（未命中规则的 Codex / OpenAI / Gemini 及 `count_tokens` 请求静默跳过）；`ineligible_target_format` / `ineligible_request_id` / `ineligible_caller_scope` / `ineligible_body_size` / `ineligible_count_tokens` 分别对应规则误配非 Claude 凭证、缺请求 ID、缺调用方范围、请求体超限和 token 计数请求。
- **未命中与校验**：`no_function_tool` 表示非 Claude 请求未携带可关联的函数工具；`no_signed_tool` 表示响应无完整签名工具轮（普通文本首块即早退）；`cache_miss` 表示历史中有未签名 `tool_use` 助手轮未命中缓存；`cache_miss_empty` 表示当前内存缓存为空；`result_mismatch` 表示 `tool_result` ID 或数量校验不匹配；`ambiguous` 表示命中多条候选存在歧义并 fail-closed。
- **预算与生命周期**：`capture_timeout`、`capture_oversize`、`capture_expired`、`capture_budget`、`cache_expired`、`cache_evicted`、`cache_full`、`inflight_limit`、`reconfigured`、`reconfigure_noop`。

## 构建与测试

在 `plugins/anthropic-relay-compat/go/` 下运行：

```bash
go test -race ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o anthropic-relay-compat-v0.3.6.so .
```

## 许可证与致谢

- 许可证：MIT
- ABI 桥接层改编自 CLIProxyAPI `request-lifecycle` 示例，详见 [LICENSE.upstream](LICENSE.upstream)。
