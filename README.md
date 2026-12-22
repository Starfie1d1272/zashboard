# Zashboard

<p align="center">
  <a href="https://github.com/Starfie1d1272/zashboard/releases"><img src="https://img.shields.io/github/package-json/v/Starfie1d1272/zashboard?style=flat-square&label=version&color=007ec6" alt="版本"></a>
  <a href="https://github.com/Starfie1d1272/zashboard/actions/workflows/deploy.yml"><img src="https://img.shields.io/github/actions/workflow/status/Starfie1d1272/zashboard/deploy.yml?style=flat-square&label=build" alt="构建状态"></a>
  <img src="https://img.shields.io/badge/Mihomo-Stable%20%7C%20Smart-7c3aed?style=flat-square" alt="支持 Mihomo Stable 与 Smart">
  <img src="https://img.shields.io/badge/%E9%83%A8%E7%BD%B2-%E7%BA%AF%E9%9D%99%E6%80%81-0d9488?style=flat-square" alt="纯静态部署">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-1a7f37?style=flat-square" alt="MIT 许可证"></a>
  <a href="https://github.com/Starfie1d1272/mihomo-native"><img src="https://img.shields.io/badge/%E6%90%AD%E9%85%8D-Mihomo%20Native-ea580c?style=flat-square" alt="搭配 Mihomo Native 使用"></a>
</p>

[English](README.en.md) · [部署与更新](docs/deployment.md) · [连接参数](docs/configuration.md) · [开发指南](docs/development.md) · [策星原生宿主](docs/cexing-host.md)

这是策星 HarmonyOS 原生宿主使用的 Zashboard 面板。通过策星打开面板即可切换节点、查看连接或排查分流问题。部署、资源版本与内核生命周期由策星管理。

<p align="center">
  <img src="readme/overview-zh.webp" width="100%" alt="独立概览页中的实时流量与 3D 地球">
</p>
<p align="center">
  <img src="readme/proxies-zh.webp" width="77%" alt="桌面端代理组与节点选择">
  <img src="readme/mobile-zh.webp" width="21.3%" alt="移动端深色模式">
</p>

<sub>截图使用演示数据。</sub>

## 使用

连接策星 VPN 后，从应用内打开面板。构建和打包方式见[策星原生宿主](docs/cexing-host.md)。独立部署的 Zashboard 文档见本仓库 [`main` 分支](https://github.com/Starfie1d1272/zashboard/tree/main)。

## 使用技巧

- **代理**　右键点击节点或代理组测速。代理组按 `GLOBAL` 中的顺序排列，Smart 组支持按权重排序。
- **连接**　拖动表格查看各列，右键复制单元格内容。可按来源、目标或规则筛选连接。
- **概览**　查看实时流量、连接拓扑与 3D 地球，按需调整卡片顺序和可见性。
- **外观**　切换主题、字体和布局。

## 项目来源

这是 [Zephyruso/zashboard](https://github.com/Zephyruso/zashboard) 的独立维护分支，沿用原项目的名称与设计，专注于 Mihomo 和 Smart。感谢 Zephyruso 和所有贡献者。

[MIT 许可证](LICENSE) · [更新记录](CHANGELOG.md)
