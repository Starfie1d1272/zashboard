import { createReadStream, statSync } from 'node:fs'
import { extname, resolve, sep } from 'node:path'

const MIME = {
  '.css': 'text/css',
  '.html': 'text/html; charset=utf-8',
  '.ico': 'image/x-icon',
  '.jpg': 'image/jpeg',
  '.js': 'text/javascript',
  '.json': 'application/json',
  '.md': 'text/plain; charset=utf-8',
  '.png': 'image/png',
  '.svg': 'image/svg+xml',
  '.ttf': 'font/ttf',
  '.webmanifest': 'application/manifest+json',
  '.webp': 'image/webp',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
}

export const servePanel = (root, prefix) => (pathname, res) => {
  let file
  try {
    const requested = decodeURIComponent(pathname.slice(prefix.length)) || 'index.html'
    file = resolve(root, requested)
  } catch {
    res.writeHead(400)
    return res.end()
  }

  if (!file.startsWith(root + sep) || !statSync(file, { throwIfNoEntry: false })?.isFile()) {
    res.writeHead(404)
    return res.end()
  }

  res.writeHead(200, { 'content-type': MIME[extname(file)] ?? 'application/octet-stream' })
  createReadStream(file).pipe(res)
}
