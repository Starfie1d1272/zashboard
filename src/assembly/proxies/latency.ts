import { driver } from '@/assembly/driver'
import { IPV6_TEST_URL, NOT_CONNECTED, PROXY_TYPE, SPEEDTEST_MODE } from '@/constant'
import { isProxyGroup } from '@/helper'
import { showNotification } from '@/helper/notification'
import { i18n } from '@/i18n'
import { independentLatencyTest, IPv6test, speedtestMode, speedtestTimeout } from '@/store/settings'
import axios from 'axios'
import pLimit from 'p-limit'
import { fetchProxies } from './actions'
import {
  getHistoryByName,
  getLatencyByName,
  getNowProxyNodeName,
  getProviderNameByProxy,
  getTestUrl,
  IPv6Map,
  isLatencyTestable,
  proxyGroupList,
  proxyMap,
  speedtestUrlWithDefault,
} from './state'

// A Mihomo probe failure is a measurement, not evidence of a stopped controller.
const latencyErrorKey = (error: unknown, group = false) => {
  if (axios.isAxiosError(error)) {
    const status = error.response?.status
    if (!group && status === 503) return 'latencyNodeUnavailable'
    if (!group && status === 504) return 'latencyNodeTimeout'
    if (
      group &&
      status === 504 &&
      error.response?.data?.message === 'get delay: all proxies timeout'
    )
      return 'latencyGroupUnavailable'
    if (status === 401 || status === 403) return 'latencyControllerUnauthorized'
    if (
      status === 408 ||
      status === 504 ||
      error.code === 'ECONNABORTED' ||
      error.code === 'ETIMEDOUT'
    )
      return 'latencyControllerTimeout'
    if (status !== undefined) return 'latencyControllerRejected'
  }
  return 'latencyControllerUnavailable'
}

const isNodeProbeFailure = (key: string) =>
  key === 'latencyNodeUnavailable' || key === 'latencyNodeTimeout'

const testNodeLatency = (proxyName: string, url: string, timeout: number) => {
  const providerName = getProviderNameByProxy(proxyName)

  if (providerName) {
    return driver.proxies.testProviderNode(providerName, proxyName, url, timeout)
  }

  return driver.proxies.testNode(proxyName, url, timeout)
}

const latencyTestForSingle = async (proxyName: string, url: string, timeout: number) => {
  const now = getNowProxyNodeName(proxyName)

  if (IPv6test.value) {
    try {
      IPv6Map.value[now] = (await testNodeLatency(now, IPV6_TEST_URL, 2000)) > NOT_CONNECTED
    } catch {
      IPv6Map.value[now] = false
    }
  }

  return await testNodeLatency(independentLatencyTest.value ? proxyName : now, url, timeout)
}

const getNameForNotification = (name: string, url: string) => {
  if (independentLatencyTest.value) {
    return `${name}\n@${url}`
  }

  return name
}

export const proxyLatencyTest = async (
  proxyName: string,
  url = speedtestUrlWithDefault.value,
  timeout = speedtestTimeout.value,
) => {
  try {
    await latencyTestForSingle(proxyName, url, timeout)
  } catch (error) {
    showNotification({ content: latencyErrorKey(error), type: 'alert-error' })
  } finally {
    await fetchProxies().catch(() => {})
  }
}

const setHistory = (proxyName: string, delay: number, groupName?: string) => {
  const history = getHistoryByName(proxyName, groupName)

  history?.push({
    time: new Date().toISOString(),
    delay,
  })
}

const TIP_KEY = 'testLatencyOneByOneWithTip'
const limiter = pLimit(5)

const testLatencyOneByOneWithTip = async (
  tipName: string,
  nodes: string[],
  url = speedtestUrlWithDefault.value,
  groupName?: string,
) => {
  const total = nodes.length
  let testDone = 0
  let testFailed = 0
  let requestError: string | undefined

  await Promise.allSettled(
    nodes.map((name) =>
      limiter(async () => {
        try {
          const delay = await latencyTestForSingle(
            name,
            url,
            Math.min(2000, speedtestTimeout.value),
          )

          setHistory(name, delay, groupName)
        } catch (error) {
          const key = latencyErrorKey(error)
          if (isNodeProbeFailure(key)) {
            testFailed++
            setHistory(name, NOT_CONNECTED, groupName)
          } else {
            requestError ??= key
          }
        } finally {
          testDone++
          showNotification({
            content: 'testFinishedTip',
            key: TIP_KEY + tipName,
            params: {
              name: getNameForNotification(tipName, url),
              total: total.toString(),
              number: testDone.toString(),
            },
            type: 'alert-info',
            timeout: 0,
          })
        }
      }),
    ),
  )

  await fetchProxies().catch(() => {})

  if (requestError) {
    showNotification({ content: requestError, key: TIP_KEY + tipName, type: 'alert-error' })
    return
  }

  showNotification({
    content: 'testFinishedResultTip',
    key: TIP_KEY + tipName,
    params: {
      name: getNameForNotification(tipName, url),
      total: total.toString(),
      success: `${total - testFailed}`,
      failed: `${testFailed}`,
    },
    type: testFailed ? 'alert-warning' : 'alert-success',
    timeout: 3000,
  })
}

export const proxyGroupLatencyTest = async (proxyGroupName: string) => {
  const proxyNode = proxyMap.value[proxyGroupName]
  const all = (proxyNode.all ?? []).filter(isLatencyTestable)
  const url = getTestUrl(proxyGroupName)

  if (
    speedtestMode.value === SPEEDTEST_MODE.DASHBOARD &&
    [PROXY_TYPE.Selector, PROXY_TYPE.LoadBalance, PROXY_TYPE.Smart].includes(
      proxyNode.type.toLowerCase() as PROXY_TYPE,
    )
  ) {
    if (proxyNode.fixed) {
      driver.proxies.clearFixed(proxyGroupName).catch(() => {})
    }
    return testLatencyOneByOneWithTip(proxyGroupName, all, url, proxyGroupName)
  }

  const timeout = Math.max(5000, speedtestTimeout.value)

  if (IPv6test.value) {
    try {
      const ipv6LatencyResult = await driver.proxies.testGroup(
        proxyGroupName,
        IPV6_TEST_URL,
        timeout,
      )

      all?.forEach((name) => {
        IPv6Map.value[getNowProxyNodeName(name)] = ipv6LatencyResult[name] > NOT_CONNECTED
      })
    } catch {
      all?.forEach((name) => {
        IPv6Map.value[getNowProxyNodeName(name)] = false
      })
    }
  }
  try {
    await driver.proxies.testGroup(proxyGroupName, url, timeout)
  } catch (error) {
    const key = latencyErrorKey(error, true)
    if (key === 'latencyGroupUnavailable') {
      await fetchProxies().catch(() => {})
      for (const name of all) setHistory(name, NOT_CONNECTED, proxyGroupName)
    }
    showNotification({ content: key, type: 'alert-error' })
    return
  }

  await fetchProxies().catch(() => {})
  const total = all.length
  const testFailed = all.filter(
    (name) => getLatencyByName(name, proxyGroupName) === NOT_CONNECTED,
  ).length

  showNotification({
    content: 'testFinishedResultTip',
    key: TIP_KEY + proxyGroupName,
    params: {
      name: getNameForNotification(proxyGroupName, url),
      total: total.toString(),
      success: `${total - testFailed}`,
      failed: `${testFailed}`,
    },
    type: testFailed ? 'alert-warning' : 'alert-success',
    timeout: 3000,
  })
}

export const allProxiesLatencyTest = async () => {
  if (independentLatencyTest.value) {
    const limit = pLimit(3)

    return await Promise.all(
      proxyGroupList.value.map((proxyGroupName) =>
        limit(async () => {
          await proxyGroupLatencyTest(proxyGroupName)
        }),
      ),
    )
  }

  const proxyNode = Object.keys(proxyMap.value).filter(
    (proxy) => !isProxyGroup(proxy) && isLatencyTestable(proxy),
  )

  return testLatencyOneByOneWithTip(i18n.global.t('all'), proxyNode)
}
