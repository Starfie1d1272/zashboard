// Synthetic Recorder authorization lifecycle in a real browser profile.
import assert from 'node:assert/strict'
import { createServer } from 'node:http'
import { join } from 'node:path'
import { createMockServer } from './mock-server.mjs'
import { connectBrowser, waitFor } from './lib/cdp.mjs'
import { launchChrome } from './lib/chrome.mjs'
import { findFreePort } from './lib/ports.mjs'
import { serveDirectory } from './lib/static-server.mjs'

const dist = join(import.meta.dirname, '..', 'dist')
const uuid = '12345678-1234-4123-8123-123456789abc'
const token = 'synthetic-read-token'
const receiptToken = 'synthetic-receipt-token'
const id = 'fixture'
const code = 'A'.repeat(43)
const key = 'cache/runtime-history-recorders'

const wait = async (predicate, description) => {
  assert.notEqual(await waitFor(predicate, { timeout: 10000, interval: 100 }), null, description)
}
const text = (page, value) =>
  page.evaluate(`document.body.innerText.includes(${JSON.stringify(value)})`)
const button = async (page, name) => {
  await wait(() => page.evaluate(`Array.from(document.querySelectorAll('button')).some(b => b.textContent.trim() === ${JSON.stringify(name)} && !b.disabled)`), 'button ' + name)
  await page.evaluate(`Array.from(document.querySelectorAll('button')).find(b => b.textContent.trim() === ${JSON.stringify(name)} && !b.disabled).click()`)
}
const openHistory = async (page, url) => {
  await page.goto(url + '/#/overview')
  const selector = 'button[title="Runtime history"]'
  await wait(() => page.evaluate(`Boolean(document.querySelector(${JSON.stringify(selector)}))`), 'overview history control')
  await page.evaluate(`document.querySelector(${JSON.stringify(selector)}).click()`)
}

const scenario = async (quota) => {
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
      pairs++
      return res.end(JSON.stringify({ version: 1, backendId: id, baseUrl, controllerUrl: mock.url, readToken: token, receiptToken }))
    }
    if (req.headers.authorization !== 'Bearer ' + token) return res.writeHead(401).end('{}')
    if (path.endsWith('/capabilities')) return res.end(JSON.stringify({ version: 1, backendId: id, controllerUrl: mock.url, receipt: true, collector: 'synthetic' }))
    if (path.endsWith('/history')) return res.end(JSON.stringify({ version: 1, events: [], coverage: { intervalSeconds: 30, lastPollAt: new Date().toISOString(), streams: { version: { state: 'ok' } } } }))
    res.writeHead(404).end('{}')
  })
  let pairs = 0
  let baseUrl
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  baseUrl = 'http://127.0.0.1:' + server.address().port
  const port = await findFreePort()
  const chrome = await launchChrome({ port })
  const browser = await connectBrowser(port)
  let page
  try {
    page = await browser.newPage()
    const profile = [{ uuid, type: 'clash', protocol: 'http', host: '127.0.0.1', port: String(mock.port), password: '', secondaryPath: '', label: 'fixture' }]
    const seed = await page.call('Page.addScriptToEvaluateOnNewDocument', {
      source: `
        localStorage.setItem('setup/api-list', ${JSON.stringify(JSON.stringify(profile))});
        localStorage.setItem('setup/active-uuid', ${JSON.stringify(uuid)});
        localStorage.setItem('config/language', 'en-US');
      `,
    })
    if (quota) await page.call('Page.addScriptToEvaluateOnNewDocument', {
      source: `const write = Storage.prototype.setItem; Storage.prototype.setItem = function(k, v) {
        if (k === ${JSON.stringify(key)}) throw new DOMException('synthetic quota', 'QuotaExceededError');
        return write.call(this, k, v);
      };`,
    })
    const grant = Buffer.from(JSON.stringify({ v: 1, baseUrl, backendId: id, code })).toString('base64url')
    await page.goto(app.url + '/#recorderPair=' + grant)
    await button(page, 'Connect recorder')
    await wait(() => text(page, 'Recorder connected'), 'initial pair')
    assert.equal(pairs, 1)
    await page.call('Page.removeScriptToEvaluateOnNewDocument', { identifier: seed.identifier })
    await openHistory(page, app.url)
    await wait(() => text(page, 'Recorder connected'), 'pair restored after full navigation')
    await page.close()
    page = await browser.newPage()
    await openHistory(page, app.url)
    await wait(() => text(page, 'Recorder connected'), 'pair restored after closing and reopening the page')
    assert.equal(pairs, 1, 'no repeated pairing on reload or reopen')
    console.log('PASS ' + (quota ? 'Recorder localStorage quota' : 'normal profile') + ': one pair, reload and reopen')
  } finally {
    if (page) await page.close().catch(() => {})
    browser.close()
    await chrome.close()
    await app.close()
    await mock.close()
    server.closeAllConnections?.()
    await new Promise(resolve => server.close(resolve))
  }
}

await scenario(false)
await scenario(true)
