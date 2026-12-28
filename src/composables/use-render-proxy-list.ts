import { getLatencyEvidence, smartOrderMap, useLatencyClock } from '@/assembly/proxies'
import { PROXY_SORT_TYPE } from '@/constant'
import { isProxyGroup } from '@/helper'
import {
  isProxyNodeSearchMode,
  matchProxySearchKeyword,
  proxySearchKeyword,
} from '@/helper/proxy-search'
import {
  hideUnavailableProxies,
  proxyGroupFilterMap,
  proxySortType,
  useSmartGroupSort,
} from '@/store/settings'
import { computed, type ComputedRef } from 'vue'

export function useRenderProxyList(proxies: ComputedRef<string[]>, groupName?: string) {
  const now = useLatencyClock()
  const evidence = computed(
    () =>
      new Map(proxies.value.map((name) => [name, getLatencyEvidence(name, groupName, now.value)])),
  )

  const renderProxies = computed(() => {
    const filtered = filterProxies(proxies.value, groupName, evidence.value)

    return sortProxies(filtered, groupName, evidence.value)
  })

  const proxiesCount = computed(() => {
    const samples = evidence.value
    let available = 0

    for (const proxy of renderProxies.value) {
      if (samples.get(proxy)?.state === 'value') {
        available++
      }
    }

    return `${available}/${proxies.value.length}`
  })

  return { renderProxies, proxiesCount }
}

type EvidenceMap = Map<string, ReturnType<typeof getLatencyEvidence>>

const filterProxies = (proxies: string[], groupName: string | undefined, evidence: EvidenceMap) => {
  let result = proxies

  if (hideUnavailableProxies.value) {
    result = result.filter((name) => isProxyGroup(name) || evidence.get(name)?.state !== 'failed')
  }

  if (isProxyNodeSearchMode.value && proxySearchKeyword.value) {
    const keyword = proxySearchKeyword.value
    result = result.filter((name) => matchProxySearchKeyword(name, keyword))
  }

  const groupKeyword = groupName ? proxyGroupFilterMap.value[groupName] : ''
  if (groupKeyword) {
    result = result.filter((name) => matchProxySearchKeyword(name, groupKeyword))
  }

  return result
}

const sortProxies = (proxies: string[], groupName: string | undefined, evidence: EvidenceMap) => {
  if (groupName && useSmartGroupSort.value && smartOrderMap.value[groupName]) {
    return sortBySmartOrder(proxies, smartOrderMap.value[groupName])
  }

  if (proxySortType.value === PROXY_SORT_TYPE.DEFAULT) {
    return proxies
  }

  const groups: string[] = []
  const nodes: string[] = []
  proxies.forEach((proxy) => {
    ;(isProxyGroup(proxy) ? groups : nodes).push(proxy)
  })

  const sortFunc = getSortFunc(proxySortType.value, evidence)
  return groups.concat(nodes.sort(sortFunc))
}

const sortBySmartOrder = (proxies: string[], orderMap: Record<string, number>) => {
  return [...proxies].sort((a, b) => {
    const ia = orderMap[a] ?? Number.MAX_SAFE_INTEGER
    const ib = orderMap[b] ?? Number.MAX_SAFE_INTEGER
    return ia - ib
  })
}

const getSortFunc = (sortType: PROXY_SORT_TYPE, evidence: EvidenceMap) => {
  const byDelay = (a: string, b: string) => {
    const first = evidence.get(a)
    const second = evidence.get(b)
    if (first?.state !== 'value') return second?.state === 'value' ? 1 : 0
    if (second?.state !== 'value') return -1
    const direction = sortType === PROXY_SORT_TYPE.LATENCY_ASC ? 1 : -1
    return direction * (first.delay - second.delay)
  }
  switch (sortType) {
    case PROXY_SORT_TYPE.NAME_ASC:
      return (a: string, b: string) => a.localeCompare(b)
    case PROXY_SORT_TYPE.NAME_DESC:
      return (a: string, b: string) => b.localeCompare(a)
    case PROXY_SORT_TYPE.LATENCY_ASC:
    case PROXY_SORT_TYPE.LATENCY_DESC:
      return byDelay
    default:
      return undefined
  }
}
