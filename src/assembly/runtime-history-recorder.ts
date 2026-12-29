import { showNotification } from '@/helper/notification'
import { getUrlFromBackend } from '@/helper/utils'
import {
  activeBackend,
  activeBackendHistoryBinding,
  isNativeBackend,
  nativeUiSession,
  setNativeRecorder,
} from '@/store/setup'
import { v4 as uuid } from 'uuid'
import { computed, ref, shallowRef, watch } from 'vue'
import { cliBootstrap, postNative } from './cli-bootstrap'

export const runtimeHistoryOpen = ref(false)
export const runtimeHistoryInstallUrl =
  'https://github.com/Starfie1d1272/zashboard/blob/main/recorder/README.md'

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
const SOURCES = ['dashboard-receipt', 'cli-receipt', 'controller-sample', 'recorder'] as const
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
type PairGrant = {
  v: 1
  baseUrl: string
  backendId: string
  code: string
  managedController?: string
  requestId?: string
}

// Authorization stays on this origin, separate from settings sync/export.
const savedRecorders = shallowRef<Record<string, SavedRecorder>>({})
const savedBindingsLoading = ref(true)
const savedBindingsError = ref(false)
const nativeActive = computed(() => isNativeBackend(activeBackendHistoryBinding.value))
export const recorderBindingsLoading = computed(
  () => !nativeActive.value && savedBindingsLoading.value,
)
export const recorderBindingsError = computed(() => !nativeActive.value && savedBindingsError.value)
export const pendingRecorderGrant = shallowRef<PairGrant>()

export type RecorderErrorKind =
  'receipt-rejected' | 'invalid' | 'backend-mismatch' | 'unauthorized' | 'unreachable' | 'storage'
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

const isLoopback = (url: string) => {
  try {
    return ['127.0.0.1', '[::1]', 'localhost'].includes(new URL(url).hostname)
  } catch {
    return false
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

const validBindingKey = (id: string) =>
  /^(?:[a-f\d]{8}(?:-[a-f\d]{4}){3}-[a-f\d]{12}|ohos-local)$/i.test(id)
const bindingKey = () => {
  const id = activeBackendHistoryBinding.value
  return validBindingKey(id) ? id : ''
}
export const activeRecorder = computed(() => {
  const key = bindingKey()
  if (!nativeActive.value) return savedRecorders.value[key]
  const session = nativeUiSession.value
  if (!session || session.id !== key || !session.recorder) return undefined
  try {
    const authority = record(session.recorder)?.authority
    if (!safeId(authority)) throw new RecorderError('invalid')
    const binding = decodeBinding(session.recorder)
    ensureMatchingController(binding, activeControllerUrl.value)
    return { ...binding, authority }
  } catch {
    return undefined
  }
})

// Store one authoritative map in IndexedDB. An empty map is still a committed
// state, so disconnecting the last binding cannot resurrect a migrated entry.
const DB_NAME = 'runtime-history-recorder'
const STORE = 'bindings'
const STATE = 'state'
const LEGACY = 'cache/runtime-history-recorders'
type BindingState = { bindings: Record<string, SavedRecorder>; legacyDigest?: string }
let database: Promise<IDBDatabase> | undefined
const openBindings = () => {
  database ??= new Promise<IDBDatabase>((resolve, reject) => {
    const request = indexedDB.open(DB_NAME, 1)
    let blocked = false
    request.onupgradeneeded = () => request.result.createObjectStore(STORE)
    request.onsuccess = () => {
      const db = request.result
      if (blocked) return db.close()
      db.onversionchange = () => {
        db.close()
        database = undefined
      }
      resolve(db)
    }
    request.onerror = () => reject(request.error)
    request.onblocked = () => {
      blocked = true
      reject(new RecorderError('storage'))
    }
  })
  return database
}
const legacySnapshot = async () => {
  const bindings: Record<string, SavedRecorder> = {}
  let raw: string | null = null
  try {
    raw = localStorage.getItem(LEGACY)
  } catch {
    return { bindings, raw, unavailable: true }
  }
  try {
    if (raw === null) return { bindings, raw }
    const entries = record(JSON.parse(raw))
    if (!entries) return { bindings, raw }
    let allValid = true
    for (const [key, item] of Object.entries(entries)) {
      try {
        const authority = record(item)?.authority
        if (!validBindingKey(key) || !safeId(authority)) throw new RecorderError('invalid')
        bindings[key] = { ...decodeBinding(item), authority }
      } catch {
        allValid = false
      }
    }
    // Remember only a digest, not a redundant copy of credentials. If removal
    // was interrupted, a later load can remove the same migrated snapshot.
    const digest =
      allValid && crypto.subtle
        ? Array.from(
            new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(raw))),
          )
            .map((byte) => byte.toString(16).padStart(2, '0'))
            .join('')
        : undefined
    return { bindings, raw, digest }
  } catch {
    // Do not erase malformed or inaccessible legacy data. Valid authoritative
    // IndexedDB state still works even if localStorage is unavailable.
    return { bindings, raw }
  }
}

const persistBindings = async (
  modify?: (bindings: Record<string, SavedRecorder>) => Record<string, SavedRecorder>,
) => {
  const legacy = await legacySnapshot()
  const db = await openBindings()
  const state = await new Promise<BindingState>((resolve, reject) => {
    const tx = db.transaction(STORE, 'readwrite')
    const store = tx.objectStore(STORE)
    let next: BindingState
    // A request's success is not durable until the transaction completes.
    tx.oncomplete = () => resolve(next)
    tx.onabort = tx.onerror = () => reject(new RecorderError('storage'))
    const get = store.get(STATE)
    get.onsuccess = () => {
      try {
        const previous: BindingState | undefined = get.result
        if (!previous && legacy.unavailable) throw new RecorderError('storage')
        next = previous ?? { bindings: legacy.bindings, legacyDigest: legacy.digest }
        if (modify) next = { ...next, bindings: modify(next.bindings) }
        if (!previous || modify) store.put(next, STATE)
      } catch {
        tx.abort()
      }
    }
  })
  if (legacy.digest && state.legacyDigest === legacy.digest) {
    try {
      if (localStorage.getItem(LEGACY) === legacy.raw) localStorage.removeItem(LEGACY)
    } catch {
      // The committed state is authoritative even if this cleanup is blocked.
    }
  }
  return state.bindings
}

const bindingUpdates = (() => {
  try {
    return typeof BroadcastChannel !== 'undefined' ? new BroadcastChannel(DB_NAME) : undefined
  } catch {
    return undefined
  }
})()
let bindingOperation = Promise.resolve()
const serialize = <T>(operation: () => Promise<T>) => {
  const result = bindingOperation.then(operation)
  bindingOperation = result.then(
    () => {},
    () => {},
  )
  return result
}
const restoreBindings = () =>
  serialize(async () => {
    try {
      savedRecorders.value = await persistBindings()
      savedBindingsError.value = false
    } catch {
      database = undefined
      savedBindingsError.value = true
    } finally {
      savedBindingsLoading.value = false
    }
  })
const restoringBindings = cliBootstrap
  ? cliBootstrap.then(() => {
      if (!nativeActive.value) return restoreBindings()
    })
  : restoreBindings()
watch(nativeActive, (active, previous) => {
  if (!active && previous) {
    savedBindingsLoading.value = true
    void restoreBindings()
  }
})
bindingUpdates?.addEventListener('message', () => {
  if (!nativeActive.value) void restoreBindings()
})
const updateBindings = async (
  modify: (bindings: Record<string, SavedRecorder>) => Record<string, SavedRecorder>,
  onCommit?: () => void,
) =>
  serialize(async () => {
    try {
      const committed = await persistBindings(modify)
      onCommit?.()
      savedRecorders.value = committed
      savedBindingsError.value = false
      try {
        bindingUpdates?.postMessage(true)
      } catch {
        // Cross-tab notification is optional; the authorization already committed.
      }
    } catch {
      database = undefined
      savedBindingsError.value = true
      throw new RecorderError('storage')
    }
  })
// Native authorization lives only in the still-running Full server and this page.
// Never pass it to the ordinary browser storage transaction.
const updateNativeBinding = (key: string, binding: SavedRecorder | null) =>
  serialize(async () => {
    const session = nativeUiSession.value
    if (!session || session.id !== key || !nativeActive.value)
      throw new RecorderError('backend-mismatch')
    try {
      if (
        (await postNative('/.zashboard/bootstrap/recorder', {
          session: session.handle,
          recorder: binding,
        })) !== true
      )
        throw new RecorderError('storage')
    } catch {
      throw new RecorderError('storage')
    }
    if (!setNativeRecorder(key, session.handle, binding))
      throw new RecorderError('backend-mismatch')
  })

export const forgetActiveRecorder = async () => {
  const current = bindingKey()
  if (!current) return
  if (nativeActive.value) return updateNativeBinding(current, null)
  await updateBindings((bindings) => {
    const next = { ...bindings }
    delete next[current]
    return next
  })
}

const request = async (
  baseUrl: string,
  id: string,
  path: string,
  token?: string,
  body?: object,
  signal?: AbortSignal,
) => {
  try {
    const response = await fetch(baseUrl + '/v1/backends/' + encodeURIComponent(id) + path, {
      method: body ? 'POST' : 'GET',
      headers: {
        ...(token ? { Authorization: 'Bearer ' + token } : {}),
        ...(body ? { 'Content-Type': 'application/json' } : {}),
      },
      body: body ? JSON.stringify(body) : undefined,
      signal: signal
        ? AbortSignal.any([signal, AbortSignal.timeout(8000)])
        : AbortSignal.timeout(8000),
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
  return {
    aliases,
    collector: typeof value.collector === 'string' ? value.collector : '',
    overview: value.overview === true,
  }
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
  const managed = typeof input !== 'string' && input.managedController
  if (
    typeof input !== 'string' &&
    managed &&
    (managed !== controller ||
      !isLoopback(location.origin) ||
      !isLoopback(managed) ||
      !isLoopback(input.baseUrl))
  )
    throw new RecorderError('backend-mismatch')

  const native = isNativeBackend(key)
  if (!native) {
    await restoringBindings
    if (recorderBindingsError.value) await restoreBindings()
    // Ordinary browser authorization remains a durable IndexedDB transaction.
    try {
      await serialize(() => persistBindings((bindings) => bindings))
    } catch {
      savedBindingsError.value = true
      throw new RecorderError('storage')
    }
  }
  if (key !== bindingKey() || controller !== activeControllerUrl.value)
    throw new RecorderError('backend-mismatch')

  let binding: RecorderBinding
  let managedAck: string | undefined
  if (typeof input === 'string') {
    try {
      binding = decodeBinding(JSON.parse(input))
    } catch {
      throw new RecorderError('invalid')
    }
  } else {
    const response = await request(input.baseUrl, input.backendId, '/pair', undefined, {
      code: input.code,
      ...(input.managedController
        ? { managedController: input.managedController, requestId: input.requestId }
        : {}),
    })
    const result = record(await response.json())
    binding = decodeBinding(result)
    if (managed) {
      if (!validToken(result?.managedAck) || result.managedAck.length !== 43)
        throw new RecorderError('invalid')
      managedAck = result.managedAck
    }
    if (binding.baseUrl !== input.baseUrl || binding.backendId !== input.backendId)
      throw new RecorderError('invalid')
  }
  const capabilities = await readRecorderCapabilities(binding)
  ensureMatchingController({ ...binding, controllerAliases: capabilities.aliases }, controller)
  if (key !== bindingKey() || controller !== activeControllerUrl.value) {
    throw new RecorderError('backend-mismatch')
  }
  const nextBinding = (old?: SavedRecorder): SavedRecorder => {
    if (managed && old && (old.baseUrl !== binding.baseUrl || old.backendId !== binding.backendId))
      throw new RecorderError('backend-mismatch')
    const authority =
      old?.baseUrl === binding.baseUrl && old.backendId === binding.backendId
        ? old.authority
        : uuid()
    return { ...binding, authority, controllerAliases: capabilities.aliases }
  }
  const onCommit = () => {
    if (typeof input !== 'string') pendingRecorderGrant.value = undefined
  }
  if (native) {
    await updateNativeBinding(key, nextBinding(activeRecorder.value))
    onCommit()
  } else {
    await updateBindings(
      (bindings) => ({ ...bindings, [key]: nextBinding(bindings[key]) }),
      onCommit,
    )
  }
  return { ...capabilities, managedAck }
}

const confirmManagedRecorder = async (grant: PairGrant, body: object, token?: string) => {
  const payload = {
    ...body,
    requestId: grant.requestId,
    managedController: grant.managedController,
  }
  for (let attempt = 0; ; attempt++) {
    try {
      const response = await request(grant.baseUrl, grant.backendId, '/pair', token, payload)
      const result = record(await response.json())
      if (result?.requestId !== grant.requestId || result?.state !== 'bound')
        throw new RecorderError('invalid')
      return
    } catch (cause) {
      if (attempt >= 1 || !(cause instanceof RecorderError) || cause.kind !== 'unreachable')
        throw cause
    }
  }
}

const autoConnectRecorder = async (grant: PairGrant) => {
  try {
    // A fresh Recorder pair link may arrive while the native browser grant is
    // resuming. Capture its fragment first, but never pair the previous profile.
    if (cliBootstrap) {
      const outcome = await cliBootstrap
      if (outcome !== 'complete' && !nativeActive.value) throw new RecorderError('backend-mismatch')
    }
    if (!nativeActive.value) {
      await restoringBindings
      await restoreBindings()
      if (recorderBindingsError.value) throw new RecorderError('storage')
    }
    const key = bindingKey()
    const ensureScope = () => {
      if (key !== bindingKey() || grant.managedController !== activeControllerUrl.value)
        throw new RecorderError('backend-mismatch')
    }
    // A managed grant never activates or reconfigures a different backend.
    if (
      !grant.managedController ||
      grant.managedController !== activeControllerUrl.value ||
      !isLoopback(location.origin) ||
      !isLoopback(grant.baseUrl) ||
      !isLoopback(grant.managedController)
    )
      throw new RecorderError('backend-mismatch')
    const current = activeRecorder.value
    if (current) {
      if (current.baseUrl !== grant.baseUrl || current.backendId !== grant.backendId)
        throw new RecorderError('backend-mismatch')
      let healthy = false
      try {
        await verifyActiveRecorder(current)
        await readRecorderHistory(current, {})
        healthy = true
      } catch (cause) {
        // Only an expired/rejected credential warrants a new grant. A transient
        // connection failure must not replace an already configured binding.
        if (!(cause instanceof RecorderError) || cause.kind !== 'unauthorized') throw cause
      }
      if (healthy) {
        ensureScope()
        await confirmManagedRecorder(
          grant,
          { code: grant.code, alreadyBound: true },
          current.readToken,
        )
        return
      }
    }
    const { managedAck } = await connectRecorder(grant)
    const committed = activeRecorder.value
    if (
      !managedAck ||
      !committed ||
      committed.baseUrl !== grant.baseUrl ||
      committed.backendId !== grant.backendId
    )
      throw new RecorderError('invalid')
    await readRecorderHistory(committed, {})
    ensureScope()
    await confirmManagedRecorder(grant, { ack: managedAck })
    showNotification({ content: 'runtimeRecorderConnected', type: 'alert-success' })
  } catch (cause) {
    const kind = cause instanceof RecorderError ? cause.kind : 'invalid'
    const content = {
      'backend-mismatch': 'runtimeBackendMismatch',
      storage: 'runtimeRecorderStorageError',
      unauthorized: 'runtimeAuthorizationFailed',
      invalid: 'runtimeInvalidPairing',
      unreachable: 'runtimeRecorderUnreachable',
      'receipt-rejected': 'runtimeRecorderUnreachable',
    }[kind]
    showNotification({ content, type: 'alert-error' })
  }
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
      const grant: PairGrant = { v: 1, baseUrl, backendId: value.backendId, code: value.code }
      if ('managedController' in value) {
        const managedController = canonicalUrl(value.managedController)
        if (!managedController || !validToken(value.requestId) || value.requestId.length !== 43)
          return
        void autoConnectRecorder({ ...grant, managedController, requestId: value.requestId })
        return
      }
      pendingRecorderGrant.value = grant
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

export type OverviewPoint = {
  from: string
  to: string
  passed: number
  total: number
  incomplete?: boolean
}
export type RecorderOverview = {
  asOf: string
  bucketSeconds: number
  trend: OverviewPoint[]
  current: OverviewPoint
  medianMs: number | null
  coverage: {
    intervalSeconds: number
    lastPollAt?: string
    recording: 'recording' | 'gap' | 'partial' | 'recovered' | 'storage_error'
    streams: Record<
      string,
      { state: 'ok' | 'error' | 'disabled' | 'unknown' | 'partial'; at?: string }
    >
    storageError: boolean
  }
}
const validPoint = (value: unknown): value is OverviewPoint => {
  const v = record(value)
  return Boolean(
    v &&
    typeof v.from === 'string' &&
    typeof v.to === 'string' &&
    Number.isFinite(Date.parse(v.from)) &&
    Date.parse(v.to) - Date.parse(v.from) === 300_000 &&
    typeof v.passed === 'number' &&
    Number.isSafeInteger(v.passed) &&
    v.passed >= 0 &&
    typeof v.total === 'number' &&
    Number.isSafeInteger(v.total) &&
    v.total >= v.passed &&
    (v.incomplete === undefined || typeof v.incomplete === 'boolean'),
  )
}
export const readRecorderOverview = async (binding: SavedRecorder, signal?: AbortSignal) => {
  ensureMatchingController(binding, activeControllerUrl.value)
  const response = await request(
    binding.baseUrl,
    binding.backendId,
    '/overview',
    binding.readToken,
    undefined,
    signal,
  )
  const result = record(await response.json())
  const coverage = record(result?.coverage)
  const streams = record(coverage?.streams)
  if (
    result?.version !== 1 ||
    result.backendId !== binding.backendId ||
    result.scope !== 'latest-provider-node-target-per-window' ||
    result.bucketSeconds !== 300 ||
    typeof result.asOf !== 'string' ||
    !Number.isFinite(Date.parse(result.asOf)) ||
    !Array.isArray(result.trend) ||
    result.trend.length !== 288 ||
    !result.trend.every(validPoint) ||
    !validPoint(result.current) ||
    !(
      result.medianMs === null ||
      (typeof result.medianMs === 'number' &&
        Number.isFinite(result.medianMs) &&
        result.medianMs > 0)
    ) ||
    !coverage ||
    !streams ||
    typeof coverage.storageError !== 'boolean' ||
    typeof coverage.intervalSeconds !== 'number' ||
    !['recording', 'gap', 'partial', 'recovered', 'storage_error'].includes(
      String(coverage.recording),
    ) ||
    !['version', 'proxies', 'providers', 'connections'].every((key) =>
      ['ok', 'error', 'disabled', 'unknown', 'partial'].includes(
        String(record(streams[key])?.state),
      ),
    )
  )
    throw new RecorderError('invalid')
  const overview = result as unknown as RecorderOverview
  const last = overview.trend[overview.trend.length - 1]
  if (
    !overview.trend.every(
      (point, index) => index === 0 || point.from === overview.trend[index - 1]?.to,
    ) ||
    last.to !== overview.asOf ||
    last.from !== overview.current.from ||
    last.to !== overview.current.to ||
    last.passed !== overview.current.passed ||
    last.total !== overview.current.total ||
    Boolean(last.incomplete) !== Boolean(overview.current.incomplete) ||
    (overview.current.passed === 0) !== (overview.medianMs === null)
  )
    throw new RecorderError('invalid')
  return overview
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
