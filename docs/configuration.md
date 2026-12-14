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
