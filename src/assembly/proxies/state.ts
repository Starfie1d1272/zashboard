import { IPV6_TEST_URL, NOT_CONNECTED, PROXY_TYPE, TEST_URL } from '@/constant'
import { groupTestUrls, independentLatencyTest, speedtestUrl } from '@/store/settings'
import { activeBackend } from '@/store/setup'
import type { History, Proxy, ProxyProvider } from '@/types'
import { createSharedComposable, useTimestamp } from '@vueuse/core'
import { last } from 'lodash'
import { computed, ref, shallowReactive, watch } from 'vue'

export const proxyGroupList = ref<string[]>([])
export const proxyMap = ref<Record<string, Proxy>>({})
export const proxyProviederList = ref<ProxyProvider[]>([])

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

const getTestUrlBucket = (groupName?: string) => {
  if (groupName && independentLatencyTest.value) {
    return getTestUrl(groupName)
  }

  return DEFAULT_TEST_URL_BUCKET
}

export const getHistoryByName = (name: string, groupName?: string): History => {
  const { history, sample } = readHistory(name, getTestUrlBucket(groupName))
  return sample ? [...history, sample] : history
}

const RECENT_SAMPLE_MS = 15 * 60_000
export const useLatencyClock = createSharedComposable(() => useTimestamp({ interval: 60_000 }))
export type LatencyEvidence = 'unknown' | 'failed' | 'stale' | 'value'

export const classifyLatency = (
  sample: History[number] | undefined,
  now: number,
): LatencyEvidence => {
  if (!sample || !Number.isFinite(sample.delay) || sample.delay < NOT_CONNECTED) return 'unknown'
  const at = Date.parse(sample.time)
  if (!Number.isFinite(at) || now - at > RECENT_SAMPLE_MS) return 'stale'
  return sample.delay === NOT_CONNECTED ? 'failed' : 'value'
}

export const getLatencyEvidence = (name: string, groupName: string | undefined, now: number) => {
  const { history, sample } = readHistory(name, getTestUrlBucket(groupName))
  const latest = sample ?? last(history)
  return { state: classifyLatency(latest, now), delay: latest?.delay ?? NOT_CONNECTED }
}

export const getIPv6ByName = (proxyName: string, now: number) => {
  const { history, sample } = readHistory(getNowProxyNodeName(proxyName), IPV6_TEST_URL)
  return classifyLatency(sample ?? last(history), now) === 'value'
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

export const isProxyLatencyTestable = (proxy?: Proxy) => {
  const type = proxy?.type.toLowerCase() as PROXY_TYPE | undefined

  return !type || !untestableProxyTypes.has(type)
}

export const isLatencyTestable = (name: string) => isProxyLatencyTestable(proxyMap.value[name])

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
