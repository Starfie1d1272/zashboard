// Real Full CLI -> embedded browser UI -> temporary browser session -> CLI receipt.
import assert from 'node:assert/strict'
import { execFile, spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { promisify } from 'node:util'
import { connectBrowser, waitFor } from './lib/cdp.mjs'
import { launchChrome } from './lib/chrome.mjs'
import { findFreePort } from './lib/ports.mjs'
import { createMockServer } from './mock-server.mjs'

const bin = process.env.ZASHBOARD_CLI_FIXTURE
assert.ok(bin, 'An actual Full CLI executable must be provided')
const dir = await mkdtemp(join(tmpdir(), 'zashboard-native-bind-'))
const secret = 'native-bootstrap-synthetic-secret'
const other = 'native-bootstrap-synthetic-other'
const env = {
  ...process.env,
  ZASHBOARD_CONFIG_DIR: join(dir, 'config'),
  BOOTSTRAP_TEST_TOKEN: secret,
  BOOTSTRAP_OTHER_TOKEN: other,
}
const cli = (args) => promisify(execFile)(bin, args, { env, timeout: 20000 })
const mock = await createMockServer({ groups: 4, nodes: 8, connections: 2 })
const uiPort = await findFreePort()
let service
let events
let browser
let chrome
let page

const expectEvent = async (kind) => {
  const found = await waitFor(() => events.some((e) => e.data?.kind === kind), { timeout: 15000 })
  assert.notEqual(found, null, `Full CLI did not emit ${kind}`)
  return events.find((e) => e.data?.kind === kind)
}
const start = async (id) => {
  events = []
  service = spawn(bin, ['--json', '--profile', id, 'ui', 'serve', '--port', String(uiPort)], {
    env,
    stdio: ['ignore', 'pipe', 'pipe'],
  })
  const lines = createInterface({ input: service.stdout })
  lines.on('line', (line) => {
    assert.ok(!line.includes(secret) && !line.includes(other), 'Credential appeared in CLI output')
    events.push(JSON.parse(line))
  })
  const ready = await expectEvent('ready')
  assert.equal(ready.profile, id)
  assert.match(new URL(ready.data.url).hash, /^#zashboard-bootstrap=[a-f0-9]{64}$/)
  return ready.data.url
}
const stop = async () => {
  if (!service) return
  if (service.exitCode === null) {
    const exited = once(service, 'close')
    service.kill('SIGINT')
    await exited
  }
  service = undefined
}
const readStored = async () =>
  page.evaluateJson(`JSON.stringify({
    list: JSON.parse(localStorage.getItem('setup/api-list') || '[]'),
    active: localStorage.getItem('setup/active-uuid'),
    session: sessionStorage.getItem('zashboard/native-session'),
    hash: location.hash,
    href: location.href,
    persisted: JSON.stringify([Object.entries(localStorage), Object.entries(sessionStorage)]),
  })`)
const evaluateWhenReady = async (expression) => {
  try {
    return await page.evaluate(expression)
  } catch {
    return false // A navigation can invalidate the previous document in CDP.
  }
}
const routingReady = async (label) =>
  assert.notEqual(
    await waitFor(
      () =>
        evaluateWhenReady(
          `location.hash === '#/proxies' && document.title.startsWith(${JSON.stringify(label + ' |')}) && !!document.querySelector('#app-content')`,
        ),
      { timeout: 15000 },
    ),
    null,
    'Expected dashboard profile did not open automatically',
  )
const confirmAuth = async () =>
  assert.notEqual(
    await waitFor(() => evaluateWhenReady('window.__fixtureHasNativeAuth === true')),
    null,
    'Browser did not issue an authorized Controller request',
  )
const assertNoStoredCredential = (state) => {
  assert.ok(
    !state.persisted.includes(secret) && !state.persisted.includes(other),
    'Controller credential was written to browser storage',
  )
  assert.ok(
    !state.href.includes(secret) &&
      !state.href.includes(other) &&
      (!state.session || !state.href.includes(state.session)),
    'Native credential or session handle appeared in page URL',
  )
  assert.equal(state.active, 'existing')
  assert.equal(state.list.length, 1)
  assert.equal(state.list[0].operationHistoryBinding, 'existing-history')
}
const watchAuth = async () =>
  page.call('Page.addScriptToEvaluateOnNewDocument', {
    source: `window.__fixtureHasNativeAuth = false;
      window.__fixtureDocument = crypto.randomUUID();
      const original = XMLHttpRequest.prototype.setRequestHeader;
      XMLHttpRequest.prototype.setRequestHeader = function(key, value) {
        if (key.toLowerCase() === 'authorization' && value === ${JSON.stringify('Bearer ' + secret)}) window.__fixtureHasNativeAuth = true;
        return original.call(this, key, value);
      };`,
  })

try {
  await cli(['profile', 'add', 'fixture', '--url', mock.url, '--token-env', 'BOOTSTRAP_TEST_TOKEN'])
  await cli(['profile', 'add', 'other', '--url', mock.url, '--token-env', 'BOOTSTRAP_OTHER_TOKEN'])
  const url = await start('fixture')
  const debuggingPort = await findFreePort()
  chrome = await launchChrome({ port: debuggingPort })
  browser = await connectBrowser(debuggingPort)
  page = await browser.newPage()
  await watchAuth()

  const existing = {
    uuid: 'existing',
    type: 'clash',
    protocol: 'http',
    host: '127.0.0.1',
    port: String(mock.port),
    secondaryPath: '',
    password: '',
    label: 'Existing',
    operationHistoryBinding: 'existing-history',
  }
  const seed = await page.call('Page.addScriptToEvaluateOnNewDocument', {
    source: `localStorage.setItem('setup/api-list', ${JSON.stringify(JSON.stringify([existing]))});
      localStorage.setItem('setup/active-uuid', 'existing');`,
  })
  await page.goto(url)
  assert.equal((await expectEvent('bootstrap_ack')).profile, 'fixture')
  await routingReady('fixture')
  await confirmAuth()
  const stored = await readStored()
  assertNoStoredCredential(stored)
  assert.match(stored.session, /^[a-f0-9]{64}$/)
  assert.notEqual(stored.session, new URL(url).hash.split('=')[1])
  assert.ok(!stored.hash.includes('zashboard-bootstrap'))
  await page.call('Page.removeScriptToEvaluateOnNewDocument', { identifier: seed.identifier })

  // A real same-tab reload reauthorizes from the running server. A new tab
  // must not get a persisted Controller credential from the temporary origin.
  const firstDocument = await page.evaluate('window.__fixtureDocument')
  await page.reload()
  assert.notEqual(
    await waitFor(() =>
      evaluateWhenReady(
        `Boolean(window.__fixtureDocument) && window.__fixtureDocument !== ${JSON.stringify(firstDocument)}`,
      ),
    ),
    null,
    'Browser did not reload',
  )
  await routingReady('fixture')
  await confirmAuth()
  const reloaded = await readStored()
  assertNoStoredCredential(reloaded)
  assert.equal(reloaded.session, stored.session)
  const originalPage = page
  page = await browser.newPage()
  await page.goto(new URL(url).origin + '/')
  await routingReady('Existing')
  const fresh = await readStored()
  assertNoStoredCredential(fresh)
  assert.equal(fresh.session, null)
  await page.close()
  page = originalPage
  await stop()
  console.log(
    'PASS: authorized native runtime, same-tab reload, no bearer in storage, ordinary profile unchanged',
  )

  // Reuse the same port with a different CLI profile; the former tab's handle
  // is invalid on the new server. It must not receive the new profile.
  const blocked = await start('other')
  await page.reload()
  await routingReady('Existing')
  const expired = await readStored()
  assertNoStoredCredential(expired)
  assert.equal(expired.session, null)
  assert.equal(await page.evaluate('window.__fixtureHasNativeAuth'), false)
  assert.ok(!events.some((e) => e.data?.kind === 'bootstrap_ack'))
  await page.close()

  // If sessionStorage fails, do not activate a native Controller or emit ACK.
  page = await browser.newPage()
  await page.call('Page.addScriptToEvaluateOnNewDocument', {
    source: `const write = Storage.prototype.setItem;
      Storage.prototype.setItem = function(key, value) {
        if (this === sessionStorage && key === 'zashboard/native-session') throw new DOMException('synthetic storage block', 'QuotaExceededError');
        return write.call(this, key, value);
      };`,
  })
  await page.goto(blocked)
  await routingReady('Existing')
  const after = await readStored()
  assertNoStoredCredential(after)
  assert.equal(after.session, null)
  await stop()
  assert.equal(
    events.some((e) => e.data?.kind === 'bootstrap_ack'),
    false,
  )
  assert.equal(events.find((e) => e.data?.kind === 'summary')?.data.bootstrapAcknowledged, false)
  console.log(
    'PASS: restarted server rejects stale handle, blocked session storage produces no acknowledgement',
  )
} finally {
  await page?.close().catch(() => {})
  browser?.close()
  await chrome?.close()
  await stop()
  await mock.close()
  await rm(dir, { recursive: true, force: true })
}
