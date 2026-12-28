# 连接参数

[返回首页](../README.md) · [部署与更新](deployment.md)

## 首次连接

没有已保存的后端且未指定 `hostname` 时，面板同时尝试当前页面的来源与 `http://127.0.0.1:9090`。同源地址优先。若它要求认证，表单会保留该地址，输入密钥即可。编辑表单会取消自动连接。

打开 `http://127.0.0.1:9090/ui/` 时，面板会请求同一控制器的 `/version`。手动指定的 `protocol` 和 `port` 不会改变同源探测地址。已有后端时，面板沿用保存的选择。

## 指定控制器

```text
http://127.0.0.1:9090/ui/#/setup?protocol=http&hostname=127.0.0.1&port=9090&label=Local
```

参数可写在页面地址或哈希路由的查询串中。两处出现同名参数时，哈希路由中的值优先。

| 参数 | 用途 |
| --- | --- |
| `hostname`、`port` | 指定控制器时一起填写，主机名不含协议 |
| `protocol` | `http` 或 `https`，默认沿用页面协议。优先于旧参数 `http=1`、`https=1` |
| `secondaryPath` | 反向代理路径前缀，例如 `/mihomo` |
| `label` | 后端显示名称 |
| `secret` | 控制器密钥。建议在表单中输入，避免密钥出现在历史记录中 |
| `disableUpgradeCore=1` | 隐藏内核升级入口 |
| `disableTunMode=1` | 隐藏 TUN 模式开关 |

标准版与 Smart 共用连接表单。面板根据内核版本和代理组数据展示 Smart 功能。旧版保存的 dae 或 sing-box 后端不参与连接和切换，原记录仍保留在浏览器中。

## 本地代理操作历史（Agent 分析）

在代理页打开代理设置 → 代理操作历史，主动开启记录。它只记录此浏览器实际发送的节点选择请求，关闭记录后不会新增操作，已有数据可手动清除。记录与配置同步独立，保存在当前浏览器的 IndexedDB；按面板保存的 profile UUID 和控制器绑定标识区分，新增记录或打开历史时清理 30 天以上及超过 5000 条的旧记录。清空全部本地历史会删除各后端的操作记录。

历史默认只显示当前控制器绑定最近 100 条操作，可选择同一 profile 的历史绑定单独查看，主动导出当前选定绑定的全部保留记录为 UTF-8 JSONL。修改控制器地址、协议、端口、路径或凭据会生成新的随机绑定标识，原 profile UUID 不变；仅改显示名称不会轮换。无法验证控制器物理身份，故即使仅改凭据或重新填回旧地址，也保守地视为新绑定。不会另外存储地址、凭据或其散列。每行是一条 schemaVersion: 1 事件：timestamp 与 observedAt 为 UTC ISO 8601 时间；backendId 是面板保存的本地 profile UUID；bindingId 是该 profile 当前/历史控制器的本地不透明绑定标识；id 是操作唯一标识；source: dashboard、action: select 表示面板发出的选择请求；group、groupType、requested 和 before 是操作目标及操作前面板显示的选择。outcome 为 accepted（API 受理）、rejected（明确拒绝）或 unknown（没有确切应答、浏览器中断或后端切换），reason 是对应的闭集分类。observed 是随后一次成功刷新得到的 now/fixed 快照，尚未观察到时为 null。快速连续或并发选择时，快照可能已包含其他操作，不能把它作为本次操作的因果证明。

Agent 可以按 backendId 与 bindingId、组和时间排序、统计手动切换及变化。受理和观察结果不证明实际连接出口；不推断用户动机、Smart 每连接选路、自动回退或其他客户端上的操作。导出不包含控制器地址、请求/测速 URL、请求头、密钥、连接数据或完整配置。像地址或凭据的节点和组显示标签替换为 [redacted]，仍建议分享前检查自定义标签。
