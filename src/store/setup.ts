import { useStorage } from '@/composables/use-storage'
import type { Backend } from '@/types'
import { isEqual, omit } from 'lodash'
import { v4 as uuid } from 'uuid'
import { computed, ref } from 'vue'
import { sourceIPLabelList } from './settings'

type LegacyBackend = Omit<Backend, 'type'> & {
  type?: string
  operationHistoryBinding?: string
}

// Keep entries from other backends intact for users sharing storage with older builds.
const backendListKey = 'setup/api-list'
const activeUuidKey = 'setup/active-uuid'
const storedBackends = useStorage<LegacyBackend[]>(backendListKey, [])
export const backendList = computed(() =>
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

export const activeUuid = useStorage<string>(activeUuidKey, '')

if (activeUuid.value && !backendList.value.some((item) => item.uuid === activeUuid.value)) {
  activeUuid.value = ''
}
export const activeBackend = computed(() =>
  backendList.value.find((backend) => backend.uuid === activeUuid.value),
)

// The same profile UUID may be reassigned to a different controller. Keep the
// opaque history binding in the same saved entry, not a second address/secret map.
export const activeBackendHistoryBinding = computed(() => {
  const profile = storedBackends.value.find((item) => item.uuid === activeUuid.value)
  return profile ? (profile.operationHistoryBinding ?? profile.uuid) : ''
})

export const setActiveBackend = (uuid: string) => {
  activeUuid.value = uuid
}

export type BackendManagerView =
  { mode: 'list' } | { mode: 'create' } | { mode: 'edit'; uuid: string }

export const backendManagerView = ref<BackendManagerView | null>(null)

export const openBackendManager = (view: BackendManagerView = { mode: 'list' }) => {
  backendManagerView.value = view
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
  const currentEnd = backendList.value.find((end) => {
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

// A one-time native launch selects only its authorized target. Reuse an exact
// existing endpoint/credential without replacing labels, flags or history bindings.
export const saveNativeLaunchBackend = (backend: Omit<Backend, 'uuid'>) => {
  const matching = backendList.value.filter((item) =>
    (['protocol', 'host', 'port', 'secondaryPath', 'password'] as const).every(
      (field) => (item[field] ?? '') === (backend[field] ?? ''),
    ),
  )
  const existing = matching.find((item) => item.uuid === activeUuid.value) ?? matching[0]
  const id = existing?.uuid ?? uuid()
  const next = existing ? storedBackends.value : [...storedBackends.value, { ...backend, uuid: id }]

  // VueUse persists asynchronously and may swallow storage errors. Commit and
  // verify the exact existing storage keys synchronously before returning a receipt.
  const oldList = localStorage.getItem(backendListKey)
  const oldActive = localStorage.getItem(activeUuidKey)
  const encoded = JSON.stringify(next)
  if (!isEqual(oldList === null ? [] : JSON.parse(oldList), storedBackends.value)) {
    throw new Error('Saved profiles changed before native launch')
  }
  try {
    if (oldList !== encoded) localStorage.setItem(backendListKey, encoded)
    localStorage.setItem(activeUuidKey, id)
    if (
      localStorage.getItem(backendListKey) !== encoded ||
      localStorage.getItem(activeUuidKey) !== id
    ) {
      throw new Error('Native launch profile was not saved')
    }
  } catch {
    // Leave previous state intact where possible; never acknowledge a partial write.
    try {
      if (localStorage.getItem(backendListKey) === encoded && oldList !== encoded) {
        if (oldList === null) localStorage.removeItem(backendListKey)
        else localStorage.setItem(backendListKey, oldList)
      }
      if (localStorage.getItem(activeUuidKey) === id && oldActive !== id) {
        if (oldActive === null) localStorage.removeItem(activeUuidKey)
        else localStorage.setItem(activeUuidKey, oldActive)
      }
    } catch {
      // Do not expose the storage error or its potentially sensitive values.
    }
    throw new Error('Native launch profile could not be saved')
  }
  storedBackends.value = next
  setActiveBackend(id)
}

const newHistoryBinding = () => uuid()

export const updateBackend = (uuid: string, backend: Omit<Backend, 'uuid'>) => {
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
  const wasActive = activeUuid.value === uuid

  storedBackends.value = storedBackends.value.filter((end) => end.uuid !== uuid)

  if (wasActive) {
    setActiveBackend(backendList.value[0]?.uuid ?? '')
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
