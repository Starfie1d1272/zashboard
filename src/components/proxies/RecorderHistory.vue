<template>
  <section class="border-base-content/10 space-y-2 border-b pb-3">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <span class="text-sm font-medium">
        {{ $t(statusLabel) }}
      </span>
      <div
        v-if="connection && status === 'ready'"
        class="join"
      >
        <button
          type="button"
          class="btn join-item btn-xs"
          :aria-pressed="mode === 'device'"
          :class="{ 'btn-active': mode === 'device' }"
          @click="mode = 'device'"
        >
          {{ $t('runtimeDeviceHistory') }}
        </button>
        <button
          type="button"
          class="btn join-item btn-xs"
          :aria-pressed="mode === 'browser'"
          :class="{ 'btn-active': mode === 'browser' }"
          @click="mode = 'browser'"
        >
          {{ $t('runtimeBrowserHistory') }}
        </button>
      </div>
      <button
        v-else-if="connection && !showPair"
        class="btn btn-xs"
        type="button"
        :disabled="busy"
        @click="requiresPairing ? (showPair = true) : load()"
      >
        {{ $t(requiresPairing ? 'runtimeReconnect' : 'refresh') }}
      </button>
      <button
        v-else-if="!showPair"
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
          :disabled="!activeBackend || recorderBindingsLoading || busy || (!pendingRecorderGrant && !pairText.trim())"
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

    <div
      v-if="deviceVisible"
      class="space-y-2"
    >
      <div class="flex flex-wrap items-center gap-2 text-xs">
        <select
          v-model="rangeHours"
          class="select select-xs min-w-0"
          :aria-label="$t('runtimeTimeRange')"
        >
          <option value="24">24h</option>
          <option value="168">7d</option>
          <option value="720">30d</option>
          <option value="0">{{ $t('runtimeAll') }}</option>
        </select>
        <select
          v-model="kind"
          class="select select-xs min-w-0"
          :aria-label="$t('runtimeEventType')"
        >
          <option value="">{{ $t('runtimeAll') }}</option>
          <option
            v-for="item in recorderEventKinds"
            :key="item"
            :value="item"
          >
            {{ $t('runtimeEvent.' + item) }}
          </option>
        </select>
        <select
          v-model="source"
          class="select select-xs min-w-0"
          :aria-label="$t('runtimeSourceFilter')"
        >
          <option value="">{{ $t('runtimeAll') }}</option>
          <option
            v-for="item in recorderSources"
            :key="item"
            :value="item"
          >
            {{ $t('runtimeSource.' + item) }}
          </option>
        </select>
        <input
          v-model.lazy="group"
          :placeholder="$t('runtimeGroupFilter')"
          :aria-label="$t('runtimeGroupFilter')"
          class="input input-xs min-w-0 flex-1"
          maxlength="240"
        />
      </div>

      <p
        v-if="page"
        class="text-base-content/60 text-xs break-words"
      >
        {{
          $t('runtimeCoverage', {
            last: formatTime(page.coverage.lastPollAt),
            interval: page.coverage.intervalSeconds,
          })
        }}
        <span v-if="collector"> · {{ collector }}</span>
      </p>
      <div
        v-if="page"
        class="flex flex-wrap gap-1"
      >
        <span
          v-for="(stream, name) in page.coverage.streams"
          :key="name"
          :title="stream.reason"
          class="badge badge-xs"
          :class="{
            'badge-error': stream.state === 'error',
            'badge-success': stream.state === 'ok',
          }"
        >
          {{ name }} · {{ $t('runtimeStream.' + stream.state) }}
        </span>
      </div>
      <p
        v-if="busy && !events.length"
        class="loading loading-spinner loading-sm"
        role="status"
      />
      <p
        v-else-if="!events.length"
        class="text-base-content/60 py-5 text-center text-xs"
      >
        {{ $t('runtimeNoObservations') }}
      </p>
      <ul
        v-else
        class="divide-base-content/10 divide-y text-xs"
      >
        <li
          v-for="event in events"
          :key="event.id"
          class="py-2"
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-2">
              <span
                class="badge badge-sm"
                :class="{ 'badge-ghost': event.kind === 'coverage' }"
                >{{ $t('runtimeEvent.' + event.kind) }}</span
              >
              <span class="font-medium break-all">{{ titleFor(event) }}</span>
            </div>
            <time
              :datetime="event.observedAt"
              class="text-base-content/60"
              >{{ formatTime(event.observedAt) }}</time
            >
          </div>
          <p
            v-if="summaryFor(event)"
            class="text-base-content/70 mt-1 break-all"
          >
            {{ summaryFor(event) }}
          </p>
          <details class="text-base-content/70 mt-1">
            <summary class="cursor-pointer">
              {{ $t('runtimeEvidence') }} · {{ $t('runtimeSource.' + event.source) }}
            </summary>
            <p v-if="event.at !== event.observedAt">
              {{ $t('runtimeEventTime', { time: formatTime(event.at) }) }}
            </p>
            <pre
              class="bg-base-200 mt-1 max-h-48 max-w-full overflow-auto rounded p-2 text-[11px] break-all whitespace-pre-wrap"
              >{{ JSON.stringify(event.data, null, 2) }}</pre>
          </details>
        </li>
      </ul>
      <div class="flex flex-wrap gap-2">
        <button
          v-if="page?.nextCursor"
          class="btn btn-xs"
          type="button"
          :disabled="busy"
          @click="load(page.nextCursor)"
        >
          {{ $t('proxyOperationHistoryOlder') }}
        </button>
        <button
          class="btn btn-ghost btn-xs"
          type="button"
          :disabled="busy"
          @click="load()"
        >
          {{ $t('refresh') }}
        </button>
      </div>
      <p class="text-base-content/60 text-xs">{{ $t('runtimeRecorderManaged') }}</p>
    </div>

    <button
      v-if="connection"
      type="button"
      :disabled="busy"
      class="btn btn-ghost btn-xs"
      @click="disconnect"
    >
      {{ $t('runtimeDisconnect') }}
    </button>
  </section>
</template>

<script setup lang="ts">
import {
  activeRecorder,
  connectRecorder,
  forgetActiveRecorder,
  pendingRecorderGrant,
  recorderBindingsLoading,
  recorderBindingsError,
  verifyActiveRecorder,
  readRecorderHistory,
  RecorderError,
  type RecorderErrorKind,
  type RecorderEvent,
  type RecorderEventKind,
  recorderEventKinds,
  type RecorderHistoryPage,
  runtimeHistoryInstallUrl,
  type RecorderSource,
  recorderSources,
} from '@/assembly/runtime-history-recorder'
import { scheduleRecorderReceipts } from '@/store/proxy-operation-history'
import { activeBackend, activeBackendHistoryBinding } from '@/store/setup'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'

const props = defineProps<{ open: boolean }>()
const emit = defineEmits<{ device: [value: boolean] }>()
const { t } = useI18n()
const connection = activeRecorder
const mode = ref<'device' | 'browser'>('device')
const status = ref<'idle' | 'ready' | 'unavailable'>('idle')
const busy = ref(false)
const error = ref<RecorderErrorKind>()
const page = ref<RecorderHistoryPage>()
const collector = ref('')
const events = ref<RecorderEvent[]>([])
const showPair = ref(false)
const pairText = ref('')
const rangeHours = ref('24')
const kind = ref<RecorderEventKind | ''>('')
const source = ref<RecorderSource | ''>('')
const group = ref('')
let epoch = 0
let scopedRange: { from?: string; to: string } | undefined

const deviceVisible = computed(
  () => props.open && status.value === 'ready' && mode.value === 'device',
)
watch(deviceVisible, (visible) => emit('device', visible), { immediate: true })

const requiresPairing = computed(
  () => error.value === 'backend-mismatch' || error.value === 'unauthorized',
)

const statusLabel = computed(() => {
  if (status.value === 'ready') return 'runtimeRecorderConnected'
  if (status.value === 'unavailable') return 'runtimeRecorderUnavailable'
  if (recorderBindingsError.value) return 'runtimeRecorderStorageError'
  if (busy.value || recorderBindingsLoading.value || connection.value) return 'runtimeRecorderChecking'
  return 'runtimeRecorderAbsent'
})
const errorLabel = computed(() => {
  if (error.value === 'backend-mismatch') return 'runtimeBackendMismatch'
  if (error.value === 'unauthorized') return 'runtimeAuthorizationFailed'
  if (error.value === 'storage') return 'runtimeRecorderStorageError'
  if (error.value === 'invalid') return 'runtimeInvalidPairing'
  return 'runtimeRecorderUnreachable'
})

const load = async (cursor?: string) => {
  const recorder = connection.value
  const request = ++epoch
  if (!props.open || !recorder) return
  if (!cursor) {
    const now = Date.now()
    scopedRange = {
      from: Number(rangeHours.value)
        ? new Date(now - Number(rangeHours.value) * 3600_000).toISOString()
        : undefined,
      to: new Date(now).toISOString(),
    }
    events.value = []
  }
  busy.value = true
  error.value = undefined
  try {
    const capability = !cursor ? await verifyActiveRecorder(recorder) : undefined
    if (request !== epoch) return
    const result = await readRecorderHistory(recorder, {
      ...scopedRange,
      kind: kind.value || undefined,
      source: source.value || undefined,
      group: group.value.trim() || undefined,
      cursor,
    })
    if (request !== epoch) return
    collector.value = capability?.collector ?? collector.value
    if (cursor) {
      const retained = new Set(events.value.map(({ id }) => id))
      events.value.push(...result.events.filter(({ id }) => !retained.has(id)))
    } else {
      events.value = result.events
    }
    page.value = result
    status.value = 'ready'
    scheduleRecorderReceipts()
  } catch (cause) {
    if (request !== epoch) return
    if (!cursor) status.value = 'unavailable'
    error.value = cause instanceof RecorderError ? cause.kind : 'invalid'
  } finally {
    if (request === epoch) busy.value = false
  }
}

const reset = () => {
  epoch++
  status.value = 'idle'
  mode.value = 'device'
  busy.value = false
  events.value = []
  page.value = undefined
  error.value = undefined
  collector.value = ''
  group.value = ''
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
watch([rangeHours, kind, source, group], () => {
  if (deviceVisible.value) void load()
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
    mode.value = 'device'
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
const disconnect = async () => {
  try {
    await forgetActiveRecorder()
    reset()
  } catch {
    error.value = 'storage'
  }
}

const formatTime = (value?: string) => {
  if (!value) return '—'
  const timestamp = Date.parse(value)
  return Number.isFinite(timestamp) ? new Date(timestamp).toLocaleString() : '—'
}
const stringValue = (value: unknown) => (typeof value === 'string' ? value : '')
const titleFor = (event: RecorderEvent) =>
  stringValue(event.data.group) ||
  stringValue(event.data.node) ||
  stringValue(event.data.provider) ||
  stringValue(event.data.host) ||
  stringValue(event.data.destinationIP) ||
  stringValue(event.data.stream)

const summaryFor = (event: RecorderEvent) => {
  if (event.kind === 'operation') {
    const data = event.data
    const outcome = stringValue(data.outcome)
    const operation = data.action === 'unpin' ? t('runtimeUnpin') : stringValue(data.requested)
    const receipt = ['accepted', 'rejected', 'unknown'].includes(outcome)
      ? t('proxyOperationOutcome.' + outcome)
      : ''
    return [operation, receipt].filter(Boolean).join(' · ')
  }
  if (event.kind === 'group') return stringValue(event.data.now)
  if (event.kind === 'health') {
    const delay =
      typeof event.data.delayMs === 'number' && event.data.success === true
        ? event.data.delayMs + ' ms'
        : event.data.success === false
          ? t('testFailed')
          : t('runtimeStream.unknown')
    return [stringValue(event.data.target) || t('runtimeUnknownTarget'), delay].join(' · ')
  }
  if (event.kind === 'connection' && Array.isArray(event.data.chains)) {
    return event.data.chains.filter((name): name is string => typeof name === 'string').join(' → ')
  }
  if (event.kind === 'coverage') {
    const state = stringValue(event.data.state)
    return ['ok', 'error', 'disabled', 'unknown'].includes(state) ? t('runtimeStream.' + state) : ''
  }
  return ''
}
</script>
