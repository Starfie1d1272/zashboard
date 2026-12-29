<template>
  <section class="space-y-3">
    <div
      v-if="status !== 'ready' && !overview"
      class="flex flex-wrap items-center justify-between gap-2"
    >
      <span
        class="flex items-center gap-1.5 text-sm font-medium"
        :class="error ? 'text-error' : 'text-base-content/75'"
        :role="error ? 'alert' : 'status'"
      >
        <component
          :is="
            error ? ExclamationCircleIcon : status === 'update' ? ArrowPathIcon : MinusCircleIcon
          "
          class="size-4"
          aria-hidden="true"
        />
        {{ $t(statusLabel) }}
      </span>
      <button
        v-if="connection && !showPair && status !== 'update'"
        class="btn btn-xs"
        type="button"
        :disabled="busy"
        @click="requiresPairing ? (showPair = true) : load()"
      >
        {{ $t(requiresPairing ? 'runtimeReconnect' : 'refresh') }}
      </button>
      <button
        v-else-if="!connection && !showPair"
        class="btn btn-xs"
        type="button"
        :disabled="!activeBackend || recorderBindingsLoading"
        :title="$t('runtimeIntro')"
        :aria-description="$t('runtimeIntro')"
        @click="showPair = true"
      >
        {{ $t('runtimeEnable') }}
      </button>
    </div>

    <form
      v-if="showPair"
      class="space-y-2"
      @submit.prevent="pair"
    >
      <p
        v-if="pendingRecorderGrant"
        class="text-base-content/65 text-xs break-all"
      >
        {{ $t('runtimeGrantFrom', { recorder: pendingRecorderGrant.baseUrl }) }}
      </p>
      <template v-else>
        <p class="text-base-content/65 text-xs">
          {{ $t('runtimeInstallHint') }}
        </p>
        <a
          class="link text-xs"
          :href="runtimeHistoryInstallUrl"
          target="_blank"
          rel="noopener noreferrer"
          >{{ $t('runtimeInstall') }}</a
        >
        <input
          v-model="pairText"
          :aria-label="$t('runtimePairing')"
          :placeholder="$t('runtimePairing')"
          class="input input-sm w-full"
          type="password"
          autocomplete="off"
          maxlength="12000"
        />
      </template>
      <p
        v-if="!activeBackend"
        class="text-base-content/65 text-xs"
      >
        {{ $t('runtimeChooseBackend') }}
      </p>
      <div class="flex flex-wrap gap-2">
        <button
          type="submit"
          class="btn btn-sm"
          :disabled="
            !activeBackend ||
            recorderBindingsLoading ||
            busy ||
            (!pendingRecorderGrant && !pairText.trim())
          "
        >
          {{ $t('runtimeConnect') }}
        </button>
        <button
          type="button"
          class="btn btn-ghost btn-sm"
          :disabled="busy"
          @click="cancelPair"
        >
          {{ $t('cancel') }}
        </button>
      </div>
    </form>

    <a
      v-if="status === 'update'"
      class="link text-xs"
      :href="runtimeHistoryInstallUrl"
      target="_blank"
      rel="noopener noreferrer"
      >{{ $t('runtimeInstall') }}</a
    >
    <p
      v-if="busy && !overview"
      class="loading loading-spinner loading-sm"
      role="status"
    />
    <RuntimeOverview
      v-if="overview"
      :overview="overview"
      :stale="status !== 'ready'"
    />
  </section>
</template>
<script setup lang="ts">
import {
  activeRecorder,
  connectRecorder,
  pendingRecorderGrant,
  recorderBindingsLoading,
  recorderBindingsError,
  verifyActiveRecorder,
  readRecorderOverview,
  RecorderError,
  type RecorderErrorKind,
  type RecorderOverview,
  runtimeHistoryInstallUrl,
} from '@/assembly/runtime-history-recorder'
import { scheduleRecorderReceipts } from '@/store/proxy-operation-history'
import { ArrowPathIcon, ExclamationCircleIcon, MinusCircleIcon } from '@heroicons/vue/24/outline'
import { activeBackend, activeBackendHistoryBinding } from '@/store/setup'
import { computed, onUnmounted, ref, watch } from 'vue'
import RuntimeOverview from './RuntimeOverview.vue'

const props = defineProps<{ open: boolean }>()
const connection = activeRecorder
const status = ref<'idle' | 'ready' | 'unavailable' | 'update'>('idle')
const busy = ref(false)
const error = ref<RecorderErrorKind>()
const overview = ref<RecorderOverview>()
const showPair = ref(false)
const pairText = ref('')
let epoch = 0
const refreshInterval = 120_000
let refreshTimer: ReturnType<typeof setInterval> | undefined
let lastAttempt = 0
let activeOverviewRequest: AbortController | undefined

const requiresPairing = computed(
  () => error.value === 'backend-mismatch' || error.value === 'unauthorized',
)

const statusLabel = computed(() => {
  if (status.value === 'update') return 'runtimeOverviewUpdate'
  if (status.value === 'ready') return 'runtimeRecorderConnected'
  if (error.value) return errorLabel.value
  if (status.value === 'unavailable') return 'runtimeRecorderUnavailable'
  if (recorderBindingsError.value) return 'runtimeRecorderStorageError'
  if (busy.value || recorderBindingsLoading.value || connection.value)
    return 'runtimeRecorderChecking'
  return 'runtimeRecorderAbsent'
})
const errorLabel = computed(() => {
  if (error.value === 'backend-mismatch') return 'runtimeBackendMismatch'
  if (error.value === 'unauthorized') return 'runtimeAuthorizationFailed'
  if (error.value === 'storage') return 'runtimeRecorderStorageError'
  if (error.value === 'invalid') return 'runtimeInvalidPairing'
  return 'runtimeRecorderUnreachable'
})

const load = async (refresh = false) => {
  const recorder = connection.value
  if (!props.open || !recorder || (refresh && (busy.value || showPair.value))) return
  const request = ++epoch
  lastAttempt = Date.now()
  busy.value = true
  error.value = undefined
  if (!refresh) overview.value = undefined
  try {
    const capability = await verifyActiveRecorder(recorder)
    if (request !== epoch) return
    if (!capability.overview) {
      status.value = 'update'
      overview.value = undefined
      scheduleRecorderReceipts()
      return
    }
    activeOverviewRequest = new AbortController()
    const result = await readRecorderOverview(recorder, activeOverviewRequest.signal)
    if (request !== epoch) return
    overview.value = result
    status.value = 'ready'
    scheduleRecorderReceipts()
  } catch (cause) {
    if (request !== epoch) return
    status.value = 'unavailable'
    error.value = cause instanceof RecorderError ? cause.kind : 'invalid'
    if (requiresPairing.value || error.value === 'storage') overview.value = undefined
  } finally {
    if (request === epoch) {
      busy.value = false
      activeOverviewRequest = undefined
    }
  }
}
const reset = () => {
  epoch++
  activeOverviewRequest?.abort()
  activeOverviewRequest = undefined
  lastAttempt = 0
  status.value = 'idle'
  busy.value = false
  overview.value = undefined
  error.value = undefined
  pairText.value = ''
  showPair.value = Boolean(pendingRecorderGrant.value)
}
const refreshIfVisible = () => {
  if (
    props.open &&
    connection.value &&
    !showPair.value &&
    !requiresPairing.value &&
    status.value !== 'update' &&
    document.visibilityState === 'visible' &&
    !busy.value &&
    Date.now() - lastAttempt >= refreshInterval
  )
    void load(true)
}
const syncTimer = () => {
  if (refreshTimer !== undefined) clearInterval(refreshTimer)
  refreshTimer = undefined
  if (props.open && document.visibilityState === 'visible') {
    refreshTimer = setInterval(refreshIfVisible, refreshInterval)
  }
}
const onVisibility = () => {
  syncTimer()
  refreshIfVisible()
}
document.addEventListener('visibilitychange', onVisibility)
onUnmounted(() => {
  epoch++
  activeOverviewRequest?.abort()
  if (refreshTimer !== undefined) clearInterval(refreshTimer)
  document.removeEventListener('visibilitychange', onVisibility)
})
watch(
  [() => props.open, activeBackendHistoryBinding, connection],
  () => {
    reset()
    if (props.open && connection.value) void load()
    syncTimer()
  },
  { immediate: true },
)
watch(pendingRecorderGrant, (grant) => {
  if (grant) showPair.value = true
})
const pair = async () => {
  const request = ++epoch
  busy.value = true
  error.value = undefined
  try {
    await connectRecorder(pendingRecorderGrant.value ?? pairText.value.trim())
    if (request !== epoch) return
    showPair.value = false
    pairText.value = ''
    await load()
  } catch (cause) {
    if (request === epoch) error.value = cause instanceof RecorderError ? cause.kind : 'invalid'
  } finally {
    if (request === epoch) busy.value = false
  }
}
const cancelPair = () => {
  pendingRecorderGrant.value = undefined
  pairText.value = ''
  showPair.value = false
  error.value = undefined
}
</script>
