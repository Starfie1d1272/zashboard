import axios from 'axios'

type Site = 'baidu' | 'cloudflare' | 'github' | 'youtube'

const probeSite = async (site: Site) => {
  try {
    const { data } = await axios.get<{ delay: number }>(`/ohos/probes/latency/${site}`, {
      timeout: 5000,
    })
    return Number.isFinite(data.delay) && data.delay > 0 ? data.delay : 0
  } catch {
    return 0
  }
}

export const getCloudflareLatencyAPI = () => probeSite('cloudflare')
export const getYouTubeLatencyAPI = () => probeSite('youtube')
export const getGithubLatencyAPI = () => probeSite('github')
export const getBaiduLatencyAPI = () => probeSite('baidu')
