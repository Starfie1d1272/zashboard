import { useStorage } from '@/composables/use-storage'
import type { Proxy } from '@/types'
import axios from 'axios'
import { v4 as uuid } from 'uuid'
import { computed, ref, watch } from 'vue'
import { activeBackendHistoryBinding, activeUuid } from './setup'

// Local consent must not be included in the dashboard settings sync/export.
export const proxyOperationHistoryEnabled = useStorage(
  'cache/proxy-operation-history-enabled',
  false,
)
export const proxyOperationHistoryError = ref(false)
const DB_NAME = 'proxy-operation-history'
const STORE = 'events'
const RETENTION_MS = 30 * 24 * 60 * 60 * 1000
const MAX_EVENTS = 5000

export type ProxySelectionState = { now: string | null; fixed: string | null }
export type SelectionOutcome = 'accepted' | 'rejected' | 'unknown'
export type SelectionReason =
  'awaiting-response' | 'api-accepted' | 'api-rejected' | 'no-confirmation' | 'backend-changed'
export type ProxyOperationEvent = {
  schemaVersion: 1
  id: string
  timestamp: string
  backendId: string
  bindingId: string
  source: 'dashboard'
  action: 'select'
  group: string
  groupType: string
  before: ProxySelectionState
  requested: string
  outcome: SelectionOutcome
  reason: SelectionReason
  observed: ProxySelectionState | null
  observedAt: string | null
}

const safeLabel = (label: string): string => {
  // Node/group names are display labels, not network addresses. Subscription labels
  // are untrusted too: avoid retaining URL, address or credential-shaped labels.
  if (
    typeof label !== 'string' ||
    /(?:[:][/][/]|www\.|@|(?:\d{1,3}\.){3}\d{1,3}|(?:[a-f\d]{0,4}:){2,}[a-f\d:]*|(?:[\da-z-]+\.)+[a-z]{2,}|(?:token|secret|password|passwd|api[-_ ]?key)\s*[:=]|[a-z\d+_/-]{32,})/i.test(
      label,
    )
  ) {
    return '[redacted]'
  }
  return label.slice(0, 160)
}

const selectionState = (proxy: Proxy): ProxySelectionState => ({
  now: proxy.now ? safeLabel(proxy.now) : null,
  fixed: proxy.fixed ? safeLabel(proxy.fixed) : null,
})

let historyGeneration = 0
let backendGeneration = 0
watch(proxyOperationHistoryEnabled, () => historyGeneration++, { flush: 'sync' })
const validId = (id: string) =>
  /^(?:[a-f\d]{8}(?:-[a-f\d]{4}){3}-[a-f\d]{12}|ohos-local)$/i.test(id) ? id : ''
const backendId = () => validId(activeUuid.value)
export const proxyOperationHistoryBinding = computed(() =>
  validId(activeBackendHistoryBinding.value),
)
watch([activeUuid, proxyOperationHistoryBinding], () => backendGeneration++, { flush: 'sync' })

let database: Promise<IDBDatabase> | undefined
const openDatabase = () => {
  database ??= new Promise<IDBDatabase>((resolve, reject) => {
    const request = indexedDB.open(DB_NAME, 1)
    request.onupgradeneeded = () => {
      const store = request.result.createObjectStore(STORE, { keyPath: 'id' })
      store.createIndex('timestamp', 'timestamp')
    }
    request.onsuccess = () => resolve(request.result)
    request.onerror = () => reject(request.error)
  }).catch((error: unknown) => {
    database = undefined
    throw error
  })
  return database
}

const transaction = async (write: (store: IDBObjectStore) => void) => {
  const db = await openDatabase()
  return new Promise<void>((resolve, reject) => {
    const tx = db.transaction(STORE, 'readwrite')
    tx.oncomplete = () => resolve()
    tx.onabort = () => reject(tx.error)
    write(tx.objectStore(STORE))
  })
}

const cutoff = () => new Date(Date.now() - RETENTION_MS).toISOString()
const prune = (store: IDBObjectStore) => {
  const index = store.index('timestamp')
  const expired = index.getAllKeys(IDBKeyRange.upperBound(cutoff(), true))
  expired.onsuccess = () => {
    expired.result.forEach((key) => store.delete(key))
    const count = store.count()
    count.onsuccess = () => {
      if (count.result <= MAX_EVENTS) return
      const oldest = index.getAllKeys(undefined, count.result - MAX_EVENTS)
      oldest.onsuccess = () => oldest.result.forEach((key) => store.delete(key))
    }
  }
}

const save = (write: (store: IDBObjectStore) => void) =>
  transaction(write).then(
    () => {
      proxyOperationHistoryError.value = false
    },
    () => {
      proxyOperationHistoryError.value = true
    },
  )

// Clicking a node does not prove it was reached. Record intent at request start,
// then refine the same receipt on a controller response and on a fresh read.
// Storage failure must never delay or fail proxy operations.
const beginSelection = (group: Proxy, requested: string) => {
  const id = backendId()
  const bindingId = proxyOperationHistoryBinding.value
  if (!proxyOperationHistoryEnabled.value || !id || !bindingId) return
  const epoch = historyGeneration
  const backendEpoch = backendGeneration
  const sameBackend = () =>
    backendEpoch === backendGeneration &&
    id === backendId() &&
    bindingId === proxyOperationHistoryBinding.value
  const recording = () => proxyOperationHistoryEnabled.value && epoch === historyGeneration
  let event: ProxyOperationEvent = {
    schemaVersion: 1,
    id: uuid(),
    timestamp: new Date().toISOString(),
    backendId: id,
    bindingId,
    source: 'dashboard',
    action: 'select',
    group: safeLabel(group.name),
    groupType: ['selector', 'fallback', 'urltest', 'smart'].includes(group.type.toLowerCase())
      ? group.type.toLowerCase()
      : 'other',
    before: selectionState(group),
    requested: safeLabel(requested),
    outcome: 'unknown',
    reason: 'awaiting-response',
    observed: null,
    observedAt: null,
  }
  const initial = event
  let queued = save((store) => {
    if (!recording()) return
    store.add(initial)
    prune(store)
  })
  const update = (changes: Partial<ProxyOperationEvent>) => {
    if (!recording()) return
    event = { ...event, ...changes }
    const snapshot = event
    queued = queued.then(() =>
      save((store) => {
        if (!recording()) return
        // Never resurrect a receipt deleted by retention or by another tab.
        const existing = store.get(snapshot.id)
        existing.onsuccess = () => {
          if (existing.result && recording()) store.put(snapshot)
        }
      }),
    )
  }
  let settled = false
  return {
    sameBackend,
    settle: (accepted: boolean, error?: unknown) => {
      if (settled) return
      settled = true
      if (!sameBackend()) {
        update({ outcome: 'unknown', reason: 'backend-changed' })
      } else if (accepted) {
        update({ outcome: 'accepted', reason: 'api-accepted' })
      } else if (
        axios.isAxiosError(error) &&
        [400, 401, 403, 404, 405, 422].includes(error.response?.status ?? 0)
      ) {
        update({ outcome: 'rejected', reason: 'api-rejected' })
      } else {
        update({ outcome: 'unknown', reason: 'no-confirmation' })
      }
    },
    observe: (proxy?: Proxy) => {
      if (!sameBackend() || !proxy) return
      update({ observed: selectionState(proxy), observedAt: new Date().toISOString() })
    },
  }
}

export const beginProxySelection = (group: Proxy, requested: string) => {
  try {
    return beginSelection(group, requested)
  } catch {
    proxyOperationHistoryError.value = true
  }
}

export const readProxyOperationHistory = async () => {
  const epoch = backendGeneration
  const id = backendId()
  if (!id || !proxyOperationHistoryBinding.value) return []
  await transaction(prune)
  const db = await openDatabase()
  const events = await new Promise<ProxyOperationEvent[]>((resolve, reject) => {
    const tx = db.transaction(STORE, 'readonly')
    const request = tx
      .objectStore(STORE)
      .index('timestamp')
      .getAll(IDBKeyRange.lowerBound(cutoff()))
    request.onsuccess = () => resolve(request.result as ProxyOperationEvent[])
    request.onerror = () => reject(request.error)
  })
  return epoch === backendGeneration && id === backendId()
    ? events
        .filter((event) => event.backendId === id)
        .map((event) => ({
          ...event,
          bindingId: event.bindingId ?? event.backendId,
        }))
    : []
}

export const clearProxyOperationHistory = () => {
  historyGeneration++
  return transaction((store) => store.clear())
}
