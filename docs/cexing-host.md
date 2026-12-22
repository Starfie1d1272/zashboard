# 策星原生宿主面板

[返回首页](../README.md) · [部署与更新](deployment.md) · [连接参数](configuration.md)

本分支将 zashboard v3.31.0 适配到策星 HarmonyOS 原生宿主。面板只负责运行时控制，配置与内核生命周期由原生宿主管理。

## 职责边界

- **原生宿主**：订阅管理、持久配置、内核生命周期（启动、停止、重启、升级）、通用 GEO 数据库更新、资源版本与离线资源托管。
- **面板**：节点与策略组选取、测速、连接、规则、日志、Smart 权重查看与清空、Fake IP / DNS 缓存操作，以及用户主动触发的城市 GeoIP 下载、取消与本地查询。

## 控制面约定

面板从「设置 → 后端」与快捷操作菜单中移除了以下入口及其专用实现：

- 添加、编辑、切换或探测其他控制器
- 内核重启、内核或面板自动检查与升级
- 端口、TUN 与局域网监听编辑
- 重载配置
- 更新 / 导入配置（路径、YAML 内容与强制更新）
- 更新通用 GEO 数据库

面板不再发送 `PUT /configs`（含 reload、force、path、payload）或 `POST /configs/geo`。运行时会读取 `GET /configs`，并通过 `PATCH /configs` 修改宿主支持的模式与日志级别。

城市 GeoIP 仍通过宿主接口按需下载、取消和查询：`/ohos/geoip/status`、`/ohos/geoip/download`、`/ohos/geoip/cancel`、`/ohos/geoip/lookup`。

旧浏览器偏好（如自定义显示设置或导入的旧设置）不会恢复已移除的入口。

## 连接与安全

- 面板只连接单一回环后端 `http://127.0.0.1:9090`，不提供凭据编辑或远端目标。
- 宿主注入的凭据仅保存在内存中，页面离开或收到撤销信号后立即清除，并关闭请求与 WebSocket。
- REST 请求使用 `Authorization: Bearer`，WebSocket 使用 `token` 参数鉴权；未经宿主版本路径打开的页面不会获得会话。
- 资源版本由 ArkWeb 管理，缺少会话时提示从策星打开面板；已有会话的探测失败时可以重试。

## 构建与检查

```sh
pnpm install --frozen-lockfile
pnpm type-check
pnpm build:firasans-only
```

依赖清单与锁文件保持上游版本不变。
