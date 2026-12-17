# CPA Credential Importer

[中文](#中文) · [English](#english)

## 中文

在 CPAMC 的独立插件页面中粘贴包含凭证的文本，预览拆分结果，然后将每条记录保存为一个 CPA 认证文件。所有操作都可以在浏览器中完成，文本由当前 CPA 实例解析。

### 使用步骤

1. 安装并启用 `cpa-credential-splitter` 后，在 CPAMC 左侧的 **插件** 分组中点击 **Credential Import**。页面标题为 **认证文件导入 / Credential Importer**。
2. 输入 **CPA 管理密钥**，再将整段文本粘贴到下方的文本框。
3. 点击 **预览拆分 / Preview**，核对记录数量和每条记录的字段名。预览不会保存文件，也不会验证凭证是否有效。
4. 点击 **导入 CPA / Import to CPA**。成功后，页面显示已保存的文件名，并清空两个输入框。打开 **认证文件** 即可查看结果。

支持单个 JSON 对象、多个连续对象、对象数组，以及夹在编号、日志或 Markdown 代码块中的 JSON。无需添加“第 1 张”之类的标记。普通 JSON 对象也会被识别，若预览中出现无关记录，请删去对应内容后再次预览。

如果导入中途失败，已保存的文件会保留。请先在 **认证文件** 中核对，只重试剩余记录。

## English

Paste text into the standalone CPAMC plugin page, preview the extracted records, and save each record as a separate CPA auth file. You can do this from your browser. Your CPA instance parses the text.

### How to use

1. Install and enable `cpa-credential-splitter`. In the CPAMC sidebar, click **Credential Import** under **Plugins**. The page title is **认证文件导入 / Credential Importer**.
2. Enter your **CPA management key** and paste the full text into the box below it.
3. Click **预览拆分 / Preview** to check the record count and field names. Preview does not save files or verify credential validity.
4. Click **导入 CPA / Import to CPA**. On success, the page lists the saved filenames and clears both fields. Open **Auth Files** to see the results.

The plugin recognizes individual JSON objects, adjacent objects, arrays of objects, and JSON surrounded by labels, logs, or Markdown fences. Numbering is optional. Unrelated JSON objects may also appear in the preview. Remove those from the input and preview again before importing.

If an import stops partway through, earlier files remain saved. Check **Auth Files** and retry only the remaining records.
