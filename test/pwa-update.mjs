// A real controlled browser page must update between two distinct builds at the
// same origin without a hard reload or clearing its profile / IndexedDB.
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { join, resolve } from 'node:path'
import { connectBrowser, sleep, waitFor } from './lib/cdp.mjs'
import { launchChrome } from './lib/chrome.mjs'
import { serveDirectory } from './lib/static-server.mjs'
import { createMockServer } from './mock-server.mjs'

const first = resolve(process.argv[2] || 'dist')
const next = resolve(process.argv[3] || '')
assert.notEqual(first, next, 'Provide two distinct actual build directories')
assert.notEqual(
  await readFile(join(first, 'sw.js'), 'utf8'),
  await readFile(join(next, 'sw.js'), 'utf8'),
)

let current = first
const app = await serveDirectory(() => current)
const mock = await createMockServer({ groups: 4, nodes: 8, connections: 2 })
let chrome
let browser
let appClosed = false
const moduleAsset = 'document.querySelector("script[type=module][src]")?.src'
const ready = async (probe, message, timeout = 15000) => {
  const result = await waitFor(
    async () => {
      try {
        return await probe()
      } catch {
        // An actual navigation destroys the old CDP execution context.
        return false
      }
    },
    { timeout },
  )
  assert.notEqual(result, null, message)
}
try {
  chrome = await launchChrome()
  browser = await connectBrowser(chrome.port)
  const page = await browser.newPage({ bypassServiceWorker: false })
  const profile = [
    {
      uuid: 'pwa-fixture',
      label: 'pwa-fixture',
      type: 'clash',
      protocol: 'http',
      host: '127.0.0.1',
      port: String(mock.port),
      password: '',
      secondaryPath: '',
    },
  ]
  await page.call('Page.addScriptToEvaluateOnNewDocument', {
    source: `if (!localStorage.getItem('pwa-fixture-seeded')) {
      localStorage.setItem('setup/api-list', ${JSON.stringify(JSON.stringify(profile))});
      localStorage.setItem('setup/active-uuid', 'pwa-fixture');
      localStorage.setItem('pwa-fixture-seeded', 'yes');
    }`,
  })
  await page.goto(`${app.url}/#/proxies`)
  await ready(
    () =>
      page.evaluate(
        "Boolean(navigator.serviceWorker.controller && document.querySelector('#app-content')) && location.hash === '#/proxies'",
      ),
    'first build not controlled by service worker',
  )
  const firstAsset = await page.evaluate(moduleAsset)
  assert.ok(firstAsset)
  await page.evaluate(`new Promise((resolve, reject) => {
    const open = indexedDB.open('pwa-fixture', 1);
    open.onupgradeneeded = () => open.result.createObjectStore('markers');
    open.onerror = reject;
    open.onsuccess = () => {
      const db = open.result;
      const tx = db.transaction('markers', 'readwrite');
      tx.objectStore('markers').put('retained', 'value');
      tx.oncomplete = () => { db.close(); resolve(true); };
      tx.onerror = reject;
    };
  })`)
  await page.evaluate(`(() => {
    sessionStorage.setItem('pwa-fixture-session', 'retained');
    const edit = document.createElement('input');
    edit.id = 'pwa-fixture-edit';
    edit.value = 'unsaved text';
    document.body.append(edit);
    edit.focus();
    edit.dispatchEvent(new Event('input', { bubbles: true }));
    return document.activeElement === edit;
  })()`)
  assert.equal(await page.evaluate('document.activeElement.id'), 'pwa-fixture-edit')

  current = next
  // Simulate the PWA returning to the foreground. Don't call registration.update
  // from the fixture; production code must observe focus by itself.
  await page.evaluate("window.dispatchEvent(new Event('focus'))")
  await ready(
    () => page.evaluate('navigator.serviceWorker.getRegistration().then(r => !!r?.waiting)'),
    'new build not discovered automatically',
  )
  await sleep(5500)
  assert.equal(
    await page.evaluate(moduleAsset),
    firstAsset,
    'reloaded while a field was being edited',
  )
  assert.equal(
    await page.evaluate("document.querySelector('#pwa-fixture-edit').value"),
    'unsaved text',
  )
  await page.evaluate(
    "document.querySelector('#pwa-fixture-edit').blur(); document.querySelector('#pwa-fixture-edit').remove()",
  )
  await ready(
    async () =>
      (await page.evaluate(moduleAsset)) !== firstAsset &&
      (await page.evaluate(
        "Boolean(navigator.serviceWorker.controller && document.querySelector('#app-content')) && location.hash === '#/proxies'",
      )),
    'new build did not activate and reload automatically',
  )
  const nextAsset = await page.evaluate(moduleAsset)
  assert.ok(nextAsset && nextAsset !== firstAsset)
  assert.equal(await page.evaluate("localStorage.getItem('setup/active-uuid')"), 'pwa-fixture')
  assert.deepEqual(
    await page.evaluate("JSON.parse(localStorage.getItem('setup/api-list'))"),
    profile,
  )
  assert.equal(await page.evaluate("sessionStorage.getItem('pwa-fixture-session')"), 'retained')
  const readMarker = () =>
    page.evaluate(`new Promise((resolve, reject) => {
    const open = indexedDB.open('pwa-fixture', 1);
    open.onerror = reject;
    open.onsuccess = () => {
      const db = open.result;
      const req = db.transaction('markers').objectStore('markers').get('value');
      req.onsuccess = () => { db.close(); resolve(req.result); };
      req.onerror = reject;
    };
  })`)
  assert.equal(await readMarker(), 'retained')
  // Stop only synthetic static server. A regular navigation still works offline.
  await app.close()
  appClosed = true
  await page.reload()
  await ready(
    () =>
      page.evaluate(
        "Boolean(navigator.serviceWorker.controller && document.querySelector('#app-content')) && location.hash === '#/proxies'",
      ),
    'new build lost offline cache',
  )
  assert.equal(await page.evaluate(moduleAsset), nextAsset)
  assert.equal(await readMarker(), 'retained')
  console.log(
    'PWA: foreground update, editing protected, automatic activation, profile/IDB preserved, offline reload passed',
  )
} finally {
  browser?.close()
  await chrome?.close()
  if (!appClosed) await app.close()
  await mock.close()
}
