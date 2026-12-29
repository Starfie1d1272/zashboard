import { saveNativeLaunchBackend } from '@/store/setup'
import type { Backend } from '@/types'

type BootstrapOutcome = 'complete' | 'import-failed' | 'ack-failed'

const fragmentPrefix = '#zashboard-bootstrap='

const decodeBackend = (input: unknown): Omit<Backend, 'uuid'> | null => {
  if (!input || typeof input !== 'object') return null
  const grant = input as Record<string, unknown>
  if (
    typeof grant.id !== 'string' ||
    !/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(grant.id) ||
    typeof grant.url !== 'string' ||
    grant.url.length > 2048 ||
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
    type: 'clash',
    protocol: raw[1]!,
    host: url.hostname,
    port: url.port || (url.protocol === 'https:' ? '443' : '80'),
    secondaryPath: url.pathname.replace(/\/+$/, ''),
    password: grant.secret,
    label: grant.id,
  }
}

const post = async (route: string, nonce: string) => {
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
      body: JSON.stringify({ nonce }),
      signal: controller.signal,
    })
    if (route.endsWith('/ack')) return response.status === 204
    if (!response.ok || !response.headers.get('Content-Type')?.includes('application/json')) {
      throw new Error('Native launch unavailable')
    }
    return (await response.json()) as unknown
  } finally {
    window.clearTimeout(timer)
  }
}

const importProfile = async (nonce: string): Promise<BootstrapOutcome> => {
  try {
    const backend = decodeBackend(await post('/.zashboard/bootstrap', nonce))
    if (!backend) return 'import-failed'
    saveNativeLaunchBackend(backend)
  } catch {
    // Never log the response, credential, nonce or exception.
    return 'import-failed'
  }
  try {
    return (await post('/.zashboard/bootstrap/ack', nonce)) === true ? 'complete' : 'ack-failed'
  } catch {
    return 'ack-failed'
  }
}

const beginBootstrap = (): Promise<BootstrapOutcome> | null => {
  if (!location.hash.startsWith(fragmentPrefix)) return null
  const nonce = location.hash.slice(fragmentPrefix.length)
  try {
    history.replaceState(history.state, '', location.pathname + location.search)
  } catch {
    return Promise.resolve('import-failed')
  }
  // Standalone Lite and arbitrary web origins never request the native grant.
  if (
    location.hash ||
    location.protocol !== 'http:' ||
    location.hostname !== '127.0.0.1' ||
    !location.port ||
    location.pathname !== '/' ||
    location.search ||
    !/^[a-f0-9]{64}$/.test(nonce)
  ) {
    return Promise.resolve('import-failed')
  }
  return importProfile(nonce)
}

// Imported before the hash router and the Controller session starts.
export const cliBootstrap = beginBootstrap()
