#!/usr/bin/env node
// copy-extract - pull the visible copy of one page and run the messaging
// playbook's mechanical checks, so the messaging-review skill reasons over
// facts instead of eyeballing HTML. Dependency-free stdlib Node (read-only tier).
//
// Usage: node skills/messaging-review/copy-extract.mjs --url https://example.com [--jargon "word, word"] [--format json|text]
// Only public https:// pages are fetched: localhost, private, link-local and
// metadata hosts are refused before any request, on every redirect hop too.
// Exit 0 with {"ok":true,...}; exit 1 with {"ok":false,"error":...} when the page can't be read.
// --check-url <url> validates a URL without fetching it (exit 0 public, exit 1 refused).

import { lookup } from 'node:dns/promises'
import { BlockList, isIP } from 'node:net'

const VERSION = 2
const MAX_REDIRECTS = 5
const args = Object.fromEntries(
  process.argv.slice(2).reduce((pairs, arg, i, all) => (arg.startsWith('--') ? [...pairs, [arg.slice(2), all[i + 1]?.startsWith('--') ? true : all[i + 1] ?? true]] : pairs), []),
)
const target = typeof args['check-url'] === 'string' ? args['check-url'] : args.url
const url = typeof target === 'string' ? (/^[a-z][a-z0-9+.-]*:\/\//i.test(target) ? target : `https://${target}`) : null
const format = args.format === 'text' ? 'text' : 'json'

// Product-neutral words that belong to the system or to marketing filler, not
// the reader. Product-specific system words come from the skill's config via
// --jargon. Matched whole-word, case-insensitive.
const JARGON = [
  'leverage', 'leverages', 'seamless', 'seamlessly', 'robust', 'utilize', 'utilizes', 'synergy', 'synergies',
  'end-to-end', 'cutting-edge', 'next-generation', 'empower', 'empowers', 'revolutionize', 'revolutionary',
  'best-in-class', 'paradigm', 'world-class', 'game-changing', 'frictionless', 'turnkey', 'holistic',
  'mission-critical', 'enterprise-grade', 'state-of-the-art',
  ...(typeof args.jargon === 'string' ? args.jargon.split(',').map((t) => t.trim()).filter(Boolean) : []),
].filter((t, i, list) => list.findIndex((u) => u.toLowerCase() === t.toLowerCase()) === i)
const GENERIC_LINKS = /^(learn more|read more|click here|more|submit|continue|get started|details|the details live in the docs)$/i

const decode = (s) =>
  s
    .replace(/&nbsp;/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;|&#39;|&apos;/g, "'")
    .replace(/&#(\d+);/g, (_, n) => String.fromCodePoint(Number(n)))
    .replace(/&#x([0-9a-f]+);/gi, (_, n) => String.fromCodePoint(parseInt(n, 16)))
const text = (html) => decode(html.replace(/<[^>]+>/g, ' ')).replace(/\s+/g, ' ').trim()
const all = (html, tag) => [...html.matchAll(new RegExp(`<${tag}\\b[^>]*>([\\s\\S]*?)</${tag}>`, 'gi'))].map((m) => text(m[1])).filter(Boolean)
const sentences = (block) => block.split(/(?<=[.!?])\s+/).map((s) => s.trim()).filter(Boolean)
const words = (s) => s.split(/\s+/).filter(Boolean).length
// Animated labels often render twice ("Learn more Learn more"); keep one copy.
const once = (s) => {
  const half = s.split(' ')
  const n = half.length / 2
  return Number.isInteger(n) && half.slice(0, n).join(' ') === half.slice(n).join(' ') ? half.slice(0, n).join(' ') : s
}

function fail(error) {
  console.log(JSON.stringify({ ok: false, url, error, extractor_version: VERSION }))
  process.exit(1)
}

// Addresses a public page never lives on: loopback, private, shared, link-local
// (cloud metadata), multicast, reserved and documentation ranges.
const BLOCKED = new BlockList()
for (const [net, bits] of [
  ['0.0.0.0', 8], ['10.0.0.0', 8], ['100.64.0.0', 10], ['127.0.0.0', 8], ['169.254.0.0', 16], ['172.16.0.0', 12],
  ['192.0.0.0', 24], ['192.0.2.0', 24], ['192.168.0.0', 16], ['198.18.0.0', 15], ['198.51.100.0', 24],
  ['203.0.113.0', 24], ['224.0.0.0', 4], ['240.0.0.0', 4],
]) BLOCKED.addSubnet(net, bits, 'ipv4')
for (const [net, bits] of [
  ['::', 128], ['::1', 128], ['100::', 64], ['2001:db8::', 32],
  ['fc00::', 7], ['fe80::', 10], ['fec0::', 10], ['ff00::', 8],
]) BLOCKED.addSubnet(net, bits, 'ipv6')
const BLOCKED_HOSTS = /^(localhost|metadata|metadata\.google\.internal|instance-data)$|\.(localhost|local|internal|intranet|lan|home\.arpa|corp|private)$/i

// IPv4-mapped IPv6 (::ffff:7f00:1 or ::ffff:127.0.0.1) is judged as the IPv4 it
// carries. (No ::ffff:0:0/96 rule above: BlockList would match every IPv4 against it.)
const mappedV4 = (ip) => {
  const m = ip.toLowerCase().match(/^::ffff:(?:([0-9.]+)|([0-9a-f]{1,4}):([0-9a-f]{1,4}))$/)
  if (!m) return null
  if (m[1]) return m[1]
  const hi = parseInt(m[2], 16)
  const lo = parseInt(m[3], 16)
  return [hi >> 8, hi & 255, lo >> 8, lo & 255].join('.')
}
const blockedIP = (ip) => {
  const v4 = mappedV4(ip)
  if (v4) return BLOCKED.check(v4, 'ipv4')
  return BLOCKED.check(ip, isIP(ip) === 6 ? 'ipv6' : 'ipv4')
}

// Refuse anything that is not a public https:// page. Resolves the host and
// rejects it when any address it resolves to is internal.
async function publicURL(raw) {
  let u
  try {
    u = new URL(raw)
  } catch {
    return { error: `not a valid URL: ${raw}` }
  }
  if (u.protocol !== 'https:') return { error: `refused ${raw}: only https:// URLs are fetched` }
  if (u.username || u.password) return { error: `refused ${raw}: credentials in URL` }
  const host = u.hostname.replace(/^\[|\]$/g, '').replace(/\.$/, '')
  if (!host || BLOCKED_HOSTS.test(host)) return { error: `refused ${raw}: internal host` }
  let addrs
  if (isIP(host)) addrs = [host]
  else {
    try {
      addrs = (await lookup(host, { all: true, verbatim: true })).map((a) => a.address)
    } catch (e) {
      return { error: `cannot resolve ${host}: ${e instanceof Error ? e.message : String(e)}` }
    }
  }
  if (addrs.length === 0 || addrs.some(blockedIP)) return { error: `refused ${raw}: resolves to a private or internal address` }
  return { url: u.href }
}

if (!url) fail('pass --url <page>')

if (args['check-url'] !== undefined) {
  const checked = await publicURL(url)
  console.log(JSON.stringify(checked.error ? { ok: false, url, error: checked.error } : { ok: true, url: checked.url }))
  process.exit(checked.error ? 1 : 0)
}

// Follow redirects by hand so every hop passes the same public-URL check.
let html
try {
  let next = url
  for (let hop = 0; ; hop++) {
    const checked = await publicURL(next)
    if (checked.error) fail(checked.error)
    const res = await fetch(checked.url, { headers: { 'user-agent': 'diel-messaging-review/1' }, redirect: 'manual', signal: AbortSignal.timeout(20000) })
    if (res.status >= 300 && res.status < 400 && res.headers.get('location')) {
      if (hop >= MAX_REDIRECTS) fail(`too many redirects (> ${MAX_REDIRECTS})`)
      next = new URL(res.headers.get('location'), checked.url).href
      continue
    }
    if (!res.ok) fail(`HTTP ${res.status}`)
    html = await res.text()
    break
  }
} catch (e) {
  fail(e instanceof Error ? e.message : String(e))
}

const page = html.replace(/<(script|style|noscript|svg|template)\b[\s\S]*?<\/\1>/gi, ' ')
// Navigation and footers repeat on every page; the message lives in between.
const body = page.replace(/<(nav|footer)\b[\s\S]*?<\/\1>/gi, ' ')

const title = text(page.match(/<title[^>]*>([\s\S]*?)<\/title>/i)?.[1] ?? '')
const description = decode(page.match(/<meta[^>]+name=["']description["'][^>]*content=["']([^"']*)["']/i)?.[1] ?? '')
const h1 = all(body, 'h1')
const h2 = all(body, 'h2')
const h3 = all(body, 'h3')
const paragraphs = all(body, 'p').filter((p) => words(p) >= 3)
const buttons = [...all(page, 'button'), ...all(page, 'a').filter((a) => words(a) <= 12)].map(once).filter((t, i, list) => list.indexOf(t) === i)
const lists = [...body.matchAll(/<(ul|ol)\b[^>]*>([\s\S]*?)<\/\1>/gi)].map((m) => all(m[2], 'li')).filter((items) => items.length > 0)

const blocks = [...h1, ...h2, ...h3, ...paragraphs]
const corpus = blocks.join('\n')

// "A does. B does. C pays." - three or more short sentences in a row inside one block.
const fragmentChains = blocks.filter((b) => {
  let run = 0
  for (const s of sentences(b)) {
    run = words(s) <= 4 ? run + 1 : 0
    if (run >= 3) return true
  }
  return false
})

const jargon = JARGON.flatMap((term) => {
  const pattern = term.replace(/[.*+?^${}()|[\]\\]/g, '\\$&').replace(/[- ]/g, '[- ]')
  const hits = corpus.match(new RegExp(`(?<![\\w-])${pattern}(?![\\w-])`, 'gi'))
  return hits ? [{ term, count: hits.length }] : []
})

const report = {
  ok: true,
  url,
  extractor_version: VERSION,
  fetched_at: new Date().toISOString(),
  title,
  description,
  hero: { headline: h1[0] ?? null, words: h1[0] ? words(h1[0]) : 0, subline: paragraphs[0] ?? null },
  headings: { h1, h2, h3 },
  paragraphs: paragraphs.slice(0, 40),
  buttons: buttons.slice(0, 40),
  checks: {
    sections: h2.length,
    fragment_chains: fragmentChains,
    jargon,
    generic_links: buttons.filter((b) => GENERIC_LINKS.test(b)),
    long_sequences: lists.filter((items) => items.length > 3).map((items) => items.slice(0, 8)),
    hero_too_long: h1[0] ? words(h1[0]) > 14 : false,
    no_hero: h1.length === 0,
  },
}

if (format === 'text') {
  console.log(`# ${report.url}\nHero: ${report.hero.headline}\nSubline: ${report.hero.subline}\nSections (h2): ${report.checks.sections}`)
  console.log(`Fragment chains: ${fragmentChains.length}\nJargon: ${jargon.map((j) => `${j.term}×${j.count}`).join(', ') || 'none'}`)
  console.log(`Generic links: ${report.checks.generic_links.join(', ') || 'none'}`)
} else {
  console.log(JSON.stringify(report, null, 2))
}
