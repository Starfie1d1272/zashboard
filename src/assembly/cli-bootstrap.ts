import { activateNativeBackend, nativeSessionKey } from '@/store/setup'
import type { Backend } from '@/types'

type BootstrapOutcome = 'complete' | 'import-failed' | 'ack-failed'

const fragmentPrefix = '#zashboard-bootstrap='

type NativeGrant = { backend: Backend; session: string; recorder?: unknown }
const validHandle = (input: unknown): input is string =>
  typeof input === 'string' && input.length === 64 && !/[^a-f0-9]/.test(input)

const decodeGrant = (input: unknown): NativeGrant | null => {
  if (!input || typeof input !== 'object') return null
  const grant = input as Record<string, unknown>
  if (
    typeof grant.bindingId !== 'string' ||
    !/^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/.test(
      grant.bindingId,
    ) ||
    typeof grant.id !== 'string' ||
    !/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(grant.id) ||
    typeof grant.url !== 'string' ||
    grant.url.length > 2048 ||
    !validHandle(grant.session) ||
    typeof grant.secret !== 'string' ||
    grant.secret.length > 4096 ||
    /[^!-~]/.test(grant.secret)
  ) {
    return null
  }
  // Do not allow the browser's URL parser to silently normalize a different
  // path from the one selected in the native profile.
  const raw = /^(https?):\/\/([^/?#\\]+)(\/[^?#\\]*)?$/.exec(grant.url)
  if (!raw || /[@%]/.test(raw[2]!) || /[\u0000-\u0020\u007f]/.test(grant.url)) return null
  const url = new URL(grant.url)
  if (url.username || url.password || url.pathname !== (raw[3] || '/')) return null
  if (
    grant.secret &&
    url.protocol === 'http:' &&
    url.hostname !== '[::1]' &&
    !/^127\.\d+\.\d+\.\d+$/.test(url.hostname)
  ) {
    return null
  }
  return {
    session: grant.session,
    recorder: grant.recorder,
    backend: {
      uuid: grant.bindingId,
      type: 'clash',
      protocol: raw[1]!,
      host: url.hostname,
      port: url.port || (url.protocol === 'https:' ? '443' : '80'),
      secondaryPath: url.pathname.replace(/\/+$/, ''),
      password: grant.secret,
      label: grant.id,
    },
  }
}

export const postNative = async (
  route:
    | '/.zashboard/bootstrap'
    | '/.zashboard/bootstrap/ack'
    | '/.zashboard/bootstrap/resume'
    | '/.zashboard/bootstrap/recorder',
  body: { nonce: string } | { session: string; recorder?: object | null },
) => {
  const controller = new AbortController()
  const timer = window.setTimeout(() => controller.abort(), 5000)
  try {
    const response = await fetch(route, {
      method: 'POST',
      mode: 'same-origin',
      redirect: 'error',
      credentials: 'omit',
      cache: 'no-store',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
      signal: controller.signal,
    })
    if (route.endsWith('/ack') || route.endsWith('/recorder')) return response.status === 204
    if (!response.ok || !response.headers.get('Content-Type')?.includes('application/json')) {
      throw new Error('Native launch unavailable')
    }
    return (await response.json()) as unknown
  } finally {
    window.clearTimeout(timer)
  }
}

const forgetSession = () => {
  try {
    sessionStorage.removeItem(nativeSessionKey)
  } catch {
    // No controller credential was stored in the browser storage.
  }
}

const activateGrant = (grant: NativeGrant) => {
  // The only storage entry is an opaque handle scoped to the running server
  // and this tab. Never copy the Controller bearer into persistent storage.
  sessionStorage.setItem(nativeSessionKey, grant.session)
  if (sessionStorage.getItem(nativeSessionKey) !== grant.session) {
    throw new Error('Temporary native session was not saved')
  }
  activateNativeBackend(grant.backend, grant.session, grant.recorder)
}

const importProfile = async (nonce: string): Promise<BootstrapOutcome> => {
  try {
    sessionStorage.removeItem(nativeSessionKey)
    if (sessionStorage.getItem(nativeSessionKey) !== null) return 'import-failed'
    const grant = decodeGrant(await postNative('/.zashboard/bootstrap', { nonce }))
    if (!grant || grant.session === nonce) return 'import-failed'
    activateGrant(grant)
  } catch {
    forgetSession()
    // Never log the response, credential, nonce or exception.
    return 'import-failed'
  }
  try {
    return (await postNative('/.zashboard/bootstrap/ack', { nonce })) === true
      ? 'complete'
      : 'ack-failed'
  } catch {
    return 'ack-failed'
  }
}

const resumeProfile = async (session: string): Promise<BootstrapOutcome> => {
  try {
    const grant = decodeGrant(await postNative('/.zashboard/bootstrap/resume', { session }))
    if (grant && grant.session === session) {
      activateGrant(grant)
      return 'complete'
    }
  } catch {
    // Expired or unavailable server: use the existing ordinary browser setup.
  }
  forgetSession()
  return 'import-failed'
}

const isNativeOrigin = () =>
  location.protocol === 'http:' &&
  location.hostname === '127.0.0.1' &&
  !!location.port &&
  location.pathname === '/' &&
  !location.search

const beginBootstrap = (): Promise<BootstrapOutcome> | null => {
  if (location.hash.startsWith(fragmentPrefix)) {
    const nonce = location.hash.slice(fragmentPrefix.length)
    try {
      history.replaceState(history.state, '', location.pathname + location.search)
    } catch {
      return Promise.resolve('import-failed')
    }
    if (location.hash || !isNativeOrigin() || !validHandle(nonce)) {
      return Promise.resolve('import-failed')
    }
    return importProfile(nonce)
  }

  // No grant and no per-tab handle: ordinary Lite has no bootstrap/network traffic.
  if (!isNativeOrigin()) return null
  try {
    const session = sessionStorage.getItem(nativeSessionKey)
    if (session === null) return null
    if (validHandle(session)) return resumeProfile(session)
    forgetSession()
  } catch {
    // Ordinary Lite continues even if session storage is disabled.
    return null
  }
  return Promise.resolve('import-failed')
}

// Imported before the hash router and the Controller session starts.
export const cliBootstrap = beginBootstrap()
