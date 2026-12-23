import axios from 'axios'
import pLimit from 'p-limit'
import { hostAuthorization } from './http'

const limit = pLimit(3)
const pending = new Map<string, Promise<unknown>>()

// One queue for automatic and manual latency/IP checks. A pagehidden session
// rejects stale queued probes locally, and the existing interceptor aborts in-flight requests.
export const fetchOverviewProbe = <T>(kind: 'latency' | 'ip', service: string): Promise<T> => {
  const key = `${kind}/${service}`
  const existing = pending.get(key)
  if (existing) return existing as Promise<T>
  const result = limit(async () => {
    hostAuthorization()
    const { data } = await axios.get<T>(`/ohos/probes/${key}`, { timeout: 5000 })
    return data
  }).finally(() => pending.delete(key))
  pending.set(key, result)
  return result
}
