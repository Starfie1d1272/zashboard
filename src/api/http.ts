// Native host build: credentials exist only in this module's closure.
import type { Backend } from '@/types'
import axios from 'axios'

const bootstrap = (
  window as Window & { __OHOS_PANEL_BOOTSTRAP__?: { secret: string; version: string } }
).__OHOS_PANEL_BOOTSTRAP__
delete (window as Window & { __OHOS_PANEL_BOOTSTRAP__?: unknown }).__OHOS_PANEL_BOOTSTRAP__
const origin = 'http://127.0.0.1:9090'
const trusted =
  window.top === window &&
  location.origin === origin &&
  /^[a-f0-9]{64}$/.test(bootstrap?.version || '') &&
  location.pathname === `/ui/versions/${bootstrap?.version}/` &&
  !location.search
let secret = trusted && /^[a-f0-9]{64}$/.test(bootstrap?.secret || '') ? bootstrap!.secret : ''
if (bootstrap) bootstrap.secret = ''
const sockets = new Set<{ close: () => void }>()
const requests = new AbortController()

export const hostBackend: Backend | undefined = secret
  ? Object.freeze({
      type: 'clash',
      protocol: 'http',
      host: '127.0.0.1',
      port: '9090',
      secondaryPath: '',
      password: '',
      uuid: 'ohos-local',
      label: '本机内核',
    })
  : undefined

const requireSession = () => {
  if (!secret) throw new Error('Panel session unavailable; reopen from native host')
}

export const hostAuthorization = () => {
  requireSession()
  return `Bearer ${secret}`
}

const safePath = (path: string) => {
  if (!path.startsWith('/') || path.startsWith('//') || /[\\#]/.test(path)) return false
  try {
    const decoded = decodeURIComponent(path.split('?')[0])
    return (
      !decoded.split('/').some((part) => part === '.' || part === '..') &&
      !/^\/(restart|upgrade|debug)(\/|$)/.test(decoded) &&
      !/(?:^|[?&])(token|secret|password)=/i.test(path)
    )
  } catch {
    return false
  }
}

export const hostSocketUrl = (path: string, params?: Record<string, string>) => {
  requireSession()
  if (!['traffic', 'memory', 'connections', 'logs'].includes(path)) {
    throw new Error('Blocked stream')
  }
  const url = new URL(`ws://127.0.0.1:9090/${path}`)
  if (params) {
    Object.entries(params).forEach(([key, value]) => {
      if (key !== 'token' && key !== 'secret' && key !== 'password') {
        url.searchParams.set(key, value)
      }
    })
  }
  url.searchParams.set('token', secret)
  return url.toString()
}

export const createHostSocket = (
  path: string,
  params: Record<string, string> | undefined,
  message: (data: string) => void,
) => {
  requireSession()
  let stopped = false
  let current: WebSocket | null = null
  let retryTimer: ReturnType<typeof setTimeout> | undefined
  const resource = {
    close: () => {
      stopped = true
      clearTimeout(retryTimer)
      if (current) {
        current.onclose = current.onerror = current.onmessage = null
        current.close()
        current = null
      }
      sockets.delete(resource)
    },
  }
  const connect = () => {
    if (stopped) return
    try {
      const socket = new WebSocket(hostSocketUrl(path, params))
      current = socket
      socket.onmessage = (event) => {
        if (!stopped && current === socket && typeof event.data === 'string') {
          message(event.data)
        }
      }
      const retry = () => {
        if (stopped || current !== socket) return
        socket.onclose = socket.onerror = socket.onmessage = null
        current = null
        socket.close()
        retryTimer = setTimeout(connect, 3000)
      }
      socket.onclose = socket.onerror = retry
    } catch {
      resource.close() // Revoked/invalid paths must never retry anonymously.
    }
  }
  sockets.add(resource)
  connect()
  return resource
}

const revoke = () => {
  secret = ''
  requests.abort()
  sockets.forEach((socket) => socket.close())
  sockets.clear()
}
Object.defineProperty(window, '__OHOS_PANEL_REVOKE__', { value: revoke, configurable: false })
window.addEventListener('pagehide', revoke, { once: true })

// No response/error objects with Authorization or WS URLs reach notifications/logs.
axios.interceptors.request.use((config) => {
  requireSession()
  if (!safePath(config.url || '')) throw new Error('Blocked request')
  config.baseURL = origin
  config.headers.Authorization = hostAuthorization()
  config.signal = requests.signal
  return config
})
export type ControllerFailure =
  | 'unauthorized'
  | 'timeout'
  | 'missing'
  | 'invalid'
  | 'network'
  | 'server'
  | 'node-unreachable'
  | 'node-timeout'
  | 'group-unreachable'

export class ControllerRequestError extends Error {
  constructor(readonly kind: ControllerFailure) {
    super(kind)
  }
}

axios.interceptors.response.use(undefined, (error: unknown) => {
  let kind: ControllerFailure = 'network'
  if (axios.isAxiosError(error)) {
    const status = error.response?.status
    // These errors are normal probe results from Mihomo, not a failed controller.
    // Keep only a closed category; never expose its URL, credentials or response text.
    const path = error.config?.url?.split('?')[0] ?? ''
    const nodeProbe =
      /^\/proxies\/[^/]+\/delay$/.test(path) ||
      /^\/providers\/proxies\/[^/]+\/[^/]+\/healthcheck$/.test(path)
    const groupProbe = /^\/group\/[^/]+\/delay$/.test(path)
    if (nodeProbe && status === 503) kind = 'node-unreachable'
    else if (nodeProbe && status === 504) kind = 'node-timeout'
    else if (
      groupProbe &&
      status === 504 &&
      error.response?.data?.message === 'get delay: all proxies timeout'
    )
      kind = 'group-unreachable'
    else if (status === 401 || status === 403) kind = 'unauthorized'
    else if (
      error.code === 'ECONNABORTED' ||
      error.code === 'ETIMEDOUT' ||
      status === 408 ||
      status === 504
    )
      kind = 'timeout'
    else if (status === 404) kind = 'missing'
    else if (status === 400 || status === 422) kind = 'invalid'
    else if (status !== undefined) kind = 'server'
  }
  return Promise.reject(new ControllerRequestError(kind))
})
