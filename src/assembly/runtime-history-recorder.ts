import { useStorage } from '@/composables/use-storage'
import { getUrlFromBackend } from '@/helper/utils'
import { activeBackend, activeBackendHistoryBinding } from '@/store/setup'
import { v4 as uuid } from 'uuid'
import { computed, ref, shallowRef } from 'vue'

export const runtimeHistoryOpen = ref(false)
export const runtimeHistoryInstallUrl =
  'https://github.com/Starfie1d1272/zashboard/blob/recorder-v1.0.0/recorder/README.md'

const EVENT_KINDS = [
  'operation',
  'group',
  'health',
  'connection',
  'provider',
  'controller',
  'coverage',
  'summary',
] as const
export type RecorderEventKind = (typeof EVENT_KINDS)[number]
export const recorderEventKinds = EVENT_KINDS
const SOURCES = ['dashboard-receipt', 'controller-sample', 'recorder'] as const
export type RecorderSource = (typeof SOURCES)[number]
export const recorderSources = SOURCES

export type RecorderEvent = {
  id: string
  backendId: string
  kind: RecorderEventKind
  at: string
  observedAt: string
  source: RecorderSource
  data: Record<string, unknown>
}

export type RecorderHistoryPage = {
  events: RecorderEvent[]
  nextCursor?: string
  coverage: {
    intervalSeconds: number
    lastPollAt?: string
    streams: Record<
      string,
      { state: 'ok' | 'error' | 'disabled' | 'unknown'; at?: string; reason?: string }
    >
  }
}

type RecorderBinding = {
  version: 1
  baseUrl: string
  backendId: string
  controllerUrl: string
  controllerAliases?: string[]
  readToken: string
  receiptToken: string
}
type SavedRecorder = RecorderBinding & { authority: string }
type PairGrant = { v: 1; baseUrl: string; backendId: string; code: string }

// Authorization stays on this browser and never enters settings sync/export.
const savedRecorders = useStorage<Record<string, SavedRecorder>>(
  'cache/runtime-history-recorders',
  {},
)
export const pendingRecorderGrant = shallowRef<PairGrant>()

export type RecorderErrorKind =
  'receipt-rejected' | 'invalid' | 'backend-mismatch' | 'unauthorized' | 'unreachable'
export class RecorderError extends Error {
  constructor(readonly kind: RecorderErrorKind) {
    super(kind)
  }
}

const record = (value: unknown): Record<string, unknown> | undefined =>
  value !== null && typeof value === 'object' && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined

const canonicalUrl = (value: unknown, recorder = false) => {
  if (typeof value !== 'string' || value.length > 4096) return
  try {
    const url = new URL(value)
    if (
      !['http:', 'https:'].includes(url.protocol) ||
      url.username ||
      url.password ||
      url.search ||
      url.hash
    )
      return
    if (
      recorder &&
      url.protocol !== 'https:' &&
      !['127.0.0.1', '[::1]', 'localhost'].includes(url.hostname) &&
      url.origin !== location.origin
    )
      return
    return url.href.replace(/\/+$/, '')
  } catch {
    return undefined
  }
}

const safeId = (value: unknown): value is string =>
  typeof value === 'string' && /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/.test(value)
const validToken = (value: unknown): value is string =>
  typeof value === 'string' && /^[!-~]{12,512}$/.test(value) && !value.includes(',')
const activeControllerUrl = computed(() => {
  const backend = activeBackend.value
  return backend ? canonicalUrl(getUrlFromBackend(backend)) : undefined
})

const decodeBinding = (value: unknown): RecorderBinding => {
  const candidate = record(value)
  const baseUrl = canonicalUrl(candidate?.baseUrl, true)
  const controllerUrl = canonicalUrl(candidate?.controllerUrl)
  if (
    candidate?.version !== 1 ||
    !baseUrl ||
    !controllerUrl ||
    !safeId(candidate.backendId) ||
    !validToken(candidate.readToken) ||
    !validToken(candidate.receiptToken)
  )
    throw new RecorderError('invalid')
  return {
    version: 1,
    baseUrl,
    backendId: candidate.backendId,
    controllerUrl,
    controllerAliases: Array.isArray(candidate.controllerAliases)
      ? candidate.controllerAliases
          .map((alias) => canonicalUrl(alias))
          .filter((alias): alias is string => Boolean(alias))
      : [],
    readToken: candidate.readToken,
    receiptToken: candidate.receiptToken,
  }
}

const bindingKey = () => {
  const id = activeBackendHistoryBinding.value
  return /^(?:[a-f\d]{8}(?:-[a-f\d]{4}){3}-[a-f\d]{12}|ohos-local)$/i.test(id) ? id : ''
}
export const activeRecorder = computed(() => savedRecorders.value[bindingKey()])
export const forgetActiveRecorder = () => {
  const current = bindingKey()
  if (current) delete savedRecorders.value[current]
}

const request = async (
  baseUrl: string,
  id: string,
  path: string,
  token?: string,
  body?: object,
) => {
  try {
    const response = await fetch(baseUrl + '/v1/backends/' + encodeURIComponent(id) + path, {
      method: body ? 'POST' : 'GET',
      headers: {
        ...(token ? { Authorization: 'Bearer ' + token } : {}),
        ...(body ? { 'Content-Type': 'application/json' } : {}),
      },
      body: body ? JSON.stringify(body) : undefined,
      signal: AbortSignal.timeout(8000),
      credentials: 'omit',
      redirect: 'error',
      cache: 'no-store',
      referrerPolicy: 'no-referrer',
    })
    if ([401, 403, 410].includes(response.status)) throw new RecorderError('unauthorized')
    if (path === '/operations' && [400, 409, 413].includes(response.status))
      throw new RecorderError('receipt-rejected')
    if (!response.ok) throw new RecorderError('unreachable')
    return response
  } catch (error) {
    if (error instanceof RecorderError) throw error
    throw new RecorderError('unreachable')
  }
}

const ensureMatchingController = (binding: RecorderBinding, controller: string | undefined) => {
  if (
    !controller ||
    ![binding.controllerUrl, ...(binding.controllerAliases ?? [])].includes(controller)
  ) {
    throw new RecorderError('backend-mismatch')
  }
}

export const readRecorderCapabilities = async (binding: RecorderBinding) => {
  const response = await request(
    binding.baseUrl,
    binding.backendId,
    '/capabilities',
    binding.readToken,
  )
  const value = record(await response.json())
  if (
    value?.version !== 1 ||
    value.backendId !== binding.backendId ||
    value.receipt !== true ||
    canonicalUrl(value.controllerUrl) !== binding.controllerUrl
  )
    throw new RecorderError('invalid')
  // The Recorder owner declares aliases; the browser must not invent or trust
  // endpoints added only to the imported binding document.
  const aliases = Array.isArray(value.controllerAliases)
    ? value.controllerAliases
        .map((alias) => canonicalUrl(alias))
        .filter((alias): alias is string => Boolean(alias))
    : []
  return { aliases, collector: typeof value.collector === 'string' ? value.collector : '' }
}

export const verifyActiveRecorder = async (binding: RecorderBinding) => {
  const capability = await readRecorderCapabilities(binding)
  ensureMatchingController(
    { ...binding, controllerAliases: capability.aliases },
    activeControllerUrl.value,
  )
  return capability
}

export const connectRecorder = async (input: string | PairGrant) => {
  const key = bindingKey()
  const controller = activeControllerUrl.value
  if (!key || !controller) throw new RecorderError('backend-mismatch')

  let binding: RecorderBinding
  if (typeof input === 'string') {
    try {
      binding = decodeBinding(JSON.parse(input))
    } catch {
      throw new RecorderError('invalid')
    }
  } else {
    const response = await request(input.baseUrl, input.backendId, '/pair', undefined, {
      code: input.code,
    })
    binding = decodeBinding(await response.json())
    if (binding.baseUrl !== input.baseUrl || binding.backendId !== input.backendId)
      throw new RecorderError('invalid')
  }
  const capabilities = await readRecorderCapabilities(binding)
  ensureMatchingController({ ...binding, controllerAliases: capabilities.aliases }, controller)
  if (key !== bindingKey() || controller !== activeControllerUrl.value) {
    throw new RecorderError('backend-mismatch')
  }
  const old = savedRecorders.value[key]
  const authority =
    old?.baseUrl === binding.baseUrl && old.backendId === binding.backendId ? old.authority : uuid()
  savedRecorders.value[key] = { ...binding, authority, controllerAliases: capabilities.aliases }
  if (typeof input !== 'string') pendingRecorderGrant.value = undefined
  return capabilities
}

export const takeRecorderPairLink = () => {
  if (!location.hash.startsWith('#recorderPair=')) return
  const payload = location.hash.slice('#recorderPair='.length)
  history.replaceState(history.state, '', location.pathname + location.search)
  if (payload.length > 12_000 || !/^[A-Za-z0-9_-]+$/.test(payload)) return
  try {
    const decoded = atob(payload.replace(/-/g, '+').replace(/_/g, '/'))
    const value = record(
      JSON.parse(new TextDecoder().decode(Uint8Array.from(decoded, (byte) => byte.charCodeAt(0)))),
    )
    const baseUrl = canonicalUrl(value?.baseUrl, true)
    if (value?.v === 1 && baseUrl && safeId(value.backendId) && validToken(value.code)) {
      pendingRecorderGrant.value = { v: 1, baseUrl, backendId: value.backendId, code: value.code }
      runtimeHistoryOpen.value = true
    }
  } catch {
    // An expired or invalid URL does not configure a recorder or retain its grant.
  }
}

export const readRecorderHistory = async (
  binding: SavedRecorder,
  options: {
    from?: string
    to?: string
    kind?: RecorderEventKind
    source?: RecorderSource
    group?: string
    cursor?: string
  },
) => {
  ensureMatchingController(binding, activeControllerUrl.value)
  const query = new URLSearchParams({ limit: '100' })
  for (const [key, value] of Object.entries(options)) if (value) query.set(key, value)
  const response = await request(
    binding.baseUrl,
    binding.backendId,
    '/history?' + query,
    binding.readToken,
  )
  const result = record(await response.json())
  const coverage = record(result?.coverage)
  if (
    result?.version !== 1 ||
    !Array.isArray(result.events) ||
    result.events.some((value: unknown) => {
      const event = record(value)
      return (
        !event ||
        event.backendId !== binding.backendId ||
        typeof event.id !== 'string' ||
        !EVENT_KINDS.includes(event.kind as RecorderEventKind) ||
        !SOURCES.includes(event.source as RecorderSource) ||
        typeof event.at !== 'string' ||
        typeof event.observedAt !== 'string' ||
        !record(event.data)
      )
    }) ||
    !coverage ||
    !record(coverage.streams) ||
    typeof coverage.intervalSeconds !== 'number'
  )
    throw new RecorderError('invalid')
  return {
    events: result.events as RecorderEvent[],
    nextCursor: typeof result.nextCursor === 'string' ? result.nextCursor : undefined,
    coverage: coverage as RecorderHistoryPage['coverage'],
  }
}

export type BrowserOperationReceipt = {
  id: string
  at: string
  action: 'select' | 'unpin'
  group: string
  requested: string
  outcome: 'accepted' | 'rejected' | 'unknown'
  before: { now: string | null; fixed: string | null }
  observed?: { now: string | null; fixed: string | null }
  observedAt?: string
}

export const sendRecorderReceipt = async (
  binding: SavedRecorder,
  receipt: BrowserOperationReceipt,
) => {
  ensureMatchingController(binding, activeControllerUrl.value)
  const response = await request(
    binding.baseUrl,
    binding.backendId,
    '/operations',
    binding.receiptToken,
    receipt,
  )
  const ack = record(await response.json().catch(() => undefined))
  if (ack?.id !== receipt.id || ack.stored !== true) throw new RecorderError('unreachable')
}
