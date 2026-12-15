# anthropic-relay-compat · 0.1.0 实验版

实验版，建议先在隔离环境验证。使用 CPA v8.1.27 的插件 SDK，不适用于 CPA v7。针对客户端会移除原始签名的 Claude Messages 流式串行工具调用。按 CPA 选定凭证的 auth-index 和实际模型精确匹配，不依赖别名。需给各调用方分配独立 CPA 客户端密钥；共享密钥不能隔离终端用户。

```yaml
plugins:
  enabled: true
  configs:
    anthropic-relay-compat:
      enabled: true
      auth-index: "替换为目标凭证索引"
      model: gemini-4-neon-cc-format
```

在 go/ 下运行 `go test -race ./...`、`go build -buildmode=c-shared -o anthropic-relay-compat-v0.1.0.so .`。只在 Linux amd64、CPA v8.1.27 验证。ABI 桥改自 CPA 的 request-lifecycle 示例，许可见 LICENSE.upstream。

临时缓存原始签名思考块，不写日志或磁盘。按 caller scope、凭证索引、模型、system、tools、可见历史和工具 ID/参数匹配，要求紧随对应 tool_result。只处理前置 thinking、可选文本、单个末尾 tool_use；不处理普通纯文本轮次、并行工具、非流式、redacted_thinking 或历史变更。签名有效期由上游决定；本地可回放窗口 5 分钟，过期在下一次匹配请求清理，重载清空。最多 128 项、16 个在途流，单流 256 KiB、请求 4 MiB。未命中不干预，不保证上游接受。原型全局锁与逐块 RPC 未做负载验证。

实测：原版 Hermes v1.0.4 AnthropicTransport → 独立 CPA → 本地比对转发器 → AnyRouter。使用人工 next_number 两次，三次 HTTP 200，客户端历史签名块 0/0/0，上游 0/1/2，完整块与响应逐一相等，答案 5。未运行生产 Gateway 或验证压缩、错误恢复、并发重试、其他模型及平台。
