# CPA Credential Importer

从混杂文本中提取 JSON 凭证对象或对象数组，并按条目导入 CPA 本地认证目录。

提交到资源 `/v0/resource/plugins/cpa-credential-splitter/split` 的 JSON 示例：

```json
{
  "text": "日志前缀 [{\"type\":\"codex\"},{\"type\":\"codex\"}] 日志后缀",
  "import": true,
  "write_files": true,
  "output_dir": "C:\\temp\\cpa-preview"
}
```

`import=true` 才会调用 CPA 的本地 `host.auth.save` 回调。插件不会访问外部上传接口。
