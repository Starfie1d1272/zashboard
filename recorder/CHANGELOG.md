# Changelog

## 1.0.0 (2026-12-28)

### 中文

#### 新增功能

- 首个独立运行历史记录器版本。无需打开面板或修改 Mihomo 内核，即可持续记录已授权 Mihomo 和 Mihomo Smart 控制器的运行观测；可为多个控制器分别采集，并按授权选择是否记录连接元数据。
- 支持 AI Agent 通过命令行或 HTTP 接口查询历史、采集覆盖情况、指定测试目标的代理提供者诊断和每日摘要。面板可接入同一记录器，记录节点选择和解除固定的操作结果。
- 支持有上限的本地历史存储，包含运行观测明细与每日摘要。不同控制器的记录独立保存，采集间断、未观测及过期数据明确标识。
- 提供 Windows、macOS 和 Linux 的 amd64/arm64 安装包、独立可执行文件及 SHA-256 校验文件。

#### 说明

- 记录器需独立安装并授权控制器，通过单次授权链接连接面板；记录器只读取内核状态，不发起额外测速或修改代理策略。
- 实际历史保留时长取决于运行状态、采集范围和存储上限；历史观测不代表真实出口或应用可达性。

### English

#### Features

- First standalone runtime history recorder release. Continuously record observations from authorized Mihomo and Mihomo Smart controllers without opening the dashboard or modifying the core. Collect separately for multiple controllers, with optional connection metadata for an authorized scope.
- AI agents can query history, collection coverage, target-specific proxy provider diagnostics and daily summaries through the CLI or HTTP API. The dashboard can connect to the same recorder to record proxy selection and unpin operation outcomes.
- Bounded local history stores detailed observations and daily aggregates. Records are isolated by controller, with collection gaps, unobserved and stale data made explicit.
- Windows, macOS and Linux amd64/arm64 setup packages, standalone executables and SHA-256 checksums are available.

#### Notes

- Install and authorize the recorder separately, then connect the dashboard using a one-time authorization link. The recorder only reads core state; it does not initiate extra latency tests or change proxy strategies.
- Actual retention depends on availability, collection scope and the storage budget. Historical observations do not establish actual egress or application availability.
