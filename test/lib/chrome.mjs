// 启动一次性的 headless Chrome:用临时 user-data-dir,跑完就删,不碰用户自己的浏览器配置。
import { spawn } from 'node:child_process'
import { existsSync } from 'node:fs'
import { mkdtemp, readFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { sleep } from './cdp.mjs'

const CANDIDATES = [
  process.env.CHROME_BIN,
  'google-chrome-stable',
  'google-chrome',
  'chromium',
  'chromium-browser',
  '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  'C:/Program Files/Google/Chrome/Application/chrome.exe',
].filter(Boolean)

const resolveChrome = () => {
  for (const candidate of CANDIDATES) {
    // 带路径的候选要求文件真的在;裸命令名交给 PATH 解析,启动失败时再报错
    if (!candidate.includes('/') && !candidate.includes('\\')) return candidate
    if (existsSync(candidate)) return candidate
  }

  throw new Error(
    `没找到 Chrome。装一个 Chrome / Chromium,或用 CHROME_BIN 指定可执行文件路径。已尝试:\n  ${CANDIDATES.join('\n  ')}`,
  )
}

export const launchChrome = async ({ headless = true, args = [] } = {}) => {
  const binary = resolveChrome()
  const userDataDir = await mkdtemp(join(tmpdir(), 'zashboard-perf-'))
  const child = spawn(
    binary,
    [
      headless ? '--headless=new' : '',
      '--remote-debugging-port=0',
      '--remote-debugging-address=127.0.0.1',
      `--user-data-dir=${userDataDir}`,
      '--no-first-run',
      '--no-default-browser-check',
      '--disable-gpu',
      '--disable-extensions',
      // 后台标签页会被降频,基准数据会失真
      '--disable-background-timer-throttling',
      '--disable-renderer-backgrounding',
      ...args,
      'about:blank',
    ].filter(Boolean),
    { stdio: ['ignore', 'ignore', 'pipe'] },
  )

  let stderr = ''
  let spawnError
  child.stderr.setEncoding('utf8')
  child.stderr.on('data', (data) => (stderr = (stderr + data).slice(-4096)))
  child.on('error', (error) => (spawnError = error))

  const close = async () => {
    if (child.pid && child.exitCode === null && child.signalCode === null) {
      const exited = new Promise((resolve) => child.once('exit', resolve))
      child.kill()
      await Promise.race([exited, sleep(3000)])
      if (child.exitCode === null && child.signalCode === null) {
        child.kill('SIGKILL')
        await Promise.race([exited, sleep(1000)])
      }
      if (child.exitCode === null && child.signalCode === null) {
        throw new Error('Chrome did not exit before profile cleanup')
      }
    }
    // Chromium helper processes may still finish cache writes after parent exit.
    // Retry the transient recursive-remove errors, but never suppress failure.
    await rm(userDataDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
  }

  // Let Chrome bind the actual port rather than releasing a reserved port
  // before spawn. This file belongs to this isolated browser profile.
  // Hosted Chrome has taken more than 10s before advertising DevTools.
  // Bound startup independently of the existing browser assertions.
  const deadline = Date.now() + 20000
  let lastError
  try {
    while (Date.now() < deadline) {
      if (spawnError) throw spawnError
      if (child.exitCode !== null || child.signalCode !== null) {
        throw new Error(`Chrome exited (code=${child.exitCode}, signal=${child.signalCode})`)
      }
      try {
        let portText, browserPath
        try {
          ;[portText, browserPath] = (
            await readFile(join(userDataDir, 'DevToolsActivePort'), 'utf8')
          )
            .trim()
            .split('\n')
        } catch (error) {
          // Chrome can advertise its endpoint before the profile file is
          // visible (observed on hosted Linux). Only trust this child's stderr.
          const announced = stderr.match(
            /DevTools listening on ws:\/\/127\.0\.0\.1:(\d+)(\/devtools\/browser\/[a-f0-9-]+)/,
          )
          if (!announced) throw error
          ;[, portText, browserPath] = announced
        }
        const port = Number(portText)
        if (
          !Number.isInteger(port) ||
          port < 1 ||
          port > 65535 ||
          !browserPath?.startsWith('/devtools/browser/')
        ) {
          throw new Error('Chrome did not report a valid DevTools endpoint')
        }
        const response = await fetch(`http://127.0.0.1:${port}/json/version`, {
          signal: AbortSignal.timeout(Math.max(1, Math.min(500, deadline - Date.now()))),
        })
        if (!response.ok) throw new Error(`DevTools returned HTTP ${response.status}`)
        const { webSocketDebuggerUrl } = await response.json()
        const endpoint = new URL(webSocketDebuggerUrl)
        if (
          endpoint.protocol !== 'ws:' ||
          endpoint.hostname !== '127.0.0.1' ||
          Number(endpoint.port) !== port ||
          endpoint.pathname !== browserPath
        ) {
          throw new Error('DevTools endpoint does not belong to the launched browser')
        }
        return { port, close }
      } catch (error) {
        lastError = error
        await sleep(100)
      }
    }
    throw new Error(`Chrome DevTools startup timed out: ${lastError?.message || 'no endpoint'}`)
  } catch (error) {
    await close()
    throw new Error(
      `${error.message} (${binary})\nChrome stderr (last 4096 chars):\n${stderr || '(empty)'}`,
      { cause: error },
    )
  }
}
