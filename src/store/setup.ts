import { hostBackend } from '@/api/http'
import { computed } from 'vue'

export const activeBackend = computed(() => hostBackend)
export const activeUuid = computed(() => hostBackend?.uuid ?? '')
export const backendList = computed(() => (hostBackend ? [hostBackend] : []))
