<template>
  <div
    ref="previewRef"
    class="flex flex-wrap"
    :class="[showDots ? 'gap-1 pt-3' : 'gap-2 pt-3.5 pb-0.5']"
  >
    <template v-if="showDots">
      <div
        v-for="node in latencyList"
        :key="node.name"
        class="flex size-3 items-center justify-center rounded-sm transition hover:scale-110"
        :class="nodeColor(node)"
        :aria-label="t(evidenceLabel(node.state))"
        ref="dotsRef"
        @mouseenter="(e) => makeTippy(e, node)"
        @click.stop="$emit('nodeclick', node.name)"
      >
        <div
          class="size-[5px] rounded-[2px] bg-white"
          v-if="now === node.name"
        ></div>
      </div>
    </template>
    <div
      v-else
      class="flex flex-1 items-center justify-center overflow-hidden rounded-2xl *:h-2"
    >
      <div
        :class="getBgColor(lowLatency - 1)"
        :style="{
          width: getPreviewWidth(latencyCounts.good),
        }"
      />
      <div
        :class="getBgColor(mediumLatency - 1)"
        :style="{
          width: getPreviewWidth(latencyCounts.medium),
        }"
      />
      <div
        :class="getBgColor(mediumLatency + 1)"
        :style="{
          width: getPreviewWidth(latencyCounts.bad),
        }"
      />
      <div
        class="bg-error/65"
        :title="t('testFailed')"
        :style="{
          width: getPreviewWidth(latencyCounts.failed),
        }"
      />
      <div
        class="bg-base-content/25"
        :title="t('latencyNotMeasured')"
        :style="{ width: getPreviewWidth(latencyCounts.unknown) }"
      />
      <div
        class="bg-base-content/40"
        :title="t('latencySampleStale')"
        :style="{ width: getPreviewWidth(latencyCounts.stale) }"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { PROXY_PREVIEW_TYPE } from '@/constant'
import { getColorForLatency } from '@/helper'
import { useTooltip } from '@/composables/use-tooltip'
import { getLatencyEvidence, useLatencyClock, type LatencyEvidence } from '@/assembly/proxies'
import { lowLatency, mediumLatency, proxyPreviewType } from '@/store/settings'
import { useElementSize } from '@vueuse/core'
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'

const props = defineProps<{
  nodes: string[]
  now?: string
  groupName?: string
}>()

const { showTip } = useTooltip()
const { t } = useI18n()
const clock = useLatencyClock()
const previewRef = ref<HTMLElement | null>(null)
const { width } = useElementSize(previewRef)

const widthEnough = computed(() => {
  return width.value > 16 * props.nodes.length
})

const makeTippy = (e: Event, node: (typeof latencyList.value)[number]) => {
  const tag = document.createElement('div')
  const name = document.createElement('div')

  name.textContent = node.name
  tag.append(name)

  const latency = document.createElement('div')
  latency.textContent = node.state === 'value' ? `${node.delay}ms` : t(evidenceLabel(node.state))
  if (node.state === 'value') latency.classList.add(getColorForLatency(node.delay))
  tag.append(latency)

  tag.classList.add('flex', 'items-center', 'gap-2')
  showTip(e, tag)
}

const getPreviewWidth = (count: number) => {
  if (!props.nodes.length) {
    return '0%'
  }

  return `${(count * 100) / props.nodes.length}%`
}

const showDots = computed(() => {
  return (
    proxyPreviewType.value === PROXY_PREVIEW_TYPE.DOTS ||
    (proxyPreviewType.value === PROXY_PREVIEW_TYPE.AUTO && widthEnough.value)
  )
})

const latencyList = computed(() =>
  props.nodes.map((name) => ({ name, ...getLatencyEvidence(name, props.groupName, clock.value) })),
)
const evidenceLabel = (state: LatencyEvidence) => {
  if (state === 'unknown') return 'latencyNotMeasured'
  if (state === 'failed') return 'testFailed'
  if (state === 'stale') return 'latencySampleStale'
  return 'latencyLastSample'
}
const nodeColor = (node: (typeof latencyList.value)[number]) => {
  if (node.state === 'failed') return 'bg-error/65'
  if (node.state === 'stale') return 'bg-base-content/40'
  if (node.state === 'unknown') return 'bg-base-content/25'
  return getBgColor(node.delay)
}
const getBgColor = (latency: number) => {
  if (latency < lowLatency.value) {
    return 'bg-low-latency'
  } else if (latency < mediumLatency.value) {
    return 'bg-medium-latency'
  } else {
    return 'bg-high-latency'
  }
}

const latencyCounts = computed(() => {
  const counts = { good: 0, medium: 0, bad: 0, failed: 0, stale: 0, unknown: 0 }

  for (const { state, delay } of latencyList.value) {
    if (state !== 'value') {
      counts[state]++
    } else if (delay < lowLatency.value) {
      counts.good++
    } else if (delay < mediumLatency.value) {
      counts.medium++
    } else {
      counts.bad++
    }
  }

  return counts
})
</script>

<style scoped>
.tooltip:before {
  left: 0;
  transform: translateX(-10px);
}
</style>
