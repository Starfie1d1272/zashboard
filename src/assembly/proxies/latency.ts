import { ControllerRequestError } from '@/api/http'
import { driver } from '@/assembly/driver'
import { IPV6_TEST_URL, NOT_CONNECTED, PROXY_TYPE, SPEEDTEST_MODE } from '@/constant'
import { isProxyGroup } from '@/helper'
import { showNotification } from '@/helper/notification'
import { notifyRequestError } from '@/helper/request-error'
import { i18n } from '@/i18n'
import { independentLatencyTest, IPv6test, speedtestMode, speedtestTimeout } from '@/store/settings'
import pLimit from 'p-limit'
import { fetchProxies } from './actions'
import {
  getHistoryByName,
  getNowProxyNodeName,
  getProviderNameByProxy,
  getTestUrl,
  IPv6Map,
  isLatencyTestable,
  proxyGroupList,
  proxyMap,
  speedtestUrlWithDefault,
} from './state'

const testNodeLatency = (proxyName: string, url: string, timeout: number) => {
  const providerName = getProviderNameByProxy(proxyName)

  if (providerName) {
    return driver.proxies.testProviderNode(providerName, proxyName, url, timeout)
  }

  return driver.proxies.testNode(proxyName, url, timeout)
}

const isNodeProbeFailure = (error: unknown) =>
  error instanceof ControllerRequestError &&
  (error.kind === 'node-unreachable' || error.kind === 'node-timeout')

const boundedTimeout = (ms: number) =>
  Number.isFinite(ms) && ms > 0 ? Math.max(250, Math.min(30_000, Math.round(ms))) : 5000

const latencyTestForSingle = async (proxyName: string, url: string, timeout: number) => {
  const now = getNowProxyNodeName(proxyName)

  if (IPv6test.value) {
    try {
      IPv6Map.value[now] = (await testNodeLatency(now, IPV6_TEST_URL, 2000)) > NOT_CONNECTED
    } catch {
      IPv6Map.value[now] = false
    }
  }

  return await testNodeLatency(
    independentLatencyTest.value ? proxyName : now,
    url,
    boundedTimeout(timeout),
  )
}

const getNameForNotification = (name: string, url: string) => {
  if (independentLatencyTest.value) {
    return `${name}\n@${url}`
  }

  return name
}

export const proxyLatencyTest = async (proxyName: string, groupName?: string) => {
  const url = getTestUrl(groupName)
  try {
    const delay = await latencyTestForSingle(proxyName, url, speedtestTimeout.value)
    await fetchProxies().catch(() => {})
    setHistory(proxyName, isValidDelay(delay) ? delay : NOT_CONNECTED, groupName)
  } catch (error) {
    if (isNodeProbeFailure(error)) {
      await fetchProxies().catch(() => {})
      setHistory(proxyName, NOT_CONNECTED, groupName)
    }
    notifyRequestError(error)
  }
}

const setHistory = (proxyName: string, delay: number, groupName?: string) => {
  const history = getHistoryByName(proxyName, groupName)

  if (!history || history.at(-1)?.delay === delay) return
  history.push({
    time: new Date().toISOString(),
    delay,
  })
}

const isValidDelay = (delay: number | undefined): delay is number =>
  typeof delay === 'number' && Number.isFinite(delay) && delay > NOT_CONNECTED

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
  const results = new Map<string, number>()
  let requestError: unknown

  await Promise.allSettled(
    nodes.map((name) =>
      limiter(async () => {
        try {
          const delay = await latencyTestForSingle(name, url, speedtestTimeout.value)
          results.set(name, isValidDelay(delay) ? delay : NOT_CONNECTED)
        } catch (error) {
          if (isNodeProbeFailure(error)) results.set(name, NOT_CONNECTED)
          else requestError ??= error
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
  for (const [name, delay] of results) setHistory(name, delay, groupName)
  if (results.size !== total) {
    notifyRequestError(requestError, TIP_KEY + tipName)
    return
  }
  const testFailed = [...results.values()].filter((delay) => !isValidDelay(delay)).length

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
  if (!proxyNode) return
  const all = (proxyNode.all ?? []).filter(isLatencyTestable)
  const url = getTestUrl(proxyGroupName)

  if (
    speedtestMode.value === SPEEDTEST_MODE.DASHBOARD &&
    [PROXY_TYPE.Selector, PROXY_TYPE.LoadBalance, PROXY_TYPE.Smart].includes(
      proxyNode.type.toLowerCase() as PROXY_TYPE,
    )
  ) {
    return testLatencyOneByOneWithTip(proxyGroupName, all, url, proxyGroupName)
  }

  const timeout = boundedTimeout(speedtestTimeout.value)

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
  let results: Record<string, number>
  try {
    results = await driver.proxies.testGroup(proxyGroupName, url, timeout)
  } catch (error) {
    if (!(error instanceof ControllerRequestError && error.kind === 'group-unreachable')) {
      notifyRequestError(error)
      return
    }
    await fetchProxies().catch(() => {})
    for (const name of all) setHistory(name, NOT_CONNECTED, proxyGroupName)
    notifyRequestError(error)
    return
  }

  await fetchProxies().catch(() => {})
  for (const name of all) {
    const delay = Object.hasOwn(results, name) ? results[name] : undefined
    setHistory(name, isValidDelay(delay) ? delay : NOT_CONNECTED, proxyGroupName)
  }
  const total = all.length
  const testFailed = all.filter(
    (name) => !Object.hasOwn(results, name) || !isValidDelay(results[name]),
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
