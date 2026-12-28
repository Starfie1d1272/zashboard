import { driver } from '@/assembly/driver'
import { IPV6_TEST_URL, NOT_CONNECTED, PROXY_TYPE, SPEEDTEST_MODE } from '@/constant'
import { isProxyGroup } from '@/helper'
import { dismissNotification, showNotification } from '@/helper/notification'
import { i18n } from '@/i18n'
import { independentLatencyTest, IPv6test, speedtestMode, speedtestTimeout } from '@/store/settings'
import { activeBackend } from '@/store/setup'
import axios from 'axios'
import pLimit from 'p-limit'
import { fetchProxies } from './actions'
import {
  getNowProxyNodeName,
  getProviderNameByProxy,
  getTestUrl,
  isLatencyTestable,
  proxyGroupList,
  proxyMap,
  recordLatencySample,
  speedtestUrlWithDefault,
} from './state'

// A Mihomo probe failure is a measurement, not evidence of a stopped controller.
const latencyErrorKey = (error: unknown, group = false) => {
  if (axios.isAxiosError(error)) {
    const status = error.response?.status
    const message = error.response?.data?.message
    // Match Mihomo's probe error payloads, not gateway HTTP status alone.
    if (!group && status === 503 && message === 'An error occurred in the delay test')
      return 'latencyNodeUnavailable'
    if (!group && status === 504 && message === 'Timeout') return 'latencyNodeTimeout'
    if (group && status === 504 && message === 'get delay: all proxies timeout')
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

// Don't let delayed work from an old profile issue requests or publish evidence
// against whichever controller the user switched to while probes were queued.
const controllerGuard = () => {
  const backend = activeBackend.value
  return () => activeBackend.value === backend
}

const probeNode = (name: string) =>
  independentLatencyTest.value ? name : getNowProxyNodeName(name)

const latencyTestForSingle = async (
  name: string,
  url: string,
  timeout: number,
  isCurrent: () => boolean,
) => {
  if (IPv6test.value) {
    try {
      const delay = await testNodeLatency(name, IPV6_TEST_URL, 2000)
      if (isCurrent() && isDelay(delay)) recordLatencySample(name, IPV6_TEST_URL, delay)
    } catch (error) {
      if (isCurrent() && isNodeProbeFailure(latencyErrorKey(error))) {
        recordLatencySample(name, IPV6_TEST_URL, NOT_CONNECTED)
      }
    }
  }

  if (isCurrent()) return testNodeLatency(name, url, timeout)
}

const isDelay = (delay: unknown): delay is number =>
  typeof delay === 'number' && Number.isFinite(delay) && delay >= NOT_CONNECTED

const getNameForNotification = (name: string, url: string) => {
  // Toast translations render formatted HTML; measured group and target names are text.
  const text = document.createElement('span')
  text.textContent = independentLatencyTest.value ? name + '\n@' + url : name
  return text.innerHTML
}

export const proxyLatencyTest = async (
  proxyName: string,
  url = speedtestUrlWithDefault.value,
  timeout = speedtestTimeout.value,
) => {
  const isCurrent = controllerGuard()
  const name = probeNode(proxyName)
  try {
    const delay = await latencyTestForSingle(name, url, timeout, isCurrent)
    if (isCurrent() && isDelay(delay)) recordLatencySample(name, url, delay)
  } catch (error) {
    if (!isCurrent()) return
    const key = latencyErrorKey(error)
    if (isNodeProbeFailure(key)) recordLatencySample(name, url, NOT_CONNECTED)
    showNotification({ content: key, type: 'alert-error' })
  } finally {
    if (isCurrent()) await fetchProxies().catch(() => {})
  }
}

const TIP_KEY = 'testLatencyOneByOneWithTip'
const limiter = pLimit(5)

const showTestResult = (
  name: string,
  url: string,
  total: number,
  success: number,
  failed: number,
) => {
  const unknown = total - success - failed
  showNotification({
    content: unknown ? 'testResultWithUnknown' : 'testFinishedResultTip',
    key: TIP_KEY + name,
    params: {
      name: getNameForNotification(name, url),
      total: String(total),
      success: String(success),
      failed: String(failed),
      unknown: String(unknown),
    },
    type: failed || unknown ? 'alert-warning' : 'alert-success',
    timeout: 3000,
  })
}

const testLatencyOneByOneWithTip = async (
  tipName: string,
  nodes: string[],
  url = speedtestUrlWithDefault.value,
) => {
  const total = nodes.length
  let testDone = 0
  let success = 0
  let failed = 0
  let requestError: string | undefined
  const isCurrent = controllerGuard()

  await Promise.allSettled(
    nodes.map((proxyName) =>
      limiter(async () => {
        if (!isCurrent()) return
        const name = probeNode(proxyName)
        try {
          const delay = await latencyTestForSingle(
            name,
            url,
            Math.min(2000, speedtestTimeout.value),
            isCurrent,
          )

          if (!isCurrent() || !isDelay(delay)) return
          recordLatencySample(name, url, delay)
          if (delay > NOT_CONNECTED) success++
          else failed++
        } catch (error) {
          if (!isCurrent()) return
          const key = latencyErrorKey(error)
          if (isNodeProbeFailure(key)) {
            failed++
            recordLatencySample(name, url, NOT_CONNECTED)
          } else {
            requestError ??= key
          }
        } finally {
          if (isCurrent()) {
            testDone++
            showNotification({
              content: 'testFinishedTip',
              key: TIP_KEY + tipName,
              params: {
                name: getNameForNotification(tipName, url),
                total: String(total),
                number: String(testDone),
              },
              type: 'alert-info',
              timeout: 0,
            })
          }
        }
      }),
    ),
  )

  if (isCurrent()) await fetchProxies().catch(() => {})
  if (!isCurrent()) {
    dismissNotification(TIP_KEY + tipName)
    return
  }
  if (requestError) {
    showNotification({ content: requestError, key: TIP_KEY + tipName, type: 'alert-error' })
    return
  }
  showTestResult(tipName, url, total, success, failed)
}

export const proxyGroupLatencyTest = async (proxyGroupName: string) => {
  const proxyNode = proxyMap.value[proxyGroupName]
  if (!proxyNode) return
  const all = (proxyNode.all ?? []).filter(isLatencyTestable)
  const isCurrent = controllerGuard()
  const url = getTestUrl(proxyGroupName)

  if (
    speedtestMode.value === SPEEDTEST_MODE.DASHBOARD &&
    [PROXY_TYPE.Selector, PROXY_TYPE.LoadBalance, PROXY_TYPE.Smart].includes(
      proxyNode.type.toLowerCase() as PROXY_TYPE,
    )
  ) {
    return testLatencyOneByOneWithTip(proxyGroupName, all, url)
  }

  const timeout = Math.max(5000, speedtestTimeout.value)

  if (IPv6test.value) {
    try {
      const ipv6LatencyResult = await driver.proxies.testGroup(
        proxyGroupName,
        IPV6_TEST_URL,
        timeout,
      )

      if (!isCurrent()) return
      for (const name of all) {
        const delay = ipv6LatencyResult?.[name]
        if (isDelay(delay)) recordLatencySample(name, IPV6_TEST_URL, delay)
      }
    } catch {
      // A failed IPv6 group request supplies no new evidence for any node.
    }
  }
  if (!isCurrent()) return
  try {
    const results = await driver.proxies.testGroup(proxyGroupName, url, timeout)
    if (!isCurrent()) return
    let success = 0
    let failed = 0
    for (const name of all) {
      const delay = results?.[name]
      if (!isDelay(delay)) continue
      recordLatencySample(name, url, delay)
      if (delay > NOT_CONNECTED) success++
      else failed++
    }
    await fetchProxies().catch(() => {})
    if (isCurrent()) showTestResult(proxyGroupName, url, all.length, success, failed)
  } catch (error) {
    if (!isCurrent()) return
    // A failed group request doesn't identify each attempted member. Don't
    // manufacture per-node failures or count absent responses as failures.
    showNotification({ content: latencyErrorKey(error, true), type: 'alert-error' })
  }
}

export const allProxiesLatencyTest = async () => {
  if (independentLatencyTest.value) {
    const limit = pLimit(3)
    const isCurrent = controllerGuard()

    return await Promise.all(
      proxyGroupList.value.map((proxyGroupName) =>
        limit(async () => {
          if (isCurrent()) await proxyGroupLatencyTest(proxyGroupName)
        }),
      ),
    )
  }

  const proxyNode = Object.keys(proxyMap.value).filter(
    (proxy) => !isProxyGroup(proxy) && isLatencyTestable(proxy),
  )

  return testLatencyOneByOneWithTip(i18n.global.t('all'), proxyNode)
}
