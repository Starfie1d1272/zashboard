import { useStorage } from '@/composables/use-storage'
import type { Proxy } from '@/types'
import axios from 'axios'
import { v4 as uuid } from 'uuid'
import { computed, ref, watch } from 'vue'
import { activeBackendHistoryBinding, activeUuid } from './setup'

// Keep the recording preference on this browser, separate from settings sync/export.
export const proxyOperationHistoryEnabled = useStorage(
  'cache/proxy-operation-history-enabled',
  true,
)
export const proxyOperationHistoryError = ref(false)
const DB_NAME = 'proxy-operation-history'
const STORE = 'events'
const TOTALS = 'totals'
const TOTALS_KEY = 'events'
const RETENTION_MS = 90 * 24 * 60 * 60 * 1000
const MAX_EVENTS = 5000
const MAX_BYTES = 10 * 1024 * 1024
const encoder = new TextEncoder()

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

const omitLabelCredentials = (label: string) =>
  label
    // Only remove an explicit credential, not the URL's destination or the name.
    .replace(/(\b[a-z][a-z\d+.-]*:\/\/)[^/?#\s]+@/gi, '$1[redacted]@')
    .replace(
      /(^|[?#&;,\s(\[])(password|passwd|secret|token|access[_-]?token|refresh[_-]?token|client[_-]?secret|api[_-]?key)(\s*=\s*)("[^"\r\n]*"|'[^'\r\n]*'|[^\s&#,;)\]]+)/gi,
      '$1$2$3[redacted]',
    )

const selectionState = (proxy: Proxy): ProxySelectionState => ({
  now: proxy.now ? omitLabelCredentials(proxy.now) : null,
  fixed: proxy.fixed ? omitLabelCredentials(proxy.fixed) : null,
})

type HistoryTotals = { count: number; bytes: number }
const emptyTotals = (): HistoryTotals => ({ count: 0, bytes: 0 })
const eventBytes = (event: ProxyOperationEvent) => encoder.encode(JSON.stringify(event)).length + 1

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
    let blocked = false
    const request = indexedDB.open(DB_NAME, 2)
    request.onupgradeneeded = ({ oldVersion }) => {
      const db = request.result
      const tx = request.transaction!
      const events =
        oldVersion === 0 ? db.createObjectStore(STORE, { keyPath: 'id' }) : tx.objectStore(STORE)
      if (oldVersion === 0) events.createIndex('timestamp', 'timestamp')
      events.createIndex('backendId', 'backendId')
      const totals = db.createObjectStore(TOTALS)
      const stats = emptyTotals()
      const scan = events.openCursor()
      scan.onsuccess = () => {
        const cursor = scan.result
        if (!cursor) {
          totals.put(stats, TOTALS_KEY)
          return
        }
        stats.count++
        stats.bytes += eventBytes(cursor.value as ProxyOperationEvent)
        cursor.continue()
      }
    }
    request.onsuccess = () => {
      const db = request.result
      if (blocked) {
        db.close()
        return
      }
      db.onversionchange = () => {
        db.close()
        database = undefined
      }
      resolve(db)
    }
    request.onerror = () => reject(request.error)
    request.onblocked = () => {
      blocked = true
      reject(new Error('History database upgrade is blocked by another tab'))
    }
  }).catch((error: unknown) => {
    database = undefined
    throw error
  })
  return database
}

type HistoryWrite =
  | { kind: 'append' | 'update'; event: ProxyOperationEvent; recording: () => boolean }
  | { kind: 'prune' }
  | { kind: 'clear' }

const mutateHistory = async (write: HistoryWrite) => {
  const db = await openDatabase()
  return new Promise<void>((resolve, reject) => {
    // Keep the byte/count budget atomic across updates and across open tabs.
    const tx = db.transaction([STORE, TOTALS], 'readwrite')
    tx.oncomplete = () => resolve()
    tx.onabort = () => reject(tx.error)
    const events = tx.objectStore(STORE)
    const totals = tx.objectStore(TOTALS)
    if (write.kind === 'clear') {
      events.clear()
      totals.put(emptyTotals(), TOTALS_KEY)
      return
    }

    const current = totals.get(TOTALS_KEY)
    current.onsuccess = () => {
      const stats = current.result as HistoryTotals
      const prune = () => {
        const cutoff = new Date(Date.now() - RETENTION_MS).toISOString()
        const scan = events.index('timestamp').openCursor()
        scan.onsuccess = () => {
          const cursor = scan.result
          if (
            cursor &&
            ((typeof cursor.key === 'string' && cursor.key < cutoff) ||
              stats.count > MAX_EVENTS ||
              stats.bytes > MAX_BYTES)
          ) {
            stats.count--
            stats.bytes -= eventBytes(cursor.value as ProxyOperationEvent)
            cursor.delete()
            cursor.continue()
          } else {
            totals.put(stats, TOTALS_KEY)
          }
        }
      }
      if (write.kind === 'prune') {
        prune()
        return
      }
      if (!write.recording()) return
      const size = eventBytes(write.event)
      // A single oversized receipt should not erase the rest of the history.
      if (size > MAX_BYTES) return
      if (write.kind === 'append') {
        events.add(write.event)
        stats.count++
        stats.bytes += size
        prune()
        return
      }
      const existing = events.get(write.event.id)
      existing.onsuccess = () => {
        // Never resurrect a receipt deleted by retention or by another tab.
        if (!existing.result || !write.recording()) return
        stats.bytes += size - eventBytes(existing.result as ProxyOperationEvent)
        events.put(write.event)
        prune()
      }
    }
  })
}

const save = (write: HistoryWrite) =>
  mutateHistory(write).then(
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
    group: omitLabelCredentials(group.name),
    groupType: ['selector', 'fallback', 'urltest', 'smart'].includes(group.type.toLowerCase())
      ? group.type.toLowerCase()
      : 'other',
    before: selectionState(group),
    requested: omitLabelCredentials(requested),
    outcome: 'unknown',
    reason: 'awaiting-response',
    observed: null,
    observedAt: null,
  }
  let queued = save({ kind: 'append', event, recording })
  const update = (changes: Partial<ProxyOperationEvent>) => {
    if (!recording()) return
    event = { ...event, ...changes }
    const snapshot = event
    queued = queued.then(() => save({ kind: 'update', event: snapshot, recording }))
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
  await mutateHistory({ kind: 'prune' })
  const db = await openDatabase()
  const events = await new Promise<ProxyOperationEvent[]>((resolve, reject) => {
    const tx = db.transaction(STORE, 'readonly')
    const request = tx.objectStore(STORE).index('backendId').getAll(id)
    request.onsuccess = () => resolve(request.result as ProxyOperationEvent[])
    request.onerror = () => reject(request.error)
  })
  return epoch === backendGeneration && id === backendId()
    ? events
        .sort((a, b) => a.timestamp.localeCompare(b.timestamp) || a.id.localeCompare(b.id))
        .map((event) => ({
          ...event,
          bindingId: event.bindingId ?? event.backendId,
        }))
    : []
}

export const clearProxyOperationHistory = () => {
  historyGeneration++
  return mutateHistory({ kind: 'clear' })
}
