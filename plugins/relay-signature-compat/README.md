# relay-signature-compat · 0.3.12

基于 `anthropic-relay-compat` v0.3.5 演进而来的**双协议思考签名缓存与跨协议切换兜底插件**（CPA v8.1.27 / Schema v13，不适用于 CPA v7）。同时支持 **Anthropic Messages（`claude`）** 与 **Gemini / Vertex AI（`gemini` / `vertex` / `aistudio`）** 两类上游协议，无论下游客户端使用 Claude、OpenAI Chat Completions、OpenAI Responses、Codex 还是 Gemini 协议（流式与非流式）均可生效。

## 核心能力

1. **双协议同渠道无损缓存与回放 + 模型别名前后统一共享**
   - **Anthropic Messages 上游（`claude`）**：完整继承 `anthropic-relay-compat` v0.3.5 的串行/并行工具调用思考签名采集、精确前缀回放（`cache_hit`）、前缀漂移按轮次兜底（`cache_hit_turn`）、滑动 TTL 续期、LRU 淘汰与无感热重载保活。
   - **Gemini / Vertex 上游（`gemini`）**：支持直通（`gemini → gemini`）与跨协议转换（`claude / openai / openai-response / codex → gemini`），采集并按 `(auth_index, model, caller_scope)` 隔离缓存 `thought` 思考块、首个 `functionCall` 的 `thoughtSignature` 与终轮 `text` 签名；回放时保留实时 `functionCall.id` 且严格遵循 Gemini 4 Neon 并行调用规范（仅首个 `functionCall` 挂签名、兄弟调用不重复挂签名）。
   - **别名前后统一命中与共享缓存**：规则同时匹配上游真实模型名（`Model`）与客户端请求的模型别名（`RequestedModel`），并自动记录已观测到的 `(auth_index, canonical_model) ↔ alias` 映射；无论规则填写的是别名还是真实上游模型名，指向同一上游 `(auth_index, targetFormat, canonical_model)` 的别名前后请求都会**共享同一份热回放缓存与签名归属索引**。
   - **跨下游协议精确前缀共享**：同一会话在 `chat_completions`（`openai`）、`codex_responses`（`codex` / `openai-response`）、`anthropic_messages`（`claude`）与 `gemini` 间切换下游协议时，精确前缀回放缓存可直接命中（前缀漂移的 `byTurn` 兜底仍保持按 `SourceFormat` 严格隔离）。
   - **规则级同上游签名池共享（可选 `shared-pool: true`，默认 `false`）**：当同一批 `GEMINI` 与 `CLAUDE` 凭证在指定模型（如 `gemini-4-neon*`）背后指向同一上游签名池时，可在对应规则中显式开启 `shared-pool: true`；开启后，`GEMINI ↔ CLAUDE` 与同协议多凭证切换将通过 `CallerScope` 隔离的协议无关工具链索引（`byCrossSeq` / `byCrossTurn`）双向无损转换并恢复**真实加密签名与原始思考文本**（事件记为 `cache_hit_pool`），同时自动解包同池 `cpa-gemini-responses-carrier-v1:...` 载体，并在任一凭证收到 400 签名无效时全池联动吊销与驱逐，未勾选的其他规则和模型继续保持严格隔离。
2. **跨协议 / 跨渠道切换安全兜底 + 400 负反馈自愈 + 长周期脱敏冷快照持久化（解决 `HTTP 400 Invalid thought signature.`）**
   - **400 签名拒绝负反馈自愈（覆盖单凭证聚合站切子渠道 / 密钥轮换）**：当上游返回 `HTTP 400`（或外层包装 `502`）提示 `Invalid thought signature` / `Invalid signature in thinking` 时，自动将本次请求携带的签名哈希从 `sigOwner` 中吊销、写入有界 `revokedSig` 负缓存（同样仅存 `sha256` 哈希，零明文，并随冷快照持久化），并驱逐包含该坏签名的热缓存条目；下次重试时立即清洗并注入 `skip_thought_signature_validator` 自愈，不再死锁会话。
   - **全协议无工具轮 / 在途饱和轮外源清洗**：兜底清洗完整覆盖 `claude`、`gemini`、`openai`（Chat Completions `extra_content.google.thought_signature`）与 `openai-response` / `codex`（CPA Responses `cpa-gemini-responses-carrier-v1:...` 推理载体）。
   - **TTL 解耦、扩容与空闲防丢落盘**：将签名归属索引（`sigOwner`，容量 **16384 条**）及负反馈吊销集（`revokedSig`，容量 **4096 条**）与热回放缓存（`saved`，纯内存 32 MiB 硬顶）彻底解耦；默认独立 **`provenance-ttl: 168h`（7 天，可配 1m–720h）** 并支持活跃校验滑动续期。
   - **仅落盘脱敏摘要的冷快照（热路径 0 磁盘 I/O）**：默认启用 `provenance-persistence: auto`，仅将 `sha256(signature)` 摘要与归属元数据原子落盘（临时文件 `0600` + `fsync` + `rename`，拒绝 symlink，**绝不落盘任何明文签名、思考内容或凭证**）。变更后按 `provenance-flush-interval`（默认 `5m`）异步刷盘，并在节流窗口内自动挂载尾随 debounce 定时器防止静默空窗遇 `SIGKILL` 丢失，优雅停机同步刷盘。
   - 提供 `cross-protocol-fallback` 三档策略（内置管理页可热切换）：
     - `auto`（默认）：当会话在 Anthropic 桥接与 Vertex/Gemini 渠道间切换（含 `GEMINI` 超时故障转移至对接 `gemini-*` 模型的 `CLAUDE` 中转渠道）、或上游 400 负反馈吊销签名时，自动识别并清洗外源/失效加密签名；发往 Gemini/Vertex（以及对接 `gemini-*` 模型的 Anthropic 协议中转渠道）时，不仅 100% 保留工具调用与工具结果，还会**自动保留或从同 `CallerScope` 上一渠道缓存中无损迁移该轮的 `thinking` / `thought` 思考过程文本**，并搭配官方哨兵 `skip_thought_signature_validator`（防止 `400 Invalid thought signature` 与 `400 Function call is missing a thought_signature`），随后恢复原生无损签名链；真实原生 Claude 模型（`claude-*`）绝不注入 Gemini 哨兵。
     - `strict`：在 `auto` 基础上，针对 Gemini/Vertex 目标（及对接 `gemini-*` 的 Anthropic 中转渠道）额外清洗所有**未在归属索引中验证过**的历史签名（适合在**已有长会话中途刚装上插件、或超长静置超过 `provenance-ttl` 切渠道**时立即救场，无需新开会话）。
     - `off`：关闭跨协议兜底，仅执行同协议缓存回放。
3. **内置原生管理界面**
   - 侧边栏入口：**Relay Signature Compat**（`/v0/resource/plugins/relay-signature-compat/app`），自动继承 CPAMC 主题与语言，自动发现 Claude / Anthropic / Vertex / Gemini / AI Studio 凭证（同时列出上游模型名与别名）、提供支持别名的规则匹配模拟器、近期未命中规则请求脱敏摘要（支持一键补入规则）、可视化配置 `cross-protocol-fallback` 与冷快照参数、一键「立即落盘」及分页诊断事件。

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
        - auth-indexes: ["vertex-prod-index", "claude-relay-index"]
          models: ["gemini-4-neon*"]
          shared-pool: true              # 可选（默认 false）：仅在所有凭证对应模型共享同一上游池时开启
        - auth-indexes: ["claude-relay-index"]
          models: ["claude-*"]
        - auth-indexes: ["vertex-prod-index"]
          models: ["gemini-4-*", "gemini-3.*"]
```

## 构建与测试

在 `go/` 下运行：

```bash
GOCACHE=/tmp/go-build go test -race ./...
CGO_ENABLED=1 go build -buildmode=c-shared -ldflags="-X main.pluginVersion=0.3.12" -o relay-signature-compat-v0.3.12.so .
```

ABI 桥改自 CPA 的 request-lifecycle 示例，许可见 `LICENSE.upstream`。

## 诊断事件说明

- `rule_hit` → `captured`：首次命中规则并成功采集签名（及写入签名归属索引）。
- `provenance_recorded`：已记录该轮思考签名的来源归属（如纯文本思考回复或流式 `partialArgs` 响应），不写入回放缓存但供跨协议 `auto`/`strict` 识别。
- `provenance_loaded` / `provenance_flushed`：已从冷快照加载脱敏归属索引，或已将内存归属索引原子落盘到冷快照文件。
- `provenance_load_error` / `provenance_flush_error`：冷快照读写异常（自动 fail-open，不影响内存归属索引与主链路转发）。
- `cache_hit` / `cache_hit_turn` → `restored`：同协议同凭证精确/轮次兜底命中并无损恢复原始签名。
- `cache_hit_pool` → `restored`：命中 `shared-pool: true` 同上游签名池缓存（或解包同池 Responses Carrier），已跨协议/跨凭证无损恢复真实加密签名与原始思考文本。
- `cross_protocol_fallback`：检测到跨协议/跨渠道未命中或外源签名，已自动清洗并在 Gemini/Vertex（及对接 `gemini-*` 的 Claude 中转渠道）工具轮注入 `skip_thought_signature_validator` 兜底。
- `signature_revoked`：上游返回 400 签名无效（含 HTTP 错误与流式带内 `error` 帧），已自动吊销对应签名哈希并驱逐关联热缓存，以便下一次重试立即自愈。
- `upstream_error`：上游返回流式带内错误帧，已安全中止采集（不误计为 `no_signed_tool`）。
- 其余生命周期与超限事件与 `anthropic-relay-compat` 一致（`reconfigure_noop`、`cache_expired`、`cache_evicted`、`no_signed_tool`、`result_mismatch`、`ambiguous`、`capture_timeout`、`capture_oversize` 等）。

## 能力边界与迁移说明

- **切勿同时在相同规则上启用旧插件**：`relay-signature-compat` 已完整覆盖 `anthropic-relay-compat` 的全部能力；请在新插件安装并核对规则生效后，及时禁用或卸载旧版 `anthropic-relay-compat`。
- **`auto` vs `strict` 选择**：搭配 7 天冷快照持久化，`auto` 与 `strict` 均可在 CPA 重启和跨天续聊后准确识别本地与外源签名；若存在插件安装前就已开启的旧会话，可切到 `strict` 模式立即清洗未验证历史签名（跑通一轮后即恢复原生签名链）。
- **流式 `partialArgs` 与复杂多段签名响应**：当 Vertex 响应使用流式 `partialArgs` 或包含多组不连续签名布局时，插件会安全记录签名归属（保证不被误清洗），但不做有损回放覆盖。
