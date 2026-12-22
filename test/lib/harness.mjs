/*
 * 把「mock 后端 + 静态服务(dist) + headless Chrome + 打开代理页」串成一件事。
 * bench 与 verify 都从这里起步,免得各写一份启动流程。
 */
import { existsSync } from 'node:fs'
import { join } from 'node:path'
import { createMockServer } from '../mock-server.mjs'
import { connectBrowser, waitFor } from './cdp.mjs'
import { launchChrome } from './chrome.mjs'
import { findFreePort } from './ports.mjs'
import { servePanel } from './static-server.mjs'

const REPO_ROOT = join(import.meta.dirname, '..', '..')

const DIST_DIR = join(REPO_ROOT, 'dist')
const version = 'a'.repeat(64)
const secret = 'b'.repeat(64)
const prefix = `/ui/versions/${version}/`
const panelUrl = `http://127.0.0.1:9090${prefix}`

export const startHarness = async ({
  groups = 150,
  nodes = 60,
  connections = 300,
  headless = true,
} = {}) => {
  if (!existsSync(join(DIST_DIR, 'index.html'))) {
    throw new Error('dist/ 里没有构建产物，先运行 pnpm build')
  }

  const mock = await createMockServer({
    groups,
    nodes,
    connections,
    panel: { prefix, serve: servePanel(DIST_DIR, prefix) },
  })
  const debuggingPort = await findFreePort()
  let chrome
  let browser
  try {
    chrome = await launchChrome({
      port: debuggingPort,
      headless,
      args: [
        '--no-proxy-server',
        `--host-resolver-rules=MAP 127.0.0.1:9090 127.0.0.1:${mock.port}`,
      ],
    })
    browser = await connectBrowser(debuggingPort)
  } catch (error) {
    await chrome?.close()
    await mock.close()
    throw error
  }

  const openProxiesPage = async ({ cpuThrottling = 1, viewport = {}, settings = {} } = {}) => {
    const page = await browser.newPage({ cpuThrottling, ...viewport })

    /* bootstrap 必须在应用脚本读取之前落地。 */
    await page.call('Page.addScriptToEvaluateOnNewDocument', {
      source: `
        window.__OHOS_PANEL_BOOTSTRAP__ = ${JSON.stringify({ secret, version })}
        ${Object.entries(settings)
          .map(
            ([key, value]) =>
              `localStorage.setItem(${JSON.stringify(key)}, ${JSON.stringify(value)})`,
          )
          .join('\n        ')}
      `,
    })

    // 计时起点定在这里:冷启动不算用户的等待,「打开代理页到看见卡片」才是
    const navigationStartedAt = Date.now()

    await page.goto(`${panelUrl}#/proxies`)

    const proxiesPage = withProxiesHelpers(page)
    proxiesPage.navigationStartedAt = navigationStartedAt
    // 等待卡片从 mock 数据渲染，确认宿主会话确实连通。
    const ready = await waitFor(async () => (await proxiesPage.groupCardCount()) > 0, {
      timeout: 30000,
      interval: 100,
    })

    if (ready === null) {
      const href = await page.evaluate('location.href')
      const text = await page.evaluate('document.body.innerText.slice(0, 200)')

      await page.close()
      throw new Error(`代理页没能打开(${href})\n页面上是:${text.replace(/\n/g, ' | ')}`)
    }

    return proxiesPage
  }

  return {
    mock,
    openProxiesPage,
    setMockControl: (control) =>
      fetch(`${mock.url}/__mock/control`, {
        method: 'POST',
        body: JSON.stringify(control),
      }).then((res) => res.json()),
    async close() {
      browser.close()
      await chrome.close()
      await mock.close()
    },
  }
}

// 代理页上反复要问的那几个问题,集中在这里
const withProxiesHelpers = (page) => {
  const helpers = {
    groupCardCount: () => page.evaluate(`document.querySelectorAll('[data-group-name]').length`),
    domNodeCount: () => page.evaluate(`document.getElementsByTagName('*').length`),
    scrollMetrics: () =>
      page.evaluateJson(`(() => {
        const el = document.querySelector('.overflow-y-scroll')
        return JSON.stringify(el ? { top: el.scrollTop, height: el.scrollHeight, client: el.clientHeight } : {})
      })()`),
    scrollTo: (top) =>
      page.evaluate(`(() => {
        const el = document.querySelector('.overflow-y-scroll')
        el.scrollTop = ${top}
        el.dispatchEvent(new Event('scroll'))
      })()`),
    // 返回元素中心点坐标,拿来发鼠标事件
    boxOf: (selector, { dx, dy } = {}) =>
      page.evaluateJson(`(() => {
        const el = document.querySelector(${JSON.stringify(selector)})
        if (!el) return 'null'
        const r = el.getBoundingClientRect()
        return JSON.stringify({
          x: Math.round(r.x + (${dx ?? 'null'} ?? r.width / 2)),
          y: Math.round(r.y + (${dy ?? 'null'} ?? r.height / 2)),
        })
      })()`),
    async clickSelector(selector, offset) {
      const box = await helpers.boxOf(selector, offset)

      if (!box) throw new Error(`点不到:${selector}`)

      await page.click(box.x, box.y)

      return box
    },
    waitForCards: (min = 1, timeout = 60000) =>
      waitFor(async () => (await helpers.groupCardCount()) >= min, { timeout }),
  }

  return Object.assign(page, helpers)
}
