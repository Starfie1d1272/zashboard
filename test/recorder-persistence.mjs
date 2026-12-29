// Synthetic Recorder authorization lifecycle in a real browser profile.
import assert from 'node:assert/strict'
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { join } from 'node:path'
import { connectBrowser, waitFor } from './lib/cdp.mjs'
import { launchChrome } from './lib/chrome.mjs'
import { findFreePort } from './lib/ports.mjs'
import { serveDirectory } from './lib/static-server.mjs'
import { createMockServer } from './mock-server.mjs'

const dist = join(import.meta.dirname, '..', 'dist')
const uuid = '12345678-1234-4123-8123-123456789abc'
const token = 'synthetic-read-token'
const receiptToken = 'synthetic-receipt-token'
const id = 'fixture'
const code = 'A'.repeat(43)
const requestId = 'B'.repeat(43)
const managedAck = 'C'.repeat(43)
const key = 'cache/runtime-history-recorders'
// Aggregate counts from actual 37-node observed rounds, not a live account or private log.
const actualReplay = process.env.ZASHBOARD_OVERVIEW_REPLAY
  ? JSON.parse(await readFile(process.env.ZASHBOARD_OVERVIEW_REPLAY, 'utf8'))
  : undefined
const fixtureOverview = (state) => {
  const end = new Date()
  const iso = (minutes) => new Date(end.getTime() + minutes * 60_000).toISOString()
  const trend = Array.from({ length: 288 }, (_, i) => ({
    from: iso((i - 288) * 5),
    to: iso((i - 287) * 5),
    passed: 0,
    total: 0,
  }))
  const numbers =
    state === 'stable'
      ? [33, 34, 33]
      : state === 'abnormal'
        ? [33, 34, 18]
        : state === 'recovered'
          ? [34, 18, 31]
          : [33, 34, 31]
  const offset = state === 'gap' ? 31 : 0
  for (let i = 0; i < numbers.length; i++)
    Object.assign(trend[285 + i - offset], { passed: numbers[i], total: 37 })
  const stream = Object.fromEntries(
    ['version', 'proxies', 'providers', 'connections'].map((k) => [
      k,
      {
        state:
          state === 'gap' ? 'unknown' : state === 'abnormal' && k === 'providers' ? 'error' : 'ok',
      },
    ]),
  )
  return {
    version: 1,
    backendId: id,
    scope: 'latest-provider-node-target-per-window',
    bucketSeconds: 300,
    asOf: end.toISOString(),
    trend,
    current: trend.at(-1),
    medianMs:
      state === 'gap' ? null : state === 'stable' ? 172 : state === 'abnormal' ? 183.5 : 374,
    coverage: {
      intervalSeconds: 30,
      lastPollAt: iso(state === 'gap' ? -153 : 0),
      recording: state === 'gap' ? 'gap' : state === 'abnormal' ? 'partial' : 'recording',
      storageError: false,
      streams: stream,
    },
  }
}

const wait = async (predicate, description) => {
  assert.notEqual(await waitFor(predicate, { timeout: 10000, interval: 100 }), null, description)
}
const text = (page, value) =>
  page.evaluate(`document.body.innerText.includes(${JSON.stringify(value)})`)
const button = async (page, name) => {
  await wait(
    () =>
      page.evaluate(
        `Array.from(document.querySelectorAll('button')).some(b => b.textContent.trim() === ${JSON.stringify(name)} && !b.disabled)`,
      ),
    'button ' + name,
  )
  await page.evaluate(
    `Array.from(document.querySelectorAll('button')).find(b => b.textContent.trim() === ${JSON.stringify(name)} && !b.disabled).click()`,
  )
}
const readyOverview = (page) =>
  page.evaluate(
    `Boolean(document.querySelector('[data-runtime-overview] [data-recording]:not([data-recording="stale"])'))`,
  )
const openHistory = async (page, url) => {
  await page.goto(url + '/#/overview')
  const selector = 'button[title="Runtime history"],button[title="运行历史"]'
  await wait(
    () => page.evaluate(`Boolean(document.querySelector(${JSON.stringify(selector)}))`),
    'overview history control',
  )
  await page.evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`)
}

const scenario = async (mode) => {
  const mock = await createMockServer({ groups: 4, nodes: 8, connections: 2 })
  const app = await serveDirectory(dist)
  const server = createServer((req, res) => {
    const path = new URL(req.url, 'http://localhost').pathname
    res.setHeader('Access-Control-Allow-Origin', app.url)
    res.setHeader('Access-Control-Allow-Headers', 'Authorization, Content-Type')
    res.setHeader('Access-Control-Allow-Methods', 'GET, POST, OPTIONS')
    res.setHeader('Access-Control-Allow-Private-Network', 'true')
    res.setHeader('Content-Type', 'application/json')
    if (req.method === 'OPTIONS') return res.writeHead(204).end()
    if (path === '/v1/backends/fixture/pair' && req.method === 'POST') {
      const chunks = []
      req.on('data', (chunk) => chunks.push(chunk))
      req.on('end', () => {
        const body = JSON.parse(Buffer.concat(chunks).toString())
        assert.equal(body.managedController, mode.startsWith('managed') ? mock.url : undefined)
        if (body.ack || body.alreadyBound) {
          assert.equal(body.requestId, requestId)
          assert.ok(
            body.ack === managedAck ||
              (body.alreadyBound && req.headers.authorization === 'Bearer ' + token),
          )
          return res.end(JSON.stringify({ requestId, state: 'bound' }))
        }
        pairs++
        if (mode === 'managed-forged') return res.writeHead(403).end('{}')
        res.end(
          JSON.stringify({
            version: 1,
            backendId: id,
            baseUrl,
            controllerUrl: mock.url,
            readToken: token,
            receiptToken,
            managedAck,
          }),
        )
      })
      return
    }
    if (req.headers.authorization !== 'Bearer ' + token) return res.writeHead(401).end('{}')
    if (path.endsWith('/capabilities'))
      return res.end(
        JSON.stringify({
          version: 1,
          backendId: id,
          controllerUrl: mock.url,
          receipt: true,
          collector: 'synthetic',
          overview: mode !== 'old-recorder',
        }),
      )
    if (path.endsWith('/overview')) {
      overviewCalls++
      if (failOverview) return res.writeHead(503).end('{}')
      return res.end(
        JSON.stringify(captureReal ? actualReplay[fixtureState] : fixtureOverview(fixtureState)),
      )
    }
    if (path.endsWith('/history')) {
      historyCalls++
      if (mode.startsWith('managed'))
        return res.end(
          JSON.stringify({
            version: 1,
            events: [],
            coverage: {
              intervalSeconds: 30,
              lastPollAt: new Date().toISOString(),
              streams: { version: { state: 'ok' } },
            },
          }),
        )
      return res.writeHead(500).end('{}')
    }
    res.writeHead(404).end('{}')
  })
  let pairs = 0
  let historyCalls = 0
  let overviewCalls = 0
  let failOverview = false
  let fixtureState = 'stable'
  let captureReal = false
  let baseUrl
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  baseUrl = 'http://127.0.0.1:' + server.address().port
  const port = await findFreePort()
  const chrome = await launchChrome({ port })
  const browser = await connectBrowser(port)
  let page
  try {
    page = await browser.newPage()
    const profile = [
      {
        uuid,
        type: 'clash',
        protocol: 'http',
        host: '127.0.0.1',
        port: String(mock.port),
        password: '',
        secondaryPath: '',
        label: 'fixture',
      },
    ]
    const seed = await page.call('Page.addScriptToEvaluateOnNewDocument', {
      source: `
        localStorage.setItem('setup/api-list', ${JSON.stringify(JSON.stringify(profile))});
        localStorage.setItem('setup/active-uuid', ${JSON.stringify(uuid)});
        localStorage.setItem('config/language', 'en-US');
      `,
    })
    if (mode === 'quota')
      await page.call('Page.addScriptToEvaluateOnNewDocument', {
        source: `const write = Storage.prototype.setItem; Storage.prototype.setItem = function(k, v) {
        if (k === ${JSON.stringify(key)}) throw new DOMException('synthetic quota', 'QuotaExceededError');
        return write.call(this, k, v);
      };`,
      })
    if (mode === 'blocked' || mode === 'managed-blocked')
      await page.call('Page.addScriptToEvaluateOnNewDocument', {
        source: `const open = IDBFactory.prototype.open; IDBFactory.prototype.open = function(name, ...args) {
        if (name === 'runtime-history-recorder') throw new DOMException('synthetic failure', 'InvalidStateError');
        return open.call(this, name, ...args);
      };`,
      })
    if (mode === 'legacy-blocked')
      await page.call('Page.addScriptToEvaluateOnNewDocument', {
        source: `const read = Storage.prototype.getItem; Storage.prototype.getItem = function(k) {
        if (k === ${JSON.stringify(key)}) throw new DOMException('synthetic failure', 'SecurityError');
        return read.call(this, k);
      };`,
      })
    if (mode === 'legacy') {
      const legacy = JSON.stringify({
        [uuid]: {
          version: 1,
          baseUrl,
          backendId: id,
          controllerUrl: mock.url,
          readToken: token,
          receiptToken,
          authority: uuid,
        },
      })
      await page.call('Page.addScriptToEvaluateOnNewDocument', {
        source: `localStorage.setItem(${JSON.stringify(key)}, ${JSON.stringify(legacy)});`,
      })
      await openHistory(page, app.url)
      await wait(() => readyOverview(page), 'migrated legacy binding')
      assert.equal(
        await page.evaluate(`localStorage.getItem(${JSON.stringify(key)})`),
        null,
        'committed legacy removed',
      )
      await page.evaluate(
        "document.querySelector('[role=dialog].modal-open button[aria-label=close]').click()",
      )
      await page.goto(app.url + '/#/settings?section=proxySettings')
      await button(page, 'Disconnect this browser')
      await openHistory(page, app.url)
      await wait(() => text(page, 'Not enabled'), 'disconnected')
      // Replayed stale legacy data after interruption must never resurrect a removed binding.
      await page.close()
      page = await browser.newPage()
      await page.call('Page.addScriptToEvaluateOnNewDocument', {
        source: `localStorage.setItem(${JSON.stringify(key)}, ${JSON.stringify(legacy)});`,
      })
      await openHistory(page, app.url)
      await wait(() => text(page, 'Not enabled'), 'disconnect survives stale legacy map')
      assert.equal(pairs, 0)
      console.log('PASS legacy migration: committed, removed, disconnect not resurrected')
      return
    }
    const managed = mode.startsWith('managed')
    const grant = Buffer.from(
      JSON.stringify({
        v: 1,
        baseUrl,
        backendId: id,
        code,
        ...(managed
          ? {
              managedController: mode === 'managed-mismatch' ? mock.url + '/other' : mock.url,
              requestId,
            }
          : {}),
      }),
    ).toString('base64url')
    await page.goto(app.url + '/#recorderPair=' + grant)
    if (managed) {
      if (mode === 'managed' || mode === 'managed-forged')
        await wait(() => pairs === 1, 'automatic exchange')
      await openHistory(page, app.url)
      if (mode !== 'managed') {
        await wait(
          () =>
            text(
              page,
              mode === 'managed-blocked'
                ? 'Browser could not read or save Recorder authorization'
                : 'Not enabled',
            ),
          'managed pairing rejected',
        )
        assert.equal(pairs, mode === 'managed-forged' ? 1 : 0)
        assert.equal(await text(page, 'Connect recorder'), false, 'no manual confirmation fallback')
        console.log('PASS ' + mode + ': no automatic connection')
        return
      }
    } else await button(page, 'Connect recorder')
    if (mode === 'blocked' || mode === 'legacy-blocked') {
      await wait(
        () => text(page, 'Browser could not read or save Recorder authorization'),
        'explicit persistence failure',
      )
      assert.equal(pairs, 0, 'storage failure must not redeem a single-use grant')
      console.log('PASS ' + mode + ': no pairing consumed')
      return
    }
    if (mode === 'old-recorder') {
      await wait(
        () => text(page, 'Update Recorder to view history'),
        'legacy recorder update notice',
      )
      assert.equal(pairs, 1)
      assert.equal(historyCalls, 0)
      console.log('PASS old Recorder: explicit update without raw history fallback')
      return
    }
    await wait(() => readyOverview(page), 'initial pair')
    assert.equal(pairs, 1)
    await page.call('Page.removeScriptToEvaluateOnNewDocument', { identifier: seed.identifier })
    await page.goto(app.url + '/#/overview')
    await page.evaluate('window.__recorderReloadMarker = true')
    await page.reload()
    await wait(
      () => page.evaluate('window.__recorderReloadMarker === undefined').catch(() => false),
      'document recreated by reload',
    )
    await openHistory(page, app.url)
    await wait(() => readyOverview(page), 'pair restored after full reload')
    await page.close()
    page = await browser.newPage()
    await openHistory(page, app.url)
    await wait(() => readyOverview(page), 'pair restored after closing and reopening the page')
    assert.equal(pairs, 1, 'no repeated pairing on reload or reopen')
    if (mode === 'normal') {
      if (actualReplay) {
        captureReal = true
        await page.evaluate("localStorage.setItem('config/language','zh-CN')")
        await page.reload()
        await wait(
          () => page.evaluate('Boolean(document.querySelector(\'button[title="运行历史"]\'))'),
          'Chinese locale loaded',
        )
        await openHistory(page, app.url)
      }
      for (const [state, expected] of [
        ['stable', '33'],
        ['abnormal', '18'],
        ['recovered', '31'],
        ['gap', '—'],
      ]) {
        fixtureState = state
        await page.evaluate(
          "document.querySelector('[role=dialog].modal-open button[aria-label=close]').click()",
        )
        await wait(
          () => page.evaluate("!document.querySelector('[role=dialog].modal-open')"),
          'previous overview closed',
        )
        await openHistory(page, app.url)
        const expectedText =
          captureReal && state !== 'gap' ? String(actualReplay[state].current.passed) : expected
        await wait(
          () =>
            page.evaluate(
              state === 'gap'
                ? `document.querySelector('[role=dialog].modal-open .text-4xl')?.textContent.trim()==='—' && Boolean(document.querySelector('[role=dialog].modal-open [data-recording="gap"]'))`
                : `document.querySelector('[role=dialog].modal-open .text-4xl')?.textContent.trim()===${JSON.stringify(expectedText)}`,
            ),
          state + ' overview',
        ).catch(async (error) => {
          console.log(
            'Visible overview:',
            await page.evaluate("document.querySelector('[role=dialog].modal-open')?.innerText"),
          )
          throw error
        })
        // No normal-state diagnostic prose. Meaningful changes alone show a
        // direction icon and number; their full interpretation remains accessible.
        const trendChange =
          state === 'abnormal' ? 'falling' : state === 'recovered' ? 'rising' : null
        await wait(
          () =>
            page.evaluate(
              trendChange
                ? `Boolean(document.querySelector('[data-probe-change="${trendChange}"][aria-label] svg'))`
                : "!document.querySelector('[data-probe-change]')",
            ),
          state + ' comparison glyph',
        )
        assert.equal(
          await page.evaluate(
            "document.querySelector('[data-runtime-overview]').innerText.includes('Controller coverage') || document.querySelector('[data-runtime-overview]').innerText.includes('控制器覆盖')",
          ),
          false,
          'no normal-state technical diagnostic coverage',
        )
        if (!captureReal) {
          assert.equal(
            await page.evaluate("Boolean(document.querySelector('[data-stream-issues]'))"),
            state === 'abnormal',
            'only meaningful stream errors are surfaced',
          )
          if (state === 'abnormal') {
            assert.equal(
              await page.evaluate(
                "document.querySelector('[data-stream-issues] [role=img]').getAttribute('aria-label')",
              ),
              'Providers · Error',
            )
          }
        }
        assert.equal(
          await page.evaluate(
            "document.querySelector('[role=dialog].modal-open details, [role=dialog].modal-open select, [role=dialog].modal-open ul') !== null",
          ),
          false,
          'no event list, filters or details',
        )
        assert.equal(
          await page.evaluate(
            "document.querySelector('[role=dialog].modal-open svg[role=img]') !== null",
          ),
          true,
        )
        if (process.env.ZASHBOARD_OVERVIEW_SCREENSHOTS) {
          await new Promise((resolve) => setTimeout(resolve, 400))
          await mkdir(process.env.ZASHBOARD_OVERVIEW_SCREENSHOTS, { recursive: true })
          const clip = await page.evaluate(
            "(() => { const r=document.querySelector('[role=dialog].modal-open .modal-box').getBoundingClientRect(); return {x:r.x,y:r.y,width:r.width,height:r.height,scale:1} })()",
          )
          const image = await page.call('Page.captureScreenshot', { format: 'png', clip })
          await writeFile(
            join(process.env.ZASHBOARD_OVERVIEW_SCREENSHOTS, state + '.png'),
            Buffer.from(image.data, 'base64'),
          )
        }
      }
      if (!captureReal) {
        await page.evaluate(
          "document.querySelector('[role=dialog].modal-open button[aria-label=close]').click()",
        )
        await wait(
          () => page.evaluate("!document.querySelector('[role=dialog].modal-open')"),
          'closed before refresh fixture',
        )
        await page.evaluate(`(() => {
          const realNow=Date.now.bind(Date), realSet=window.setInterval.bind(window)
          window.__overviewClockOffset=0
          window.__overviewVisible='visible'
          Date.now=()=>realNow()+window.__overviewClockOffset
          window.setInterval=(cb,ms,...args)=>realSet(cb,ms===120000?30:ms,...args)
          Object.defineProperty(document,'visibilityState',{configurable:true,get:()=>window.__overviewVisible})
        })()`)
        fixtureState = 'stable'
        await page.evaluate('document.querySelector(\'button[title="Runtime history"]\').click()')
        await wait(
          () =>
            page.evaluate(
              "document.querySelector('[role=dialog].modal-open .text-4xl')?.textContent.trim()==='33'",
            ),
          'refresh initial overview',
        )
        const first = overviewCalls
        failOverview = true
        await page.evaluate('window.__overviewClockOffset+=121000')
        await wait(() => text(page, 'Not updated'), 'refresh failure is visibly stale')
        assert.equal(
          await page.evaluate(
            "document.querySelector('[role=dialog].modal-open .text-4xl')?.textContent.trim()",
          ),
          '33',
          'retain last actual sample while stale',
        )
        assert.equal(overviewCalls, first + 1, 'one refresh only')
        await page.evaluate(
          "window.__overviewVisible='hidden';document.dispatchEvent(new Event('visibilitychange'));window.__overviewClockOffset+=121000",
        )
        await new Promise((resolve) => setTimeout(resolve, 180))
        assert.equal(overviewCalls, first + 1, 'hidden page does not refresh')
        failOverview = false
        fixtureState = 'recovered'
        await page.evaluate(
          "window.__overviewVisible='visible';document.dispatchEvent(new Event('visibilitychange'))",
        )
        await wait(
          () =>
            page.evaluate(
              "document.querySelector('[role=dialog].modal-open .text-4xl')?.textContent.trim()==='31'",
            ),
          'visible page updates',
        )
        assert.equal(overviewCalls, first + 2, 'only one resumed request')
        await page.evaluate(
          "document.querySelector('[role=dialog].modal-open button[aria-label=close]').click()",
        )
        await wait(
          () => page.evaluate("!document.querySelector('[role=dialog].modal-open')"),
          'overview closed',
        )
        await page.evaluate('window.__overviewClockOffset+=121000')
        await new Promise((resolve) => setTimeout(resolve, 180))
        assert.equal(overviewCalls, first + 2, 'closed overview does not refresh')
      }
      if (captureReal && process.env.ZASHBOARD_OVERVIEW_SCREENSHOTS) {
        fixtureState = 'stable'
        await page.evaluate(
          "localStorage.setItem('config/auto-theme','false');localStorage.setItem('config/default-theme','dark')",
        )
        await page.close()
        page = await browser.newPage({ width: 390, height: 844, mobile: true })
        await openHistory(page, app.url)
        await wait(
          () => text(page, String(actualReplay.stable.current.passed)),
          'dark mobile overview',
        )
        await new Promise((resolve) => setTimeout(resolve, 400))
        await page.screenshot(join(process.env.ZASHBOARD_OVERVIEW_SCREENSHOTS, 'dark-mobile.png'))
      }
    }
    if (managed) {
      await page.goto(app.url + '/#recorderPair=' + grant)
      await openHistory(page, app.url)
      await wait(() => readyOverview(page), 'already healthy authorization')
      assert.equal(pairs, 1, 'already valid authorization is not replaced')
    }
    if (!managed) assert.equal(historyCalls, 0, 'no raw history requests')
    else assert.ok(historyCalls >= 1, 'managed pairing confirmed an actual history read')
    console.log(
      'PASS ' +
        (managed
          ? 'managed automatic pairing'
          : mode === 'quota'
            ? 'Recorder localStorage quota'
            : 'normal profile') +
        ': one pair, reload and reopen',
    )
  } finally {
    if (page) await page.close().catch(() => {})
    browser.close()
    await chrome.close()
    await app.close()
    await mock.close()
    server.closeAllConnections?.()
    await new Promise((resolve) => server.close(resolve))
  }
}

await scenario('normal')
await scenario('quota')
await scenario('blocked')
await scenario('legacy-blocked')
await scenario('legacy')
await scenario('old-recorder')

await scenario('managed')
await scenario('managed-blocked')
await scenario('managed-mismatch')
await scenario('managed-forged')
