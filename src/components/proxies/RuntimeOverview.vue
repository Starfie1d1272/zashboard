<template>
  <div class="space-y-5">
    <div class="flex items-start justify-between gap-3">
      <div>
        <p class="text-base-content/65 text-xs">{{ $t('runtimeOverviewRecent') }}</p>
        <div class="mt-1 flex items-baseline gap-2">
          <span class="text-4xl font-semibold tabular-nums">{{
            overview.current.total ? overview.current.passed : '—'
          }}</span>
          <span
            v-if="overview.current.total"
            class="text-base-content/50 text-xl tabular-nums"
            >/ {{ overview.current.total }}</span
          >
        </div>
        <p class="text-base-content/65 mt-1 text-xs">{{ $t('runtimeOverviewScope') }}</p>
        <p
          v-if="!overview.current.incomplete"
          class="mt-1 text-xs font-medium"
          :class="probeTone"
        >
          {{
            $t('runtimeOverviewProbe.' + probeState, {
              delta: Math.abs(changePercent ?? 0).toFixed(1),
            })
          }}
        </p>
        <p
          v-if="overview.current.incomplete"
          class="text-warning mt-1 text-xs"
        >
          {{ $t('runtimeOverviewIncomplete') }}
        </p>
      </div>
      <div class="text-base-content/60 shrink-0 text-right text-xs">
        <span class="flex items-center justify-end gap-1.5">
          <span
            class="h-2 w-2 rounded-full"
            :class="stale ? 'bg-base-content/30' : 'bg-success'"
          />
          {{ $t(stale ? 'runtimeOverviewStale' : 'runtimeRecorderConnected') }}
        </span>
        <p class="mt-1 tabular-nums">
          {{ $t('runtimeOverviewUpdated', { time: formatTime(overview.asOf) }) }}
        </p>
      </div>
    </div>
    <div class="space-y-2">
      <div class="flex items-center justify-between gap-2">
        <span class="text-sm font-medium">{{ $t('runtimeOverviewTrend') }}</span>
        <span class="text-base-content/55 text-xs">{{ $t('runtimeOverview5m') }}</span>
      </div>
      <svg
        class="bg-base-200/45 h-20 w-full rounded-lg"
        viewBox="0 0 288 60"
        preserveAspectRatio="none"
        role="img"
        :aria-label="$t('runtimeOverviewTrend')"
      >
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
            stroke-opacity=".2"
            stroke-width="1.5"
          />
        </g>
      </svg>
      <div class="text-base-content/55 flex justify-between text-xs tabular-nums">
        <span>{{ formatDate(overview.trend[0]?.from) }}</span>
        <span>{{ formatDate(overview.asOf) }}</span>
      </div>
    </div>
    <div class="border-base-content/10 grid grid-cols-3 gap-3 border-t pt-3">
      <div class="min-w-0">
        <p class="text-base-content/60 text-xs">{{ $t('runtimeOverviewController') }}</p>
        <p
          class="mt-1 text-lg font-medium tabular-nums"
          :class="controllerTone"
        >
          {{ controllerKnown && !stale ? controllerOK + '/4' : '—' }}
        </p>
        <div
          class="mt-1 flex gap-1.5"
          :aria-label="$t('runtimeOverviewController')"
        >
          <span
            v-for="name in streams"
            :key="name"
            class="h-1.5 w-4 rounded-full"
            :class="
              stale ? 'bg-base-content/20' : coverageTone(overview.coverage.streams[name]?.state)
            "
            :title="
              $t('runtimeOverviewStream.' + name) +
              ' · ' +
              $t(
                'runtimeStream.' +
                  (stale ? 'unknown' : (overview.coverage.streams[name]?.state ?? 'unknown')),
              )
            "
          />
        </div>
      </div>
      <div class="min-w-0">
        <p class="text-base-content/60 text-xs">{{ $t('runtimeOverviewMedian') }}</p>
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
        <p class="text-base-content/60 text-xs">{{ $t('runtimeOverviewRecording') }}</p>
        <p
          class="mt-1 text-sm font-medium"
          :class="recordingTone"
        >
          {{
            $t(
              stale
                ? 'runtimeOverviewStale'
                : 'runtimeOverviewState.' + overview.coverage.recording,
            )
          }}
        </p>
        <p
          v-if="overview.coverage.lastPollAt"
          class="text-base-content/50 mt-1 text-xs tabular-nums"
        >
          {{ formatTime(overview.coverage.lastPollAt) }}
        </p>
      </div>
    </div>
  </div>
</template>
<script setup lang="ts">
import type { RecorderOverview } from '@/assembly/runtime-history-recorder'
import { computed } from 'vue'
const props = defineProps<{ overview: RecorderOverview; stale?: boolean }>()
const streams = ['version', 'proxies', 'providers', 'connections'] as const
// Compare observed proportions, never claim that identical node identities
// recovered. Both adjacent windows must have complete equal-size evidence.
const changePercent = computed(() => {
  const current = props.overview.current
  const previous = props.overview.trend.at(-2)
  if (
    !previous ||
    !current.total ||
    current.incomplete ||
    previous.incomplete ||
    current.total !== previous.total
  )
    return undefined
  return ((current.passed - previous.passed) / current.total) * 100
})
const probeState = computed(() => {
  const { total, passed } = props.overview.current
  const change = changePercent.value
  if (!total) return 'unknown'
  if (change !== undefined && change >= 5) return 'rising'
  if (change !== undefined && change <= -5) return 'falling'
  if (passed === total) return 'passed'
  if (!passed) return 'failed'
  if (change !== undefined) return 'steady'
  return 'mixed'
})
const probeTone = computed(() =>
  props.stale || props.overview.current.incomplete
    ? 'text-base-content/60'
    : ['passed', 'rising'].includes(probeState.value)
      ? 'text-success'
      : ['failed', 'falling'].includes(probeState.value)
        ? 'text-error'
        : probeState.value === 'mixed'
          ? 'text-warning'
          : 'text-base-content/65',
)
const controllerOK = computed(
  () => streams.filter((name) => props.overview.coverage.streams[name]?.state === 'ok').length,
)
const controllerKnown = computed(() =>
  streams.some((name) =>
    ['ok', 'error', 'partial', 'disabled'].includes(
      props.overview.coverage.streams[name]?.state ?? 'unknown',
    ),
  ),
)
const controllerTone = computed(() =>
  props.stale
    ? 'text-base-content/60'
    : controllerOK.value === 4
      ? 'text-success'
      : streams.some((name) => props.overview.coverage.streams[name]?.state === 'error')
        ? 'text-error'
        : 'text-base-content/70',
)
const recordingTone = computed(() =>
  props.stale
    ? 'text-base-content/60'
    : ['recording', 'recovered'].includes(props.overview.coverage.recording)
      ? 'text-success'
      : props.overview.coverage.recording === 'storage_error'
        ? 'text-error'
        : 'text-warning',
)
const coverageTone = (state?: string) =>
  state === 'ok'
    ? 'bg-success'
    : state === 'error'
      ? 'bg-error'
      : state === 'partial'
        ? 'bg-warning'
        : 'bg-base-content/20'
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
        ratio === undefined || point.incomplete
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
