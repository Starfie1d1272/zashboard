import { flushDNSCache, flushFakeIP } from '@/assembly/config'
import { flushSmartGroupWeights, hasSmartGroup } from '@/assembly/proxies'
import { BACKEND_ITEM_KEYS } from '@/config/settings-items'
import { showConfirmDialog } from '@/helper/confirm-dialog'
import { notifyActionPending, showNotification } from '@/helper/notification'
import { notifyRequestError } from '@/helper/request-error'
import { i18n } from '@/i18n'
import { activeBackend } from '@/store/setup'
import { TrashIcon } from '@heroicons/vue/24/outline'
import { computed, ref, type Component, type Ref } from 'vue'

const k = BACKEND_ITEM_KEYS

export type BackendAction = {
  key: string
  label: string
  icon: Component
  running: boolean
  run: () => void
}

const isDNSCacheFlushing = ref(false)
const isFakeIPFlushing = ref(false)
const isSmartWeightsFlushing = ref(false)

const runOnce = async (
  label: string,
  running: Ref<boolean>,
  request: () => Promise<unknown>,
  successMessage: string,
  afterSuccess?: () => void,
  confirm?: { title: string; message: string },
) => {
  if (running.value) return
  if (confirm) {
    const { confirmed } = await showConfirmDialog({
      title: i18n.global.t(confirm.title),
      message: i18n.global.t(confirm.message),
    })
    if (!confirmed) return
  }
  running.value = true
  const notifyKey = notifyActionPending(label)
  try {
    await request()
    afterSuccess?.()
    showNotification({
      key: notifyKey,
      content: successMessage,
      type: 'alert-success',
    })
  } catch (e) {
    notifyRequestError(e, notifyKey)
  } finally {
    running.value = false
  }
}

export const backendActions = computed<BackendAction[]>(() => {
  if (!activeBackend.value) return []

  const actions: BackendAction[] = []

  actions.push({
    key: k.flushDNSCache,
    label: 'flushDNSCache',
    icon: TrashIcon,
    running: isDNSCacheFlushing.value,
    run: () => runOnce('flushDNSCache', isDNSCacheFlushing, flushDNSCache, 'flushDNSCacheSuccess'),
  })

  actions.push({
    key: k.flushFakeIP,
    label: 'flushFakeIP',
    icon: TrashIcon,
    running: isFakeIPFlushing.value,
    run: () => runOnce('flushFakeIP', isFakeIPFlushing, flushFakeIP, 'flushFakeIPSuccess'),
  })

  if (hasSmartGroup.value) {
    actions.push({
      key: k.flushSmartWeights,
      label: 'flushSmartWeights',
      icon: TrashIcon,
      running: isSmartWeightsFlushing.value,
      run: () =>
        runOnce(
          'flushSmartWeights',
          isSmartWeightsFlushing,
          flushSmartGroupWeights,
          'flushSmartWeightsSuccess',
        ),
    })
  }

  return actions
})
