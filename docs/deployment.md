# 部署与更新

[返回首页](../README.md) · [连接参数](configuration.md)

## 选择安装包

Full 是内置无字体版面板的原生 CLI（约 12–13 MB）；Lite 是独立静态面板，无需 CLI 或记录器。开发候选通过 Actions 的 `dashboard` 产物提供；正式版本以 Releases 实际包含的构件为准。

| 文件 | 适用场景 |
| --- | --- |
| `dist.zip` | 默认选择，内置 Fira Sans、MiSans、苹方和更纱黑体 |
| `dist-no-fonts.zip` | 存储空间有限的设备，使用本机字体，字形可能不同 |
| `dist-cdn-fonts.zip` | 与原版集成兼容的 CDN 字体构建，字体从 unpkg.com 加载 |

三份构建都包含 3D 地球、主题、移动端布局和 PWA。建议使用 Chrome 111、Firefox 128、Safari 16.4 或更高版本。

### Full 安装

| 系统 | 构件名称 |
| --- | --- |
| Windows | `zashboard-full-windows-amd64.exe` / `zashboard-full-windows-arm64.exe` |
| macOS | `zashboard-full-darwin-arm64`（Apple 芯片）/ `zashboard-full-darwin-amd64`（Intel） |
| Linux | `zashboard-full-linux-amd64` / `zashboard-full-linux-arm64` |

从同一构建下载构件、`SHA256SUMS` 和 `artifacts.json`，在改名前用 `sha256sum 文件名`（Linux）、`shasum -a 256 文件名`（macOS）或 `Get-FileHash 文件名 -Algorithm SHA256`（PowerShell）核对哈希。将文件改名为 `zashboard`（Windows 为 `zashboard.exe`），放入自己的 PATH 目录（macOS/Linux 可用 `~/.local/bin`，Windows 使用用户 PATH 下的目录）；macOS/Linux 用 `chmod +x zashboard` 添加执行权限。

运行 `zashboard --json version` 核对版本、commit 和 Full 类型；用 `zashboard --json capabilities --local` 查看命令，再按[CLI 指南](../cli/README.md)连接已有内核。需要面板时使用 `zashboard --profile local ui serve`，或用 `zashboard ui export 目录` 导出同源静态文件。CLI 状态存放于 Linux 的 `$XDG_CONFIG_HOME/zashboard/cli`（默认 `~/.config/zashboard/cli`）、macOS 的 `~/Library/Application Support/zashboard/cli`、Windows 的 `%LOCALAPPDATA%\zashboard\cli`。

首发接口基线为 Mihomo Stable v1.19.36；旧版本及 Smart 的具体操作依内核响应和 capabilities 判断。运行历史持续采集需要可选 Recorder；持久/临时域名路由需要已配置对应能力的 Mihomo Native。Lite 的原有下载及更新地址保持不变。

## 由 Mihomo 托管

1. 从 [Releases](https://github.com/Starfie1d1272/zashboard/releases) 下载 ZIP。开发版可从 [Actions](https://github.com/Starfie1d1272/zashboard/actions/workflows/deploy.yml) 的 `dashboard` 产物中取得。
2. 将压缩包内的 `dist` 目录改名为 `ui`，放在 Mihomo 配置目录下。已有面板时保留旧目录的备份，避免新旧资源混用。
3. 设置 `external-ui: ui`，重载配置，访问控制器地址下的 `/ui/`。遇到 404 时检查 `ui/index.html` 是否多嵌套了一层目录。

## 默认设置与更新

概览默认作为独立页面显示。可在「设置 → 概览」关闭「分离概览页」，将概览放回设置中。

面板默认检查并自动升级自身。内核默认只检查更新，升级由你手动执行。浏览器中已保存的开关值优先，未保存过的选项使用新默认值。

### 配置面板下载地址

首次部署或从原版迁移时，请先核对内核的面板下载地址。原版通常指向 `https://github.com/Zephyruso/zashboard/releases/latest/download/dist.zip`。若仍指向原版或其他面板，请在「设置 → 面板」关闭「自动升级面板」，将地址改为下方配置并重载配置，再重新开启更新。使用无字体版时把文件名换为 `dist-no-fonts.zip`，使用 CDN 字体版时换为 `dist-cdn-fonts.zip`。

```yaml
external-ui: ui
external-ui-url: https://github.com/Starfie1d1272/zashboard/releases/latest/download/dist.zip
```

面板从本仓库检查新版本，实际下载地址由 Mihomo 的 `external-ui-url` 决定。从原版迁移时，先更新该地址并重载配置，再执行面板更新。仅修改地址不会替换已安装的文件。若仍看到旧界面，关闭同源面板标签页和已安装的 PWA 后重新打开。

## 兼容原版集成

为方便 OpenClash、ShellCrash、Nikki 等已接入原版的插件和面板聚合项目，本仓库保留与原版同构的两类产物：

- `dist-cdn-fonts.zip`：随 Release 发布的 CDN 字体构建，压缩包内保持顶层 `dist/` 目录。
- `gh-pages-cdn-fonts` 分支：同一构建的静态文件放在分支根目录，可通过 `https://codeload.github.com/Starfie1d1272/zashboard/zip/refs/heads/gh-pages-cdn-fonts` 或 GitHub archive 地址下载。

两类产物都在版本发布时由 GitHub Actions 自动生成和更新。

## 独立托管

用静态服务器托管 `dist/` 的内容。首次打开时填写控制器地址，确认浏览器能访问该地址，且控制器允许面板所在的来源。独立托管时，通过替换静态站点文件更新页面。
