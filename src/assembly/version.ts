import MetacubexLogo from '@/assets/images/metacubex.jpg'
import { MIHOMO, MIHOMO_CHANNEL } from '@/constant'
import { fetchWithLocalCache } from '@/helper/cache'
import { getRequestErrorMessage } from '@/helper/request-error'
import { autoUpgradeCore, autoUpgradeDashboard, checkUpgradeCore } from '@/store/settings'
import { activeBackend } from '@/store/setup'
import type { Backend } from '@/types'
import { computed, nextTick, ref } from 'vue'
import { hasCore } from './backend'
import { driver } from './driver'

export const version = ref()
export const isCoreUpdateAvailable = ref(false)
export const isUIUpdateAvailable = ref(false)
export const zashboardVersion = ref(__APP_VERSION__)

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

export const restartCore = () => driver.system.restartCore()

export const upgradeCore = (channel: 'release' | 'alpha' | 'auto') =>
  driver.system.upgradeCore(channel)

export const upgradeUI = () => driver.system.upgradeUI()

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

  if (!hasCore.value || !checkUpgradeCore.value || backend.disableUpgradeCore) return

  isCoreUpdateAvailable.value = await fetchIsCoreUpdateAvailable()

  if (isCoreUpdateAvailable.value && autoUpgradeCore.value) {
    upgradeCore('auto').catch(() => {})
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
  isCoreUpdateAvailable.value = false
  backendProbe.value = backend
    ? { uuid: backend.uuid, status: 'probing', latency: 0, message: '' }
    : undefined

  probe = backend ? probeBackendVersion(backend).catch(() => {}) : Promise.resolve()
  return probe
}

const fetchIsCoreUpdateAvailable = async () => {
  const versionNumber = mihomo.value?.[1] ?? version.value
  const { assets } = await fetchWithLocalCache<{ assets: { name: string }[] }>(
    MIHOMO_CHANNEL[mihomo.value?.[0] ?? MIHOMO.Meta].check_update_url,
    versionNumber,
  )

  return !assets.some(({ name }) => name.includes(versionNumber))
}

export const checkUIUpdate = async () => {
  const backend = activeBackend.value
  if (!backend) return

  const release = await fetchWithLocalCache<{ tag_name: string }>(
    'https://api.github.com/repos/Starfie1d1272/zashboard/releases/latest',
    zashboardVersion.value,
  ).catch(() => null)

  if (!release || !/^v\d+\.\d+\.\d+$/.test(release.tag_name)) return

  const latest = release.tag_name.slice(1)
  isUIUpdateAvailable.value =
    latest.localeCompare(zashboardVersion.value, 'en', { numeric: true }) > 0

  if (isUIUpdateAvailable.value && autoUpgradeDashboard.value && activeBackend.value === backend) {
    upgradeUI().catch(() => {})
  }
}
