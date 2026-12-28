<template>
  <div class="flex flex-1 items-center gap-1 truncate">
    <template v-if="proxyGroup.now">
      <button
        v-if="isFixed"
        type="button"
        class="text-base-content/50 hover:text-base-content h-3.5 w-3.5 shrink-0"
        :title="t('unpinProxy')"
        :aria-label="t('unpinProxy')"
        :disabled="releasing"
        @click.stop="releaseFixed"
      >
        <LockClosedIcon class="size-full" />
      </button>
      <ArrowRightCircleIcon
        v-else
        class="text-base-content/40 h-3.5 w-3.5 shrink-0"
      />
      <ProxyName
        :name="proxyGroup.now"
        :class="
          isNowAGroup && 'hover:bg-base-300 hover:-mx-1 hover:rounded-lg hover:px-1 hover:shadow'
        "
        class="text-base-content text-xs md:text-sm"
        @click="handlerClickNow"
      />
      <template v-if="finalOutbound && displayFinalOutbound">
        <ArrowRightCircleIcon class="text-base-content/40 h-3.5 w-3.5 shrink-0" />
        <ProxyName
          :name="finalOutbound"
          class="text-base-content text-xs md:text-sm"
        />
      </template>
    </template>
    <template v-else-if="proxyGroup.type.toLowerCase() === PROXY_TYPE.LoadBalance">
      <CheckCircleIcon class="text-base-content/40 h-3.5 w-3.5 shrink-0" />
      <span class="text-base-content text-xs md:text-sm">
        {{ $t('loadBalance') }}
      </span>
    </template>
  </div>
</template>

<script setup lang="ts">
import { openProxyGroupChain } from '@/helper/proxy-group-chain'
import { PROXY_TYPE } from '@/constant'
import {
  clearProxyGroupFixed,
  getNowProxyNodeName,
  proxyGroupList,
  proxyMap,
} from '@/assembly/proxies'
import { displayFinalOutbound } from '@/store/settings'
import { ArrowRightCircleIcon, CheckCircleIcon, LockClosedIcon } from '@heroicons/vue/24/outline'
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import ProxyName from './ProxyName.vue'

const props = defineProps<{
  name: string
  mobile?: boolean
}>()
const proxyGroup = computed(() => proxyMap.value[props.name])
const { t } = useI18n()
const releasing = ref(false)
const isFixed = computed(() => Boolean(proxyGroup.value.fixed))

const releaseFixed = async () => {
  if (releasing.value) return
  releasing.value = true
  try {
    await clearProxyGroupFixed(props.name)
  } finally {
    releasing.value = false
  }
}

const isNowAGroup = computed(() => {
  return proxyGroupList.value.includes(proxyGroup.value.now)
})

const finalOutbound = computed(() => {
  const now = getNowProxyNodeName(proxyGroup.value.now)

  if (now === proxyGroup.value.now) {
    return ''
  }

  return now
})

const handlerClickNow = (e: Event) => {
  if (isNowAGroup.value) {
    e.stopPropagation()
    openProxyGroupChain(props.name)
  }
}
</script>
