import fs from 'node:fs'
import path from 'node:path'
import { gzipSync } from 'node:zlib'

const root = path.resolve(import.meta.dirname, '..')
const html = fs.readFileSync(path.join(root, 'dist/index.html'), 'utf8')
const script = html.match(/<script[^>]+src="([^"]+)"/)?.[1]
const style = html.match(/<link[^>]+href="([^"]+\.css)"/)?.[1]
if (!script || !style) throw new Error('无法从 dist/index.html 定位入口资源')

const measure = asset => {
  const file = path.join(root, 'dist', asset.replace(/^\//, ''))
  const raw = fs.readFileSync(file)
  return { asset, raw: raw.length, gzip: gzipSync(raw).length }
}
const js = measure(script), css = measure(style)
const limits = { jsGzip: 150 * 1024, cssGzip: 40 * 1024 }
console.log(JSON.stringify({ js, css, limits }))
if (js.gzip > limits.jsGzip) throw new Error(`入口 JS gzip ${js.gzip} 超过预算 ${limits.jsGzip}`)
if (css.gzip > limits.cssGzip) throw new Error(`入口 CSS gzip ${css.gzip} 超过预算 ${limits.cssGzip}`)
