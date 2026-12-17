# CPA Credential Importer

[中文](#中文) · [English](#english)

## 中文

在 CPAMC 的独立插件页面粘贴文本，由当前 CPA 实例提取 JSON 凭证，每条记录保存为一个认证文件。

### 使用步骤

1. 安装并启用 `cpa-credential-splitter` 后，在 CPAMC 左侧的 **插件** 分组中点击 **Credential Import**。
2. 输入 **CPA 管理密钥**，粘贴整段文本。连续导入多批时，可勾选 **仅本页保留密钥**。默认在导入成功后清空密钥。
3. 点击 **预览拆分 / Preview**，核对类型、邮箱、字段名和跳过的序号。预览不会保存文件或验证凭证是否有效。修改输入后需要重新预览。
4. 点击 **导入 CPA / Import to CPA**。成功后，页面列出已保存的文件名并清空认证文本。打开 **认证文件** 即可查看结果。

支持单个或连续的 JSON 对象、混合数组，以及夹在编号、日志或 Markdown 代码块中的 JSON。每批最多 **2 MiB 文本、200 个 JSON 对象**，包括被跳过的对象。数组中的非对象值不计数。插件会跳过缺少有效 `type` 的对象。带有 `type` 的普通日志仍可能被识别，请在预览中核对并移除无关内容。

如果导入中途失败，页面会显示失败序号、错误摘要和此前已保存的文件名。请先在 **认证文件** 中核对失败项，再仅重试尚未保存的记录。

## English

Paste text into the standalone CPAMC plugin page. Your CPA instance extracts the JSON credentials and saves each record as a separate auth file.

### How to use

1. Install and enable `cpa-credential-splitter`. In the CPAMC sidebar, click **Credential Import** under **Plugins**.
2. Enter your **CPA management key** and paste the text. For multiple batches, select **Keep key on this page**. By default, a successful import clears the key.
3. Click **Preview** to check each provider, email address, field list and any skipped record numbers. Preview does not save files or validate credentials. Preview again after editing the input.
4. Click **Import to CPA**. On success, the page lists the saved filenames and clears the credential text. Open **Auth Files** to see the results.

The plugin recognizes single or adjacent JSON objects, mixed arrays, and JSON surrounded by labels, logs or Markdown fences. Each batch allows **2 MiB of text and 200 JSON objects**, including skipped objects. Non-object array elements do not count. The plugin skips objects without a valid `type`. Unrelated logs with a `type` may still appear, so check the preview and remove them before importing.

If an import stops partway through, the page shows the failed record number, an error summary and the filenames already saved. Check the failed record in **Auth Files** and retry only the unsaved records.
