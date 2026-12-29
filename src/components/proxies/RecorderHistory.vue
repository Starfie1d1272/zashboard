<template>
  <section class="space-y-3">
    <div
      v-if="status !== 'ready'"
      class="flex flex-wrap items-center justify-between gap-2"
    >
      <span class="text-sm font-medium">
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
        @click="showPair = true"
      >
        {{ $t('runtimeEnable') }}
      </button>
    </div>

    <p
      v-if="error"
      class="text-error text-xs"
      role="alert"
    >
      {{ $t(errorLabel) }}
    </p>
    <p
      v-if="!connection && !showPair"
      class="text-base-content/65 text-xs"
    >
      {{ $t('runtimeIntro') }}
    </p>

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
      v-if="overview && status === 'ready'"
      :overview="overview"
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
import { activeBackend, activeBackendHistoryBinding } from '@/store/setup'
import { computed, ref, watch } from 'vue'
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

const requiresPairing = computed(
  () => error.value === 'backend-mismatch' || error.value === 'unauthorized',
)

const statusLabel = computed(() => {
  if (status.value === 'update') return 'runtimeOverviewUpdate'
  if (status.value === 'ready') return 'runtimeRecorderConnected'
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

const load = async () => {
  const recorder = connection.value
  const request = ++epoch
  if (!props.open || !recorder) return
  busy.value = true
  error.value = undefined
  overview.value = undefined
  try {
    const capability = await verifyActiveRecorder(recorder)
    if (request !== epoch) return
    if (!capability.overview) {
      status.value = 'update'
      scheduleRecorderReceipts()
      return
    }
    const result = await readRecorderOverview(recorder)
    if (request !== epoch) return
    overview.value = result
    status.value = 'ready'
    scheduleRecorderReceipts()
  } catch (cause) {
    if (request !== epoch) return
    status.value = 'unavailable'
    error.value = cause instanceof RecorderError ? cause.kind : 'invalid'
  } finally {
    if (request === epoch) busy.value = false
  }
}
const reset = () => {
  epoch++
  status.value = 'idle'
  busy.value = false
  overview.value = undefined
  error.value = undefined
  pairText.value = ''
  showPair.value = Boolean(pendingRecorderGrant.value)
}
watch(
  [() => props.open, activeBackendHistoryBinding, connection],
  () => {
    reset()
    if (props.open && connection.value) void load()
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
