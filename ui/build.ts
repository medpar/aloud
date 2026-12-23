// Builds the web app into internal/web/dist, compressed and ready to embed.
//   bun build.ts          for a release
//   bun build.ts --dev    serve it on :5173 against a server on :4180
import { gzipSync } from 'node:zlib'
import { readdirSync, rmSync } from 'node:fs'
import { join } from 'node:path'

const here = import.meta.dir
const dist = join(here, '../internal/web/dist')
const hash = (b: string | Uint8Array) => Bun.hash(b).toString(36).slice(0, 8)

async function build(minify: boolean) {
  const files = new Map<string, Uint8Array>()
  const add = (name: string, body: string | Uint8Array) => files.set(name, typeof body === 'string' ? new TextEncoder().encode(body) : body)

  let css = await Bun.file(join(here, 'src/app.css')).text()
  const fonts: string[] = []
  for (const name of ['archivo', 'archivo-ext']) {
    const body = await Bun.file(join(here, `src/fonts/${name}.woff2`)).bytes()
    const to = `assets/${name}-${hash(body)}.woff2`
    add(to, body)
    fonts.push(to)
    css = css.replaceAll(`fonts/${name}.woff2`, `/${to}`)
  }
  if (minify) css = css.replace(/\/\*[\s\S]*?\*\//g, '').replace(/\s*\n\s*/g, '\n').replace(/\s*([{};,])\s*/g, '$1').replace(/;}/g, '}')

  const js = await Bun.build({
    entrypoints: [join(here, 'src/main.tsx')],
    minify,
    splitting: true,
    target: 'browser',
    naming: { entry: 'assets/[name]-[hash].js', chunk: 'assets/[name]-[hash].js' },
    define: { 'process.env.NODE_ENV': '"production"' },
  })
  if (!js.success) throw new AggregateError(js.logs, 'The bundle failed')
  let entry = ''
  for (const o of js.outputs) {
    const name = o.path.replace(/^\.?\//, '')
    if (o.kind === 'entry-point') entry = name
    add(name, new Uint8Array(await o.arrayBuffer()))
  }

  const style = `assets/app-${hash(css)}.css`
  add(style, css)
  for (const f of readdirSync(join(here, 'public'))) add(f, await Bun.file(join(here, 'public', f)).bytes())
  add('index.html', (await Bun.file(join(here, 'src/index.html')).text()).replace('{{css}}', `/${style}`).replace('{{js}}', `/${entry}`).replace('{{font}}', `/${fonts[0]}`))
  return files
}

if (process.argv.includes('--dev')) {
  const server = process.env.VOCERO_URL ?? 'http://127.0.0.1:4180'
  const mine = (p: string) => !/^\/(v1|auth|public|connect\/|m\/|mcp|oauth\/(consent|token|register)|openapi|llms|skill|hooks|l\/|a\/)/.test(p)
  Bun.serve({
    port: 5173,
    async fetch(req) {
      const url = new URL(req.url)
      if (!mine(url.pathname) || req.method !== 'GET') {
        const headers = new Headers(req.headers)
        headers.delete('Host')
        if (headers.has('Origin')) headers.set('Origin', server)
        return fetch(server + url.pathname + url.search, { method: req.method, headers, body: req.body, redirect: 'manual', decompress: false } as RequestInit)
      }
      try {
        const files = await build(false)
        const name = url.pathname.slice(1)
        const body = files.get(name) ?? (/\.\w+$/.test(name) ? undefined : files.get('index.html'))
        return body ? new Response(body, { headers: { 'Content-Type': Bun.file(files.has(name) ? name : 'index.html').type, 'Cache-Control': 'no-store' } }) : new Response('Not here', { status: 404 })
      } catch (e) {
        console.error(e)
        return new Response(String(e), { status: 500 })
      }
    },
  })
  console.log('http://localhost:5173')
} else {
  const files = await build(true)
  rmSync(dist, { recursive: true, force: true })
  await Bun.write(join(dist, '.keep'), '')
  let total = 0
  for (const [name, body] of [...files].sort()) {
    const z = gzipSync(body, { level: 9 })
    total += z.length
    console.log(`${(z.length / 1024).toFixed(1).padStart(7)} KB  ${name}`)
    await Bun.write(join(dist, name + '.gz'), z)
  }
  console.log(`${(total / 1024).toFixed(1).padStart(7)} KB  in total`)
}
