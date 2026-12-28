import { useStorage } from '@/composables/use-storage'
import { NOT_CONNECTED, PROXY_TYPE, TEST_URL } from '@/constant'
import { groupTestUrls, independentLatencyTest, speedtestUrl } from '@/store/settings'
import { activeBackend } from '@/store/setup'
import type { History, Proxy, ProxyProvider } from '@/types'
import { last } from 'lodash'
import {
  computed,
  effectScope,
  ref,
  shallowReactive,
  toValue,
  watch,
  type ComputedRef,
  type MaybeRefOrGetter,
} from 'vue'

export const proxyGroupList = ref<string[]>([])
export const proxyMap = ref<Record<string, Proxy>>({})
export const IPv6Map = useStorage<Record<string, boolean>>('cache/ipv6-map', {})
export const proxyProviederList = ref<ProxyProvider[]>([])

export type LatencyMap = Map<string, number>

export const speedtestUrlWithDefault = computed(() => {
  return speedtestUrl.value || TEST_URL
})

export const getTestUrl = (groupName?: string) => {
  if (!groupName || !independentLatencyTest.value) {
    return speedtestUrlWithDefault.value
  }

  const groupTestUrl = groupTestUrls.value.find((item) => item.name === groupName)

  if (groupTestUrl) {
    return groupTestUrl.url
  }

  const proxyNode =
    proxyMap.value[groupName] || proxyProviederList.value.find((p) => p.name === groupName)

  return proxyNode?.testUrl || speedtestUrlWithDefault.value
}

const DEFAULT_TEST_URL_BUCKET = ''
const EMPTY_HISTORY: History = []

const latencyMapCache = new Map<string, ComputedRef<LatencyMap>>()
// Explicit dashboard tests have known targets even when this controller reports
// only target-less history. Keep the latest separate from controller evidence.
const dashboardSamples = shallowReactive(new Map<string, History[number]>())
watch(activeBackend, () => dashboardSamples.clear(), { flush: 'sync' })

const testKey = (proxy: string, url: string) => JSON.stringify([proxy, url])

export const recordLatencySample = (proxy: string, url: string, delay: number) => {
  const key = testKey(proxy, url)
  // Refresh insertion order so changing a selected test URL cannot grow unbounded.
  dashboardSamples.delete(key)
  dashboardSamples.set(key, { time: new Date().toISOString(), delay })
  if (dashboardSamples.size > 10_000) {
    const oldest = dashboardSamples.keys().next().value
    if (oldest !== undefined) dashboardSamples.delete(oldest)
  }
}

const readHistory = (name: string, bucket: string) => {
  const proxy = bucket ? name : getNowProxyNodeName(name)
  const node = proxyMap.value[proxy]
  if (!node) return { history: EMPTY_HISTORY, sample: undefined }

  // A target-less result is "general" evidence, never a substitute for a
  // requested service URL. An absent bucket is not a failed probe either.
  const history = (bucket ? node.extra?.[bucket]?.history : node.history) ?? EMPTY_HISTORY
  const measured = dashboardSamples.get(testKey(proxy, bucket || speedtestUrlWithDefault.value))
  const reportedAt = Date.parse(last(history)?.time ?? '')
  const sample =
    measured && (!Number.isFinite(reportedAt) || Date.parse(measured.time) > reportedAt)
      ? measured
      : undefined
  return { history, sample }
}

const latencyScope = effectScope(true)

const getLatencyMap = (testUrl: string) => {
  let latencyMap = latencyMapCache.get(testUrl)

  if (!latencyMap) {
    latencyMap = latencyScope.run(() =>
      computed(() => {
        const result: LatencyMap = new Map()

        for (const name of Object.keys(proxyMap.value)) {
          const { history, sample } = readHistory(name, testUrl)
          result.set(name, (sample ?? last(history))?.delay ?? NOT_CONNECTED)
        }

        return result
      }),
    )!
    latencyMapCache.set(testUrl, latencyMap)
  }

  return latencyMap
}

const getTestUrlBucket = (groupName?: string) => {
  if (groupName && independentLatencyTest.value) {
    return getTestUrl(groupName)
  }

  return DEFAULT_TEST_URL_BUCKET
}

export const latencyMapOf = (groupName?: MaybeRefOrGetter<string | undefined>) =>
  computed(() => getLatencyMap(getTestUrlBucket(toValue(groupName))).value)

export const getLatencyByName = (proxyName: string, groupName?: string) => {
  return getLatencyMap(getTestUrlBucket(groupName)).value.get(proxyName) ?? NOT_CONNECTED
}

export const getHistoryByName = (name: string, groupName?: string): History => {
  const { history, sample } = readHistory(name, getTestUrlBucket(groupName))
  return sample ? [...history, sample] : history
}

export const getIPv6ByName = (proxyName: string) => {
  return IPv6Map.value[getNowProxyNodeName(proxyName)]
}

export const getNowProxyNodeName = (name: string) => {
  let node = proxyMap.value[name]

  if (!name || !node) {
    return name
  }

  while (node.now && node.now !== node.name) {
    const nextNode = proxyMap.value[node.now]

    if (!nextNode) {
      return node.name
    }

    node = nextNode
  }

  return node.name
}

export const getProxyGroupChains = (name: string) => {
  let proxyNode = proxyMap.value[name]

  if (!proxyNode) {
    return []
  }

  const result = [name]

  while (
    proxyNode.now &&
    proxyNode.now !== proxyNode.name &&
    proxyGroupList.value.includes(proxyNode.now)
  ) {
    result.push(proxyNode.now)
    proxyNode = proxyMap.value[proxyNode.now]
  }
  return result
}

export const hasSmartGroup = computed(() => {
  return Object.values(proxyMap.value).some(
    (proxy) => proxy.type.toLowerCase() === PROXY_TYPE.Smart,
  )
})

const untestableProxyTypes = new Set([PROXY_TYPE.Reject, PROXY_TYPE.RejectDrop, PROXY_TYPE.Block])

export const isLatencyTestable = (name: string) => {
  const type = proxyMap.value[name]?.type.toLowerCase() as PROXY_TYPE | undefined

  return !type || !untestableProxyTypes.has(type)
}

export const getProviderNameByProxy = (proxyName: string) => {
  const hinted = proxyMap.value[proxyName]?.['provider-name']

  if (hinted) {
    return proxyProviederList.value.some((provider) => provider.name === hinted) ? hinted : ''
  }

  return (
    proxyProviederList.value.find((provider) =>
      provider.proxies.some((proxy) => proxy.name === proxyName),
    )?.name ?? ''
  )
}
