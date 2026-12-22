# 开发指南

[返回首页](../README.md) · [部署与更新](deployment.md)

使用 Node.js 24 和 `package.json` 中指定的 pnpm 版本。

```sh
git clone https://github.com/Starfie1d1272/zashboard.git
cd zashboard
git switch cexing-host
pnpm install --frozen-lockfile
pnpm build:firasans-only
```

运行 `pnpm test:verify`，用临时 Chrome 和模拟本机控制器验证构建后的面板。真实会话由策星应用注入。更多说明见[本地回归工具](../test/README.md)。

## 构建

| 命令 | 结果 |
| --- | --- |
| `pnpm type-check` | 检查 Vue 和 TypeScript 类型 |
| `pnpm build` | 包含全部内置字体 |
| `pnpm build:no-fonts` | 使用系统字体 |
| `pnpm build:cdn-fonts` | 从 CDN 加载字体 |
| `pnpm build:misans-only` | 仅内置 MiSans，也可将 `misans` 换成 `firasans`、`pingfang` 或 `sarasa` |

每次构建都会重写 `dist/`。手动打包时在仓库根目录执行 `zip -qr dist.zip dist`，保留顶层目录。

## 持续集成

[工作流](../.github/workflows/deploy.yml) 在 PR 上执行类型检查，构建完整字体版和无字体版，并上传 `dashboard` 构建产物。策星打包使用固定的 `cexing-host` 提交。
