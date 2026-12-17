# relay-signature-compat · 0.3.6

基于 `anthropic-relay-compat` v0.3.5 演进而来的**双协议思考签名缓存与跨协议切换兜底插件**（CPA v8.1.27 / Schema v13，不适用于 CPA v7）。同时支持 **Anthropic Messages（`claude`）** 与 **Gemini / Vertex AI（`gemini` / `vertex` / `aistudio`）** 两类上游协议，无论下游客户端使用 Claude、OpenAI Chat Completions、OpenAI Responses、Codex 还是 Gemini 协议（流式与非流式）均可生效。

## 核心能力

1. **双协议同渠道无损缓存与回放**
   - **Anthropic Messages 上游（`claude`）**：完整继承 `anthropic-relay-compat` v0.3.5 的串行/并行工具调用思考签名采集、精确前缀回放（`cache_hit`）、前缀漂移按轮次兜底（`cache_hit_turn`）、滑动 TTL 续期、LRU 淘汰与无感热重载保活。
   - **Gemini / Vertex 上游（`gemini`）**：支持直通（`gemini → gemini`）与跨协议转换（`claude / openai / openai-response / codex → gemini`），采集并按 `(auth_index, model, caller_scope, protocol)` 严格隔离缓存 `thought` 思考块、首个 `functionCall` 的 `thoughtSignature` 与终轮 `text` 签名；回放时保留实时 `functionCall.id` 且严格遵循 Gemini 4 Neon 并行调用规范（仅首个 `functionCall` 挂签名、兄弟调用不重复挂签名）。
2. **跨协议 / 跨渠道切换安全兜底（解决 `HTTP 400 Invalid thought signature.`）**
   - 维护有界脱敏签名归属索引（仅存 `sha256(signature)` 摘要，最多 4096 条，绝不存明文或落盘），自动识别每条签名的原始来源凭证与上游协议。
   - 提供 `cross-protocol-fallback` 三档策略（内置管理页可热切换）：
     - `auto`（默认）：当会话从 Anthropic 桥接（如 `anthropic-genai-bridge`）切往 Vertex/Gemini、或反之切回 Anthropic 时，自动识别并清洗外源签名；发往 Gemini/Vertex 时清除外源空思考载体与兄弟调用脏签名，并在首个 `functionCall` 注入官方哨兵 `skip_thought_signature_validator` 平滑渡过切换轮，随后恢复原生无损签名链。
     - `strict`：在 `auto` 基础上，针对 Gemini/Vertex 目标额外清洗所有**未在归属索引中验证过**的历史签名（适合在**已有长会话中途刚装上插件、或 CPA 重启后冷启动切渠道**时立即救场，无需新开会话）。
     - `off`：关闭跨协议兜底，仅执行同协议缓存回放。
3. **内置原生管理界面**
   - 侧边栏入口：**Relay Signature Compat**（`/v0/resource/plugins/relay-signature-compat/app`），自动继承 CPAMC 主题与语言，自动发现 Claude / Anthropic / Vertex / Gemini / AI Studio 凭证（支持已禁用凭证预配与关键词/状态筛选）、可视化配置 `cross-protocol-fallback` 与分页诊断事件。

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
      max-response-kib: 2048         # 整数 1 至 4096
      cache-ttl: 2h                  # 1s 至 24h，活跃命中回放时自动滑动续期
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
CGO_ENABLED=1 go build -buildmode=c-shared -ldflags="-X main.pluginVersion=0.3.6" -o relay-signature-compat-v0.3.6.so .
```

ABI 桥改自 CPA 的 request-lifecycle 示例，许可见 `LICENSE.upstream`。

## 诊断事件说明

- `rule_hit` → `captured`：首次命中规则并成功采集签名（及写入签名归属索引）。
- `provenance_recorded`：已记录该轮思考签名的来源归属（如纯文本思考回复或流式 `partialArgs` 响应），不写入回放缓存但供跨协议 `auto`/`strict` 识别。
- `cache_hit` / `cache_hit_turn` → `restored`：同协议同凭证精确/轮次兜底命中并无损恢复原始签名。
- `cross_protocol_fallback`：检测到跨协议或外源签名，已自动清洗并在 Gemini/Vertex 活跃工具轮注入 `skip_thought_signature_validator` 兜底。
- 其余生命周期与超限事件与 `anthropic-relay-compat` 一致（`reconfigure_noop`、`cache_expired`、`cache_evicted`、`no_signed_tool`、`result_mismatch`、`ambiguous`、`capture_timeout`、`capture_oversize` 等）。

## 能力边界与迁移说明

- **切勿同时在相同规则上启用旧插件**：`relay-signature-compat` 已完整覆盖 `anthropic-relay-compat` 的全部能力；请在新插件安装并核对规则生效后，及时禁用或卸载旧版 `anthropic-relay-compat`。
- **`auto` vs `strict` 选择**：`auto` 依赖插件运行期间采集到的内存归属索引，适合从会话开始就在本插件保护下运行的场景；如果是在**已有长会话中途安装插件、或 CPA 重启后冷启动切往 Vertex/Gemini**，请切到 `strict` 模式立即清洗未验证历史签名（跑通一轮后即恢复原生 Vertex 签名链）。
- **流式 `partialArgs` 与复杂多段签名响应**：当 Vertex 响应使用流式 `partialArgs` 或包含多组不连续签名布局时，插件会安全记录签名归属（保证不被误清洗），但不做有损回放覆盖。
