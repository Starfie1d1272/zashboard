import { fetchOverviewProbe } from './overview-probes'

type Site = 'baidu' | 'cloudflare' | 'github' | 'youtube'

const probeSite = async (site: Site) => {
  try {
    const data = await fetchOverviewProbe<{ delay: number }>('latency', site)
    return Number.isFinite(data.delay) && data.delay > 0 ? data.delay : 0
  } catch {
    return 0
  }
}

export const getCloudflareLatencyAPI = () => probeSite('cloudflare')
export const getYouTubeLatencyAPI = () => probeSite('youtube')
export const getGithubLatencyAPI = () => probeSite('github')
export const getBaiduLatencyAPI = () => probeSite('baidu')
