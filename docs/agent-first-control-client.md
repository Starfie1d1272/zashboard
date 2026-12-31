# Zashboard Agent‑first 管理客户端设计

> 设计提案；先由独立 Agent 审查，再进入实施与实际使用迭代。本分支仅设计，不发版。

## 1. 产品定义

Zashboard 是面向人和 Agent 的 Mihomo 管理客户端。GUI 与 CLI 是同一个产品的两个入口，共享内核能力及操作语义；任何有业务意义的查询、配置和操作都可以通过原生 CLI 完成，不依赖浏览器、MCP 或 Computer Use。主题、表格布局、卡片折叠等纯视觉偏好不机械映射命令。

- **一个产品、唯一主分支、一套版本与 Release，多种构件。** Lite 继续提供当前纯静态面板（现有 full-fonts/no-fonts ZIP、external-ui 与 CDN 路径）；Full 提供各平台原生 `zashboard` 单文件 CLI，并携带同源面板资产，可按需 `ui serve` 或 `ui export`。CLI 无需浏览器；Lite 无需 Full 或 Recorder，亦可在移动浏览器和低资源路由器使用。
- GUI 保留直接访问 Controller 的现有模式；Full 不引入常驻控制服务、桌面壳或第二套代理内核。Mihomo 负责代理、配置执行与状态；Native 负责部署、生成持久配置、系统服务和既有客户端所有权；Zashboard 负责管理操作及可验证的观测。现有 Vue 不重写。
- Recorder 同属 Zashboard，以 `zashboard history ...` / `zashboard history service ...` 为统一入口，采集进程仍是明确可选的长期服务。无浏览器、无 Recorder 时 CLI 仍完整管理实时内核。

## 2. 控制能力与命令契约

以 [官方 API](https://wiki.metacubex.one/api/)、[稳定版 v1.19.36 实际路由](https://github.com/MetaCubeX/mihomo/tree/v1.19.36/hub/route)（d3dadabf）、[官方 Alpha](https://github.com/MetaCubeX/mihomo/tree/e0859c46c2463816e39ebeed83a15f5d776e0244/hub/route) 和 [Smart Alpha](https://github.com/vernesong/mihomo/tree/15d3fbb6145a21f24d2b645a62c7214584b11e66/hub/route) 为设计证据。前两者此基线下路由相同；Smart 扩展 groups、cache、connections、upgrade 四个领域。版本支持按实际接口动态判断，不能把基线等同于所有旧版本能力。下列命令名为接口设计，可在实施前统一单复数和参数，不增同义命令。

| 命令域 | Controller 正式能力 / 路由 |
| --- | --- |
| `profile list/show/add/edit/remove/use`、`status`、`capabilities` | 客户端本地配置；GET /、/version；运行态能力识别 |
| `groups list/show/select/unpin`、`nodes list/show` | GET /group[/{name}]、/proxies[/{name}]；PUT /proxies/{name} {name: node}；DELETE 同路由 |
| `test node/group/provider` | GET /proxies/{name}/delay、/group/{name}/delay、/providers/proxies/{provider}/{node}/healthcheck 或整个 provider /healthcheck；url、timeout、expected、keep-fixed |
| `providers proxies list/show/update/healthcheck`、`providers rules list/update` | GET /providers/proxies[/{name}] 与 /providers/rules；PUT 对应 /{name}；provider 节点详情 GET /providers/proxies/{provider}/{node} |
| `rules list/enable/disable` | GET /rules（包含命中统计等可用字段）；PATCH /rules/disable，index→disabled |
| `connections list/watch/close` | GET /connections（快照、WebSocket）；DELETE /connections[/{id}] |
| `traffic watch`、`memory watch`、`logs watch` | GET /traffic、/memory、/logs，HTTP 流或 WebSocket，日志级别及结构化格式依内核 |
| `config get/set/reload` | GET/PATCH /configs；PUT /configs（path 或 payload，force 参数）；运行态与持久配置明确分离 |
| `dns query`、`cache flush dns/fakeip` | GET /dns/query（name、type）；POST /cache/dns/flush、/cache/fakeip/flush |
| `geo update`、`core restart/upgrade`、`ui update` | POST /upgrade/geo 或 /configs/geo、/restart、/upgrade（channel/force）、/upgrade/ui |
| `smart weights/cache flush/model update`、`connections penalize` | Smart 专属 GET /group/weights、/group/{name}/weights；POST /cache/smart/flush[/{config}]、/upgrade/lgbm；DELETE /connections/smart/{id} |
| `history status/doctor/capabilities/diagnose/overview/query/config/verify/migration-check/pair/pair-status/export-legacy`，`history service install/update/status/start/stop/uninstall` | 复用当前 Recorder CLI/接口及服务管理，保留 init/add 等配置生命周期能力；不复制采集器 |

Controller KV /storage/{key} 的 GET/PUT/DELETE 只作为明确拥有的面板配置存储，限定命名空间和 schema（JSON 上限 1 MiB），不做通用任意写入；/debug、pprof、GC、DoH、静态 UI 和自定义扩展路由不属于日常业务命令。官方内核已有 -t/-v/-d/-f、convert-ruleset、generate、age 和 v1.19.36 的 yq；不在 Zashboard 重造配置语言或内核工具。

## 3. Agent 操作、权限与结果

- profile 是可读写、可发现的本地业务配置（稳定 ID、地址、认证引用、可用传输、内核与所有权提示）；每次命令可显式选择，避免隐式串到另一设备。仅当没有任何保存的 profile 且没有显式选择时，实时命令瞬时尝试本机固定 127.0.0.1:9090，先读 /version 确认 Mihomo；不扫描端口、不保存配置、不绕过 Controller 认证。支持 HTTP(S)，原生适配 Unix socket/Windows named pipe；保留 TLS 校验，不扩大监听或 CORS 权限。凭据使用 OS 安全存储或权限受限的本地文件，环境变量/安全输入导入；输出、错误、日志、命令历史、链接不包含凭据。浏览器本地 profile 独立，不能直接读 CLI 私有文件。
- Full 的按需本地 GUI 在已授权环境可通过一次性短时引导交换必要配置、校验精确 origin 和目标、提交绑定后 ACK；不在 URL 中携带长期 secret，不重复向用户问已授权事实。Lite 原有授权照常；未授权设备仍需正常授权。停止临时 serve 后 Controller 和 Recorder 不受影响。
- `--json`/JSONL 输出稳定版本化 schema（目标 profile、操作、状态、结果/错误、证据及时间）；人类默认简明文本。结果明确区分请求失败、已接受、已读回生效、不支持、未知或部分完成。退出码文档化，不能把 HTTP 2xx 当成业务成功，也不把“此刻不可观察”当失败证明。流式命令支持取消、超时及有限采样。操作参数可发现（help/capabilities），不依赖浏览器；GET 能力探测不触发写接口，也不发主动测速包。版本、类型、现场响应与 embed mode 共同决定能力；不存在官方 /capabilities。
- 选择/取消固定读回组状态并区分实际连接出口；切换后断开旧连接必须显式指定范围。规则禁用以最新规则身份解析索引，读回 extra.disabled，防止索引越界或重载漂移。连接关闭确认目标消失，不能只信 204；全断开须明确 scope。
- 测速按目标 URL、节点/组/provider区分；不隐式全量探活按量节点。组测速默认 keep-fixed=true，调用前确认版本与语义，无法确认时禁用危险路径或显式报告；Smart 惩罚不可当作普通断开。结果标明目标、时间、失败或缺样。
- PATCH 配置只允许已知字段；读取并保留 nested tun/tuic-server 的 enable 等必要状态，逐字段读回；PUT 热加载后验证配置、规则、代理和健康，持久文件归实际部署方管理。特定缓存清理没可靠只读验证时如实报告已接受；provider 更新回读更新时间/成员或报告无法证明刷新。
- 核心升级/重启仅在明确的所有权和安装渠道下使用，避免破坏包管理或 Smart；异步成功需重新连接并核对版本/健康。网络断开导致无法确认时返回未知，不自动重播破坏性请求。批量任务逐项结果，不用一次成功掩盖部分失败。

## 4. 实现、发行与迁移

优先使用 Go 原生 CLI，与 Go Recorder 同仓复用能力；GUI 继续使用原有 Vue 和 Controller driver，通过共同的操作契约、兼容矩阵及高价值场景测试保持语义一致，不强迫浏览器依赖 CLI 守护进程。

Full 的静态资源由同一构建产生，压缩嵌入；测量实际包体后选择默认精简字体构件或完整字体构件，确保必要本地语言资源。保留 Lite 独立 ZIP、名字及 Release URL 语义，不能使现有 external-ui 自动更新误下载 Full。发布统一产品版本、平台/架构标识、SHA256 和构件清单；CLI 与 GUI 使用相同产品版本，开发候选附 commit ID；命令机器输出 schema、Recorder 与 journal 的协议/兼容版本独立演进，不能因产品版本相同就假定协议相同。不要长期维护两个主分支或拆成两个产品 Release。开发阶段继续沿用现有版本线和 Recorder 独立更新通道；统一发行前需验证旧通道、下载入口与自动更新的过渡兼容。完整 CLI 与 Recorder 同一用户入口不意味着必须立刻删除旧 `zashboard-recorder` 独立二进制或替换正在运行的服务；迁移应复用唯一配置、journal、权限和 supervisor，支持旧兼容入口并禁止双写实例。Recorder 本机数据与授权格式平滑过渡，升级不重启 Mihomo。

新控制 CLI 的首发验收基线是已核对的 v1.19.36、对应官方 Alpha 及 Smart Alpha；兼容能力实测再确定最低版本，旧内核不支持单项能力不得让其他操作失效。目标平台 Windows/macOS/Linux（amd64/arm64）与 OpenWrt/NAS 实际可行架构；Lite 兼容不因 Full 改变。先测可执行体积、首启、峰值内存、资源需求与构件完整性，再决定路由器的 Full 分发范围。品牌与 1.0.0 重新起步不在本轮：等使用者对产品迭代、CLI 完整性、GUI、兼容、发布与迁移实际满意后再定。

## 5. 实施顺序与首轮验收

1. **接口骨架**：profiles、status/capabilities、结构化结果、传输与认证，构建矩阵和模拟 Controller 契约。至少两台目标可切换，失败不串 profile、不泄漏凭据。
2. **实时核心**：覆盖上述策略组、节点、测速、providers、规则、连接、配置、DNS、缓存、流式观测；分别验证 Stable/Alpha/Smart 的实际字段和副作用。只对隔离 Controller 或用户明确授权操作写路径；核实 readback/未知/unsupported，保留原 GUI 行为。
3. **维护及完整发行**：核心和 UI 更新、Geo、Smart 专属能力，静态资产 serve/export 与 Lite 回归；验证 full/no-fonts 字符展示、真实各平台启动、HTTP(S)/本地传输，旧更新 URL 仍获得可用静态构件。
4. **历史统一入口**：复用 Recorder 功能，完整安装/查询/授权/配置/升级/卸载生命周期；验证旧 journal 保留、已有 supervisor 不重复安装、CLI 独立查询与配对 ACK、无额外内核重启。所有正式业务命令在帮助与文档可发现，现存 GUI 的每项实际业务操作有相应 CLI 验收路径；无需 Computer Use/MCP 才能完成。

评审待定：Full 是否默认嵌入精简字体或完整字体（以测量和多语言要求决定），路由器发行架构/最低内核版本（以实际矩阵决定），以及旧 Recorder 独立通道退役门槛（以迁移验证决定）。这些不阻碍前两阶段。


## 6. 开发期 Agent 实际使用与反馈闭环

- **真实任务驱动**：每阶段使用独立 Agent、无需预读实现源码，完成实际管理任务（诊断、切换、更新、排障、历史查询/恢复等）。从 help/capabilities 和正常错误输出自主发现入口；记录直觉与实际用法的差异、阻塞点，以及无法判断操作是否生效的情况。使用独立测试环境或已明确授权操作的真实设备，不以模拟 API 成功替代用户旅程验收。
- **开发反馈入口**：开发候选启用轻量、可关闭的提示，只在合适时机通过 stderr/help 提示 Agent 使用 `zashboard feedback add`，不强制每次调用提交，不污染 stdout/JSON/JSONL，稳定发行默认不提示。提交字段包括期望、实际、阻塞、建议；自动附产品/构件版本、commit、命令域、结果状态等最小诊断元数据。可明确选择提供更多经审阅的信息。
- **反馈不是遥测**：默认本地、无上传、无后台采集；不自动保存命令参数、凭据、节点、连接、配置内容或其他私人信息。提供 `feedback list/export/clear`（含匿名化整理）、本地有界存储和保留期限；导出前可检查与脱敏，不自动提交 Issue 或外发。
- **闭环及发行门槛**：维护者定期去重、归类、改正高频/高阻塞反馈，保留少量高价值回归场景并由另一 Agent 重跑真实任务；开发反馈工具本身不能阻塞业务操作。正式发布须满足第 5 节验收、独立 Agent 能顺畅完成典型任务、无已知严重使用阻塞且操作结果可判断。一般可用性问题由 Agent 迭代解决，仅重大产品取舍向用户确认，不让用户逐个审阅命令设计。
