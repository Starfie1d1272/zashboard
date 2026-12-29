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
let recorderService
const recorderConfig = join(dir, 'recorder.json')
const recorder = (args) => cli(['history', ...args, '--config', recorderConfig])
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
const readRecorderStorage = async () =>
  page.evaluate(`(async () => {
    const databases = await indexedDB.databases();
    const entries = [];
    for (const entry of databases) {
      if (!entry.name) continue;
      const db = await new Promise((resolve, reject) => {
        const open = indexedDB.open(entry.name);
        open.onsuccess = () => resolve(open.result);
        open.onerror = () => reject(open.error);
      });
      for (const name of db.objectStoreNames) {
        const rows = await new Promise((resolve, reject) => {
          const tx = db.transaction(name, 'readonly');
          const read = tx.objectStore(name).getAll();
          read.onsuccess = () => resolve(read.result);
          read.onerror = () => reject(read.error);
        });
        entries.push(rows);
      }
      db.close();
    }
    return JSON.stringify(entries);
  })()`)
const assertRecorderSecretsAbsent = async (tokens) => {
  const stored = await readStored()
  const indexed = await readRecorderStorage()
  assert.ok(
    tokens?.readToken && tokens?.receiptToken,
    'Fixture did not observe Recorder authorization',
  )
  for (const token of [tokens.readToken, tokens.receiptToken]) {
    assert.ok(
      !stored.persisted.includes(token) && !indexed.includes(token) && !stored.href.includes(token),
      'Recorder authorization escaped temporary memory',
    )
  }
}
const issueRecorder = async (origin) => {
  const { stdout } = await recorder([
    'pair',
    '--id',
    'fixture',
    '--origin',
    origin,
    '--dashboard',
    origin + '/',
    '--managed-link',
  ])
  const link = stdout.trim()
  const requestId = JSON.parse(Buffer.from(new URL(link).hash.split('=')[1], 'base64url')).requestId
  const proof = recorder([
    'pair-status',
    '--id',
    'fixture',
    '--request-id',
    requestId,
    '--wait',
    '15',
  ])
  // The same authorized browser tab, not a second tab or a new unrelated profile.
  await page.goto(link)
  assert.equal(JSON.parse((await proof).stdout).state, 'bound')
}
const watchAuth = async () =>
  page.call('Page.addScriptToEvaluateOnNewDocument', {
    source: `window.__fixtureHasNativeAuth = false;
      window.__fixtureDocument = crypto.randomUUID();
      const original = XMLHttpRequest.prototype.setRequestHeader;
      XMLHttpRequest.prototype.setRequestHeader = function(key, value) {
        if (key.toLowerCase() === 'authorization' && value === ${JSON.stringify('Bearer ' + secret)}) window.__fixtureHasNativeAuth = true;
        return original.call(this, key, value);
      };
      const nativeFetch = window.fetch;
      window.fetch = async function(request, ...args) {
        const response = await nativeFetch.call(this, request, ...args);
        const path = new URL(typeof request === 'string' ? request : request.url, location.href).pathname;
        if (response.ok && (path === '/.zashboard/bootstrap' || path === '/.zashboard/bootstrap/resume' || path.endsWith('/pair'))) {
          try {
            const data = await response.clone().json();
            if (data.bindingId) window.__fixtureGrant = { bindingId: data.bindingId, recorder: data.recorder };
            if (data.readToken && data.receiptToken) window.__fixtureRecorder = { readToken: data.readToken, receiptToken: data.receiptToken };
          } catch {}
        }
        return response;
      };`,
  })

try {
  await cli(['profile', 'add', 'fixture', '--url', mock.url, '--token-env', 'BOOTSTRAP_TEST_TOKEN'])
  await cli(['profile', 'add', 'other', '--url', mock.url, '--token-env', 'BOOTSTRAP_OTHER_TOKEN'])
  const recorderPort = await findFreePort()
  await recorder(['init', '--listen', '127.0.0.1:' + recorderPort, '--interval', '30'])
  await recorder(['add', '--id', 'fixture', '--url', mock.url])
  recorderService = spawn(bin, ['history', 'serve', '--config', recorderConfig], {
    env,
    stdio: 'ignore',
  })
  assert.notEqual(
    await waitFor(
      async () => {
        try {
          await recorder(['query', '--id', 'fixture', '--limit', '1'])
          return true
        } catch {
          return false
        }
      },
      { timeout: 10000, interval: 200 },
    ),
    null,
    'Real Recorder is ready',
  )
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
      localStorage.setItem('setup/active-uuid', 'existing');
      localStorage.setItem('config/language','en-US');`,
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
  const origin = new URL(url).origin
  const initialGrant = await page.evaluate('window.__fixtureGrant')
  assert.match(initialGrant.bindingId, /^[a-f0-9-]{36}$/)
  await issueRecorder(origin)
  const tokens = await page.evaluate('window.__fixtureRecorder')
  await assertRecorderSecretsAbsent(tokens)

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
  const resumed = await page.evaluate('window.__fixtureGrant')
  assert.equal(resumed.bindingId, initialGrant.bindingId)
  assert.ok(
    resumed.recorder?.readToken === tokens.readToken &&
      resumed.recorder?.receiptToken === tokens.receiptToken,
    'Same-server resume did not preserve Recorder authorization',
  )
  await assertRecorderSecretsAbsent(tokens)

  // Managed proof must use the resumed authorization, not pair again. Revoke
  // through the actual browser settings and make an independent resume check.
  await issueRecorder(origin)
  await page.goto(origin + '/#/settings?section=proxies&setting=proxies.runtimeHistory')
  const disconnect = `[...document.querySelectorAll('button')].find(b => b.textContent.trim() === 'Disconnect this browser')`
  assert.notEqual(
    await waitFor(() => evaluateWhenReady(`Boolean(${disconnect})`)),
    null,
    'Native Recorder disconnect action is visible',
  )
  await page.evaluate(`(${disconnect}).click()`)
  assert.notEqual(
    await waitFor(() => evaluateWhenReady(`!(${disconnect})`)),
    null,
    'Recorder binding revoked in UI',
  )
  await page.goto(origin + '/#/proxies')
  const beforeRevokeReload = await page.evaluate('window.__fixtureDocument')
  await page.reload()
  assert.notEqual(
    await waitFor(() =>
      evaluateWhenReady(
        `Boolean(window.__fixtureDocument) && window.__fixtureDocument !== ${JSON.stringify(beforeRevokeReload)}`,
      ),
    ),
    null,
  )
  await routingReady('fixture')
  const revoked = await page.evaluate('window.__fixtureGrant')
  assert.equal(revoked.bindingId, initialGrant.bindingId)
  assert.ok(!revoked.recorder, 'Revoked Recorder authorization returned on resume')
  await assertRecorderSecretsAbsent(tokens)
  await issueRecorder(origin)
  const replacement = await page.evaluate('window.__fixtureRecorder')
  await assertRecorderSecretsAbsent(replacement)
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
  await assertRecorderSecretsAbsent(tokens)
  await assertRecorderSecretsAbsent(replacement)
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
  if (recorderService && recorderService.exitCode === null) {
    const exited = once(recorderService, 'close')
    recorderService.kill('SIGINT')
    await exited
  }
  await mock.close()
  await rm(dir, { recursive: true, force: true })
}
