<template>
  <div
    v-if="hasVisibleItems"
    class="text-sm"
  >
    <template v-if="hasVisibleActions">
      <div class="settings-section-label">{{ $t('settingsSectionCoreOperations') }}</div>
      <div class="settings-grid">
        <SettingItem
          v-for="action in backendActions"
          :key="action.key"
          :setting-key="action.key"
        >
          <div class="setting-item-label">{{ $t(action.label) }}</div>
          <button
            class="btn btn-sm min-w-11"
            :disabled="action.running"
            :aria-label="$t(action.label)"
            @click="action.run()"
          >
            <span
              v-if="action.running"
              class="loading loading-spinner h-4 w-4"
            ></span>
            <component
              :is="action.icon"
              v-else
              class="h-4 w-5"
            />
          </button>
        </SettingItem>
      </div>
    </template>

    <template v-if="showDnsQuery">
      <div class="settings-section-label">{{ $t('settingsSectionDiagnostics') }}</div>
      <div class="settings-grid">
        <SettingItem
          :setting-key="k.DNSQuery"
          class="py-3"
        >
          <DnsQuery />
        </SettingItem>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import DnsQuery from '@/components/settings/backend/DnsQuery.vue'
import SettingItem from '@/components/settings/SettingItem.vue'
import { backendActions } from '@/helper/backend-actions'
import { useIsSettingVisible } from '@/composables/use-setting-visibility'
import { isSettingVisible } from '@/helper/settings'
import { BACKEND_ITEM_KEYS } from '@/config/settings-items'
import { computed } from 'vue'

const k = BACKEND_ITEM_KEYS

const isVisibleDnsQuery = useIsSettingVisible(k.DNSQuery)
const showDnsQuery = isVisibleDnsQuery
const hasVisibleActions = computed(() =>
  backendActions.value.some((action) => isSettingVisible(action.key)),
)
const hasVisibleItems = computed(() => hasVisibleActions.value || showDnsQuery.value)
</script>
