<template>
  <DialogWrapper
    v-model="open"
    :title="$t('proxyOperationHistory')"
    box-class="md:max-w-xl"
  >
    <div class="flex flex-col gap-3 text-sm">
      <RecorderHistory
        :open="Boolean(open)"
        @device="deviceVisible = $event"
      />
      <template v-if="!deviceVisible">
        <label class="flex cursor-pointer items-center justify-between gap-2">
          <span class="font-medium">{{ $t('proxyOperationHistoryEnable') }}</span>
          <input
            v-model="proxyOperationHistoryEnabled"
            class="toggle"
            type="checkbox"
          />
        </label>
        <p class="text-base-content/70 text-xs leading-relaxed">
          {{ $t('proxyOperationHistoryScope') }}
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
            {{ $t('proxyOperationHistoryClear') }}
          </button>
        </div>
        <p
          v-if="error || proxyOperationHistoryError"
          role="alert"
          class="text-error text-xs"
        >
          {{ $t('proxyOperationHistoryError') }}
        </p>
        <p
          v-if="busy"
          class="loading loading-spinner loading-sm"
          role="status"
        />
        <p
          v-else-if="!bindingEvents.length"
          class="text-base-content/60 py-6 text-center"
        >
          {{ $t('noData') }}
        </p>
        <template v-else>
          <div class="flex flex-wrap items-center justify-between gap-2">
            <p class="text-base-content/60 text-xs">
              {{
                $t('proxyOperationHistoryCount', {
                  from: page * PAGE_SIZE + 1,
                  to: page * PAGE_SIZE + visibleEvents.length,
                  total: bindingEvents.length,
                })
              }}
            </p>
            <div
              v-if="lastPage > 0"
              class="join"
            >
              <button
                class="btn join-item btn-xs"
                :disabled="page === 0"
                @click="page--"
              >
                {{ $t('proxyOperationHistoryNewer') }}
              </button>
              <button
                class="btn join-item btn-xs"
                :disabled="page === lastPage"
                @click="page++"
              >
                {{ $t('proxyOperationHistoryOlder') }}
              </button>
            </div>
          </div>
          <ul class="divide-base-content/10 divide-y">
            <li
              v-for="event in visibleEvents"
              :key="event.id"
              class="flex flex-col gap-1 py-3"
            >
              <div class="flex flex-wrap items-center justify-between gap-1">
                <span class="font-medium break-all">{{ event.group }}</span>
                <time
                  class="text-base-content/60 text-xs"
                  :datetime="event.timestamp"
                >
                  {{ new Date(event.timestamp).toLocaleString() }}
                </time>
              </div>
              <div class="flex flex-wrap items-center gap-2 break-all">
                <span v-if="event.action === 'unpin'"
                  >{{ $t('runtimeUnpin') }} · {{ event.requested }}</span
                >
                <template v-else>{{ event.before.now || '—' }} → {{ event.requested }}</template>
                <span
                  class="badge badge-sm"
                  :class="
                    event.outcome === 'accepted'
                      ? 'badge-success'
                      : event.outcome === 'rejected'
                        ? 'badge-error'
                        : 'badge-warning'
                  "
                >
                  {{ $t('proxyOperationOutcome.' + event.outcome) }}
                </span>
                <span
                  v-if="event.deviceDeliveryPending"
                  class="badge badge-ghost badge-sm"
                  >{{ $t('runtimeDeviceDeliveryPending') }}</span
                >
              </div>
              <p class="text-base-content/70 text-xs break-all">
                {{ $t('proxyOperationHistoryObserved') }}: {{ event.observed?.now || '—' }}
                <template v-if="event.observed?.fixed">
                  · {{ $t('proxyOperationHistoryFixed') }}: {{ event.observed.fixed }}</template
                >
              </p>
            </li>
          </ul>
        </template>
      </template>
    </div>
  </DialogWrapper>
</template>

<script setup lang="ts">
import DialogWrapper from '@/components/common/DialogWrapper.vue'
import { showConfirmDialog } from '@/helper/confirm-dialog'
import {
  clearProxyOperationHistory,
  proxyOperationHistoryEnabled,
  proxyOperationHistoryError,
  proxyOperationHistoryBinding,
  readProxyOperationHistory,
  type BrowserHistoryEvent,
} from '@/store/proxy-operation-history'
import { activeUuid } from '@/store/setup'
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import RecorderHistory from './RecorderHistory.vue'

const open = defineModel<boolean>()
const deviceVisible = ref(false)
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
const PAGE_SIZE = 100
const page = ref(0)
const lastPage = computed(() => Math.max(0, Math.ceil(bindingEvents.value.length / PAGE_SIZE) - 1))
const visibleEvents = computed(() => {
  const end = bindingEvents.value.length - page.value * PAGE_SIZE
  return bindingEvents.value.slice(Math.max(0, end - PAGE_SIZE), end).reverse()
})
watch(selectedBinding, () => (page.value = 0))
watch(lastPage, (last) => (page.value = Math.min(page.value, last)))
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
  [open, activeUuid, proxyOperationHistoryBinding],
  ([isOpen]) => {
    selectedBinding.value = ''
    page.value = 0
    events.value = []
    if (isOpen) void load()
    else request++
  },
  { immediate: true },
)

const exportHistory = async () => {
  const id = ++request
  busy.value = true
  error.value = false
  try {
    const result = await readProxyOperationHistory()
    if (id !== request || !open.value) return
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
  // Present only one dialog at a time so the shared confirmation is clickable.
  open.value = false
  const { confirmed } = await showConfirmDialog({
    title: t('proxyOperationHistoryClear'),
    message: t('proxyOperationHistoryClearConfirm'),
    confirmButtonClass: 'btn-error',
  })
  if (confirmed) {
    try {
      await clearProxyOperationHistory()
      proxyOperationHistoryError.value = false
    } catch {
      proxyOperationHistoryError.value = true
    }
  }
  open.value = true
}
</script>
