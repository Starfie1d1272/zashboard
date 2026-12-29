<template>
  <DialogWrapper
    v-model="open"
    :title="$t('proxyOperationHistory')"
    box-class="md:max-w-xl"
  >
    <p
      v-if="proxyOperationHistoryTemporary"
      class="text-base-content/70 mb-3 text-xs"
    >
      {{ $t('proxyOperationHistoryTemporaryScope') }}
    </p>
    <RecorderHistory :open="Boolean(open)" />
  </DialogWrapper>
</template>
<script setup lang="ts">
import DialogWrapper from '@/components/common/DialogWrapper.vue'
import RecorderHistory from './RecorderHistory.vue'
import { proxyOperationHistoryTemporary } from '@/store/proxy-operation-history'
const open = defineModel<boolean>()
</script>
