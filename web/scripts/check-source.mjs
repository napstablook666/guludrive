// Source-level contracts that build/typecheck alone cannot catch.
// Pure Node script (no dependencies, no compilation): runs locally and in CI.
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, join, relative } from 'node:path'

const webDir = join(dirname(fileURLToPath(import.meta.url)), '..')
const repoRoot = join(webDir, '..')
const errors = []

function read(...parts) {
  return readFileSync(join(...parts), 'utf8').replace(/\r\n/g, '\n')
}

function walk(dir, out = []) {
  for (const name of readdirSync(dir)) {
    const full = join(dir, name)
    if (statSync(full).isDirectory()) walk(full, out)
    else if (full.endsWith('.ts') || full.endsWith('.vue')) out.push(full)
  }
  return out
}

// 1. i18n tables must have identical keys with no duplicates, and every literal
//    t('key') call in web/src must resolve. Catches missing-key fallbacks like
//    t('folders') that were only noticed by manual review.
const i18nSrc = read(webDir, 'src', 'lib', 'i18n.ts')
function parseTable(startMarker, endMarker) {
  const start = i18nSrc.indexOf(startMarker)
  if (start < 0) throw new Error(`missing table marker ${startMarker}`)
  const end = i18nSrc.indexOf(endMarker, start + startMarker.length)
  if (end < 0) throw new Error(`missing table end ${endMarker}`)
  const keys = []
  const re = /^ {2}([A-Za-z_$][\w$]*)\s*:/gm
  let m
  const body = i18nSrc.slice(start + startMarker.length, end)
  while ((m = re.exec(body))) keys.push(m[1])
  return keys
}

const zhKeys = parseTable('const zh = {', '} as const')
const enKeys = parseTable('const en: Record<keyof typeof zh, string> = {', '\n}\n')
const zhSet = new Set(zhKeys)
const enSet = new Set(enKeys)
for (const [label, keys] of [['zh', zhKeys], ['en', enKeys]]) {
  const seen = new Set()
  for (const k of keys) {
    if (seen.has(k)) errors.push(`i18n: duplicate ${label} key "${k}"`)
    seen.add(k)
  }
}
for (const k of zhSet) if (!enSet.has(k)) errors.push(`i18n: key "${k}" missing from en`)
for (const k of enSet) if (!zhSet.has(k)) errors.push(`i18n: key "${k}" missing from zh`)

const keyCall = /\bt\(\s*['"]([A-Za-z_$][\w$]*)['"]/g
for (const file of walk(join(webDir, 'src'))) {
  const src = read(file)
  let m
  while ((m = keyCall.exec(src))) {
    if (!zhSet.has(m[1])) {
      errors.push(`${relative(repoRoot, file)}: unknown i18n key t('${m[1]}')`)
    }
  }
}

// 2. DOM traversal hooks must be data-* attributes, not visual layout classes:
//    background-click used to clear selection on every row/card click because
//    it matched stale .entry-card selectors while rows used .fm-card.
const entryList = read(webDir, 'src', 'components', 'EntryList.vue')
const divTags = entryList.match(/<div\b[\s\S]*?>/g) || []
const hasHookedTag = (cls) =>
  divTags.some((tag) => tag.includes(cls) && /\bdata-entry-item\b/.test(tag))
if (!hasHookedTag('fm-row')) errors.push('EntryList.vue: list row must carry data-entry-item')
if (!hasHookedTag('fm-card')) errors.push('EntryList.vue: grid card must carry data-entry-item')

const filesView = read(webDir, 'src', 'views', 'FilesView.vue')
function fnBody(name) {
  const start = filesView.indexOf(`function ${name}(`)
  if (start < 0) return ''
  const end = filesView.indexOf('\n}\n', start)
  return filesView.slice(start, end < 0 ? undefined : end)
}
for (const fn of ['onCardBackgroundClick', 'onBackgroundContextMenu']) {
  const body = fnBody(fn)
  if (!body.includes('closest(') || !body.includes('[data-entry-item]')) {
    errors.push(`FilesView.vue: ${fn} must guard via closest(... '[data-entry-item]' ...) hook`)
  }
}

// 3. CI must not drift from Makefile canonical checks or fake go:embed assets:
//    stubbing internal/webui/dist and running go test before web build failed
//    asset/HTTP tests and required repeated CI rework.
const ciPath = join(repoRoot, '.github', 'workflows', 'ci.yml')
const ci = read(ciPath)
if (/mkdir[^\n]*internal\/webui\/dist|internal\/webui\/dist\/index\.html/.test(ci)) {
  errors.push('ci.yml: must not create a stub internal/webui/dist (Go tests embed real web assets)')
}
if (!ci.includes('make check')) {
  errors.push('ci.yml: run canonical `make check` so ui/ and worker tests stay aligned with Makefile')
}
const fontsIdx = ci.indexOf('scripts/fetch-fonts.sh')
const webBuildIdx = ci.indexOf('npm run build')
const makeCheckIdx = ci.indexOf('make check')
if (!(fontsIdx >= 0 && webBuildIdx > fontsIdx && makeCheckIdx > webBuildIdx)) {
  errors.push('ci.yml: order must be fetch-fonts -> npm run build -> make check')
}
if (!ci.includes('check:source')) {
  errors.push('ci.yml: run `npm --prefix web run check:source` so source contracts stay enforced')
}

if (errors.length) {
  console.error('Source contract check failed:')
  for (const e of errors) console.error('  - ' + e)
  process.exit(1)
}
console.log(`Source contract check passed (${zhKeys.length} i18n keys, DOM hooks, CI embed/check alignment).`)
