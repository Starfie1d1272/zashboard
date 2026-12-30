# Zashboard

<p align="center">
  <a href="https://github.com/Starfie1d1272/zashboard/releases"><img src="https://img.shields.io/github/package-json/v/Starfie1d1272/zashboard?style=flat-square&label=version&color=007ec6" alt="Version"></a>
  <a href="https://github.com/Starfie1d1272/zashboard/actions/workflows/deploy.yml"><img src="https://img.shields.io/github/actions/workflow/status/Starfie1d1272/zashboard/deploy.yml?style=flat-square&label=build" alt="Build status"></a>
  <img src="https://img.shields.io/badge/Mihomo-Stable%20%7C%20Smart-7c3aed?style=flat-square" alt="Supports Mihomo Stable and Smart">
  <img src="https://img.shields.io/badge/serving-static-0d9488?style=flat-square" alt="Served as static files">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-1a7f37?style=flat-square" alt="MIT license"></a>
  <a href="https://github.com/Starfie1d1272/mihomo-native"><img src="https://img.shields.io/badge/pairs%20with-Mihomo%20Native-ea580c?style=flat-square" alt="Pairs with Mihomo Native"></a>
</p>

[简体中文](README.md) · [Releases](https://github.com/Starfie1d1272/zashboard/releases) · [CLI Guide](cli/README.md) · [Builds](https://github.com/Starfie1d1272/zashboard/actions/workflows/deploy.yml)

Zashboard is a management client for people and agents using [Mihomo](https://github.com/MetaCubeX/mihomo) and [Mihomo Smart](https://github.com/vernesong/mihomo). The native CLI manages the controller directly, and the same web dashboard can be served on demand by the CLI or hosted independently as static files.

Used daily with [Mihomo Native](https://github.com/Starfie1d1272/mihomo-native) (desktop/gateway) and [Cexing](https://github.com/Starfie1d1272/Cexing) (HarmonyOS).

<p align="center">
  <img src="readme/overview-en.webp" width="100%" alt="Traffic charts and the 3D globe on the Overview page">
</p>
<p align="center">
  <img src="readme/proxies-en.webp" width="77%" alt="Desktop proxy groups and node selection">
  <img src="readme/mobile-en.webp" width="21.3%" alt="Mobile dashboard in dark mode">
</p>

<sub>Screenshots use sample data.</sub>

## Quick start

- **Full**: native CLI with the bundled no-fonts dashboard, available on demand via `zashboard ui serve` or export. See the [installation and command guide](cli/README.md).
- **Lite**: standalone static dashboard for browsers, routers and Mihomo-hosted deployments. Follow the steps below.

### Lite deployment

Download `dist.zip` from [Releases](https://github.com/Starfie1d1272/zashboard/releases). For a development build, download the `dashboard` artifact from a [workflow run](https://github.com/Starfie1d1272/zashboard/actions/workflows/deploy.yml) with the artifact available and extract the inner archive. Choose `dist-no-fonts.zip` to use locally installed fonts.

Copy the contents of `dist/` into `ui/` under your Mihomo configuration directory. Check that `ui/index.html` exists. Keep your existing controller address and secret if already configured.

```yaml
external-controller: 127.0.0.1:9090
external-ui: ui
```

Reload the configuration and open [the dashboard](http://127.0.0.1:9090/ui/). On first launch, Zashboard tries the current origin and falls back to the local controller. Enter the secret if prompted.

Overview has its own tab by default. Zashboard updates automatically and checks for core updates without installing them. Saved preferences take precedence.

If your controller still points to another dashboard, turn off automatic UI updates until you switch the download URL. Once a release is available, set `external-ui-url` to `https://github.com/Starfie1d1272/zashboard/releases/latest/download/dist.zip` to use the dashboard update button. Changing the URL alone leaves existing files in place.

## Using the dashboard

- Right-click a proxy or group to test latency. Group order follows `GLOBAL`. Smart groups can sort by weight.
- Drag the connections table to scroll, or right-click a cell to copy it.
- Arrange the overview cards, including the 3D globe and traffic charts. Customize the theme, fonts and layout, or install the PWA on your home screen.

To select a controller explicitly, open `/#/setup?protocol=http&hostname=127.0.0.1&port=9090`. Optional parameters include `secondaryPath`, `label`, `secret`, `disableUpgradeCore=1` and `disableTunMode=1`. Enter secrets in the form to keep them out of browser history.

## Runtime history

Open Runtime history beside Overview settings or from proxy settings. Browser recording is on by default for selection and unpin requests, their outcomes and subsequent observations, with per-controller isolation and JSONL export.

For history beyond browser sessions, configure the recorder through [Mihomo Native](https://github.com/Starfie1d1272/mihomo-native), or install the standalone [Recorder v1.0.0](https://github.com/Starfie1d1272/zashboard/releases/tag/recorder-v1.0.0) on an always-on host that can reach the controller. Follow the [installation and authorization guide](recorder/README.md), verify the SHA-256 checksums and confirm the required OS and controller permissions. Neither stock Mihomo nor Smart requires a modified core.

An agent can query authorized records directly, including observed group/provider state, exact-target latency, connections and collection coverage, without copying history from the dashboard. Persistent history requires the recorder to be running; connection capture has an explicit scope. Missing or stale evidence is not treated as either a success or failure.

## Build from source

Use Node.js 24 and the pnpm version pinned in `package.json`.

```sh
pnpm install --frozen-lockfile
pnpm dev
```

Run `pnpm build` for the full dashboard or `pnpm build:no-fonts` for the smaller package. Both write to `dist/`.

## Origin and scope

Based on [Zephyruso/zashboard](https://github.com/Zephyruso/zashboard) (archived in November 2026), this repository is now independently maintained and released for Mihomo and Mihomo Smart, keeping the original name and design. Thanks to Zephyruso and all contributors.

- Supports [Mihomo](https://github.com/MetaCubeX/mihomo) and [Mihomo Smart](https://github.com/vernesong/mihomo) only; the sing-box and dae backends are not included.
- Before migrating from the original project or another dashboard, switch `external-ui-url` as described in the [deployment guide](docs/deployment.md#配置面板下载地址) (Chinese).
- Also publishes the `dist-cdn-fonts.zip` archive and `gh-pages-cdn-fonts` branch in the same layout as the original project for existing router plugins and dashboard aggregators.
- Please report issues and ideas to [this repository](https://github.com/Starfie1d1272/zashboard/issues); the archived upstream no longer accepts reports.

[MIT license](LICENSE) · [Changelog](CHANGELOG.md)
