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
const existingId = '01234567-89ab-4def-8123-456789abcdef'
const existingBinding = '01234567-89ab-4def-8123-456789abcdea'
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
const routingReady = async (label) => {
  let actual
  const ready = await waitFor(
    async () => {
      try {
        actual = await page.evaluate(`(() => {
        const route = location.hash.split('?')[0];
        return {
          route: ['#/proxies', '#/settings', '#/setup', '#/overview', '#/'].includes(route) ? route : 'other',
          proxies: location.hash === '#/proxies',
          titleMatches: document.title.startsWith(${JSON.stringify(label + ' |')}),
          mounted: !!document.querySelector('#app-content'),
          documentReady: document.readyState,
          nativeGrant: !!window.__fixtureGrant?.bindingId,
          nativeSession: !!sessionStorage.getItem('zashboard/native-session'),
          priorProfileSelected: localStorage.getItem('setup/active-uuid') === ${JSON.stringify(existingId)},
        };
      })()`)
      } catch {
        return false
      }
      return actual.proxies && actual.titleMatches && actual.mounted
    },
    { timeout: 15000 },
  )
  assert.notEqual(
    ready,
    null,
    `Expected dashboard profile did not open automatically: ${JSON.stringify(actual)}`,
  )
}
const reloadAndWait = async (label) => {
  const previous = await page.evaluate('window.__fixtureDocument')
  assert.ok(previous, 'Reload probe has a document marker')
  await page.reload()
  assert.notEqual(
    await waitFor(() =>
      evaluateWhenReady(
        `Boolean(window.__fixtureDocument) && window.__fixtureDocument !== ${JSON.stringify(previous)}`,
      ),
    ),
    null,
    'Reload must enter a fresh document',
  )
  await routingReady(label)
}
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
  assert.equal(state.active, existingId)
  assert.equal(state.list.length, 1)
  assert.equal(state.list[0].operationHistoryBinding, existingBinding)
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
const readOperationRows = async () =>
  page.evaluate(`(async () => {
    if (!(await indexedDB.databases()).some(db => db.name === 'proxy-operation-history')) return [];
    return await new Promise((resolve, reject) => {
      const open = indexedDB.open('proxy-operation-history');
      open.onerror = () => reject(open.error);
      open.onsuccess = () => {
        const db = open.result;
        const read = db.transaction('events', 'readonly').objectStore('events').getAll();
        read.onsuccess = () => { resolve(read.result); db.close(); };
        read.onerror = () => reject(read.error);
      };
    });
  })()`)
// Use same-document hash navigation for page-lifetime assertions. CDP
// Page.navigate can reload an already-open URL, which would intentionally
// discard page-only operation history rather than exercise the Vue route.
const navigateHash = async (origin, hash) => {
  const documentId = await page.evaluate(`window.__fixtureDocument ??= crypto.randomUUID()`)
  assert.equal(
    await page.evaluate('location.origin'),
    origin,
    'Fixture stayed on its selected origin',
  )
  await page.evaluate(`location.hash = ${JSON.stringify(hash)}`)
  assert.notEqual(
    await waitFor(() => evaluateWhenReady(`location.hash === ${JSON.stringify(hash)}`)),
    null,
  )
  assert.equal(
    await page.evaluate('window.__fixtureDocument'),
    documentId,
    'Route navigation must not reload the document',
  )
  return documentId
}
const selectionGroup = 'Group-003'
const selectNode = async (origin) => {
  const card = `document.querySelector('[data-group-name="${selectionGroup}"]')`
  const nodes = `[...(${card})?.querySelectorAll('.proxies-scrollable-parent .cursor-pointer') || []]`
  await navigateHash(origin, '#/proxies')
  assert.notEqual(
    await waitFor(() => evaluateWhenReady(`Boolean(${card})`)),
    null,
    'Selector group rendered',
  )
  if (!(await page.evaluate(`${nodes}.length`)))
    await page.evaluate(`(${card}).querySelector('.collapse-motion-header').click()`)
  const prior = mock.proxies[selectionGroup].now
  const pick = `${nodes}.find(el => el.innerText.split('\\n')[0].startsWith('Node-') && el.innerText.split('\\n')[0] !== ${JSON.stringify(prior)})`
  assert.notEqual(
    await waitFor(() => evaluateWhenReady(`Boolean(${pick})`)),
    null,
    'Selectable node rendered',
  )
  const selected = await page.evaluate(
    `(() => { const el = ${pick}; const name = el.innerText.split('\\n')[0]; el.click(); return name })()`,
  )
  assert.notEqual(
    await waitFor(() => mock.proxies[selectionGroup].now === selected),
    null,
    'Controller accepted UI selection',
  )
  return selected
}
const historyState = async (origin, temporary, hasEvents) => {
  const documentId = await navigateHash(
    origin,
    '#/settings?section=proxies&setting=proxies.runtimeHistory',
  )
  const retention = temporary ? 'page' : 'persistent'
  const expectedCopy = temporary
    ? 'Temporary CLI connection: selections'
    : 'Records selections made in this browser'
  const observe = async () =>
    await page.evaluate(`(() => {
    const section = document.querySelector('section[data-operation-history]');
    const button = [...(section?.querySelectorAll('button') || [])].find(b => b.textContent.trim() === 'Export JSONL');
    const count = section?.getAttribute('data-operation-history-count');
    return {
      section: !!section,
      retention: section?.getAttribute('data-operation-history') ?? null,
      busy: section?.getAttribute('aria-busy') ?? null,
      count: count === null || count === undefined ? null : Number(count),
      exportPresent: !!button,
      exportDisabled: button?.disabled ?? null,
      copy: section?.textContent.replace(/\\s+/g, ' ').includes(${JSON.stringify(expectedCopy)}) ?? false,
      enabled: section?.querySelector('input[type=checkbox]')?.checked ?? null,
      hasError: !!section?.querySelector('[role=alert]'),
      sameDocument: window.__fixtureDocument === ${JSON.stringify(documentId)},
    };
  })()`)
  let actual
  const ready = await waitFor(async () => {
    try {
      actual = await observe()
    } catch {
      return false
    }
    return (
      actual.section &&
      actual.retention === retention &&
      actual.busy === 'false' &&
      (hasEvents ? actual.count > 0 : actual.count === 0) &&
      actual.exportPresent &&
      actual.exportDisabled === !hasEvents &&
      actual.copy &&
      actual.enabled &&
      !actual.hasError &&
      actual.sameDocument
    )
  })
  assert.notEqual(
    ready,
    null,
    `Expected browser-history retention/export state (${retention}, events=${hasEvents}); observed ${JSON.stringify(actual)}`,
  )
}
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
  chrome = await launchChrome()
  browser = await connectBrowser(chrome.port)
  page = await browser.newPage()
  await watchAuth()

  const existing = {
    uuid: existingId,
    type: 'clash',
    protocol: 'http',
    host: '127.0.0.1',
    port: String(mock.port),
    secondaryPath: '',
    password: '',
    label: 'Existing',
    operationHistoryBinding: existingBinding,
  }
  const seed = await page.call('Page.addScriptToEvaluateOnNewDocument', {
    source: `localStorage.setItem('setup/api-list', ${JSON.stringify(JSON.stringify([existing]))});
      localStorage.setItem('setup/active-uuid', ${JSON.stringify(existingId)});
      localStorage.setItem('config/language','en-US');`,
  })
  await page.goto(url)
  assert.equal((await expectEvent('bootstrap_ack')).profile, 'fixture')
  await routingReady('fixture')
  assert.equal(
    await page.evaluate('navigator.serviceWorker.getRegistration().then(r => !!r)'),
    false,
    'native bootstrap must not register a PWA worker',
  )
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
  // An unpaired native selection is available only for this page, never IDB.
  await selectNode(origin)
  await historyState(origin, true, true)
  assert.ok(!(await readOperationRows()).some((row) => row.backendId === initialGrant.bindingId))
  await issueRecorder(origin)
  const tokens = await page.evaluate('window.__fixtureRecorder')
  await assertRecorderSecretsAbsent(tokens)
  const dispatched = await selectNode(origin)
  assert.notEqual(
    await waitFor(
      async () => {
        try {
          const result = await recorder([
            'query',
            '--id',
            'fixture',
            '--kind',
            'operation',
            '--limit',
            '100',
          ])
          return JSON.parse(result.stdout).events?.some(
            (event) =>
              event.data?.group === selectionGroup &&
              event.data?.requested === dispatched &&
              event.data?.outcome === 'accepted',
          )
        } catch {
          return false
        }
      },
      { timeout: 15000, interval: 300 },
    ),
    null,
    'Paired native selection delivered to real Recorder',
  )
  await historyState(origin, true, true)
  assert.ok(
    !(await readOperationRows()).some((row) => row.backendId === initialGrant.bindingId),
    'Delivered native event was persisted in browser IDB',
  )
  await page.goto(origin + '/#/proxies')
  console.log(
    'PASS: native unpaired and delivered history stays in page memory; actual Recorder receipt verified',
  )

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
  await historyState(origin, true, false)
  assert.ok(
    !(await readOperationRows()).some((row) => row.backendId === initialGrant.bindingId),
    'Native operation history survived reload',
  )
  await page.goto(origin + '/#/proxies')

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
  await navigateHash(origin, '#/proxies')
  await routingReady('fixture')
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
  await watchAuth()
  await page.goto(new URL(url).origin + '/')
  await routingReady('Existing')
  const fresh = await readStored()
  assertNoStoredCredential(fresh)
  assert.equal(fresh.session, null)
  await selectNode(origin)
  await historyState(origin, false, true)
  const ordinaryRows = await readOperationRows()
  assert.ok(
    ordinaryRows.some((row) => row.backendId === existingId && row.bindingId === existingBinding),
    'Ordinary saved profile stopped persisting history',
  )
  assert.ok(!ordinaryRows.some((row) => row.backendId === initialGrant.bindingId))
  await navigateHash(origin, '#/proxies')
  await routingReady('Existing')
  await reloadAndWait('Existing')
  await historyState(origin, false, true)
  console.log('PASS: ordinary browser history persists while native page-only history does not')
  await page.close()
  page = originalPage
  await navigateHash(origin, '#/proxies')
  await routingReady('fixture')
  await stop()
  console.log(
    'PASS: authorized native runtime, same-tab reload, no bearer in storage, ordinary profile unchanged',
  )

  // Reuse the same port with a different CLI profile; the former tab's handle
  // is invalid on the new server. It must not receive the new profile.
  const blocked = await start('other')
  await reloadAndWait('Existing')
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
