import { hostBackend } from '@/api/http'
import type { Backend } from '@/types'
import { computed, ref } from 'vue'

export const backendList = ref<Backend[]>(hostBackend ? [hostBackend] : [])
export const activeUuid = ref<string>(hostBackend?.uuid || '')

export const activeBackend = computed(() =>
  backendList.value.find((backend) => backend.uuid === activeUuid.value),
)

export const setActiveBackend = (uuid: string) => {
  void uuid
  activeUuid.value = hostBackend?.uuid || ''
}

export type BackendManagerView =
  { mode: 'list' } | { mode: 'create' } | { mode: 'edit'; uuid: string }

export const backendManagerView = ref<BackendManagerView | null>(null)

export const openBackendManager = (view: BackendManagerView = { mode: 'list' }) => {
  void view
  // Native host owns the only backend; no credential editor or remote targets.
}

export const closeBackendManager = () => {
  backendManagerView.value = null
}

export const switchActiveBackend = (direction: 1 | -1) => {
  void direction
  return null
}

export const addBackend = (backend: Omit<Backend, 'uuid'>): string => {
  void backend
  throw new Error('Backend is managed by native host')
}

export const updateBackend = (uuid: string, backend: Omit<Backend, 'uuid'>) => {
  void uuid
  void backend
}

export const removeBackend = (uuid: string) => {
  void uuid
}
