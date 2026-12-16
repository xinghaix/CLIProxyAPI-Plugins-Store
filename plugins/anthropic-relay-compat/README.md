# anthropic-relay-compat · 0.3.5 实验版

实验版，建议先在隔离环境验证。使用 CPA v8.1.27 的插件 SDK（Schema v13），不适用于 CPA v7。针对客户端会移除原始签名的 Claude Messages 串行与并行工具调用。按 CPA 调度后的 `selected_auth_index` 和实际上游模型匹配，不依赖别名。API Key 和认证文件共用索引机制；不是提供商名称或密钥。只要上游目标协议是 Anthropic Messages（`claude`），无论下游客户端是 Claude、OpenAI Chat Completions、OpenAI Responses 还是 Gemini（流式和非流式）均生效；非 Anthropic 上游不处理。需给各调用方分配独立 CPA 客户端密钥；共享密钥不能隔离终端用户。

## 管理界面（内置）

安装并启用插件后，CPA 管理台侧边栏会自动出现 **Anthropic Relay Compat** 入口（`/v0/resource/plugins/anthropic-relay-compat/app`），内置单文件页面，自动复用管理台登录态（兼容 `enc::v2::` / `enc::v1::`）并支持仅内存态手输管理密钥：

- **概览与诊断**：查看签名恢复数、命中率、在途采集数、缓冲/缓存占用进度条（各自 32 MiB）、异常计数及最近 120 条脱敏诊断事件，支持一键清空签名缓存与重置诊断记录。
- **规则与凭证**：自动列出 CPA 中的 Claude OAuth 与 API Key 凭证（不暴露明文密钥），自动标红失效或非 Claude 的 `auth-index`，提供可视化规则编辑与即时规则命中模拟器；保存直接写入插件配置并热重载，保留 `enabled` 与 `priority`。
- **采集与缓存参数**：提供常用档位预设与表单校验，调整 `capture-timeout`、`max-response-kib`、`cache-ttl` 与 `diagnostics`。

## 配置示例

```yaml
plugins:
  enabled: true
  configs:
    anthropic-relay-compat:
      enabled: true
      diagnostics: false
      capture-timeout: 15m  # 1s 至 1h，从请求命中起算，不按分块续期
      max-response-kib: 2048  # 整数 1 至 4096
      cache-ttl: 30m  # 1s 至 24h，活跃命中回放时自动滑动续期，空闲超时后清理
      rules:
        - auth-indexes: ["index-a", "index-b"]
          models: ["gemini-4-neon-cc-format", "claude-*"]
        - auth-indexes: ["index-c"]
          models: ["*"]
```

规则之间取并集；每条规则的索引和模型须同时命中。索引必须精确匹配；模型区分大小写，只有 `*` 是通配符（可跨 `/`），其余字符按字面匹配。即使在同一规则内，也不跨实际凭证或模型复用。索引变化后必须更新配置。`ConfigFields` 已声明各字段默认值，可直接在管理台弹窗或内置管理页中修改。

兼容 v0.1.0 旧字段 `auth-index` 和 `model`（单值精确匹配）。迁移时删除旧字段再填写规则（在内置管理页保存会自动清理旧字段）；不能混用两套非空配置。空配置不处理请求。错误配置拒绝加载，更新后检查管理页状态或 CPA 日志确认重载成功。

## 构建与测试

在 `go/` 下运行：

```bash
go test -race ./...
go build -buildmode=c-shared -o anthropic-relay-compat-v0.3.5.so .
```

只在 Linux amd64、CPA v8.1.27 验证。ABI 桥改自 CPA 的 request-lifecycle 示例，许可见 LICENSE.upstream。

## 工作机制与边界

- 临时缓存原始签名思考块，不写日志或磁盘。优先按 caller scope、源协议、凭证索引、模型、system、tools、可见历史与完整前缀精确匹配（`cache_hit`）；当长会话发生动态 `system`/`tools` 更新、上下文裁剪/压缩或 CPA 派生 `metadata.user_id` 漂移导致前缀未命中时，自动回退到同调用方、同凭证、同模型、同协议、同调用方自带 `metadata` 隔离的按轮次兜底索引（`cache_hit_turn`），仍严格校验该轮完整的 `tool_use` ID/名称/参数、紧随其后的 `tool_result` 完整性及歧义冲突剔除（`ambiguous`）。
- 非 Claude 下游通过 CPA 原生协议转换钩子在 Anthropic 侧恢复与采集签名（要求请求包含可用的非延迟加载函数工具定义，仅有 custom 或 `defer_loading` 工具时跳过，且在同一插件实例内自动剥离关联标记；替换动态库或停用插件前须排空在途请求）。
- 仅处理前置带签名 `thinking`、文本和一个或多个 `tool_use`，下一条用户消息必须包含全部对应结果（顺序不限）。缓存还区分 `metadata`；匹配时忽略 `system`、工具定义与消息内容块顶层的 `cache_control` 位置变化、工具块默认的 `caller: {type: direct}` 有无差异，以及跨协议译码时纯空白 `text` 块丢弃或相邻纯 `text` 块合并造成的差异；仍校验工具输入、ID、非空白文本和其他调用方信息。Gemini 等客户端必须保留工具调用 ID，缺失或重写时不回放。不支持普通纯文本轮次、`redacted_thinking` 或被重写的历史。
- **凭证状态/名称/API 地址展示与禁用凭证预配（v0.3.5）**：管理页合并 Go 后端 `host.auth.list` ∪ `host.auth.models`（补齐 OAuth/文件凭证的 `disabled`、`status`、`unavailable`、文件名、`note`、`base_url`、`priority`）与浏览器内存只读脱敏的 `GET /v0/management/claude-api-key`（按 `auth-index` 展示 `prefix`、脱敏 Key、`base-url`、`priority`、权重 0 / 全模型排除停用状态及完整模型列表）；支持「全部 / 启用 / 禁用」筛选、允许单方面提前勾选已禁用凭证预配规则（转发由 CPA 后台拦截），并用「刷新凭证」按钮替代多余的手动 `auth-index` 输入框。
- **诊断降噪与精确命中率（v0.3.4）**：`after()` 改为先校验规则归属，未命中规则的非 Claude 渠道（Codex / OpenAI / Gemini）及 `count_tokens` 请求静默跳过，不再刷屏 `ineligible_target_format`（仅在规则误配非 Claude 凭证时记录）；历史回放查表跳过普通纯文本与已带 `thinking` 块的助手轮次，消除误报 `cache_miss` 与命中率失真。
- **长会话滑动续期与兼容加固（v0.3.3）**：每次命中回放并通过 `tool_result` 完整性校验后，自动将 `saved` 与对应 `byTurn` 槽位的过期时间滑动续期至 `now + cache-ttl`（若存在 `ambiguous` 墓碑则同步顺延以维持 fail-closed，空闲超过 `cache-ttl` 仍正常过期），避免持续超过 30 分钟的活跃长会话中途触发 `cache_expired` 掉签名；兼容无摘要纯签名 `thinking` 块与省略 `input` 的零参 `tool_use`；LRU 条目上限提升至 512 条（仍受 32 MiB 硬预算约束），并对单次请求内的重复诊断事件行去重而保持精确计数。
- **管理页原生体验与分页（v0.3.3）**：管理页自动继承 CPAMC 宿主主题配色（羊毛纸/纯白/暗色）与当前语言（简体/繁体/英文），移除多余的插件内主题/语言开关，样式、留白与交互与 CPAMC 官方桌面端及移动端对齐；诊断事件接入后端真实分页与筛选（首屏默认 20 条/页），规则与凭证选择器支持 5 项/页分页与关键词检索。
- **无感热重载保活（v0.3.2）**：CPA 在 `config.yaml` 任意变更（包括其他插件或无关模型/密钥保存）时都会触发所有已加载插件的 `reconfigure`。v0.3.2 仅在首次加载或停机时重置内存，热重载期间若插件配置未变则直接跳过（记入 `reconfigure_noop` 计数），配置变更时也仅清理被移除规则对应的缓存与在途采集、收缩缩短后的 TTL/超时，不再无故清空所有活跃会话的签名缓存或中断在途流采集。
- **性能优化（v0.3.0）**：启用 Schema v13 的 `request_interceptor_omit_body_before` 与 `stream_chunk_omit_request_bodies_on_header_init` 省略非必要请求体；在 CGO 入口对空闲/未匹配热路径走原子快路径零拷贝返回；跨协议流式采集采用轻量字段扫描与 Base64 相位定位避免逐行解码整包请求；流式采集使用增量状态机，普通纯文本响应在首块即早退释放；JSON 编解码与历史哈希移出全局锁，缓存满 512 条或 32 MiB 时按 LRU 自动淘汰，最多支持 64 个并发在途请求。
- 默认采集时限 15 分钟，单响应 2 MiB（流式按累计采集的 SSE 内容含分隔符计算），回放窗口 30 分钟，请求体上限 4 MiB。流式缓冲与已编码签名缓存各限 32 MiB，不是进程内存上限。未命中不干预，不保证上游接受。

## 诊断事件说明

可在内置管理页直接查看最近 120 条脱敏事件；如需同时输出到 CPA 进程标准错误，启用 `diagnostics` 并搜索 `anthropic-relay-compat`。日志仅含 12 位请求 ID 摘要及状态，不含凭证、正文或签名：

- 第一轮看 `rule_hit` → `captured`，第二轮看 `rule_hit` → `cache_hit`（或前缀漂移兜底 `cache_hit_turn`）→ `restored`。
- `rule_miss` 仅针对上游目标协议为 `claude` 但未命中任何规则的请求；未命中规则的非 Claude 渠道（如 Codex / OpenAI / Gemini）及 `count_tokens` 请求会静默跳过，不再刷屏诊断日志。命中规则后，`ineligible_target_format` / `ineligible_request_id` / `ineligible_caller_scope` / `ineligible_body_size` / `ineligible_count_tokens` 分别对应规则误配非 Claude 凭证、缺请求 ID、缺调用方范围、请求体超限和 token 计数请求。
- `no_function_tool` 表示非 Claude 请求未携带可关联的函数工具；`no_signed_tool` 表示没有可缓存的完整签名工具轮（普通纯文本会在首块早退）；`cache_miss` 表示历史中有未命中缓存的未签名 `tool_use` 助手消息（普通纯文本回复及已带签名的轮次不再误报 `cache_miss`）；`cache_miss_empty` 表示当前内存缓存为空（重启、重载或清空后）；`result_mismatch` 检查工具结果 ID 和数量。
- `capture_timeout` 表示响应到达时采集已超时；`capture_oversize` 表示采集内容超过单响应限制；`capture_expired` 表示清理已过期的在途记录；`capture_budget` 表示流式缓冲总量不足；`cache_expired` 表示清理了过期签名；`cache_evicted` 表示缓存满时按 LRU 自动淘汰了最旧条目；`cache_full` 表示单条签名超总容量；`inflight_limit` 表示并发在途数达到 64 上限。
