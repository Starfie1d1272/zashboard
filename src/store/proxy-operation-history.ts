import {
  activeRecorder,
  RecorderError,
  sendRecorderReceipt,
  verifyActiveRecorder,
  type BrowserOperationReceipt,
} from '@/assembly/runtime-history-recorder'
import { useStorage } from '@/composables/use-storage'
import type { Proxy } from '@/types'
import axios from 'axios'
import { v4 as uuid } from 'uuid'
import { computed, ref, watch } from 'vue'
import { activeBackendHistoryBinding, activeUuid, isNativeBackend } from './setup'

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
  action: 'select' | 'unpin'
  group: string
  groupType: string
  before: ProxySelectionState
  requested: string
  outcome: SelectionOutcome
  reason: SelectionReason
  observed: ProxySelectionState | null
  observedAt: string | null
}

type StoredEvent = ProxyOperationEvent & {
  delivery?: { authority: string; acknowledged?: string }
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
const eventBytes = (event: StoredEvent) => encoder.encode(JSON.stringify(event)).length + 1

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
  | { kind: 'append' | 'update' | 'ack'; event: StoredEvent; recording: () => boolean }
  | { kind: 'prune' }
  | { kind: 'clear' }

const receiptStamp = (event: StoredEvent) => event.outcome + ':' + (event.observedAt ?? '')

const reviseEvent = (
  previous: StoredEvent,
  write: Extract<HistoryWrite, { event: StoredEvent }>,
) => {
  if (
    write.kind === 'ack' &&
    (!previous.delivery ||
      previous.delivery.authority !== write.event.delivery?.authority ||
      receiptStamp(previous) !== receiptStamp(write.event))
  )
    return
  return write.kind === 'ack'
    ? { ...previous, delivery: write.event.delivery }
    : {
        ...write.event,
        delivery:
          write.event.delivery && previous.delivery?.authority === write.event.delivery.authority
            ? previous.delivery
            : write.event.delivery,
      }
}

// Disposable loopback origins can later be reused by another process. Native
// selections and pending receipts must never be written to browser disk.
export const proxyOperationHistoryTemporary = computed(() => isNativeBackend(activeUuid.value))
const nativeEvents = new Map<string, StoredEvent>()
let nativeBytes = 0
const clearNative = () => {
  nativeEvents.clear()
  nativeBytes = 0
}
watch(
  proxyOperationHistoryTemporary,
  (temporary) => {
    if (!temporary) clearNative()
  },
  { flush: 'sync' },
)
const mutateNativeHistory = (write: HistoryWrite) => {
  if (write.kind === 'clear') {
    clearNative()
    return
  }
  if (write.kind !== 'prune') {
    if (!write.recording() || eventBytes(write.event) > MAX_BYTES) return
    const previous = nativeEvents.get(write.event.id)
    const next = write.kind === 'append' ? write.event : previous && reviseEvent(previous, write)
    if (!next) return
    nativeBytes += eventBytes(next) - (previous ? eventBytes(previous) : 0)
    nativeEvents.set(next.id, next)
  }
  const cutoff = new Date(Date.now() - RETENTION_MS).toISOString()
  for (const [id, event] of nativeEvents) {
    if (event.timestamp >= cutoff && nativeEvents.size <= MAX_EVENTS && nativeBytes <= MAX_BYTES)
      break
    nativeBytes -= eventBytes(event)
    nativeEvents.delete(id)
  }
}

const mutateHistory = async (write: HistoryWrite, temporary: boolean) => {
  if (temporary) {
    mutateNativeHistory(write)
    return
  }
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
        const previous = existing.result as StoredEvent | undefined
        if (!previous || !write.recording()) return
        const next = reviseEvent(previous, write)
        if (!next) return
        stats.bytes += eventBytes(next) - eventBytes(previous)
        events.put(next)
        prune()
      }
    }
  })
}

const save = (write: HistoryWrite, temporary: boolean) =>
  mutateHistory(write, temporary).then(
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
const beginOperation = (group: Proxy, requested: string, action: ProxyOperationEvent['action']) => {
  const id = backendId()
  const bindingId = proxyOperationHistoryBinding.value
  if (!proxyOperationHistoryEnabled.value || !id || !bindingId) return
  const temporary = isNativeBackend(id)
  const epoch = historyGeneration
  const backendEpoch = backendGeneration
  const sameBackend = () =>
    backendEpoch === backendGeneration &&
    id === backendId() &&
    bindingId === proxyOperationHistoryBinding.value
  const recording = () =>
    proxyOperationHistoryEnabled.value &&
    epoch === historyGeneration &&
    (!temporary || sameBackend())
  const authority = activeRecorder.value?.authority
  let event: StoredEvent = {
    schemaVersion: 1,
    id: uuid(),
    timestamp: new Date().toISOString(),
    backendId: id,
    bindingId,
    source: 'dashboard',
    action,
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
    ...(authority ? { delivery: { authority } } : {}),
  }
  const queueDelivery = () => {
    if (authority) scheduleRecorderReceipts()
  }
  let queued = save({ kind: 'append', event, recording }, temporary).then(queueDelivery)
  const update = (changes: Partial<ProxyOperationEvent>) => {
    if (!recording()) return
    event = { ...event, ...changes }
    const snapshot = event
    queued = queued.then(() =>
      save({ kind: 'update', event: snapshot, recording }, temporary).then(queueDelivery),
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

export const beginProxySelection = (
  group: Proxy,
  requested: string,
  action: ProxyOperationEvent['action'] = 'select',
) => {
  try {
    return beginOperation(group, requested, action)
  } catch {
    proxyOperationHistoryError.value = true
  }
}

const readStoredHistory = async (): Promise<StoredEvent[]> => {
  const epoch = backendGeneration
  const id = backendId()
  if (!id || !proxyOperationHistoryBinding.value) return []
  const temporary = isNativeBackend(id)
  await mutateHistory({ kind: 'prune' }, temporary)
  let events: StoredEvent[]
  if (temporary) {
    events = [...nativeEvents.values()].filter((event) => event.backendId === id)
  } else {
    const db = await openDatabase()
    events = await new Promise<StoredEvent[]>((resolve, reject) => {
      const tx = db.transaction(STORE, 'readonly')
      const request = tx.objectStore(STORE).index('backendId').getAll(id)
      request.onsuccess = () => resolve(request.result as StoredEvent[])
      request.onerror = () => reject(request.error)
    })
  }
  return epoch === backendGeneration && id === backendId()
    ? events
        .sort((a, b) => a.timestamp.localeCompare(b.timestamp) || a.id.localeCompare(b.id))
        .map((event) => ({
          ...event,
          bindingId: event.bindingId ?? event.backendId,
        }))
    : []
}

export type BrowserHistoryEvent = ProxyOperationEvent & { deviceDeliveryPending?: boolean }

export const readProxyOperationHistory = async (): Promise<BrowserHistoryEvent[]> =>
  (await readStoredHistory()).map(({ delivery, ...event }) => ({
    ...event,
    ...(delivery && delivery.acknowledged !== receiptStamp(event)
      ? { deviceDeliveryPending: true }
      : {}),
  }))

let deliveryTimer: ReturnType<typeof setTimeout> | undefined
let flushing = false
const blockedReceipts = new Set<string>()
let needsDelivery = false
let retryAttempt = 0
const RETRY_LIMIT = 5

const queueRecorderDelivery = (delay = 500) => {
  if (deliveryTimer) clearTimeout(deliveryTimer)
  deliveryTimer = setTimeout(() => void flushRecorderReceipts(), delay)
}

export const scheduleRecorderReceipts = () => {
  retryAttempt = 0
  if (!activeRecorder.value || !proxyOperationHistoryEnabled.value) {
    if (deliveryTimer) clearTimeout(deliveryTimer)
    deliveryTimer = undefined
    return
  }
  if (flushing) {
    needsDelivery = true
    return
  }
  queueRecorderDelivery()
}

const flushRecorderReceipts = async () => {
  deliveryTimer = undefined
  const recorder = activeRecorder.value
  if (flushing || !recorder || !proxyOperationHistoryEnabled.value) return
  const generation = historyGeneration
  const temporary = proxyOperationHistoryTemporary.value
  const isCurrent = () =>
    proxyOperationHistoryEnabled.value &&
    historyGeneration === generation &&
    activeRecorder.value === recorder
  flushing = true
  let retry = false

  try {
    const pending = (await readStoredHistory()).filter(
      (event) =>
        event.bindingId === proxyOperationHistoryBinding.value &&
        event.delivery?.authority === recorder.authority &&
        event.delivery.acknowledged !== receiptStamp(event) &&
        !blockedReceipts.has(event.id + ':' + receiptStamp(event)),
    )
    if (!pending.length || !isCurrent()) return
    // Owner aliases can be revoked independently of the receipt token. Check
    // that this controller is still authorized before delivering any pending data.
    await verifyActiveRecorder(recorder)
    // Limit replay work per tick. Unacknowledged receipts stay in the bounded
    // local store and are retried when the browser reconnects or opens history.
    for (const event of pending.slice(0, 50)) {
      if (!isCurrent()) return
      const receipt: BrowserOperationReceipt = {
        id: event.id,
        at: event.timestamp,
        action: event.action,
        group: event.group,
        requested: event.requested,
        outcome: event.outcome,
        before: event.before,
        ...(event.observed ? { observed: event.observed } : {}),
        ...(event.observedAt ? { observedAt: event.observedAt } : {}),
      }
      try {
        await sendRecorderReceipt(recorder, receipt)
      } catch (reason) {
        if (reason instanceof RecorderError && reason.kind === 'receipt-rejected') {
          if (blockedReceipts.size >= MAX_EVENTS) blockedReceipts.clear()
          blockedReceipts.add(event.id + ':' + receiptStamp(event))
          continue
        }
        throw reason
      }
      retryAttempt = 0
      await mutateHistory(
        {
          kind: 'ack',
          event: {
            ...event,
            delivery: { authority: recorder.authority, acknowledged: receiptStamp(event) },
          },
          recording: isCurrent,
        },
        temporary,
      )
    }
    if (pending.length > 50 && isCurrent()) needsDelivery = true
  } catch (reason) {
    // Temporary loss or an unconfirmed ACK can retry without another action.
    // Invalid authorization or controller binding must never be retried blindly.
    retry = reason instanceof RecorderError && reason.kind === 'unreachable'
  } finally {
    flushing = false
    if (needsDelivery) {
      needsDelivery = false
      scheduleRecorderReceipts()
    } else if (retry && isCurrent() && retryAttempt < RETRY_LIMIT) {
      queueRecorderDelivery(1000 * 2 ** ++retryAttempt)
    }
  }
}

watch([activeRecorder, proxyOperationHistoryEnabled], scheduleRecorderReceipts, { immediate: true })
window.addEventListener('online', scheduleRecorderReceipts)

export const clearProxyOperationHistory = () => {
  historyGeneration++
  return mutateHistory({ kind: 'clear' }, proxyOperationHistoryTemporary.value)
}
