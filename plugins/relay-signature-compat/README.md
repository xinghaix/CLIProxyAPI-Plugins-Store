# relay-signature-compat · 0.3.7

基于 `anthropic-relay-compat` v0.3.5 演进而来的**双协议思考签名缓存与跨协议切换兜底插件**（CPA v8.1.27 / Schema v13，不适用于 CPA v7）。同时支持 **Anthropic Messages（`claude`）** 与 **Gemini / Vertex AI（`gemini` / `vertex` / `aistudio`）** 两类上游协议，无论下游客户端使用 Claude、OpenAI Chat Completions、OpenAI Responses、Codex 还是 Gemini 协议（流式与非流式）均可生效。

## 核心能力

1. **双协议同渠道无损缓存与回放**
   - **Anthropic Messages 上游（`claude`）**：完整继承 `anthropic-relay-compat` v0.3.5 的串行/并行工具调用思考签名采集、精确前缀回放（`cache_hit`）、前缀漂移按轮次兜底（`cache_hit_turn`）、滑动 TTL 续期、LRU 淘汰与无感热重载保活。
   - **Gemini / Vertex 上游（`gemini`）**：支持直通（`gemini → gemini`）与跨协议转换（`claude / openai / openai-response / codex → gemini`），采集并按 `(auth_index, model, caller_scope, protocol)` 严格隔离缓存 `thought` 思考块、首个 `functionCall` 的 `thoughtSignature` 与终轮 `text` 签名；回放时保留实时 `functionCall.id` 且严格遵循 Gemini 4 Neon 并行调用规范（仅首个 `functionCall` 挂签名、兄弟调用不重复挂签名）。
2. **跨协议 / 跨渠道切换安全兜底 + 长周期脱敏冷快照持久化（解决 `HTTP 400 Invalid thought signature.`）**
   - **TTL 解耦与扩容**：将签名归属索引（`sigOwner`）与热回放缓存（`saved`）彻底解耦——热回放缓存仍保持纯内存 LRU（32 MiB 硬顶，绝不落盘明文思考文本或签名），归属索引容量扩大至 **16384 条**、独立默认 **`provenance-ttl: 168h`（7 天，可配 1m–720h）** 并支持活跃校验滑动续期，覆盖隔夜与跨天续聊而不增加内存负担。
   - **仅落盘脱敏摘要的冷快照（热路径 0 磁盘 I/O）**：默认启用 `provenance-persistence: auto`，仅将 `sha256(signature)` 摘要与 `(auth_index, targetFormat, model, expires)` 原子落盘（临时文件 `0600` + `fsync` + `rename`，拒绝 symlink，**绝不落盘任何明文签名、思考内容或凭证**）。热路径 100% 查内存，有变更时后台按 `provenance-flush-interval`（默认 `5m`）异步刷盘、优雅停机自动同步刷盘，重启后无缝加载保活。
   - 提供 `cross-protocol-fallback` 三档策略（内置管理页可热切换）：
     - `auto`（默认）：当会话从 Anthropic 桥接（如 `anthropic-genai-bridge`）切往 Vertex/Gemini、或反之切回 Anthropic 时，自动识别并清洗外源签名；发往 Gemini/Vertex 时清除外源空思考载体与兄弟调用脏签名，并在首个 `functionCall` 注入官方哨兵 `skip_thought_signature_validator` 平滑渡过切换轮，随后恢复原生无损签名链。
     - `strict`：在 `auto` 基础上，针对 Gemini/Vertex 目标额外清洗所有**未在归属索引中验证过**的历史签名（适合在**已有长会话中途刚装上插件、或超长静置超过 `provenance-ttl` 切渠道**时立即救场，无需新开会话）。
     - `off`：关闭跨协议兜底，仅执行同协议缓存回放。
3. **内置原生管理界面**
   - 侧边栏入口：**Relay Signature Compat**（`/v0/resource/plugins/relay-signature-compat/app`），自动继承 CPAMC 主题与语言，自动发现 Claude / Anthropic / Vertex / Gemini / AI Studio 凭证（支持已禁用凭证预配与关键词/状态筛选）、可视化配置 `cross-protocol-fallback`、归属索引持久化参数、一键「立即落盘」及分页诊断事件。

## 配置示例

```yaml
plugins:
  enabled: true
  configs:
    relay-signature-compat:
      enabled: true
      diagnostics: false
      cross-protocol-fallback: auto  # auto（默认） / strict（冷启动切渠道救场） / off
      capture-timeout: 15m           # 1s 至 1h
      cache-ttl: 30m                 # 1s 至 24h，热回放缓存（纯内存），活跃命中时自动滑动续期
      max-response-kib: 2048         # 整数 1 至 4096
      provenance-ttl: 168h           # 1m 至 720h（默认 7 天），独立于 cache-ttl
      provenance-persistence: auto   # auto（默认落盘脱敏冷快照） / off（纯内存）
      provenance-flush-interval: 5m  # 10s 至 1h，变更后后台异步刷盘最小间隔
      provenance-file: ""            # 可选自定义路径；留空默认使用用户缓存目录或 RELAY_SIGNATURE_COMPAT_PROVENANCE_FILE
      rules:
        - auth-indexes: ["claude-relay-index"]
          models: ["gemini-4-neon-cc-*", "claude-*"]
        - auth-indexes: ["vertex-prod-index"]
          models: ["gemini-4-*", "gemini-3.*"]
```

## 构建与测试

在 `go/` 下运行：

```bash
GOCACHE=/tmp/go-build go test -race ./...
CGO_ENABLED=1 go build -buildmode=c-shared -ldflags="-X main.pluginVersion=0.3.7" -o relay-signature-compat-v0.3.7.so .
```

ABI 桥改自 CPA 的 request-lifecycle 示例，许可见 `LICENSE.upstream`。

## 诊断事件说明

- `rule_hit` → `captured`：首次命中规则并成功采集签名（及写入签名归属索引）。
- `provenance_recorded`：已记录该轮思考签名的来源归属（如纯文本思考回复或流式 `partialArgs` 响应），不写入回放缓存但供跨协议 `auto`/`strict` 识别。
- `provenance_loaded` / `provenance_flushed`：已从冷快照加载脱敏归属索引，或已将内存归属索引原子落盘到冷快照文件。
- `provenance_load_error` / `provenance_flush_error`：冷快照读写异常（自动 fail-open，不影响内存归属索引与主链路转发）。
- `cache_hit` / `cache_hit_turn` → `restored`：同协议同凭证精确/轮次兜底命中并无损恢复原始签名。
- `cross_protocol_fallback`：检测到跨协议或外源签名，已自动清洗并在 Gemini/Vertex 活跃工具轮注入 `skip_thought_signature_validator` 兜底。
- 其余生命周期与超限事件与 `anthropic-relay-compat` 一致（`reconfigure_noop`、`cache_expired`、`cache_evicted`、`no_signed_tool`、`result_mismatch`、`ambiguous`、`capture_timeout`、`capture_oversize` 等）。

## 能力边界与迁移说明

- **切勿同时在相同规则上启用旧插件**：`relay-signature-compat` 已完整覆盖 `anthropic-relay-compat` 的全部能力；请在新插件安装并核对规则生效后，及时禁用或卸载旧版 `anthropic-relay-compat`。
- **`auto` vs `strict` 选择**：搭配 7 天冷快照持久化，`auto` 与 `strict` 均可在 CPA 重启和跨天续聊后准确识别本地与外源签名；若存在插件安装前就已开启的旧会话，可切到 `strict` 模式立即清洗未验证历史签名（跑通一轮后即恢复原生签名链）。
- **流式 `partialArgs` 与复杂多段签名响应**：当 Vertex 响应使用流式 `partialArgs` 或包含多组不连续签名布局时，插件会安全记录签名归属（保证不被误清洗），但不做有损回放覆盖。
