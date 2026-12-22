<template>
  <Transition name="connection-error">
    <div
      v-if="!activeBackend || failed"
      role="alert"
      class="bg-base-200/80 fixed inset-0 z-[100000] flex items-center justify-center overflow-auto p-4 backdrop-blur-sm"
    >
      <div
        class="border-base-border bg-base-100 flex w-96 max-w-full flex-col gap-3 rounded-xl border px-6 py-5 shadow-lg"
      >
        <p v-if="!activeBackend">{{ $t('panelSessionUnavailable') }}</p>
        <template v-else>
          <div class="flex items-start gap-3">
            <span
              class="bg-error/10 text-error flex h-10 w-10 flex-none items-center justify-center rounded-lg"
            >
              <ExclamationTriangleIcon class="h-5 w-5" />
            </span>
            <div class="min-w-0 flex-1">
              <h1 class="text-base font-medium">{{ $t('backendUnreachable') }}</h1>
              <div class="text-base-content/60 truncate text-sm">{{ label }}</div>
              <div
                v-if="url !== label"
                class="text-base-content/40 truncate text-xs"
              >
                {{ url }}
              </div>
            </div>
          </div>

          <div class="bg-error/10 text-error rounded-lg px-3 py-2 text-xs leading-5 break-all">
            {{ detail || $t('backendUnreachable') }}
          </div>

          <button
            class="btn btn-primary btn-sm w-full"
            :disabled="isRetrying"
            @click="retry"
          >
            <span
              v-if="isRetrying"
              class="loading loading-spinner loading-xs"
            ></span>
            {{ isRetrying ? $t('backendConnecting') : $t('retry') }}
          </button>
        </template>
      </div>
    </div>
  </Transition>
</template>

<script setup lang="ts">
import { startBackendSession } from '@/assembly/session'
import { backendProbe } from '@/assembly/version'
import { describeConnectionError } from '@/helper/connectivity'
import { getBackendProbeUrl, getLabelFromBackend } from '@/helper/utils'
import { activeBackend, activeUuid } from '@/store/setup'
import { ExclamationTriangleIcon } from '@heroicons/vue/24/outline'
import { computed, ref, watch } from 'vue'

const detail = ref('')

const probe = computed(() =>
  backendProbe.value?.uuid === activeUuid.value ? backendProbe.value : undefined,
)
const isRetrying = computed(() => probe.value?.status === 'probing')

const failed = ref(false)

watch(
  () => probe.value?.status,
  (status) => {
    if (status === 'failed') failed.value = true
    if (status === 'connected' || status === undefined) failed.value = false
  },
  { immediate: true },
)

const label = computed(() => (activeBackend.value ? getLabelFromBackend(activeBackend.value) : ''))
const url = computed(() => (activeBackend.value ? getBackendProbeUrl(activeBackend.value) : ''))

watch(
  probe,
  async (value) => {
    if (!value || value.status === 'connected') {
      detail.value = ''
      return
    }
    if (value.status !== 'failed') return

    const described = await describeConnectionError(value.message, url.value)

    if (probe.value === value) {
      detail.value = described
    }
  },
  { immediate: true },
)

const retry = () => startBackendSession()
</script>

<style scoped>
.connection-error-enter-active,
.connection-error-leave-active {
  transition: opacity 0.2s ease;
}

.connection-error-enter-from,
.connection-error-leave-to {
  opacity: 0;
}
</style>
