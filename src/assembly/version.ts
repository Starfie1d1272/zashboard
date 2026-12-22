import MetacubexLogo from '@/assets/images/metacubex.jpg'
import { MIHOMO, MIHOMO_CHANNEL } from '@/constant'
import { getRequestErrorMessage } from '@/helper/request-error'
import { activeBackend } from '@/store/setup'
import type { Backend } from '@/types'
import { computed, nextTick, ref } from 'vue'
import { hasCore } from './backend'
import { driver } from './driver'

export const version = ref()
export const zashboardVersion = ref(__APP_VERSION__)

export type ReachabilityStatus = 'idle' | 'checking' | 'online' | 'offline'

export type BackendProbe = {
  uuid: string
  status: 'probing' | 'connected' | 'failed'
  latency: number
  message: string
}

export const backendProbe = ref<BackendProbe | undefined>()

export const coreBrand = computed(() => ({
  logo: MetacubexLogo,
  url: MIHOMO_CHANNEL[mihomo.value?.[0] ?? MIHOMO.Meta].url,
}))

export const mihomo = computed<[MIHOMO, string] | undefined>(() => {
  if (!hasCore.value) return undefined

  const match = /(alpha-smart|alpha|beta|meta)-?(\w+)/i.exec(version.value)
  switch (match?.[1]?.toLowerCase()) {
    case 'alpha':
      return [MIHOMO.Alpha, match[2] ?? version.value]
    case 'alpha-smart':
      return [MIHOMO.Smart, match[2] ?? version.value]
    case 'meta':
      return [MIHOMO.Meta, match[2] ?? version.value]
    default:
      return [MIHOMO.Meta, version.value]
  }
})

const probeBackendVersion = async (backend: Backend) => {
  const startAt = Date.now()
  let versionString: string

  try {
    versionString = await driver.system.fetchVersion()
  } catch (e) {
    if (activeBackend.value?.uuid === backend.uuid) {
      backendProbe.value = {
        uuid: backend.uuid,
        status: 'failed',
        latency: 0,
        message: getRequestErrorMessage(e),
      }
    }
    throw e
  }

  if (activeBackend.value?.uuid !== backend.uuid) return

  version.value = versionString
  hasCore.value = Boolean(versionString) && !/\bhonk\b/i.test(versionString)
  backendProbe.value = {
    uuid: backend.uuid,
    status: 'connected',
    latency: Date.now() - startAt,
    message: '',
  }
}

let probe: Promise<void> = Promise.resolve()

export const coreReady = async () => {
  await nextTick()
  await probe
}

export const probeActiveBackend = () => {
  const backend = activeBackend.value

  hasCore.value = false
  version.value = ''
  backendProbe.value = backend
    ? { uuid: backend.uuid, status: 'probing', latency: 0, message: '' }
    : undefined

  probe = backend ? probeBackendVersion(backend).catch(() => {}) : Promise.resolve()
  return probe
}
