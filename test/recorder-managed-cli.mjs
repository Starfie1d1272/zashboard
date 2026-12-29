// Official owner CLI → real Recorder → browser-managed authorization → CLI proof.
import assert from 'node:assert/strict'
import { execFile, spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { promisify } from 'node:util'
import { createMockServer } from './mock-server.mjs'
import { connectBrowser, waitFor } from './lib/cdp.mjs'
import { launchChrome } from './lib/chrome.mjs'
import { findFreePort } from './lib/ports.mjs'
import { serveDirectory } from './lib/static-server.mjs'

const bin = process.env.ZASHBOARD_RECORDER_FIXTURE
assert.ok(bin, 'a real Recorder executable must be provided')
const exec = promisify(execFile)
const dir = await mkdtemp(join(tmpdir(), 'zashboard-managed-pair-'))
const config = join(dir, 'config.json')
const id = 'fixture'
const uuid = '12345678-1234-4123-8123-123456789abc'
const mock = await createMockServer({ groups: 4, nodes: 8, connections: 2 })
const app = await serveDirectory(join(import.meta.dirname, '..', 'dist'))
const listen = '127.0.0.1:' + await findFreePort()
const cli = (args) => exec(bin, [...args, '--config', config], { timeout: 20000 })
let service
let chrome
let browser
let page
const issue = async () => {
  const { stdout } = await cli(['pair', '--id', id, '--origin', app.url, '--dashboard', app.url + '/', '--managed-link'])
  const url = stdout.trim()
  const payload = JSON.parse(Buffer.from(new URL(url).hash.split('=')[1], 'base64url'))
  assert.equal(payload.managedController, mock.url)
  return { url, requestId: payload.requestId }
}
const status = async (requestId, seconds) => {
  try {
    const result = await cli(['pair-status', '--id', id, '--request-id', requestId, '--wait', String(seconds)])
    return { ok: true, ...JSON.parse(result.stdout) }
  } catch (error) {
    return { ok: false, ...JSON.parse(error.stdout) }
  }
}
const startBrowser = async (blocked = false) => {
  chrome = await launchChrome()
  browser = await connectBrowser(chrome.port)
  page = await browser.newPage()
  const profile = [{ uuid, type: 'clash', protocol: 'http', host: '127.0.0.1', port: String(mock.port), password: '', secondaryPath: '', label: 'fixture' }]
  const seed = await page.call('Page.addScriptToEvaluateOnNewDocument', {
    source: `
      localStorage.setItem('setup/api-list', ${JSON.stringify(JSON.stringify(profile))});
      localStorage.setItem('setup/active-uuid', ${JSON.stringify(uuid)});
      localStorage.setItem('config/language', 'en-US');
    `,
  })
  if (blocked) await page.call('Page.addScriptToEvaluateOnNewDocument', {
    source: `const open = IDBFactory.prototype.open; IDBFactory.prototype.open = function(name, ...args) {
      if (name === 'runtime-history-recorder') throw new DOMException('synthetic failure', 'InvalidStateError');
      return open.call(this, name, ...args);
    };`,
  })
  return seed
}
const closeBrowser = async () => {
  if (page) await page.close().catch(() => {})
  browser?.close()
  await chrome?.close()
  page = browser = chrome = undefined
}
try {
  await cli(['init', '--listen', listen, '--interval', '30'])
  await cli(['add', '--id', id, '--url', mock.url])
  service = spawn(bin, ['serve', '--config', config], { stdio: 'ignore' })
  assert.ok(await waitFor(async () => {
    try {
      await cli(['query', '--id', id, '--limit', '1'])
      return true
    } catch { return false }
  }, { timeout: 10000, interval: 200 }), 'real Recorder ready')

  const seed = await startBrowser()
  const cancelled = await issue()
  const cancelResult = await cli(['pair-cancel', '--id', id, '--request-id', cancelled.requestId])
  assert.equal(JSON.parse(cancelResult.stdout).state, 'cancelled')
  await page.goto(cancelled.url)
  assert.equal((await status(cancelled.requestId, 0)).state, 'cancelled')
  await page.goto('about:blank')
  const first = await issue()
  assert.equal((await status(first.requestId, 0)).state, 'issued')
  const waiting = status(first.requestId, 15)
  await page.goto(first.url)
  let proof = await waiting
  assert.equal(proof.ok, true, 'CLI observes durable browser acknowledgement')
  assert.equal(proof.state, 'bound')
  await page.call('Page.removeScriptToEvaluateOnNewDocument', { identifier: seed.identifier })

  // The next proof runs in a reopened tab, using authorization read from the
  // same real browser profile. No test code touches the application UI.
  await page.close()
  page = await browser.newPage()
  const second = await issue()
  const secondWaiting = status(second.requestId, 15)
  await page.goto(second.url)
  proof = await secondWaiting
  assert.equal(proof.ok, true, 'CLI can verify existing binding after browser reopen')
  assert.equal(proof.state, 'bound')
  console.log('PASS real Recorder CLI: fresh managed binding and reopened browser proof, no clicks')

  await closeBrowser()
  await startBrowser(true)
  const blocked = await issue()
  await page.goto(blocked.url)
  proof = await status(blocked.requestId, 3)
  assert.equal(proof.ok, false)
  assert.equal(proof.state, 'issued', 'blocked browser storage never exchanges the grant')
  console.log('PASS real Recorder CLI: blocked IndexedDB remains issued, nonzero exit')
} finally {
  await closeBrowser()
  if (service && service.exitCode === null) {
    const exited = once(service, 'exit')
    service.kill()
    await exited
  }
  await app.close()
  await mock.close()
  await rm(dir, { recursive: true, force: true })
}
