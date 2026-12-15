# anthropic-relay-compat · 0.2.1 实验版

实验版，建议先在隔离环境验证。使用 CPA v8.1.27 的插件 SDK，不适用于 CPA v7。针对客户端会移除原始签名的 Claude Messages 串行与并行工具调用。按 CPA 调度后的 `selected_auth_index` 和实际上游模型匹配，不依赖别名。API Key 和认证文件共用索引机制；不是提供商名称或密钥。仅处理 Claude → Claude 的流式和非流式请求，Codex 和 OpenAI 均不处理。需给各调用方分配独立 CPA 客户端密钥；共享密钥不能隔离终端用户。

```yaml
plugins:
  enabled: true
  configs:
    anthropic-relay-compat:
      enabled: true
      diagnostics: false
      rules:
        - auth-indexes: ["index-a", "index-b"]
          models: ["gemini-4-neon-cc-format", "claude-*"]
        - auth-indexes: ["index-c"]
          models: ["*"]
```

规则之间取并集；每条规则的索引和模型须同时命中。索引必须精确匹配；模型区分大小写，只有 `*` 是通配符（可跨 `/`），其余字符按字面匹配。即使在同一规则内，也不跨实际凭证或模型复用。索引变化后必须更新配置。插件通过 CPA 的 `ConfigFields` 声明 `rules` 数组，不提供独立凭证选择器。

兼容 v0.1.0 旧字段 `auth-index` 和 `model`（单值精确匹配）。迁移时删除旧字段再填写规则；不能混用两套非空配置。空配置不处理请求。错误配置拒绝加载，更新后检查 CPA 日志确认重载成功。

在 go/ 下运行 `go test -race ./...`、`go build -buildmode=c-shared -o anthropic-relay-compat-v0.2.1.so .`。只在 Linux amd64、CPA v8.1.27 验证。ABI 桥改自 CPA 的 request-lifecycle 示例，许可见 LICENSE.upstream。

临时缓存原始签名思考块，不写日志或磁盘。按 caller scope、凭证索引、模型、system、tools、可见历史和工具 ID/参数匹配，要求紧随对应 tool_result。仅处理前置带签名 thinking、文本和一个或多个 tool_use，下一条用户消息必须包含全部对应结果（顺序不限）。缓存还区分 metadata；匹配时忽略 system、工具定义与消息内容块顶层的 cache_control 位置变化，以及工具块默认的 `caller: {type: direct}` 有无差异；仍校验工具输入、ID 和其他调用方信息。不支持普通纯文本轮次、redacted_thinking 或被重写的历史。签名有效期由上游决定；本地可回放窗口 5 分钟，过期在下一次匹配请求清理，重载清空。最多 128 项、16 个在途请求，单响应 256 KiB、请求 4 MiB。未命中不干预，不保证上游接受。原型全局锁与逐块 RPC 未做负载验证。

v0.2.0 API Key 实测（未用真实 OAuth 账号）：原版 Hermes v1.0.4 AnthropicTransport → 独立 CPA → 本地比对转发器 → AnyRouter。使用人工 next_number 两次，三次 HTTP 200，客户端历史签名块 0/0/0，上游 0/1/2，完整块与响应逐一相等，答案 5。未运行生产 Gateway 或验证压缩、错误恢复、并发重试、其他模型及平台。

排查第二轮缺签名：启用 `diagnostics`、保存后新建会话，在 CPA 进程标准错误中搜索 `anthropic-relay-compat`。日志仅含请求 ID 摘要及状态，不含凭证、正文或签名。第一轮看 `rule_hit` → `captured`，第二轮看 `rule_hit` → `cache_hit` → `restored`。`rule_miss` 检查实际凭证和上游模型；`ineligible` 检查协议、调用方范围和大小；`no_signed_tool` 表示没有可缓存的完整签名工具轮；`cache_miss` 表示历史中有未匹配的助手消息（也可能是普通对话）；`result_mismatch` 检查工具结果 ID 和数量。`restored` 仅表示插件已补回，不代表上游接受。排查后关闭诊断。
