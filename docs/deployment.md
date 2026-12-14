# 部署与更新

[返回首页](../README.md) · [连接参数](configuration.md)

## 选择安装包

| 文件 | 适用场景 |
| --- | --- |
| `dist.zip` | 默认选择，内置 Fira Sans、MiSans、苹方和更纱黑体 |
| `dist-no-fonts.zip` | 存储空间有限的设备，使用本机字体，字形可能不同 |

两个版本都包含 3D 地球、主题、移动端布局和 PWA。建议使用 Chrome 111、Firefox 128、Safari 16.4 或更高版本。

## 由 Mihomo 托管

1. 从 [Releases](https://github.com/Starfie1d1272/zashboard/releases) 下载 ZIP。开发版可从 [Actions](https://github.com/Starfie1d1272/zashboard/actions/workflows/deploy.yml) 的 `dashboard` 产物中取得。
2. 将压缩包内的 `dist` 目录改名为 `ui`，放在 Mihomo 配置目录下。已有面板时保留旧目录的备份，避免新旧资源混用。
3. 设置 `external-ui: ui`，重载配置，访问控制器地址下的 `/ui/`。遇到 404 时检查 `ui/index.html` 是否多嵌套了一层目录。

## 使用面板更新按钮

本仓库首次正式发布后，可配置以下地址。使用无字体版时把文件名换为 `dist-no-fonts.zip`。

```yaml
external-ui: ui
external-ui-url: https://github.com/Starfie1d1272/zashboard/releases/latest/download/dist.zip
```

面板从本仓库检查新版本，实际下载地址由 Mihomo 的 `external-ui-url` 决定。从原版迁移时，先更新该地址并重载配置，再执行面板更新。仅修改地址不会替换已安装的文件。若仍看到旧界面，关闭同源面板标签页和已安装的 PWA 后重新打开。

## 独立托管

用静态服务器托管 `dist/` 的内容。首次打开时填写控制器地址，确认浏览器能访问该地址，且控制器允许面板所在的来源。独立托管时，通过替换静态站点文件更新页面。
