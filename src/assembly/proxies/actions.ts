import { activeConnections, connectionAccessor, disconnectById } from '@/assembly/connections'
import { driver } from '@/assembly/driver'
import { GLOBAL, PROXY_TYPE } from '@/constant'
import { showNotification } from '@/helper/notification'
import { notifyRequestError } from '@/helper/request-error'
import { beginProxySelection } from '@/store/proxy-operation-history'
import { automaticDisconnection, iconReflectList } from '@/store/settings'
import { activeBackend } from '@/store/setup'

import type { Proxy } from '@/types'
import { initSmartWeights } from './smart'
import { proxyGroupList, proxyMap, proxyProviederList } from './state'

let fetchSequence = 0

export const fetchProxies = async (observe?: (proxies: Record<string, Proxy>) => void) => {
  const request = ++fetchSequence
  const backend = activeBackend.value
  const { proxies, providers } = await driver.proxies.fetch()

  if (request !== fetchSequence || activeBackend.value !== backend) {
    return
  }

  observe?.(proxies)

  const sortIndex = proxies[GLOBAL]?.all ?? []
  const allProviderProxies: Record<string, Proxy> = {}

  for (const provider of providers) {
    for (const proxy of provider.proxies) {
      proxy['provider-name'] ||= provider.name
      allProviderProxies[proxy.name] = proxy
    }
  }

  proxyMap.value = {
    ...allProviderProxies,
    ...proxies,
  }
  proxyGroupList.value = Object.values(proxies)
    .filter((proxy) => proxy.all?.length && proxy.name !== GLOBAL)
    .sort((prev, next) => {
      const prevIndex = sortIndex.indexOf(prev.name)
      const nextIndex = sortIndex.indexOf(next.name)

      if (prevIndex === -1 && nextIndex === -1) {
        return 0
      }
      if (prevIndex === -1) {
        return 1
      }
      if (nextIndex === -1) {
        return -1
      }
      return prevIndex - nextIndex
    })
    .map((proxy) => proxy.name)

  proxyProviederList.value = providers

  let includesSmartGroup = false

  Object.entries(proxyMap.value).forEach(([name, proxy]) => {
    const iconReflect = iconReflectList.value.find((icon) => icon.name === name)

    if (iconReflect) {
      proxyMap.value[name].icon = iconReflect.icon
    }

    if (proxy.type.toLowerCase() === PROXY_TYPE.Smart) {
      includesSmartGroup = true
    }
  })

  if (includesSmartGroup) {
    initSmartWeights()
  }
}

export const handlerProxySelect = async (proxyGroupName: string, proxyName: string) => {
  const backend = activeBackend.value
  let operation: ReturnType<typeof beginProxySelection>
  const refresh = () =>
    fetchProxies((proxies) => operation?.observe(proxies[proxyGroupName])).catch(() => {})
  try {
    const proxyGroup = proxyMap.value[proxyGroupName]

    if (proxyGroup.type.toLowerCase() === PROXY_TYPE.LoadBalance) return
    if (proxyGroup.now === proxyName) {
      await fetchProxies()
      if (proxyGroup.now === proxyName) return
    }

    if (backend !== activeBackend.value) return
    operation = beginProxySelection(proxyMap.value[proxyGroupName], proxyName)
    await driver.proxies.select(proxyGroupName, proxyName)
    operation?.settle(true)
    if (backend !== activeBackend.value) return
    proxyMap.value[proxyGroupName].now = proxyName

    if (automaticDisconnection.value) {
      activeConnections.value
        .filter((c) => connectionAccessor().chains(c).includes(proxyGroupName))
        .forEach((c) => disconnectById(c.id).catch(() => {}))
    }
    refresh()
  } catch (e) {
    operation?.settle(false, e)
    if (activeBackend.value !== backend) return
    if (operation?.sameBackend()) refresh()
    notifyRequestError(e)
  }
}

export const clearProxyGroupFixed = async (name: string) => {
  const backend = activeBackend.value
  const group = proxyMap.value[name]
  if (!group?.fixed) return
  const operation = beginProxySelection(group, group.fixed, 'unpin')
  try {
    await driver.proxies.clearFixed(name)
    operation?.settle(true)
    if (activeBackend.value !== backend) return
    try {
      await fetchProxies((proxies) => operation?.observe(proxies[name]))
      if (activeBackend.value !== backend || (proxyMap.value[name] && !proxyMap.value[name].fixed))
        return
    } catch {
      if (activeBackend.value !== backend) return
    }
    showNotification({ content: 'unpinUnconfirmed' })
  } catch (error) {
    operation?.settle(false, error)
    if (activeBackend.value === backend) {
      if (operation)
        void fetchProxies((proxies) => operation.observe(proxies[name])).catch(() => {})
      notifyRequestError(error)
    }
  }
}

export const updateProxyProvider = (name: string) => driver.proxies.updateProvider(name)

export const proxyProviderHealthCheck = (name: string) => driver.proxies.healthCheckProvider(name)

export const fetchSmartWeights = () => driver.proxies.fetchSmartWeights()

export const flushSmartGroupWeights = () => driver.proxies.flushSmartWeights()
