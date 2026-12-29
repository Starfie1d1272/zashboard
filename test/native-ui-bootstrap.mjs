// Real Full CLI -> embedded browser UI -> durable browser binding -> CLI receipt.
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
  hash: location.hash,
})`)
const routingReady = async () =>
  assert.notEqual(
    await waitFor(
      () =>
        page.evaluate('location.hash === "#/proxies" && !!document.querySelector("#app-content")'),
      { timeout: 15000 },
    ),
    null,
    'Dashboard did not open automatically',
  )

try {
  await cli(['profile', 'add', 'fixture', '--url', mock.url, '--token-env', 'BOOTSTRAP_TEST_TOKEN'])
  await cli(['profile', 'add', 'other', '--url', mock.url, '--token-env', 'BOOTSTRAP_OTHER_TOKEN'])
  const url = await start('fixture')
  const debuggingPort = await findFreePort()
  chrome = await launchChrome({ port: debuggingPort })
  browser = await connectBrowser(debuggingPort)
  page = await browser.newPage()

  // Preserve unrelated existing browser state and activate only the explicit launch.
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
  await page.call('Page.addScriptToEvaluateOnNewDocument', {
    source: `localStorage.setItem('setup/api-list', ${JSON.stringify(JSON.stringify([existing]))});
      localStorage.setItem('setup/active-uuid', 'existing');`,
  })
  await page.goto(url)
  const acknowledgement = await expectEvent('bootstrap_ack')
  assert.equal(acknowledgement.profile, 'fixture')
  await routingReady()
  const stored = await readStored()
  assert.equal(stored.list.length, 2)
  assert.equal(stored.list[0].uuid, 'existing')
  assert.equal(stored.list[0].operationHistoryBinding, 'existing-history')
  assert.equal(stored.list[0].password, '')
  const bound = stored.list.find((item) => item.uuid === stored.active)
  assert.ok(bound?.password === secret, 'Authorized binding did not persist')
  assert.ok(!stored.hash.includes('zashboard-bootstrap'))
  await page.close()
  page = await browser.newPage()
  await page.goto(new URL(url).origin + '/')
  await routingReady()
  assert.equal(
    (await readStored()).active,
    stored.active,
    'Binding did not persist across reopened tab',
  )
  await page.close()
  await stop()
  console.log(
    'PASS: Full CLI received durable browser acknowledgement; existing and reopened state preserved',
  )

  // A failed active-profile commit after the list write must not emit an ACK.
  // The same browser origin retains the prior authorized profile.
  const blocked = await start('other')
  page = await browser.newPage()
  await page.call('Page.addScriptToEvaluateOnNewDocument', {
    source: `const write = Storage.prototype.setItem;
      Storage.prototype.setItem = function(key, value) {
        if (key === 'setup/active-uuid') throw new DOMException('synthetic storage block', 'QuotaExceededError');
        return write.call(this, key, value);
      };`,
  })
  await page.goto(blocked)
  await routingReady()
  const after = await readStored()
  assert.equal(after.active, stored.active)
  assert.equal(after.list.length, 2)
  assert.ok(
    !after.list.some((item) => item.password === other),
    'Failed import unexpectedly altered profiles',
  )
  await stop()
  assert.equal(
    events.some((e) => e.data?.kind === 'bootstrap_ack'),
    false,
  )
  assert.equal(events.find((e) => e.data?.kind === 'summary')?.data.bootstrapAcknowledged, false)
  console.log(
    'PASS: failed browser storage commit leaves prior binding intact and produces no acknowledgement',
  )
} finally {
  await page?.close().catch(() => {})
  browser?.close()
  await chrome?.close()
  await stop()
  await mock.close()
  await rm(dir, { recursive: true, force: true })
}
