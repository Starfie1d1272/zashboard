// The default VitePWA registration only runs on page load. An installed hash-router
// PWA can stay open for days, so check explicitly on returning to it and while visible.
const CHECK_INTERVAL = 5 * 60 * 1000
const IDLE_BEFORE_UPDATE = 5000

let registration: ServiceWorkerRegistration | undefined
let observedController: ServiceWorker | null = null
let requestedWorker: ServiceWorker | undefined
let checking = false
let reloadPending = false
let timer: number | undefined
let lastInteraction = Date.now()

const safeToRefresh = () =>
  document.visibilityState === 'visible' &&
  Date.now() - lastInteraction >= IDLE_BEFORE_UPDATE &&
  !/^#\/(settings|setup)(?:[/?]|$)/.test(location.hash) &&
  !document.activeElement?.matches(
    'input, textarea, select, [contenteditable="true"], [role="textbox"]',
  ) &&
  !document.querySelector('.modal-open, dialog[open]')

const reconsider = () => {
  if (timer !== undefined) {
    window.clearTimeout(timer)
    timer = undefined
  }
  const waiting = registration?.waiting
  if (!reloadPending && (!waiting || waiting === requestedWorker)) return
  if (!safeToRefresh()) {
    // Do not run a wake-up loop in a hidden PWA. Visibility/focus resumes it.
    if (document.visibilityState === 'visible') timer = window.setTimeout(reconsider, 1000)
    return
  }
  if (reloadPending) {
    reloadPending = false
    location.reload()
    return
  }
  if (waiting && waiting !== requestedWorker) {
    requestedWorker = waiting
    waiting.postMessage({ type: 'SKIP_WAITING' })
  }
}

const check = async () => {
  reconsider()
  if (!registration || checking || !navigator.onLine || document.visibilityState !== 'visible') {
    return
  }
  checking = true
  try {
    await registration.update()
  } catch {
    // Normal offline use keeps the current precache and all saved settings.
  } finally {
    checking = false
    reconsider()
  }
}

// Called only for ordinary dashboard pages, after mounting. Native one-time
// bootstrap/resume pages have ephemeral credentials and never auto-refresh.
export const startPwaUpdates = async () => {
  if (!('serviceWorker' in navigator) || !window.isSecureContext) return
  const workers = navigator.serviceWorker
  observedController = workers.controller
  workers.addEventListener('controllerchange', () => {
    const current = workers.controller
    if (observedController && current && current !== observedController) reloadPending = true
    observedController = current
    reconsider()
  })
  try {
    registration = await workers.register(new URL('./sw.js', document.baseURI), {
      scope: './',
      updateViaCache: 'none',
    })
  } catch {
    return
  }
  const watchInstalling = () =>
    registration?.installing?.addEventListener('statechange', reconsider)
  registration.addEventListener('updatefound', watchInstalling)
  watchInstalling()
  for (const event of ['keydown', 'pointerdown', 'input']) {
    document.addEventListener(event, () => (lastInteraction = Date.now()), { capture: true })
  }
  document.addEventListener('visibilitychange', () => void check())
  window.addEventListener('focus', () => void check())
  window.addEventListener('online', () => void check())
  window.addEventListener('hashchange', reconsider)
  window.setInterval(() => void check(), CHECK_INTERVAL)
  void check()
}

// Explicit refresh no longer unregisters unrelated same-origin service workers.
export const refreshDashboard = async () => {
  if (registration) {
    try {
      await registration.update()
      if (registration.waiting) {
        registration.waiting.postMessage({ type: 'SKIP_WAITING' })
        // The current document is explicitly being refreshed, not auto-reloaded.
        await new Promise<void>((resolve) => {
          const done = () => {
            window.clearTimeout(timeout)
            navigator.serviceWorker.removeEventListener('controllerchange', done)
            resolve()
          }
          const timeout = window.setTimeout(done, 3000)
          navigator.serviceWorker.addEventListener('controllerchange', done)
        })
      }
    } catch {
      // A regular reload is still useful when the update check is offline.
    }
  }
  location.reload()
}
