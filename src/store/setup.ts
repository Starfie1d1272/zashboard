import { useStorage } from '@/composables/use-storage'
import type { Backend } from '@/types'
import { isEqual, omit } from 'lodash'
import { v4 as uuid } from 'uuid'
import { computed, ref, shallowRef } from 'vue'
import { sourceIPLabelList } from './settings'

type LegacyBackend = Omit<Backend, 'type'> & {
  type?: string
  operationHistoryBinding?: string
}

// Keep entries from other backends intact for users sharing storage with older builds.
const storedBackends = useStorage<LegacyBackend[]>('setup/api-list', [])
const savedBackends = computed(() =>
  storedBackends.value
    .filter((item) => !item.type || item.type === 'clash')
    .map((item): Backend => {
      if (
        item.type === 'clash' &&
        !('singboxChannel' in item) &&
        !('operationHistoryBinding' in item)
      )
        return item as Backend
      return { ...omit(item, 'singboxChannel', 'operationHistoryBinding'), type: 'clash' }
    }),
)

const savedActiveUuid = useStorage<string>('setup/active-uuid', '')
const nativeBackend = ref<Backend | null>(null)
// Only the public UUID and opaque session handle identify a temporary native
// backend. Recorder and Controller credentials are never saved in browser storage.
export const nativeUiSession = shallowRef<{ id: string; handle: string; recorder?: unknown }>()
export const nativeSessionKey = 'zashboard/native-session'
export const backendList = computed(() =>
  nativeBackend.value ? [nativeBackend.value, ...savedBackends.value] : savedBackends.value,
)
export const isNativeBackend = (id: string) => nativeBackend.value?.uuid === id
export const activeUuid = computed(() => nativeBackend.value?.uuid ?? savedActiveUuid.value)

if (
  savedActiveUuid.value &&
  !savedBackends.value.some((item) => item.uuid === savedActiveUuid.value)
) {
  savedActiveUuid.value = ''
}
export const activeBackend = computed(() =>
  backendList.value.find((backend) => backend.uuid === activeUuid.value),
)

// The same profile UUID may be reassigned to a different controller. Keep the
// opaque history binding in the same saved entry, not a second address/secret map.
export const activeBackendHistoryBinding = computed(() => {
  if (nativeBackend.value) return nativeBackend.value.uuid
  const profile = storedBackends.value.find((item) => item.uuid === activeUuid.value)
  return profile ? (profile.operationHistoryBinding ?? profile.uuid) : ''
})

export const activateNativeBackend = (backend: Backend, handle: string, recorder?: unknown) => {
  nativeUiSession.value = { id: backend.uuid, handle, recorder }
  nativeBackend.value = backend
}

export const setNativeRecorder = (id: string, handle: string, recorder: unknown) => {
  const current = nativeUiSession.value
  if (!current || current.id !== id || current.handle !== handle || !isNativeBackend(id))
    return false
  nativeUiSession.value = { ...current, recorder }
  return true
}

const disconnectNativeBackend = () => {
  nativeBackend.value = null
  nativeUiSession.value = undefined
  try {
    sessionStorage.removeItem(nativeSessionKey)
  } catch {
    // Storage is inaccessible; no controller credential was stored there.
  }
}

export const setActiveBackend = (uuid: string) => {
  if (isNativeBackend(uuid)) return
  savedActiveUuid.value = uuid
  if (nativeBackend.value) disconnectNativeBackend()
}

export type BackendManagerView =
  { mode: 'list' } | { mode: 'create' } | { mode: 'edit'; uuid: string }

export const backendManagerView = ref<BackendManagerView | null>(null)

export const openBackendManager = (view: BackendManagerView = { mode: 'list' }) => {
  backendManagerView.value =
    view.mode === 'edit' && isNativeBackend(view.uuid) ? { mode: 'list' } : view
}

export const closeBackendManager = () => {
  backendManagerView.value = null
}

export const switchActiveBackend = (direction: 1 | -1) => {
  if (backendList.value.length < 2) {
    return null
  }

  const currentIndex = backendList.value.findIndex((backend) => backend.uuid === activeUuid.value)
  const startIndex = currentIndex >= 0 ? currentIndex : 0
  const nextIndex = (startIndex + direction + backendList.value.length) % backendList.value.length

  const nextBackend = backendList.value[nextIndex]

  if (!nextBackend) {
    return null
  }

  setActiveBackend(nextBackend.uuid)
  return nextBackend
}

export const addBackend = (backend: Omit<Backend, 'uuid'>) => {
  const currentEnd = savedBackends.value.find((end) => {
    return isEqual(omit(end, 'uuid'), backend)
  })

  if (currentEnd) {
    setActiveBackend(currentEnd.uuid)
    return currentEnd.uuid
  }

  const id = uuid()

  storedBackends.value.push({
    ...backend,
    uuid: id,
  })
  setActiveBackend(id)
  return id
}

const newHistoryBinding = () => uuid()

export const updateBackend = (uuid: string, backend: Omit<Backend, 'uuid'>) => {
  if (isNativeBackend(uuid)) return
  const index = storedBackends.value.findIndex((end) => end.uuid === uuid)
  if (index !== -1) {
    const previous = storedBackends.value[index]
    const reassigned = (['protocol', 'host', 'port', 'secondaryPath', 'password'] as const).some(
      (field) => (previous[field] ?? '') !== (backend[field] ?? ''),
    )
    const operationHistoryBinding = reassigned
      ? newHistoryBinding()
      : previous.operationHistoryBinding
    storedBackends.value[index] = {
      ...backend,
      uuid,
      ...(operationHistoryBinding ? { operationHistoryBinding } : {}),
    }
  }
}

export const removeBackend = (uuid: string) => {
  if (isNativeBackend(uuid)) {
    disconnectNativeBackend()
    return
  }
  const wasActive = activeUuid.value === uuid

  storedBackends.value = storedBackends.value.filter((end) => end.uuid !== uuid)

  if (wasActive) {
    setActiveBackend(backendList.value[0]?.uuid ?? '')
  } else if (savedActiveUuid.value === uuid) {
    savedActiveUuid.value = savedBackends.value[0]?.uuid ?? ''
  }

  sourceIPLabelList.value.forEach((label) => {
    if (label.scope && label.scope.includes(uuid)) {
      label.scope = label.scope.filter((scope) => scope !== uuid)
      if (!label.scope.length) {
        delete label.scope
      }
    }
  })
}
