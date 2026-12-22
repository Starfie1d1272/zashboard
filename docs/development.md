# 开发指南

[返回首页](../README.md) · [部署与更新](deployment.md)

使用 Node.js 24 和 `package.json` 中指定的 pnpm 版本。

```sh
git clone https://github.com/Starfie1d1272/zashboard.git
cd zashboard
pnpm install --frozen-lockfile
pnpm dev
```

打开终端显示的地址，连接本地控制器。需要模拟后端时，可另开终端运行 `pnpm test:mock --groups 3 --nodes 5 --conns 10`，填写 `127.0.0.1` 和端口 `9999`。更多说明见[本地回归工具](../test/README.md)。

## 构建

| 命令 | 结果 |
| --- | --- |
| `pnpm type-check` | 检查 Vue 和 TypeScript 类型 |
| `pnpm build` | 包含全部内置字体 |
| `pnpm build:no-fonts` | 使用系统字体 |
| `pnpm build:cdn-fonts` | 从 CDN 加载字体 |
| `pnpm build:misans-only` | 仅内置 MiSans，也可将 `misans` 换成 `firasans`、`pingfang` 或 `sarasa` |
| `pnpm preview` | 预览最近一次构建 |

每次构建都会重写 `dist/`。手动打包时在仓库根目录执行 `zip -qr dist.zip dist`，保留顶层目录。

## 发布

[工作流](../.github/workflows/deploy.yml) 在 PR 和推送到 `main` 时执行类型检查，构建完整字体版、无字体版和 CDN 字体版，上传名为 `dashboard` 的构建产物。也可以在 Actions 中选择 Run workflow 手动构建，手动运行不会发布版本。

正式发布时，先更新 `package.json` 的版本和 [CHANGELOG](../CHANGELOG.md)，再为对应提交推送 `vX.Y.Z` 标签。工作流核对标签与包版本后，在 GitHub Releases 发布 `dist.zip`、`dist-no-fonts.zip`、`dist-cdn-fonts.zip`，并把 CDN 字体构建发布到 `gh-pages-cdn-fonts` 分支。发布使用仓库的 `GITHUB_TOKEN`，无需个人令牌。
