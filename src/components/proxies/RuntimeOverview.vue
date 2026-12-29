<template>
  <div
    class="space-y-4"
    data-runtime-overview
  >
    <div class="flex items-start justify-between gap-3">
      <div class="min-w-0">
        <p
          class="text-base-content/70 text-xs"
          :title="$t('runtimeOverviewScope')"
        >
          {{ $t('runtimeOverviewRecent') }}
        </p>
        <div class="mt-1 flex flex-wrap items-baseline gap-x-2 gap-y-1">
          <span class="text-4xl font-semibold tabular-nums">{{
            overview.current.total ? overview.current.passed : '—'
          }}</span>
          <span
            v-if="overview.current.total"
            class="text-base-content/55 text-xl tabular-nums"
            >/ {{ overview.current.total }}</span
          >
          <span
            v-if="displayChange"
            class="inline-flex items-center gap-0.5 text-xs font-medium tabular-nums"
            :class="displayChange > 0 ? 'text-success' : 'text-error'"
            :title="changeLabel"
            :aria-label="changeLabel"
            role="img"
            :data-probe-change="displayChange > 0 ? 'rising' : 'falling'"
          >
            <component
              :is="displayChange > 0 ? ArrowUpIcon : ArrowDownIcon"
              class="size-3.5"
              aria-hidden="true"
            />
            {{ Math.abs(displayChange).toFixed(1) }} pp
          </span>
          <span
            v-else-if="overview.current.incomplete"
            class="text-warning inline-flex items-center gap-1 text-xs"
          >
            <ExclamationTriangleIcon
              class="size-4"
              aria-hidden="true"
            />
            {{ $t('runtimeOverviewIncomplete') }}
          </span>
          <span
            v-else-if="!overview.current.total"
            class="text-base-content/65 inline-flex items-center gap-1 text-xs"
          >
            <MinusCircleIcon
              class="size-4"
              aria-hidden="true"
            />
            {{ $t('runtimeOverviewProbe.unknown') }}
          </span>
        </div>
      </div>
      <div
        class="text-base-content/65 flex shrink-0 items-center gap-1 text-xs tabular-nums"
        :class="{ 'text-warning': stale }"
        :title="$t('runtimeOverviewUpdated', { time: formatTime(overview.asOf) })"
      >
        <ExclamationCircleIcon
          v-if="stale"
          class="size-4"
          aria-hidden="true"
        />
        <ClockIcon
          v-else
          class="size-4"
          aria-hidden="true"
        />
        <span v-if="stale">{{ $t('runtimeOverviewStale') }} · </span>
        {{ formatTime(overview.asOf) }}
      </div>
    </div>
    <div class="space-y-1.5">
      <span class="text-sm font-medium">{{ $t('runtimeOverviewTrend') }}</span>
      <svg
        class="bg-base-200/45 h-20 w-full rounded-lg"
        viewBox="0 0 288 60"
        preserveAspectRatio="none"
        role="img"
        :aria-label="$t('runtimeOverviewTrend') + ' · ' + $t('runtimeOverview5m')"
      >
        <title>{{ $t('runtimeOverview5m') }}</title>
        <path
          d="M0 10H288 M0 30H288 M0 50H288"
          stroke="currentColor"
          stroke-opacity=".08"
          fill="none"
        />
        <g
          v-for="point in chart"
          :key="point.index"
        >
          <line
            v-if="point.previous"
            :x1="point.index - 0.5"
            :x2="point.index + 0.5"
            :y1="point.previous.y"
            :y2="point.y"
            :stroke="point.color"
            stroke-width="1.6"
            vector-effect="non-scaling-stroke"
          />
          <circle
            v-else-if="point.y !== undefined"
            :cx="point.index + 0.5"
            :cy="point.y"
            r=".65"
            :fill="point.color"
            :opacity="point.incomplete ? 0.35 : 1"
          />
          <line
            v-else
            :x1="point.index"
            :x2="point.index + 1"
            y1="55"
            y2="55"
            stroke="currentColor"
            stroke-opacity=".25"
            stroke-width="1.5"
            stroke-dasharray=".45 .55"
          />
        </g>
      </svg>
      <div class="text-base-content/55 flex justify-between text-xs tabular-nums">
        <span>{{ formatDate(overview.trend[0]?.from) }}</span>
        <span>{{ formatDate(overview.asOf) }}</span>
      </div>
    </div>
    <div class="border-base-content/10 grid grid-cols-2 gap-3 border-t pt-3">
      <div
        class="min-w-0"
        :title="$t('runtimeOverviewMedianDetail')"
      >
        <p class="text-base-content/70 text-xs">{{ $t('runtimeOverviewMedian') }}</p>
        <p class="mt-1 text-lg font-medium tabular-nums">
          {{ overview.medianMs ?? '—' }}
          <span
            v-if="overview.medianMs !== null"
            class="text-xs"
            >ms</span
          >
        </p>
      </div>
      <div class="min-w-0">
        <p class="text-base-content/70 text-xs">{{ $t('runtimeOverviewRecording') }}</p>
        <div
          class="mt-1 flex items-center gap-1.5 text-sm font-medium"
          :class="recordingTone"
          :data-recording="recordingState"
          :title="recordingLabel"
          :aria-label="recordingLabel"
          role="img"
        >
          <component
            :is="recordingIcon"
            class="size-5"
            aria-hidden="true"
          />
          <span v-if="!stale && !['recording', 'recovered'].includes(recordingState)">
            {{ recordingLabel }}
          </span>
        </div>
      </div>
    </div>
    <div
      v-if="streamIssues.length"
      class="flex flex-wrap gap-x-3 gap-y-1"
      data-stream-issues
    >
      <span
        v-for="issue in streamIssues"
        :key="issue.name"
        class="inline-flex items-center gap-1 text-xs font-medium"
        :class="issue.state === 'error' ? 'text-error' : 'text-warning'"
        :aria-label="
          $t('runtimeOverviewStream.' + issue.name) + ' · ' + $t('runtimeStream.' + issue.state)
        "
        :title="
          $t('runtimeOverviewStream.' + issue.name) + ' · ' + $t('runtimeStream.' + issue.state)
        "
        role="img"
      >
        <component
          :is="issue.state === 'error' ? XCircleIcon : ExclamationTriangleIcon"
          class="size-4"
          aria-hidden="true"
        />
        {{ $t('runtimeOverviewStream.' + issue.name) }}
      </span>
    </div>
  </div>
</template>
<script setup lang="ts">
import type { RecorderOverview } from '@/assembly/runtime-history-recorder'
import {
  ArrowDownIcon,
  ArrowPathIcon,
  ArrowUpIcon,
  CheckCircleIcon,
  ClockIcon,
  ExclamationCircleIcon,
  ExclamationTriangleIcon,
  MinusCircleIcon,
  PauseCircleIcon,
  XCircleIcon,
} from '@heroicons/vue/24/outline'
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'

const { t } = useI18n()
const props = defineProps<{ overview: RecorderOverview; stale?: boolean }>()
const streams = ['version', 'proxies', 'providers', 'connections'] as const
// Compare observed proportions only when adjacent evidence is complete and
// equally sized, never infer a change from missing samples.
const changePercent = computed(() => {
  const current = props.overview.current
  const previous = props.overview.trend.at(-2)
  if (
    props.stale ||
    !previous ||
    !current.total ||
    current.incomplete ||
    previous.incomplete ||
    current.total !== previous.total
  )
    return undefined
  return ((current.passed - previous.passed) / current.total) * 100
})
const displayChange = computed(() =>
  Math.abs(changePercent.value ?? 0) >= 5 ? changePercent.value : undefined,
)
const changeLabel = computed(() =>
  t('runtimeOverviewProbe.' + ((displayChange.value ?? 0) > 0 ? 'rising' : 'falling'), {
    delta: Math.abs(displayChange.value ?? 0).toFixed(1),
  }),
)
const recordingState = computed(() => (props.stale ? 'stale' : props.overview.coverage.recording))
const recordingLabel = computed(() =>
  t(props.stale ? 'runtimeOverviewStale' : 'runtimeOverviewState.' + recordingState.value),
)
const recordingIcon = computed(() => {
  switch (recordingState.value) {
    case 'recording':
      return CheckCircleIcon
    case 'recovered':
      return ArrowPathIcon
    case 'gap':
      return PauseCircleIcon
    case 'storage_error':
      return XCircleIcon
    default:
      return ExclamationCircleIcon
  }
})
const recordingTone = computed(() =>
  props.stale
    ? 'text-base-content/50'
    : ['recording', 'recovered'].includes(recordingState.value)
      ? 'text-success'
      : recordingState.value === 'storage_error'
        ? 'text-error'
        : 'text-warning',
)
const streamIssues = computed(() =>
  props.stale
    ? []
    : streams.flatMap((name) => {
        const state = props.overview.coverage.streams[name]?.state
        return state === 'error' || state === 'partial' ? [{ name, state }] : []
      }),
)
const formatTime = (value?: string) =>
  value
    ? new Date(value).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false })
    : '—'
const formatDate = (value?: string) =>
  value
    ? new Date(value).toLocaleString([], {
        month: 'numeric',
        day: 'numeric',
        hour: '2-digit',
        minute: '2-digit',
        hour12: false,
      })
    : '—'
const chart = computed(() => {
  const points = props.overview.trend.map((point, index) => {
    const ratio = point.total ? point.passed / point.total : undefined
    return {
      index,
      incomplete: Boolean(point.incomplete),
      y: ratio === undefined ? undefined : 50 - 40 * ratio,
      color:
        ratio === undefined || point.incomplete || props.stale
          ? 'currentColor'
          : 'color-mix(in oklab, var(--color-success) ' + ratio * 100 + '%, var(--color-error))',
    }
  })
  return points.map((point, index) => ({
    ...point,
    previous:
      point.y !== undefined &&
      !point.incomplete &&
      index &&
      !points[index - 1]?.incomplete &&
      points[index - 1]?.y !== undefined
        ? points[index - 1]
        : undefined,
  }))
})
</script>
