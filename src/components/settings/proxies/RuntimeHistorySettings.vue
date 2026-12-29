<template>
  <section
    class="w-full space-y-3"
    :aria-label="$t('proxyOperationHistory')"
    :aria-busy="busy"
    :data-operation-history="proxyOperationHistoryTemporary ? 'page' : 'persistent'"
    :data-operation-history-count="bindingEvents.length"
  >
    <label class="flex cursor-pointer items-center justify-between gap-2">
      <span class="font-medium">{{ $t('proxyOperationHistoryEnable') }}</span>
      <input
        v-model="proxyOperationHistoryEnabled"
        class="toggle"
        type="checkbox"
      />
    </label>
    <p class="text-base-content/70 text-xs leading-relaxed">
      {{
        $t(
          proxyOperationHistoryTemporary
            ? 'proxyOperationHistoryTemporaryScope'
            : 'proxyOperationHistoryScope',
        )
      }}
    </p>
    <label
      v-if="previousBindings.length"
      class="flex flex-col gap-1"
    >
      <span class="font-medium">{{ $t('proxyOperationHistoryBinding') }}</span>
      <select
        v-model="selectedBinding"
        class="select select-sm w-full"
        :disabled="busy"
      >
        <option value="">{{ $t('proxyOperationHistoryCurrentBinding') }}</option>
        <option
          v-for="binding in previousBindings"
          :key="binding.id"
          :value="binding.id"
        >
          {{ $t('proxyOperationHistoryPreviousBinding') }} · {{ binding.id.slice(0, 8) }} ·
          {{ new Date(binding.lastTimestamp).toLocaleDateString() }}
        </option>
      </select>
    </label>
    <div class="flex flex-wrap gap-2">
      <button
        class="btn btn-sm"
        :disabled="busy"
        @click="load"
      >
        {{ $t('refresh') }}
      </button>
      <button
        class="btn btn-sm"
        :disabled="busy || !bindingEvents.length"
        @click="exportHistory"
      >
        {{ $t('proxyOperationHistoryExport') }}
      </button>
      <button
        class="btn btn-sm btn-ghost text-error"
        :disabled="busy"
        @click="clearHistory"
      >
        {{
          $t(
            proxyOperationHistoryTemporary
              ? 'proxyOperationHistoryClearTemporary'
              : 'proxyOperationHistoryClear',
          )
        }}
      </button>
    </div>
    <p
      v-if="error || proxyOperationHistoryError"
      role="alert"
      class="text-error text-xs"
    >
      {{ $t('proxyOperationHistoryError') }}
    </p>

    <button
      v-if="activeRecorder"
      class="btn btn-ghost btn-sm"
      type="button"
      @click="disconnect"
    >
      {{ $t('runtimeDisconnect') }}
    </button>
    <p
      v-if="activeRecorder"
      class="text-base-content/60 text-xs"
    >
      {{ $t('runtimeRecorderManaged') }}
    </p>
  </section>
</template>
<script setup lang="ts">
import { showConfirmDialog } from '@/helper/confirm-dialog'
import {
  clearProxyOperationHistory,
  proxyOperationHistoryEnabled,
  proxyOperationHistoryTemporary,
  proxyOperationHistoryError,
  proxyOperationHistoryBinding,
  readProxyOperationHistory,
  type BrowserHistoryEvent,
} from '@/store/proxy-operation-history'
import { activeUuid } from '@/store/setup'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { activeRecorder, forgetActiveRecorder } from '@/assembly/runtime-history-recorder'

const { t } = useI18n()
const events = ref<BrowserHistoryEvent[]>([])
const busy = ref(false)
const error = ref(false)
const selectedBinding = ref('')
const previousBindings = computed(() => {
  const ids = new Map<string, string>()
  for (const event of events.value) {
    if (event.bindingId !== proxyOperationHistoryBinding.value)
      ids.set(event.bindingId, event.timestamp)
  }
  return [...ids].reverse().map(([id, lastTimestamp]) => ({ id, lastTimestamp }))
})
const bindingEvents = computed(() =>
  events.value.filter(
    (event) => event.bindingId === (selectedBinding.value || proxyOperationHistoryBinding.value),
  ),
)
let request = 0

const load = async () => {
  const id = ++request
  busy.value = true
  error.value = false
  try {
    const result = await readProxyOperationHistory()
    if (id === request) {
      events.value = result
      if (
        selectedBinding.value &&
        !previousBindings.value.some((binding) => binding.id === selectedBinding.value)
      ) {
        selectedBinding.value = ''
      }
    }
  } catch {
    if (id === request) error.value = true
  } finally {
    if (id === request) busy.value = false
  }
}

watch(
  [activeUuid, proxyOperationHistoryBinding],
  () => {
    selectedBinding.value = ''
    events.value = []
    void load()
  },
  { immediate: true },
)

const exportHistory = async () => {
  const id = ++request
  busy.value = true
  error.value = false
  try {
    const result = await readProxyOperationHistory()
    if (id !== request) return
    events.value = result
    if (!bindingEvents.value.length) return
    const content = bindingEvents.value.map((event) => JSON.stringify(event)).join('\n') + '\n'
    const url = URL.createObjectURL(new Blob([content], { type: 'application/x-ndjson' }))
    const anchor = document.createElement('a')
    anchor.href = url
    anchor.download =
      'zashboard-proxy-operations-' +
      (selectedBinding.value || proxyOperationHistoryBinding.value).slice(0, 8) +
      '-' +
      new Date().toISOString().slice(0, 10) +
      '.jsonl'
    anchor.click()
    URL.revokeObjectURL(url)
  } catch {
    if (id === request) error.value = true
  } finally {
    if (id === request) busy.value = false
  }
}

const clearHistory = async () => {
  const target = activeUuid.value
  const { confirmed } = await showConfirmDialog({
    title: t(
      proxyOperationHistoryTemporary.value
        ? 'proxyOperationHistoryClearTemporary'
        : 'proxyOperationHistoryClear',
    ),
    message: t(
      proxyOperationHistoryTemporary.value
        ? 'proxyOperationHistoryClearTemporaryConfirm'
        : 'proxyOperationHistoryClearConfirm',
    ),
    confirmButtonClass: 'btn-error',
  })
  if (confirmed && target === activeUuid.value) {
    try {
      await clearProxyOperationHistory()
      proxyOperationHistoryError.value = false
    } catch {
      proxyOperationHistoryError.value = true
    }
  }
  await load()
}
const disconnect = async () => {
  try {
    await forgetActiveRecorder()
  } catch {
    error.value = true
  }
}
</script>
