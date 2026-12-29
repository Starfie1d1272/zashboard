<template>
  <DialogWrapper
    v-model="open"
    :title="$t('proxyOperationHistory')"
    box-class="md:max-w-xl"
  >
    <RecorderHistory :open="Boolean(open)" />
  </DialogWrapper>
</template>
<script setup lang="ts">
import DialogWrapper from '@/components/common/DialogWrapper.vue'
import RecorderHistory from './RecorderHistory.vue'
const open = defineModel<boolean>()
</script>
