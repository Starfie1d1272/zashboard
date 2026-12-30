# Zashboard

<p align="center">
  <a href="https://github.com/Starfie1d1272/zashboard/releases"><img src="https://img.shields.io/github/package-json/v/Starfie1d1272/zashboard?style=flat-square&label=version&color=007ec6" alt="版本"></a>
  <a href="https://github.com/Starfie1d1272/zashboard/actions/workflows/deploy.yml"><img src="https://img.shields.io/github/actions/workflow/status/Starfie1d1272/zashboard/deploy.yml?style=flat-square&label=build" alt="构建状态"></a>
  <img src="https://img.shields.io/badge/Mihomo-Stable%20%7C%20Smart-7c3aed?style=flat-square" alt="支持 Mihomo Stable 与 Smart">
  <img src="https://img.shields.io/badge/%E9%83%A8%E7%BD%B2-%E7%BA%AF%E9%9D%99%E6%80%81-0d9488?style=flat-square" alt="纯静态部署">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-1a7f37?style=flat-square" alt="MIT 许可证"></a>
  <a href="https://github.com/Starfie1d1272/mihomo-native"><img src="https://img.shields.io/badge/%E6%90%AD%E9%85%8D-Mihomo%20Native-ea580c?style=flat-square" alt="搭配 Mihomo Native 使用"></a>
</p>

[English](README.en.md) · [部署与更新](docs/deployment.md) · [连接参数](docs/configuration.md) · [CLI 指南](cli/README.md) · [开发指南](docs/development.md)

Zashboard 是面向人和 Agent 的 [Mihomo](https://github.com/MetaCubeX/mihomo) 与 [Mihomo Smart](https://github.com/vernesong/mihomo) 管理客户端。原生 CLI 可直接管理控制器；同源 Web 面板可由 CLI 按需提供，也可由内核托管静态文件。

日常用于 [Mihomo Native](https://github.com/Starfie1d1272/mihomo-native)（桌面/网关）与 [Cexing](https://github.com/Starfie1d1272/Cexing)（HarmonyOS）。

<p align="center">
  <img src="readme/overview-zh.webp" width="100%" alt="独立概览页中的实时流量与 3D 地球">
</p>
<p align="center">
  <img src="readme/proxies-zh.webp" width="77%" alt="桌面端代理组与节点选择">
  <img src="readme/mobile-zh.webp" width="21.3%" alt="移动端深色模式">
</p>

<sub>截图使用演示数据。</sub>

## 快速开始

- **Full**：下载对应操作系统与架构的原生 CLI，内置无字体版面板，可按需运行 `zashboard ui serve` 或导出静态资源。参见[安装步骤](docs/deployment.md#full-安装)和[命令指南](cli/README.md)。
- **Lite**：独立静态面板，适用于浏览器、路由器和 Mihomo 自带的 Web 托管，按下面的步骤部署。

### Lite 部署

从 [Releases](https://github.com/Starfie1d1272/zashboard/releases) 下载 `dist.zip`（内置字体）或 `dist-no-fonts.zip`（使用本机字体），或按[开发指南](docs/development.md)从源码构建。开发版可从 [Actions](https://github.com/Starfie1d1272/zashboard/actions/workflows/deploy.yml) 包含 `dashboard` 产物的成功构建中下载。

将 `dist/` 中的文件放入 Mihomo 配置目录下的 `ui/`，确认路径为 `ui/index.html`。在已有配置中设置以下两项，保留原有的控制器地址和密钥。

```yaml
external-controller: 127.0.0.1:9090
external-ui: ui
```

重载配置后打开 [本地面板](http://127.0.0.1:9090/ui/)。首次访问会尝试连接同源内核，启用认证时按提示输入密钥。

默认启用独立概览页和面板自动升级。内核只检查更新，保留手动升级。迁移前请核对 [面板下载地址](docs/deployment.md#配置面板下载地址)。

## 使用技巧

- **代理**　右键点击节点或代理组测速。代理组按 `GLOBAL` 中的顺序排列，Smart 组支持按权重排序。
- **连接**　拖动表格查看各列，右键复制单元格内容。可按来源、目标或规则筛选连接。
- **概览**　查看实时流量、连接拓扑与 3D 地球，按需调整卡片顺序和可见性。
- **外观**　切换主题、字体和布局。支持 PWA，可在支持的浏览器中添加到主屏幕。

## 运行历史

在概览设置旁点击「运行历史」，或从代理设置进入同一窗口。浏览器默认记录节点选择、解除固定、请求结果与随后观测，按控制器隔离并支持 JSONL 导出。

需要在关闭面板后持续记录时，可通过 [Mihomo Native](https://github.com/Starfie1d1272/mihomo-native) 配置记录器，或在能访问 Controller 的常驻设备上独立安装 [Recorder v1.0.0](https://github.com/Starfie1d1272/zashboard/releases/tag/recorder-v1.0.0)。按[安装与授权指南](recorder/README.md)核对发布包 SHA-256、确认系统权限并授予指定后端权限。标准 Mihomo 与 Smart 均无需修改内核。

Agent 可以直接查询授权记录器，分析组和供应商的实际观测、测速目标、连接与采集覆盖情况，不必手动复制历史。持续记录需要常驻记录器和明确的连接采集范围；断联、缺失样本及过期结果不会伪装为成功或失败。详见[运行历史配置](docs/configuration.md#运行历史浏览器记录)。

## 项目来源与维护范围

本仓库基于已归档的 [Zephyruso/zashboard](https://github.com/Zephyruso/zashboard)（2026 年 11 月归档），现独立维护并发布，沿用原项目名称与设计。感谢 Zephyruso 和所有贡献者。

- 仅支持 [Mihomo](https://github.com/MetaCubeX/mihomo) 与 [Mihomo Smart](https://github.com/vernesong/mihomo)，不再包含 sing-box、dae 等后端。
- 从原版或其他面板迁移前，请按[部署与更新](docs/deployment.md#配置面板下载地址)切换面板下载地址。
- 同时发布与原版同构的 `dist-cdn-fonts.zip` 和 `gh-pages-cdn-fonts` 分支，供已接入原版的插件和面板聚合项目迁移使用。
- 反馈与建议请提交到[本仓库 Issues](https://github.com/Starfie1d1272/zashboard/issues)，归档的原仓库不再接受问题。

[MIT 许可证](LICENSE) · [更新记录](CHANGELOG.md)
