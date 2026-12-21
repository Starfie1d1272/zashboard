<template>
  <div
    class="earth-globe-card base-container p-4"
    :class="{ 'earth-globe-card--expanded': expanded }"
  >
    <div class="flex items-center justify-between">
      <div class="text-base-content/60 text-xs font-semibold tracking-wider uppercase">
        {{ t('earthGlobeTitle') }}
      </div>
      <div class="flex items-center gap-1">
        <SegmentedControl
          :title="t('earthProjection')"
          :model-value="earthProjection"
          :options="[
            { value: '3d', label: '3D' },
            { value: '2d', label: '2D' },
          ]"
          @update:model-value="earthProjection = $event as '3d' | '2d'"
        />
        <SelectInput
          v-if="!isFlatMap"
          v-model="earthVisualMode"
          class="select select-ghost select-sm h-8 min-h-8 w-auto border-0"
          :aria-label="t('earthVisualStyle')"
          :title="t('earthVisualStyle')"
          :options="[
            { value: 'space', label: t('earthVisualStyle_space') },
            { value: 'flat', label: t('earthVisualStyle_flat') },
          ]"
        />
        <button
          class="btn btn-ghost btn-sm btn-square"
          :aria-label="t(showCityLabels ? 'earthHideCityLabels' : 'earthShowCityLabels')"
          :title="t(showCityLabels ? 'earthHideCityLabels' : 'earthShowCityLabels')"
          :aria-pressed="showCityLabels"
          @click="toggleCityLabels"
        >
          <MapPinIcon
            class="h-4 w-4"
            :class="{ 'opacity-40': !showCityLabels }"
          />
        </button>
        <button
          v-if="!isFlatMap"
          class="btn btn-ghost btn-sm btn-square"
          :aria-label="t(rotationPaused ? 'earthResumeRotation' : 'earthPauseRotation')"
          :title="t(rotationPaused ? 'earthResumeRotation' : 'earthPauseRotation')"
          :aria-pressed="rotationPaused"
          @click="toggleRotation"
        >
          <PlayIcon
            v-if="rotationPaused"
            class="h-4 w-4"
          />
          <PauseIcon
            v-else
            class="h-4 w-4"
          />
        </button>
        <button
          class="btn btn-ghost btn-sm btn-square"
          :aria-label="t(expanded ? 'earthCollapse' : 'earthExpand')"
          :title="t(expanded ? 'earthCollapse' : 'earthExpand')"
          :aria-pressed="expanded"
          @click="expanded = !expanded"
        >
          <ArrowsPointingInIcon
            v-if="expanded"
            class="h-4 w-4"
          />
          <ArrowsPointingOutIcon
            v-else
            class="h-4 w-4"
          />
        </button>
      </div>
    </div>

    <div
      class="relative mt-2 w-full overflow-hidden rounded-xl"
      :class="[expanded ? 'min-h-0 flex-1' : 'h-96', flatLook ? 'bg-base-200/30' : 'bg-black']"
    >
      <div
        ref="canvasRef"
        class="absolute inset-0 touch-none"
        @wheel.capture="handleWheelCapture"
        @touchstart.stop
        @touchmove.stop.prevent
        @touchend.stop
        @touchcancel.stop
      />

      <div class="pointer-events-none absolute top-2 right-2 left-2 flex flex-wrap gap-1.5 text-xs">
        <span class="bg-base-100/75 pointer-events-auto rounded-lg px-2 py-1.5">
          {{ t('earthHostLocalLookup') }}
        </span>

        <button
          v-if="showRetry"
          class="btn btn-sm btn-square pointer-events-auto"
          :aria-label="t('retry')"
          @click="retry"
        >
          <ArrowPathIcon class="h-4 w-4" />
        </button>
      </div>

      <div
        class="pointer-events-none absolute right-2 bottom-2 left-2 flex items-end justify-between gap-2"
      >
        <div
          class="pointer-events-auto flex flex-col items-start gap-0.5 text-[10px]"
          :class="flatLook ? 'text-base-content/55' : 'text-white/65'"
        >
          <a
            class="hover:underline"
            :class="flatLook ? 'hover:text-base-content' : 'hover:text-white'"
            href="https://db-ip.com/db/lite.php"
            target="_blank"
            rel="noopener noreferrer"
          >
            DB-IP City Lite
          </a>
          <a
            class="hover:underline"
            :class="flatLook ? 'hover:text-base-content' : 'hover:text-white'"
            href="https://www.solarsystemscope.com/textures/"
            target="_blank"
            rel="noopener noreferrer"
          >
            Solar System Scope · CC BY 4.0
          </a>
        </div>

        <ul
          class="bg-base-100/75 flex flex-wrap justify-end gap-x-2.5 gap-y-1 rounded-lg px-2 py-1.5 text-[10px] shadow backdrop-blur-md"
          :aria-label="t('earthLegend')"
        >
          <li
            v-for="item in legendItems"
            :key="item.label"
            class="flex items-center gap-1"
          >
            <span
              class="ring-base-content/20 h-2 w-2 shrink-0 rounded-full ring-1"
              :style="{ backgroundColor: item.color }"
            />
            <span class="text-base-content/70 whitespace-nowrap">{{ item.label }}</span>
          </li>
        </ul>
      </div>

      <div
        v-if="rendererError"
        class="pointer-events-none absolute inset-0 flex items-center justify-center p-4"
      >
        <div
          class="bg-base-100/90 max-w-sm rounded-xl p-4 text-center text-sm shadow-xl backdrop-blur-md"
        >
          <div class="text-error">{{ rendererError }}</div>
        </div>
      </div>

      <div
        v-else-if="databaseStatus === 'checking' || databaseStatus === 'loading-cache'"
        class="pointer-events-none absolute inset-0 flex items-center justify-center"
      >
        <div
          class="bg-base-100/85 flex items-center gap-2 rounded-xl px-4 py-3 text-sm shadow-xl backdrop-blur-md"
        >
          <span class="loading loading-spinner loading-sm" />
          {{ t(databaseStatus === 'checking' ? 'earthDatabaseChecking' : 'earthDatabaseLoading') }}
        </div>
      </div>

      <div
        v-else-if="databaseStatus === 'idle' && !cityPromptHidden"
        class="pointer-events-none absolute inset-0 flex items-center justify-center p-4"
      >
        <div
          class="bg-base-100/90 pointer-events-auto max-h-full w-full max-w-md min-w-0 overflow-y-auto rounded-xl p-4 text-sm shadow-xl backdrop-blur-md"
        >
          <div class="font-semibold">{{ t('earthDatabaseConsentTitle') }}</div>
          <p class="text-base-content/70 mt-1.5 leading-5">
            {{ t('earthHostCityConsent') }}
          </p>
          <p
            v-if="recoveredCorruptCache"
            class="text-warning mt-1.5 text-xs"
          >
            {{ t('earthDatabaseCacheRecovered') }}
          </p>
          <div class="mt-3 flex flex-wrap items-center gap-2">
            <button
              class="btn btn-sm"
              @click="cityPromptHidden = true"
            >
              {{ t('earthHostCityLater') }}
            </button>
            <button
              class="btn btn-primary btn-sm"
              @click="downloadDatabase"
            >
              {{ t('earthDatabaseDownload') }}
            </button>
            <a
              class="link text-xs"
              href="https://db-ip.com/db/lite.php"
              target="_blank"
              rel="noopener noreferrer"
            >
              {{ t('earthDatabaseLearnMore') }}
            </a>
          </div>
        </div>
      </div>

      <div
        v-else-if="databaseStatus === 'downloading'"
        class="pointer-events-none absolute inset-0 flex items-center justify-center p-4"
      >
        <div
          class="bg-base-100/90 pointer-events-auto w-80 max-w-full rounded-xl p-4 text-sm shadow-xl backdrop-blur-md"
        >
          <div class="flex items-center justify-between gap-3">
            <span class="font-semibold">{{ t('earthDatabaseDownloading') }}</span>
            <span class="text-base-content/60 text-xs">{{ downloadProgressLabel }}</span>
          </div>
          <progress
            class="progress progress-primary mt-3 w-full"
            :value="downloadProgress"
            max="100"
          />
          <button
            class="btn btn-ghost btn-sm mt-2"
            @click="cancelDatabaseDownload"
          >
            {{ t('cancel') }}
          </button>
        </div>
      </div>

      <div
        v-else-if="databaseStatus === 'error'"
        class="pointer-events-none absolute inset-0 flex items-center justify-center p-4"
      >
        <div
          class="bg-base-100/90 pointer-events-auto max-w-sm rounded-xl p-4 text-center text-sm shadow-xl backdrop-blur-md"
        >
          <div class="text-error">{{ databaseErrorMessage }}</div>
          <button
            v-if="databaseError !== 'host-offline'"
            class="btn btn-sm mt-3"
            @click="retry"
          >
            {{ t('retry') }}
          </button>
        </div>
      </div>

      <div
        v-else-if="showNoData"
        class="pointer-events-none absolute inset-0 flex items-center justify-center p-4"
      >
        <div class="bg-base-100/75 rounded-xl px-4 py-3 text-sm shadow backdrop-blur-md">
          {{ activeConnections.length ? t('earthNoLocatedConnections') : t('earthNoConnections') }}
        </div>
      </div>

      <div
        class="pointer-events-none absolute inset-0 flex items-center justify-center bg-black/45 p-4 text-center text-sm font-medium text-white transition-opacity duration-300"
        :class="zoomHintVisible ? 'opacity-100' : 'opacity-0'"
        :aria-hidden="!zoomHintVisible"
      >
        {{ t('earthWheelZoomHint', { key: IS_APPLE_DEVICE ? '⌘' : 'Ctrl' }) }}
      </div>
    </div>

    <div class="text-base-content/65 mt-2 flex flex-wrap items-center gap-2 text-xs">
      <span>{{ t('earthHostCityScope') }}</span>
      <button
        v-if="databaseStatus === 'idle' && cityPromptHidden"
        class="btn btn-xs"
        @click="cityPromptHidden = false"
      >
        {{ t('earthDatabaseDownload') }}
      </button>
    </div>

    <Teleport to="body">
      <div
        v-if="hoveredEndpoint"
        class="bg-base-100 border-base-300 pointer-events-none fixed z-[10000] min-w-40 rounded-lg border p-2 text-xs shadow-xl"
        :style="tooltipStyle"
      >
        <div class="font-semibold">
          {{
            [hoveredEndpoint.city, hoveredEndpoint.country].filter(Boolean).join(', ') ||
            t('unknown')
          }}
        </div>
        <div class="text-base-content/65 mt-1">
          {{ t('earthEndpointRole') }}: {{ t(`earthRole_${hoveredEndpoint.role}`) }}
        </div>
        <div class="text-base-content/65">
          {{ t('connectionCount') }}: {{ hoveredEndpoint.connections }}
        </div>
        <div
          v-if="hoveredEndpoint.role === 'destination' && hoveredEndpoint.topHosts.length"
          class="border-base-300 mt-2 border-t pt-1.5"
        >
          <div class="text-base-content/55 mb-1">{{ t('earthTopDownloadedHosts') }}</div>
          <div
            v-for="(item, index) in hoveredEndpoint.topHosts"
            :key="`${item.host}-${index}`"
            class="flex max-w-64 items-center justify-between gap-3 leading-5"
          >
            <span class="min-w-0 truncate font-mono">{{ item.host }}</span>
            <span class="text-base-content/55 shrink-0">{{
              prettyBytesHelper(item.downloaded)
            }}</span>
          </div>
        </div>
      </div>
    </Teleport>
  </div>
</template>

<script setup lang="ts">
import {
  cancelHostCity,
  downloadHostCity,
  fetchHostCityStatus,
  lookupHostCity,
  type HostCityStatus,
} from '@/assembly/host-city'
import { activeConnections } from '@/assembly/connections'
import SegmentedControl from '@/components/common/SegmentedControl.vue'
import SelectInput from '@/components/common/SelectInput.vue'
import { IS_APPLE_DEVICE } from '@/constant'
import { themeColorScheme } from '@/helper/theme'
import { prettyBytesHelper } from '@/helper/utils'
import { earthProjection, earthVisualMode, language, theme } from '@/store/settings'
import {
  ArrowPathIcon,
  ArrowsPointingInIcon,
  ArrowsPointingOutIcon,
  MapPinIcon,
  PauseIcon,
  PlayIcon,
} from '@heroicons/vue/24/outline'
import { useMediaQuery } from '@vueuse/core'
import type { CSSProperties } from 'vue'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { EarthRenderer } from './earth/earth-renderer'
import { ENDPOINT_PALETTE } from './earth/palette'
import { buildEarthRoutes } from './earth/routes'
import type {
  EarthEndpointInfo,
  EarthLocation,
  GeoDatabaseError,
  GeoDatabaseStatus,
} from './earth/types'

const { t } = useI18n()
const canvasRef = ref<HTMLElement>()
const renderer = shallowRef<EarthRenderer>()
const rendererError = ref('')
const databaseStatus = ref<GeoDatabaseStatus>('checking')
const databaseError = ref<GeoDatabaseError>()
const recoveredCorruptCache = ref(false)
const cityPromptHidden = ref(false)
const hostCity = ref<HostCityStatus>()
let cityPollTimer: ReturnType<typeof setTimeout> | null = null
const downloadedBytes = ref(0)
const downloadTotalBytes = ref(0)
const showCityLabels = ref(true)
const rotationPaused = ref(false)
const expanded = ref(false)
const zoomHintVisible = ref(false)
const routeCount = ref(0)
const routesLoading = ref(false)
const hoveredEndpoint = ref<EarthEndpointInfo | null>(null)
const tooltipPosition = ref({ x: 0, y: 0 })
const reducedMotion = useMediaQuery('(prefers-reduced-motion: reduce)')
const locationCache = new Map<string, EarthLocation | null>()
let refreshTimer: ReturnType<typeof setTimeout> | null = null
let refreshRunning = false
let refreshQueued = false
let disposed = false
let zoomHintTimer: ReturnType<typeof setTimeout> | null = null

const INIT_DELAY = 400
const INIT_IDLE_TIMEOUT = 1000
let initTimer: ReturnType<typeof setTimeout> | null = null
let initIdleTimer: ReturnType<typeof setTimeout> | null = null
let initIdleHandle: number | null = null

const isFlatMap = computed(() => earthProjection.value === '2d')
const flatLook = computed(() => isFlatMap.value || earthVisualMode.value === 'flat')

const downloadProgress = computed(() =>
  Math.min(100, (downloadedBytes.value / Math.max(1, downloadTotalBytes.value)) * 100),
)
const downloadProgressLabel = computed(() => {
  const received = prettyBytesHelper(downloadedBytes.value)

  return downloadTotalBytes.value
    ? `${received} / ${prettyBytesHelper(downloadTotalBytes.value)}`
    : received
})
const databaseErrorMessage = computed(() =>
  t(`earthDatabaseError_${databaseError.value ?? 'unknown'}`),
)
const showRetry = computed(
  () =>
    databaseError.value !== 'host-offline' &&
    (databaseStatus.value === 'error' ||
      (databaseStatus.value === 'ready' &&
        routeCount.value === 0 &&
        activeConnections.value.length > 0)),
)
const showNoData = computed(
  () => databaseStatus.value === 'ready' && !routesLoading.value && routeCount.value === 0,
)
const legendItems = computed(() => [
  { color: ENDPOINT_PALETTE.destination, label: t('earthLegendProxied') },
  { color: ENDPOINT_PALETTE.direct, label: t('direct') },
])
const tooltipStyle = computed<CSSProperties>(() => ({
  left: `${Math.min(window.innerWidth - 190, tooltipPosition.value.x + 12)}px`,
  top: `${Math.min(window.innerHeight - 100, tooltipPosition.value.y + 12)}px`,
}))

const lookupLocations = async (ips: string[], locale: string) => {
  const result: Record<string, EarthLocation | null> = {}
  const missing: string[] = []

  for (const ip of ips) {
    if (locationCache.has(ip)) result[ip] = locationCache.get(ip) ?? null
    else missing.push(ip)
  }

  if (missing.length > 0) {
    const locations = await lookupHostCity(missing, locale)

    for (const [ip, location] of Object.entries(locations)) {
      locationCache.set(ip, location)
      result[ip] = location
    }

    while (locationCache.size > 8192) {
      const oldest = locationCache.keys().next().value
      if (oldest === undefined) break
      locationCache.delete(oldest)
    }
  }

  return result
}

const refreshRoutes = async () => {
  if (refreshRunning) {
    refreshQueued = true
    return
  }

  refreshRunning = true

  do {
    refreshQueued = false

    if (databaseStatus.value !== 'ready') {
      routeCount.value = 0
      renderer.value?.setRoutes([])
      continue
    }

    routesLoading.value = true
    const snapshot = activeConnections.value

    try {
      const result = await buildEarthRoutes(
        snapshot,
        '',
        language.value,
        lookupLocations,
        null,
        undefined,
      )

      if (!disposed) {
        routeCount.value = result.routes.length
        if (result.origin) renderer.value?.setInitialLocation(result.origin)
        renderer.value?.setRoutes(result.routes)
      }
    } catch {
      if (!disposed) {
        routeCount.value = 0
        renderer.value?.setRoutes([])
      }
    } finally {
      routesLoading.value = false
    }
  } while (refreshQueued && !disposed)

  refreshRunning = false
}

const scheduleRouteRefresh = () => {
  if (refreshTimer) clearTimeout(refreshTimer)
  refreshTimer = setTimeout(() => {
    refreshTimer = null
    void refreshRoutes()
  }, 150)
}

const refreshHostCity = async () => {
  if (disposed) return
  if (cityPollTimer) clearTimeout(cityPollTimer)
  try {
    const { data } = await fetchHostCityStatus()
    if (disposed) return
    hostCity.value = data
    downloadedBytes.value = data.received
    downloadTotalBytes.value = data.downloadBytes
    databaseStatus.value = data.state === 'missing' ? 'idle' : data.state
    if (data.state === 'error') {
      databaseError.value =
        data.reason === 'storage'
          ? 'storage'
          : data.reason === 'decompress'
            ? 'decompress'
            : data.reason === 'integrity' || data.reason === 'invalid'
              ? 'invalid'
              : data.reason === 'timeout'
                ? 'host-timeout'
                : 'network'
    } else {
      databaseError.value = undefined
    }
    if (data.state === 'ready') scheduleRouteRefresh()
    if (data.state === 'downloading') cityPollTimer = setTimeout(() => void refreshHostCity(), 500)
  } catch {
    if (!disposed) {
      databaseStatus.value = 'error'
      databaseError.value = 'host-offline'
    }
  }
}

const downloadDatabase = async () => {
  if (!hostCity.value || databaseStatus.value === 'downloading') return
  cityPromptHidden.value = false
  databaseStatus.value = 'downloading'
  databaseError.value = undefined
  cityPollTimer = setTimeout(() => void refreshHostCity(), 500)
  try {
    await downloadHostCity(hostCity.value.release)
  } catch {
    /* status gives the bounded failure reason */
  }
  await refreshHostCity()
}

const cancelDatabaseDownload = async () => {
  try {
    await cancelHostCity()
  } catch {
    /* session loss is handled by the host */
  }
  await refreshHostCity()
}

const retry = () => {
  if (databaseStatus.value === 'error') void downloadDatabase()
  if (databaseStatus.value === 'ready') scheduleRouteRefresh()
}

const handleEndpointHover = (info: EarthEndpointInfo | null, x?: number, y?: number) => {
  hoveredEndpoint.value = info
  if (x != null && y != null) tooltipPosition.value = { x, y }
}

const toggleRotation = () => {
  rotationPaused.value = !rotationPaused.value
  renderer.value?.setAutoRotation(!rotationPaused.value)
}

const toggleCityLabels = () => {
  showCityLabels.value = !showCityLabels.value
  renderer.value?.setCityLabelsVisible(showCityLabels.value)
}

const ZOOM_HINT_DURATION = 1200

const handleWheelCapture = (event: WheelEvent) => {
  if (expanded.value) return
  if (event.ctrlKey || event.metaKey) {
    event.preventDefault()
    if (zoomHintTimer) clearTimeout(zoomHintTimer)
    zoomHintTimer = null
    zoomHintVisible.value = false
    return
  }
  if (!renderer.value) return
  event.stopPropagation()
  zoomHintVisible.value = true
  if (zoomHintTimer) clearTimeout(zoomHintTimer)
  zoomHintTimer = setTimeout(() => {
    zoomHintVisible.value = false
    zoomHintTimer = null
  }, ZOOM_HINT_DURATION)
}

const handleKeydown = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && expanded.value) expanded.value = false
}

watch(activeConnections, scheduleRouteRefresh)
watch(language, () => {
  locationCache.clear()
  scheduleRouteRefresh()
})
watch(reducedMotion, (value) => renderer.value?.setReducedMotion(value))
watch(earthProjection, (value) => renderer.value?.setProjection(value))
watch(earthVisualMode, (value) => renderer.value?.setVisualMode(value))
watch(
  theme,
  async () => {
    await nextTick()
    renderer.value?.setColorScheme(themeColorScheme.value)
  },
  { flush: 'post' },
)

const initialize = async () => {
  if (disposed) return

  void refreshHostCity()

  await nextTick()

  try {
    const { createEarthRenderer } = await import('./earth/earth-renderer')

    if (!canvasRef.value || disposed) return
    const createdRenderer = await createEarthRenderer(canvasRef.value, {
      reducedMotion: reducedMotion.value,
      projection: earthProjection.value,
      visualMode: earthVisualMode.value,
      colorScheme: themeColorScheme.value,
      onEndpointHover: handleEndpointHover,
    })

    if (disposed) {
      createdRenderer.dispose()
      return
    }

    renderer.value = createdRenderer
    createdRenderer.setAutoRotation(!rotationPaused.value)
    createdRenderer.setCityLabelsVisible(showCityLabels.value)
    scheduleRouteRefresh()
  } catch {
    canvasRef.value?.replaceChildren()
    rendererError.value = t('earthRendererError')
  }
}

const scheduleInitialization = () => {
  initTimer = setTimeout(() => {
    initTimer = null

    if (typeof requestIdleCallback === 'function') {
      initIdleHandle = requestIdleCallback(
        () => {
          initIdleHandle = null
          void initialize()
        },
        { timeout: INIT_IDLE_TIMEOUT },
      )
    } else {
      initIdleTimer = setTimeout(() => {
        initIdleTimer = null
        void initialize()
      })
    }
  }, INIT_DELAY)
}

onMounted(() => {
  window.addEventListener('keydown', handleKeydown)
  scheduleInitialization()
})

onBeforeUnmount(() => {
  disposed = true
  window.removeEventListener('keydown', handleKeydown)
  if (refreshTimer) clearTimeout(refreshTimer)
  if (cityPollTimer) clearTimeout(cityPollTimer)
  if (zoomHintTimer) clearTimeout(zoomHintTimer)
  if (initTimer) clearTimeout(initTimer)
  if (initIdleTimer) clearTimeout(initIdleTimer)
  if (initIdleHandle !== null) cancelIdleCallback(initIdleHandle)
  renderer.value?.dispose()
  renderer.value = undefined
  locationCache.clear()
})
</script>

<style scoped>
.earth-globe-card--expanded {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: flex;
  flex-direction: column;
  border-radius: 0;
}

@media (min-width: 769px) {
  :global(.home-page.sidebar-expanded) .earth-globe-card--expanded {
    left: 16rem;
  }

  :global(.home-page.sidebar-collapsed) .earth-globe-card--expanded {
    left: 4.5rem;
  }
}
</style>
