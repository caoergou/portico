// Vitest checks the bookmark, locale and sign-in URL tables directly. Exercise
// the other end here, with the real shell, lazy pages and sign-in callback.
const assert = require('node:assert/strict')
const { test } = require('node:test')
const { setImmediate: nextTurn } = require('node:timers/promises')
const { load, network, mount, failure, act, h } = require('./portal-react.cjs')
const { paths, retiredMessages, returns } = require('./fixtures/portal-contract.json')

const manifestPath = '/connect/bin/manifest.json'
const cliManifest = { available: true, targets: [
  { os: 'linux', arch: 'amd64', filename: 'tollarch-linux-amd64', url: '/connect/bin/linux/amd64' },
] }

async function open(t, url, { signedIn = true, canAdminister = true, embedded = false, answers, prefs, local = 'Asia/Shanghai', short = false } = {}) {
  const { App } = await load('App.tsx')
  const { ThemeProvider } = await load('lib/theme.tsx')
  const { TooltipProvider } = await load('components/ui/tooltip.tsx')
  const { TimeZoneProvider } = await load('lib/time-zone.tsx')
  const Shell = () => h(ThemeProvider, null, h(TimeZoneProvider, { local }, h(TooltipProvider, null, h(App))))
  // Resolve the dynamic imports before mounting so act can settle without a timer.
  const own = answers ? [new URL(url, 'https://portal.invalid').pathname.slice(1)].filter(Boolean) : []
  for (const name of ['vendors', 'plugins', 'changes', 'settings', 'inbox', 'signin', 'connect', 'tools', 'overview', ...own]) await load('pages/' + name + '.tsx')
  const page = await mount(t, () => null)
  const calls = network(t, request => {
    const { path } = request
    if (answers?.[path]) return typeof answers[path] === 'function' ? answers[path](request) : answers[path]
    if (path === '/portal/api/me') return signedIn
      ? { principal: { user: 'fixture', admin: true }, can_administer: canAdminister, capabilities: [] }
      : failure(401, 'expired')
    if (path === '/auth/info') return { methods: ['oidc'] }
    if (path === manifestPath) return cliManifest
    return failure(503, 'unavailable')
  })
  const posted = [], redirects = [], stored = new Map(), history = []
  if (prefs) {
    const before = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
    Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
      getItem: key => prefs.get(key) ?? null, setItem: (key, value) => prefs.set(key, value), removeItem: key => prefs.delete(key),
    } })
    t.after(() => {
      if (before) Object.defineProperty(globalThis, 'localStorage', before)
      else delete globalThis.localStorage
    })
  }
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'sessionStorage')
  Object.defineProperty(globalThis, 'sessionStorage', { configurable: true, value: {
    getItem: key => stored.get(key), setItem: (key, value) => stored.set(key, value),
    removeItem: key => stored.delete(key),
  } })
  t.after(() => {
    if (previous) Object.defineProperty(globalThis, 'sessionStorage', previous)
    else delete globalThis.sessionStorage
  })
  if (short) window.matchMedia = query => Object.assign(new EventTarget(), { matches: query.includes('max-height') })
  document.querySelector = () => null
  document.getElementById = id => page.by('id', id)
  window.location.href = new URL(url, window.location)
  window.location.assign = window.location.replace = path => redirects.push(path)
  window.postMessage = (...args) => posted.push(args)
  window.parent = embedded ? { postMessage: window.postMessage } : window
  window.history = {
    state: null,
    replaceState(state, _title, path) {
      this.state = state
      if (path !== undefined) window.location.href = new URL(path, window.location)
    },
    pushState(_state, _title, path) {
      history.push(window.location.href)
      window.location.href = new URL(path, window.location)
    },
    back() {
      window.location.href = history.pop()
      window.dispatchEvent(new Event('popstate'))
    },
  }
  globalThis.history = window.history
  t.after(() => { delete globalThis.history })
  await page.render(Shell)
  await act(async () => {})
  return { page, calls, posted, redirects, stored }
}

test('a bookmark preserves the query and leaves the skip link first in the tab order', async t => {
  const { page, posted } = await open(t, '/vendors?q=x')
  assert.equal(window.location.href, 'https://portal.invalid/vendors?q=x')
  assert.ok(page.by('data-testid', 'vendors-page'))
  assert.equal(page.by('aria-current', 'page').getAttribute('href'), '/vendors')
  assert.ok(!document.activeElement || document.activeElement === document.body)
  const skip = page.all(n => ['A', 'BUTTON', 'INPUT', 'SELECT', 'TEXTAREA'].includes(n.tagName))[0]
  assert.equal(skip.getAttribute('href'), '#main')
  assert.ok((await skip.click()).defaultPrevented)
  const main = page.by('id', 'main')
  assert.ok(main)
  assert.equal(document.activeElement, main)
  assert.equal(window.location.hash, '')
  assert.deepEqual(posted, [])
})

for (const embedded of [false, true]) {
  test('navigation uses browser history and ignores retired messages, embedded=' + embedded, async t => {
    const { page, posted, redirects, calls } = await open(t, '/changes?embed=1&next=/vendors', { embedded })
    assert.ok(page.by('data-testid', 'changes-page'))
    assert.equal(page.tags('iframe').length, 0)
    assert.equal(page.tags('nav').length, 1)
    const before = calls.length
    for (const type of retiredMessages) {
      for (const hash of ['#vendors', 'vendors']) {
        for (const sender of [
          { origin: window.location.origin, source: window.parent },
          { origin: 'https://evil.example', source: window.parent },
          { origin: window.location.origin, source: {} },
        ]) {
          const event = Object.assign(new Event('message'), sender, { data: { type, hash } })
          await act(async () => { window.dispatchEvent(event) })
          assert.equal(window.location.href, 'https://portal.invalid/changes?embed=1&next=/vendors')
          assert.ok(page.by('data-testid', 'changes-page'))
        }
      }
    }
    assert.deepEqual(redirects, [])
    assert.equal(calls.length, before)
    const click = await page.by('href', '/vendors').emit('click', { button: 0 })
    assert.ok(click.defaultPrevented)
    assert.equal(window.location.href, 'https://portal.invalid/vendors')
    assert.ok(page.by('data-testid', 'vendors-page'))
    assert.equal(page.by('data-testid', 'changes-page'), undefined)
    await act(async () => { window.history.back() })
    assert.equal(window.location.href, 'https://portal.invalid/changes?embed=1&next=/vendors')
    assert.ok(page.by('data-testid', 'changes-page'))
    assert.deepEqual(posted, [])
  })
}

test('signing out asks before unsaved settings are lost', async t => {
  const { page, calls, redirects } = await open(t, '/settings', { prefs: english(), answers: {
    '/admin/api/limits/settings': { revision: 4, settings: { timezone: 'UTC', exchange_rates: { CNY: 0.125 }, display_currency: 'USD' } },
    '/auth/logout': {},
  } })
  const ended = () => calls.filter(c => c.path === '/auth/logout').length
  await page.tags('input').find(i => i.name === 'rate-CNY').input('7.5')
  await page.button('Sign out').click()
  assert.match(page.by('data-dialog', '').textContent, /Leave without saving\?.*Currency and exchange rates/)
  assert.equal(ended(), 0)
  await page.by('data-dialog', '').button('Keep editing').click()
  assert.equal(page.tags('input').find(i => i.name === 'rate-CNY').value, '7.5')
  await page.button('Sign out').click()
  await page.by('data-dialog', '').button('Discard changes').click()
  await act(async () => {})
  assert.equal(ended(), 1)
  assert.deepEqual(redirects, ['/signin?next=%2F'])
})

const personalHeading = page => page.tags('button').find(b => b.textContent === 'Personal')
const personalPages = page => page.by('id', personalHeading(page).getAttribute('aria-controls'))
const english = () => new Map([['tollarch-lang', 'en']])

test('an administrator starts with Overview, and the personal pages come last', async t => {
  const { page } = await open(t, '/overview', { answers, prefs: english() })
  const nav = page.tags('nav')[0]
  assert.deepEqual(nav.tags('a').map(a => a.getAttribute('href')), ['/overview', '/inbox', '/status', '/traces',
    '/vendors', '/models', '/people', '/plugins', '/settings', '/changes', '/connect', '/keys', '/connect/tools', '/cli', '/usage'])
  assert.match(nav.textContent, /^Operations.*Configuration & governance.*Personal/)
  assert.equal(personalHeading(page).getAttribute('aria-expanded'), 'true')
})

test('a member sees the personal pages in the same order, without a heading that folds', async t => {
  const { page } = await open(t, '/usage', { answers, canAdminister: false, prefs: english(), short: true })
  const nav = page.tags('nav')[0]
  assert.deepEqual(nav.tags('a').map(a => a.getAttribute('href')), ['/connect', '/keys', '/connect/tools', '/cli', '/usage'])
  assert.equal(nav.tags('button').length, 0)
  assert.equal(nav.all(n => n.getAttribute('hidden') !== null).length, 0)
})

for (const canAdminister of [false, true]) {
  test('a CLI bookmark offers client setup without advertising an unavailable CLI, admin=' + canAdminister, async t => {
    const choices = '?client=codex&model=code&os=linux'
    const { page, calls } = await open(t, '/cli' + choices, { prefs: english(), answers: {
      '/portal/api/me': { principal: { user: 'fixture' }, can_administer: canAdminister, public_url: 'https://portal.invalid' },
      [manifestPath]: { available: false, targets: [] },
    } })
    assert.equal(calls.filter(call => call.path === manifestPath).length, 1)
    assert.equal(page.tags('nav')[0].by('href', '/cli'), undefined)
    assert.match(page.by('id', 'main').textContent, /This gateway does not offer tollarch/)
    assert.ok(page.by('id', 'main').by('href', '/connect/tools' + choices))
  })
}

test('a private download list keeps the active session, request ID and retry action', async t => {
  let attempts = 0, available = false
  const { page } = await open(t, '/cli', { prefs: english(), answers: {
    '/portal/api/me': { principal: { user: 'fixture' }, public_url: 'https://portal.invalid' },
    [manifestPath]: () => { attempts++; return available ? cliManifest : failure(401, 'download-401') },
  } })
  const main = page.by('id', 'main')
  assert.doesNotMatch(main.textContent, /session expired|private detail/i)
  assert.match(main.textContent, /Could not load the download list/)
  assert.match(main.textContent, /download-401/)
  assert.ok(main.tags('a').some(link => link.getAttribute('href')?.startsWith('/connect/tools')))
  const prior = attempts
  assert.ok(prior > 0)
  available = true
  await main.button('Try again').click()
  assert.ok(main.by('data-state', 'ready'))
  assert.equal(attempts, prior + 1)
})

test('retrying the CLI manifest restores the page and its navigation link together', async t => {
  let attempts = 0
  const { page } = await open(t, '/cli', { prefs: english(), answers: {
    '/portal/api/me': { principal: { user: 'fixture' }, public_url: 'https://portal.invalid' },
    [manifestPath]: () => ++attempts === 1 ? failure(503, 'manifest-read') : cliManifest,
  } })
  assert.equal(page.tags('nav')[0].by('href', '/cli'), undefined)
  const main = page.by('id', 'main')
  assert.match(main.textContent, /manifest-read/)
  await main.button('Try again').click()
  assert.equal(attempts, 2)
  assert.equal(page.by('aria-current', 'page').getAttribute('href'), '/cli')
  assert.ok(main.by('data-state', 'ready'))
})

test('in a short window the personal pages are folded, and each of them opens the section', async t => {
  const prefs = english()
  const { page } = await open(t, '/overview', { answers, prefs, short: true })
  const isOpen = () => {
    const expanded = personalHeading(page).getAttribute('aria-expanded') === 'true'
    assert.equal(personalPages(page).getAttribute('hidden') === null, expanded)
    return expanded
  }
  const go = path => page.by('href', path).emit('click', { button: 0 })
  assert.equal(isOpen(), false)
  await go('/usage')
  assert.equal(isOpen(), true)
  // Folded by hand on that page, it opens again with the next personal page.
  await personalHeading(page).click()
  assert.equal(isOpen(), false)
  assert.equal(prefs.get('tollarch-personal-nav'), 'closed')
  await go('/keys')
  assert.equal(isOpen(), true)
  await go('/overview')
  assert.equal(isOpen(), false)
  await personalHeading(page).click()
  assert.equal(isOpen(), true)
  assert.equal(prefs.get('tollarch-personal-nav'), 'open')
})

for (const path of ['/connect', '/keys', '/connect/tools', '/cli', '/usage', '/api-reference']) {
  test('a link to a personal page opens the folded section: ' + path, async t => {
    const { page } = await open(t, path, { short: true, prefs: english().set('tollarch-personal-nav', 'closed') })
    assert.equal(personalHeading(page).getAttribute('aria-expanded'), 'true')
    assert.equal(personalPages(page).by('aria-current', 'page').getAttribute('href'), path === '/api-reference' ? '/connect/tools' : path)
  })
}

test('the link of the page that opens scrolls into view', async t => {
  const { page } = await open(t, '/overview', { answers, prefs: english() })
  const link = page.by('href', '/changes')
  const seen = t.mock.method(link, 'scrollIntoView', () => {})
  await link.emit('click', { button: 0 })
  assert.deepEqual(seen.mock.calls.map(c => c.arguments), [[{ block: 'nearest' }]])
})

for (const { path, to } of paths) {
  test('a retired address opens its replacement: ' + path, async t => {
    const { page, redirects } = await open(t, path, to.startsWith('/people/') || to === '/inbox' ? { answers } : {})
    assert.equal(window.location.pathname + window.location.search, to)
    const [, id] = to.split('/')
    assert.ok(page.by('data-testid', id === 'people' ? 'member-page' : id + '-page'))
    assert.equal(page.by('aria-current', 'page').getAttribute('href'), '/' + id)
    assert.deepEqual(redirects, [])
  })
}

test('an administrator-owned member credential cannot open an administrator bookmark', async t => {
  const { page, calls } = await open(t, '/vendors?q=x', { canAdminister: false })
  assert.equal(window.location.href, 'https://portal.invalid/connect')
  assert.ok(page.by('data-testid', 'connect-page'))
  assert.equal(page.by('href', '/vendors'), undefined)
  assert.equal(page.tags('iframe').length, 0)
  assert.ok(calls.some(c => c.path === '/portal/api/models'))
  assert.deepEqual(calls.filter(c => c.path.startsWith('/admin/')), [])
})

test('expired sessions return through sign-in without starting administrator requests', async t => {
  const { page, calls } = await open(t, '/vendors?q=x', { signedIn: false })
  assert.ok(page.by('data-testid', 'signin-page'))
  assert.equal(window.location.pathname, '/signin')
  assert.equal(window.location.searchParams.get('next'), '/vendors?q=x')
  assert.deepEqual(calls.map(c => c.path), ['/portal/api/me', '/auth/info'])
})

for (const { next, ok } of [...returns, { next: null, ok: false }]) {
  test('OIDC stores only a safe destination for ' + JSON.stringify(next), async t => {
    const url = next === null ? '/signin' : '/signin?next=' + encodeURIComponent(next)
    const { page, stored, redirects } = await open(t, url, { signedIn: false })
    assert.ok(page.by('data-testid', 'signin-page'))
    assert.equal(stored.size, 0)
    const { translate } = await load('i18n/index.ts')
    await page.button(translate(document.documentElement.lang, 'signin.oidc')).click()
    assert.deepEqual([...stored.values()], [ok ? next : '/'])
    assert.deepEqual(redirects, ['/auth/login'])
  })
}

const starts = (keys, recent) => ({
  '/portal/api/keys': { keys }, '/portal/api/usage': { recent }, '/portal/api/models': { models: [] },
})

test('a member without a key and a request starts on Client setup, also after the invitation', async t => {
  // An accepted invitation and a sign-in at an identity provider both lead to "/".
  const { page } = await open(t, '/', { canAdminister: false, prefs: english(), answers: starts([], []) })
  assert.equal(window.location.pathname, '/connect/tools')
  assert.ok(page.by('data-testid', 'tools-page'))
  assert.ok(page.by('id', 'main').tags('a').some(a => a.textContent === 'See models and limits' && a.getAttribute('href') === '/connect'))
})

for (const [who, options, path] of [
  ['a member with a key', { canAdminister: false, answers: starts([{ id: 'one' }], []) }, '/connect'],
  ['a member with a request', { canAdminister: false, answers: starts([], [{ status: 'ok', capability: 'model:a' }]) }, '/connect'],
  ['a member whose keys cannot be read', { canAdminister: false }, '/connect'],
  ['an administrator', { answers: starts([], []) }, '/overview'],
]) test(who + ' starts as before', async t => {
  await open(t, '/', options)
  assert.equal(window.location.pathname, path)
})

test('the sign-in form leads a new member to Client setup', async t => {
  globalThis.HTMLInputElement = class {} // the form clears its password field
  t.after(() => { delete globalThis.HTMLInputElement })
  let signedIn = false
  const { page, calls } = await open(t, '/signin', { prefs: english(), answers: {
    ...starts([], []),
    '/auth/info': { methods: ['password'] },
    '/auth/password/login': () => { signedIn = true; return new Response(null, { status: 204 }) },
    '/portal/api/me': () => signedIn ? { principal: { user: 'fixture' }, can_administer: false, public_url: 'https://portal.invalid', capabilities: [] } : failure(401, 'expired'),
  } })
  const form = page.tags('form')[0]
  form.elements = { namedItem: () => null } // the fixture has no list of fields
  await form.emit('submit')
  await act(async () => {})
  assert.ok(calls.some(c => c.path === '/auth/password/login'))
  assert.equal(window.location.pathname, '/connect/tools')
  assert.ok(page.by('data-testid', 'tools-page'))
})

test('an active session resumes on direct sign-in instead of stacking a second identity', async t => {
  const { page, calls } = await open(t, '/signin?next=/vendors')
  assert.equal(window.location.pathname, '/vendors')
  assert.ok(page.by('data-testid', 'vendors-page'))
  assert.equal(page.by('data-testid', 'signin-page'), undefined)
  assert.ok(calls.some(c => c.path === '/portal/api/me'))
  assert.ok(!calls.some(c => c.path === '/auth/info'))
})

for (const failure of ['lazy import', 'render']) {
  test('route recovery keeps navigation after a failed ' + failure, async t => {
    const { lazy } = require('node:module').createRequire(require.resolve('../web/package.json'))('react')
    const { PAGE_COMPONENTS } = await load('pages/index.ts')
    const original = PAGE_COMPONENTS.traces
    t.after(() => { PAGE_COMPONENTS.traces = original })
    const fault = new Error('PRIVATE_ERROR_MARKER')
    // The test host uses React's default reporter. Silence only this fixture.
    const report = console.error
    t.mock.method(console, 'error', (...args) => {
      if (!args.includes(fault)) report(...args)
    })
    function Broken() { throw fault }
    PAGE_COMPONENTS.traces = failure === 'lazy import' ? lazy(async () => Broken()) : Broken

    const { page, stored, redirects } = await open(t, '/traces?user=PRIVATE_QUERY_MARKER')
    // The page checks and the screenshots refuse a page in this state.
    assert.equal(page.by('id', 'main').by('role', 'alert').getAttribute('data-state'), 'error')
    assert.doesNotMatch(page.textContent, /PRIVATE_|portal\.invalid/)
    assert.deepEqual(redirects, [])
    assert.equal(stored.size, 0)
    await page.by('href', '/vendors').emit('click', { button: 0 })
    assert.ok(page.by('data-testid', 'vendors-page'))

    const reloads = []
    window.location.reload = () => reloads.push(window.location.href)
    await act(async () => { window.history.back() })
    assert.deepEqual(reloads, [])
    const { translate } = await load('i18n/index.ts')
    await page.button(translate(document.documentElement.lang, 'portal.reload_page')).click()
    assert.deepEqual(reloads, ['https://portal.invalid/traces'])
  })
}

// 23 December, 10:21 in UTC+8. The request below was made at 02:41 there,
// which is the evening of 22 December in UTC.
const clock = Date.parse('2026-12-23T02:21:10Z'), at = '2026-12-22T18:41:07Z'
const local = '2026-12-23 02:41:07 UTC+8', utc = '2026-12-22 18:41:07 UTC'
const attempt = { status: 'ok', connection_id: 'a', account_name: 'Lab' }
const row = { request_id: '0123456789abcdef', time: at, user: 'sam', capability: 'model:m', requested_model: 'm', status: 'ok', latency_ms: 5, attempts: [attempt], observed: { kind: 'ok' } }
const session = { id: 'task-1', model: 'm', source: 'header', started_at: at, last_at: at, latency_ms: 0, requests: 1, retries: 0, failovers: 0,
  errors: 0, denied: 0, cache_reports: 0, cache_input_reports: 0, cache_input_fraction: null, ttft_p50_ms: null, cache_savings_microdollars: null,
  cache_savings_pending: 0, cost_microdollars: null, most_expensive_request_id: null, pending_cost_rows: 0, unpriced_rows: 0 }
const person = { user: 'sam', name: 'Sam', source: 'local', groups: [], calls: 1, pending_cost_rows: 0, spent: {}, last_seen: at }
// The gateway's list: the requests of the period, as the parameters ask for it.
const audit = ({ search }) => {
  const q = new URLSearchParams(search)
  if (q.get('kind') === 'config') return { config_events: [{ id: '1', actor: 'sam', action: 'group.create', target_kind: 'group', target_id: 'team', created_at: at }] }
  const rows = [row].filter(r => (!q.get('from') || r.time >= q.get('from')) && (!q.get('to') || r.time < q.get('to')))
  return { rows, matched: rows.length, choices: { models: ['m'], accounts: [] }, summary: { calls: rows.length, failed: 0, unknown: 0,
    buckets: rows.map(() => ({ time: '2026-12-22T18:41:00Z', end: '2026-12-22T18:42:00Z', calls: 1, failed: 0, unknown: 0 })) } }
}
const answers = {
  '/admin/api/audit': audit,
  '/admin/api/sessions': { sessions: [session], total: 1 },
  '/admin/api/people': { people: [person] },
  '/admin/api/entitlements': { groups: [], grants: [] },
  '/admin/api/budget-pools': { pools: [] },
  '/admin/api/requests': { requests: [{ id: 'q', user: 'sam', capability: 'model:m', status: 'pending', reason: 'work', created: at }] },
  '/admin/api/drift': { drifted: {} },
  '/admin/api/connections': { connections: [] },
  '/admin/api/channels': { channels: [], channel_status: {} },
  '/admin/api/pending': { actionable: [{ kind: 'access_request', id: 'q' }], watch: [], unknown: [] },
  '/portal/api/keys': { keys: [{ id: 'k', name: 'laptop', prefix: 'tla_1', last_used: at }] },
  '/portal/api/usage': { recent: [{ request_id: 'r', time: at, capability: 'model:m', status: 'ok', latency_ms: 5 }] },
  '/portal/api/usage/daily': { daily: [], by_capability: [] },
  '/portal/api/models': { models: [] },
  '/admin/api/stats/events': { as_of: at, truncated: false, alerts: [], events: [{ request_id: 'e', time: at, model: 'm', kind: 'failure', status: 'error', pending: false, unbilled: true, cost: {}, attempts: [] }] },
  '/admin/api/stats/health-history': { as_of: at, truncated: false, events: [{ id: 1, time: at, name: 'Lab', model: 'm', state: 'healthy' }] },
}
// The host has no layout, so nothing is ever observed.
for (const name of ['MutationObserver', 'IntersectionObserver']) globalThis[name] ??= class { observe() {} disconnect() {} }
globalThis.PopStateEvent ??= Event
const zoneSwitch = page => page.tags('button').find(b => /^UTC(?:\+8)?$/.test(b.textContent))

test('the sidebar switch names the zone in use, moves the page at once and survives a reload', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: clock })
  const prefs = new Map([['tollarch-lang', 'en']])
  const { page } = await open(t, '/traces', { answers, prefs })
  assert.equal(zoneSwitch(page).textContent, 'UTC+8')
  for (const name of ['aria-label', 'title']) assert.equal(zoneSwitch(page).getAttribute(name), 'Local time UTC+8. Switch to UTC.')
  // One row: theme, language, zone.
  assert.deepEqual(zoneSwitch(page).parentNode.tags('button').map(b => b.getAttribute('aria-label')),
    ['Switch to dark theme', 'Switch language, current: English', 'Local time UTC+8. Switch to UTC.'])
  assert.match(page.by('id', 'main').textContent, /Time \(UTC\+8\).*Today · December 23.*02:41:07/)
  await zoneSwitch(page).click()
  assert.equal(zoneSwitch(page).textContent, 'UTC')
  assert.equal(zoneSwitch(page).getAttribute('aria-label'), 'UTC. Switch to local time UTC+8.')
  assert.equal(prefs.get('tollarch-time-zone'), 'utc')
  assert.match(page.by('id', 'main').textContent, /Time \(UTC\).*Yesterday · December 22.*18:41:07/)
  await page.render(() => null)
  const { TimeZoneProvider, useTime } = await load('lib/time-zone.tsx')
  await page.render(() => h(TimeZoneProvider, { local: 'Asia/Shanghai' }, h(() => useTime().full(at))))
  assert.equal(page.textContent, utc)
})

// Keep the full observation window, including for pages that must not start a
// second read. Advance through debounced loads, then let React flush the answers.
// A held answer stays pending until the test releases it. Polls are much later.
function mockReadDelays(t, now) {
  t.mock.timers.enable({ apis: ['Date'], now: now ?? Date.now() })
  // Node's mock timers run callbacks due together without a promise checkpoint.
  // Keep the browser timers in insertion order so one answer can cancel another
  // or start a new read before the next callback, even at the same deadline.
  const pending = new Map()
  let id = 0
  function schedule(repeat) {
    return (fn, delay, ...args) => {
      // A long time to a subscription reset can overflow Node's signed delay.
      if (typeof fn !== 'function') throw new TypeError('Expected a timer callback')
      const value = +delay
      const ms = value >= 1 && value <= 2 ** 31 - 1 ? Math.trunc(value) : 1
      pending.set(++id, { at: Date.now() + ms, repeat: repeat ? ms : 0, run: () => fn(...args) })
      return id
    }
  }
  t.mock.method(globalThis, 'setTimeout', schedule(false))
  t.mock.method(globalThis, 'setInterval', schedule(true))
  t.mock.method(globalThis, 'clearTimeout', key => { pending.delete(key) })
  t.mock.method(globalThis, 'clearInterval', key => { pending.delete(key) })

  return () => act(async () => {
    const end = Date.now() + 260
    await nextTurn()
    for (;;) {
      const [key, timer] = [...pending].sort((a, b) => a[1].at - b[1].at)[0] ?? []
      if (!timer || timer.at > end) break
      t.mock.timers.setTime(timer.at)
      pending.delete(key)
      if (timer.repeat) {
        timer.at += timer.repeat
        pending.set(key, timer)
      }
      timer.run()
      await nextTurn()
    }
    t.mock.timers.setTime(end)
  })
}

test('the read window includes a second delay scheduled by an async answer', async t => {
  const settle = mockReadDelays(t)
  let reads = 0
  setTimeout(async () => {
    await Promise.resolve()
    setTimeout(() => { reads++ }, 100)
  }, 100)
  await settle()
  assert.equal(reads, 1)
})

test('the read window runs promise continuations between timers due together', async t => {
  const settle = mockReadDelays(t)
  const order = []
  setTimeout(async () => {
    await Promise.resolve()
    order.push('answer')
  }, 100)
  setTimeout(() => order.push('check'), 100)
  await settle()
  assert.deepEqual(order, ['answer', 'check'])
})

test('the read window honors cancellation and leaves later timers pending', async t => {
  const settle = mockReadDelays(t)
  const reads = []
  setTimeout(() => clearInterval(poll), 100)
  const poll = setInterval(() => reads.push('cancelled'), 100)
  setTimeout(() => reads.push('now'), 260)
  setTimeout(() => reads.push('later'), 261)
  await settle()
  assert.deepEqual(reads, ['now'])
  await settle()
  assert.deepEqual(reads, ['now', 'later'])
})

test('the read window keeps the maximum delay but observes overflowing timers', async t => {
  const settle = mockReadDelays(t)
  const reads = []
  setTimeout(() => reads.push('maximum'), 2 ** 31 - 1)
  setTimeout(() => reads.push('overflow'), 2 ** 31)
  setTimeout(() => reads.push('month'), 30 * 86_400_000)
  setTimeout(() => reads.push('infinite'), Infinity)
  await settle()
  assert.deepEqual(reads, ['overflow', 'month', 'infinite'])
})

test('the read window observes intervals and stops at its deadline', async t => {
  const settle = mockReadDelays(t)
  let polls = 0
  const timer = setInterval(() => { polls++ }, 100)
  await settle()
  clearInterval(timer)
  assert.equal(polls, 2)
})

for (const [url, before, after] of [
  ['/traces?view=sessions', 'Last active (UTC+8)', 'Last active (UTC)'],
  ['/traces?view=sessions', '2026-12-23 02:41:07', '2026-12-22 18:41:07'],
  ['/status', '2026-12-23 02:41:07', '2026-12-22 18:41:07'],
  ['/status', 'Times and days in UTC+8', 'Times and days in UTC'],
  ['/changes', 'Time (UTC+8)', 'Time (UTC)'],
  ['/changes', '2026-12-23 02:41:07', '2026-12-22 18:41:07'],
  ['/inbox', local, utc],
  // Recent use is relative: the calendar day of the zone decides between hours and "yesterday".
  ['/people', '7 hours ago', 'Yesterday 18:41'],
  ['/people', 'Last request (UTC+8)', 'Last request (UTC)'],
  ['/keys', '7 hours ago', 'Yesterday 18:41'],
  ['/keys', 'Last used (UTC+8)', 'Last used (UTC)'],
  ['/usage', '02:41:07', '18:41:07'],
]) {
  test('the switch leaves no other zone on ' + url + ': ' + before, async t => {
    const settle = mockReadDelays(t, clock)
    const { page } = await open(t, url, { answers, prefs: new Map([['tollarch-lang', 'en']]) })
    await settle()
    const text = () => document.body.textContent
    assert.ok(text().includes(before), text())
    await zoneSwitch(page).click()
    await settle()
    assert.ok(text().includes(after), text())
    assert.ok(!text().includes(before), text())
    assert.doesNotMatch(text(), /UTC\+8|02:41/)
  })
}

// The directory of models and providers takes a scan of 30 days of request
// records, so a page reads it once and only when it shows it.
for (const [url, reads] of Object.entries({
  '/overview': 0, '/people': 0, '/people?groups': 1, '/people?services': 0, '/settings': 0, '/plugins': 0, '/traces': 0, '/status': 0, '/changes': 0,
  '/models': 1, '/models?model=m': 1, '/vendors': 1, '/vendors?connection=a': 1, '/inbox': 1,
})) {
  test(url + ' reads the list of models ' + (reads ? 'once' : 'never') + ', and the number in the sidebar comes from its own read', async t => {
    const settle = mockReadDelays(t)
    const { page, calls } = await open(t, url, { answers, prefs: new Map([['tollarch-lang', 'en']]) })
    await settle()
    const count = path => calls.filter(c => c.path === path).length
    assert.equal(count('/admin/api/channels'), reads)
    assert.equal(count('/admin/api/pending'), 1)
    if (url !== '/inbox') assert.equal(calls.filter(c => c.path === '/admin/api/requests').length, 0)
    assert.equal(page.by('aria-label', '1 items need attention').textContent, '1')
  })
}

const button = (page, name, value) => page.tags('button').find(n => value === undefined ? n.getAttribute(name) !== null : n.getAttribute(name) === value)
const plan = (id, state) => ({ id, name: 'Plan ' + id, provider: 'lab', base_url: 'https://lab.invalid/v1', revision: 1, default_groups: [], auto_sync: false,
  deployments: [], subscription: { state, revision: 1, notice: '', current_notice_sha256: '', subscription_id: 's-' + id, plan: { provider: 'lab', plan: 'Pro' } } })
const subscriptions = {
  ...answers,
  '/admin/api/channels': { presets: [{ id: 'lab', name: 'Lab', deployments: [] }], groups: [], protocols: [], channel_status: {}, channels: [], proxy_profiles: [] },
  '/admin/api/connections': { connections: [plan('a', 'approved'), plan('b', 'unknown'), plan('c', 'approved')] },
  '/admin/api/stats/upstreams': { upstreams: [] },
  '/admin/api/account-pools': { revision: 1, pools: [{ id: 'team', name: 'Team plans', account_ids: ['a', 'b'], missing: 0 }] },
  '/admin/api/subscription-providers': { revision: 1, providers: [{ id: 'lab-reports.usage', provider: 'lab', name: 'Lab reports', plan: 'Pro', eligible: ['a', 'b'] }],
    reports: [{ id: 'r', plugin: 'lab-reports.usage', source: 'main', automatic: false, account_ids: ['a'], missing: 0, usage: { state: 'paused', resets: null, reset_count: null } }] },
}

test('provider labels distinguish account health, subscription review and the paused report', async t => {
  const later = mockReadDelays(t)
  const { page } = await open(t, '/vendors', { answers: subscriptions, prefs: new Map([['tollarch-lang', 'en']]) })
  await later()
  const rows = page.tags('tr').filter(n => n.getAttribute('data-testid') === 'vendor-account')
  const row = name => rows.find(r => r.textContent.includes(name)).textContent
  assert.match(row('Plan a'), /Account health/)
  assert.match(row('Plan a'), /Success — · Spend —/)
  assert.match(row('Plan a'), /Subscription access · Approved/)
  assert.match(row('Plan a'), /Report paused/)
  assert.doesNotMatch(row('Plan a'), /Review subscription/)
  assert.match(row('Plan b'), /Review subscription · Approval unavailable/)
  await page.tags('button').find(n => n.textContent === 'Review subscriptions · 1').click()
  assert.deepEqual(page.tags('a').filter(n => n.getAttribute('data-row-title') !== null).map(n => n.textContent), ['Plan b'])
})

test('report labels distinguish a paused reader from adding another report', async t => {
  const later = mockReadDelays(t)
  const path = '/admin/api/subscription-providers', data = subscriptions[path]
  const reports = [
    { ...data.reports[0], plugin: 'legacy.usage' },
    { ...data.reports[0], id: 'active', source: 'team', account_ids: ['b'], usage: { state: 'stale', resets: null, reset_count: null } },
  ]
  const { page } = await open(t, '/vendors?subscriptions=usage', {
    answers: { ...subscriptions, [path]: { ...data, reports } }, prefs: new Map([['tollarch-lang', 'en']]),
  })
  await later()
  assert.match(page.textContent, /Report paused/)
  assert.match(page.textContent, /Usage plugin unavailable/)
  assert.match(page.textContent, /Pause time unknown/)
  const check = page.tags('a').find(a => a.textContent === 'Check plugin')
  assert.equal(check.getAttribute('href'), '/plugins?kind=provider&subtype=subscription&plugin=legacy.usage')
  assert.ok(page.tags('summary').some(n => n.textContent === 'Connect another report'))
  assert.ok(page.tags('button').some(n => n.textContent === 'Connect report'))
})

test('plugin labels show only the exact paused reader, even with a similar identifier', async t => {
  const later = mockReadDelays(t)
  const reader = { name: 'Studio', kind: 'provider', subtype: 'subscription', version: '1.0', enabled: false, origin: 'staged', digest: 'reviewed' }
  const installed = { 'legacy.usage': reader, 'legacy.usage-next': { ...reader, name: 'Studio new' } }
  const data = { revision: 2, unavailable: false, installed, bindings: { 'legacy.usage': 1 },
    managed: [], catalog: { configured: true, rejected: 0, offers: [] } }
  const { page } = await open(t, '/plugins?kind=provider&subtype=subscription&plugin=legacy.usage', {
    prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers, '/admin/api/extensions': data },
  })
  await later()
  const view = page.by('data-testid', 'plugins-page')
  assert.match(view.textContent, /Studio/)
  assert.doesNotMatch(view.textContent, /Studio new/)
  assert.match(view.textContent, /Restore the original signed package/)
  assert.match(view.textContent, /Details.*Enable/)
  assert.match(view.textContent, /Reports are paused/)
  assert.ok(view.tags('input').some(field => field.value === 'legacy.usage'))

  const inventory = () => page.by('data-testid', 'plugins-page')
  await view.tags('input').find(field => field.type === 'search').input('new')
  assert.match(inventory().textContent, /Studio new/)
  await act(async () => {
    window.history.pushState(null, '', '/plugins')
    window.dispatchEvent(new Event('popstate'))
  })
  await later()
  assert.ok(inventory().tags('input').some(field => field.type === 'search' && field.value === ''))
  await act(async () => { window.history.back() })
  await later()
  assert.ok(inventory().tags('input').some(field => field.value === 'legacy.usage'))
  assert.doesNotMatch(inventory().textContent, /Studio new/)
})

test('plugin labels make a legacy reader removable without suggesting a similar plugin', async t => {
  const later = mockReadDelays(t)
  const legacy = { kind: 'subscription', name: 'Old Studio', digest: 'old', enabled: true }
  const similar = { kind: 'provider', subtype: 'subscription', name: 'New Studio', digest: 'new', origin: 'key', enabled: false }
  const data = { revision: 2, unavailable: false, installed: { plan: legacy, 'plan.usage': similar },
    bindings: { plan: 1 }, managed: [], catalog: { configured: true, rejected: 0, offers: [] } }
  const { page } = await open(t, '/plugins?kind=provider&subtype=subscription&plugin=plan', {
    prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers, '/admin/api/extensions': data },
  })
  await later()
  const view = page.by('data-testid', 'plugins-page')
  assert.match(view.textContent, /Old Studio/)
  assert.doesNotMatch(view.textContent, /New Studio|Restore the original|Enable/)
  assert.match(view.textContent, /Disconnect.*remove.*review/i)
  assert.equal(view.tags('a').find(a => a.textContent === 'Manage reports').getAttribute('href'), '/vendors?subscriptions=usage&reports=plan')
  assert.ok(!view.tags('button').some(b => b.textContent === 'Remove package'))
})

test('plugin labels let a disconnected legacy reader be removed', async t => {
  const later = mockReadDelays(t)
  const data = { revision: 3, unavailable: false, installed: { plan: { kind: 'subscription', name: 'Old Studio', digest: 'old', enabled: true } },
    bindings: {}, managed: [], catalog: { configured: true, rejected: 0, offers: [] } }
  const { page, calls } = await open(t, '/plugins?kind=provider&subtype=subscription&plugin=plan', {
    prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers, '/admin/api/extensions': ({ method }) => method === 'PUT' ? {} : data },
  })
  await later()
  const view = page.by('data-testid', 'plugins-page')
  assert.match(view.textContent, /Old Studio/)
  assert.ok(view.tags('button').some(b => b.textContent === 'Remove package'))
  assert.doesNotMatch(view.textContent, /Restore the original|Enable/)
  await view.tags('button').find(b => b.textContent === 'Remove package').click()
  await page.by('data-confirm', '').tags('button').find(b => b.textContent === 'Remove package').click()
  assert.deepEqual(calls.filter(c => c.path === '/admin/api/extensions' && c.method === 'PUT').map(c => c.body),
    [{ action: 'remove', plugin: 'plan', digest: 'old', revision: 3 }])
})

test('plugin labels preserve missing inference preset and approval controls', async t => {
  const later = mockReadDelays(t)
  const id = 'studio.plan', digest = 'd'.repeat(64), origin = 'a'.repeat(64)
  const data = { revision: 2, unavailable: false, installed: { [id]: { name: 'Plan', kind: 'provider', subtype: 'subscription', digest, origin,
    enabled: true, permission: 'inference', activation: 1 } }, bindings: {}, managed: [],
    dependencies: { [id]: { preview: 'b'.repeat(64), connections: [{ id: 'team', name: 'Team', approval: 1 }] } },
    catalog: { configured: true, rejected: 0, offers: [] } }
  const { page } = await open(t, '/plugins?kind=provider&subtype=subscription&plugin=studio.plan', {
    prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers, '/admin/api/extensions': data },
  })
  await later()
  const view = page.by('data-testid', 'plugins-page')
  assert.match(view.textContent, /New calls through this plugin are paused/)
  assert.match(view.textContent, /Withdraw approvals before removal/)
  assert.doesNotMatch(view.textContent, /Restore the original signed package|Reports are paused/)
  assert.ok(!view.tags('button').some(b => b.textContent === 'Remove package'))
})

test('plugin labels preserve review and binding protection for a new reader version', async t => {
  const later = mockReadDelays(t)
  const offer = { id: 'studio.usage', package: 'studio', entry_id: 'usage', kind: 'provider', subtype: 'subscription', name: 'Studio', publisher: 'Example',
    vendor: 'vendor', product: 'team', regions: ['global'], version: '2.0', contract: 1, terms: 'https://example.org/terms', reviewed: '2026-12-01',
    digest: 'd'.repeat(64), origin: 'a'.repeat(64), capabilities: { 'usage.read': { driver: 'local-report-v1', source: 'export' } } }
  const installed = { ...offer, version: '1.0', digest: 'c'.repeat(64), enabled: true, permission: 'usage.read', declaration: offer }
  const data = { revision: 2, unavailable: false, installed: { [offer.id]: installed }, bindings: { [offer.id]: 1 }, managed: [],
    catalog: { configured: true, rejected: 0, offers: [offer] } }
  const { page } = await open(t, '/plugins?kind=provider&subtype=subscription&plugin=studio.usage', {
    prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers, '/admin/api/extensions': data },
  })
  await later()
  const view = page.by('data-testid', 'plugins-page')
  assert.match(view.textContent, /Reports are paused|Review version 2.0/)
  assert.match(view.textContent, /Review version 2.0/)
  assert.doesNotMatch(view.textContent, /Restore the original signed package/)
  assert.ok(!view.tags('button').some(b => b.textContent === 'Switch to 2.0' || b.textContent === 'Remove package'))
})

test('plugin labels do not suggest the demo reader for a different linked plugin', async t => {
  const later = mockReadDelays(t)
  const data = { revision: 0, demo: true, unavailable: false, installed: {}, bindings: {}, managed: [],
    catalog: { configured: false, rejected: 0, offers: [] } }
  const { page } = await open(t, '/plugins?kind=provider&subtype=subscription&plugin=demo', {
    prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers, '/admin/api/extensions': data },
  })
  await later()
  const view = page.by('data-testid', 'plugins-page')
  assert.doesNotMatch(view.textContent, /Studio usage · Demo/)
  await view.tags('input').find(field => field.type === 'search').input('studio')
  assert.match(page.by('data-testid', 'plugins-page').textContent, /Studio usage · Demo/)
})

test('plugin labels give a disabled reader a visible way to resume linked reports', async t => {
  const later = mockReadDelays(t)
  const reader = {
    id: 'studio.usage', package: 'studio', entry_id: 'usage', kind: 'provider', subtype: 'subscription',
    name: 'Studio', publisher: 'Example', vendor: 'vendor', product: 'team', regions: ['standalone'],
    version: '2.0.0', contract: 1, terms: 'https://example.org/legal', reviewed: '2026-12-27',
    digest: 'd'.repeat(64), origin: 'a'.repeat(64), capabilities: { 'usage.read': { driver: 'local-report-v1', source: 'export' } },
  }
  const data = { revision: 2, unavailable: false, installed: { [reader.id]: { ...reader, enabled: false } },
    bindings: { [reader.id]: 1 }, managed: [], catalog: { configured: true, rejected: 0, offers: [reader] } }
  const { page } = await open(t, '/plugins?kind=provider&subtype=subscription&plugin=studio.usage', {
    prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers, '/admin/api/extensions': data },
  })
  await later()
  const view = page.by('data-testid', 'plugins-page')
  assert.match(view.textContent, /Reports are paused/)
  assert.doesNotMatch(view.textContent, /Restore the original/)
  assert.ok(view.tags('p').some(p => /Details.*Enable/.test(p.textContent)))
  assert.ok(view.tags('button').find(b => b.textContent === 'Enable').disabled)
})

test('plugin labels keep a populated list free of empty catalog instructions', async t => {
  const later = mockReadDelays(t)
  const catalog = { revision: 0, unavailable: false, installed: {}, bindings: {}, catalog: { configured: false, rejected: 0, offers: [] },
    managed: [{ id: 'docs', name: 'Docs server', kind: 'mcp' }, { id: 'search', name: 'Web search', kind: 'tool' }] }
  const { page } = await open(t, '/plugins', { prefs: new Map([['tollarch-lang', 'en']]),
    answers: { ...answers, '/admin/api/extensions': catalog } })
  await later()
  const list = page.by('data-testid', 'plugins-page').textContent
  assert.match(list, /Docs server/)
  assert.match(list, /Web search/)
  assert.doesNotMatch(list, /No packages staged|configure the plugin directory/i)
  assert.match(list, /From gateway configuration/)
})

test('the filters of the providers stay when their account pool is left', async t => {
  const later = mockReadDelays(t)
  const { page } = await open(t, '/vendors?inPool=team&state=working&q=plan', { answers: subscriptions, prefs: new Map([['tollarch-lang', 'en']]) })
  await later()
  assert.equal(button(page, 'data-filter', 'inPool').textContent, 'Account poolTeam plans')
  await button(page, 'data-remove', 'state').click()
  const names = () => page.tags('a').filter(n => n.getAttribute('data-row-title') !== null).map(n => n.textContent)
  assert.deepEqual(names(), ['Plan a', 'Plan b'])
  await page.tags('button').find(n => n.textContent === 'Review subscriptions · 1').click()
  assert.deepEqual(names(), ['Plan b'], 'the accounts to review are one click away')
  await button(page, 'data-remove', 'inPool').click()
  await later()
  assert.equal(button(page, 'data-filter', 'inPool'), undefined)
  assert.equal(window.location.search, '?state=review')
  assert.deepEqual(names(), ['Plan b'])
  await page.tags('button').find(n => n.textContent === 'Clear filters').click()
  assert.deepEqual(names(), ['Plan a', 'Plan b', 'Plan c'])
})

test('an account pool that is newer than the last answer is not called gone', async t => {
  const later = mockReadDelays(t)
  const path = '/admin/api/account-pools', { pools: [team] } = subscriptions[path]
  let held = { revision: 1, pools: [team] }
  const { page } = await open(t, '/vendors?inPool=team', { answers: { ...subscriptions, [path]: () => held }, prefs: new Map([['tollarch-lang', 'en']]) })
  await later()
  const go = url => act(async () => { window.history.pushState(null, '', url); window.dispatchEvent(new PopStateEvent('popstate')) })
  await go('/vendors')
  let answer
  held = new Promise(resolve => { answer = resolve })
  await go('/vendors?inPool=new')
  const text = () => page.by('data-testid', 'vendors-page').textContent
  assert.doesNotMatch(text(), /no longer available/)
  await act(async () => { answer({ revision: 2, pools: [team, { id: 'new', name: 'New plans', account_ids: ['c'], missing: 0 }] }) })
  await later()
  assert.equal(button(page, 'data-filter', 'inPool').textContent, 'Account poolNew plans')
  held = { revision: 2, pools: [team] }
  await go('/vendors')
  await go('/vendors?inPool=new')
  await later()
  assert.match(text(), /no longer available/)
})

test('the refresh button of Subscriptions reads the reports, too, and keeps what is typed', async t => {
  const later = mockReadDelays(t)
  const { page, calls } = await open(t, '/vendors?subscriptions=usage', { answers: subscriptions, prefs: new Map([['tollarch-lang', 'en']]) })
  await later()
  const reads = path => calls.filter(c => c.path === path).length
  const reports = '/admin/api/subscription-providers', accounts = '/admin/api/connections'
  const source = () => page.tags('input').find(n => n.getAttribute('maxLength') === '64' || n.getAttribute('maxlength') === '64')
  await source().input('team-plan')
  const before = [reads(reports), reads(accounts)]
  assert.equal(page.tags('button').filter(n => n.getAttribute('data-refresh') !== null).length, 1)
  await button(page, 'data-refresh').click()
  await later()
  assert.deepEqual([reads(reports), reads(accounts)], before.map(n => n + 1))
  assert.equal(source().value, 'team-plan')
})

const heldAnswer = (base, control, failureId) => path => () => {
  if (control.fail === path) return failure(503, failureId)
  const value = base[path]
  return control.hold === path ? new Promise(resolve => { control.release = () => resolve(value) }) : value
}

test('the refresh button of Usage and resets stays busy until its reports answer', async t => {
  const later = mockReadDelays(t)
  const path = '/admin/api/subscription-providers', data = subscriptions[path]
  let attempts = 0, finish
  const answer = () => ++attempts === 1 ? data : new Promise(resolve => { finish = () => resolve(data) })
  const { page } = await open(t, '/vendors?subscriptions=usage', {
    answers: { ...subscriptions, [path]: answer },
    prefs: new Map([['tollarch-lang', 'en']]),
  })
  await later()
  const refresh = () => button(page, 'data-refresh')
  assert.notEqual(refresh().getAttribute('aria-busy'), 'true')
  await refresh().click()
  await later()
  assert.equal(attempts, 2)
  assert.equal(refresh().getAttribute('aria-busy'), 'true')
  assert.ok(finish)
  await act(async () => { finish() })
  await later()
  assert.equal(refresh().getAttribute('aria-busy'), 'false')
})

test('the refresh button of My usage stays busy for every read it starts, also after a failure', async t => {
  const later = mockReadDelays(t)
  const paths = ['/portal/api/usage', '/portal/api/me/limits', '/portal/api/models']
  const base = { ...answers, '/portal/api/me/limits': { limits: [] } }
  const control = { hold: '', fail: '', release: undefined }
  const { page } = await open(t, '/usage', {
    prefs: new Map([['tollarch-lang', 'en']]),
    answers: { ...base, ...Object.fromEntries(paths.map(path => [path, heldAnswer(base, control, 'models-down')(path)])) },
  })
  await later()
  const refresh = () => button(page, 'data-refresh')
  assert.equal(refresh().getAttribute('aria-busy'), 'false')
  for (const path of paths) {
    control.hold = path
    control.release = undefined
    await refresh().click()
    await later()
    assert.equal(refresh().getAttribute('aria-busy'), 'true', path)
    assert.ok(control.release, path)
    await act(async () => { control.release() })
    await later()
    assert.equal(refresh().getAttribute('aria-busy'), 'false', path)
  }
  control.hold = ''
  control.fail = '/portal/api/models'
  await refresh().click()
  await later()
  assert.match(page.by('id', 'main').textContent, /models-down/)
  assert.equal(refresh().getAttribute('aria-busy'), 'false')
  control.fail = ''
  control.hold = '/portal/api/models'
  control.release = undefined
  await refresh().click()
  await later()
  assert.equal(refresh().getAttribute('aria-busy'), 'true')
  await act(async () => { control.release() })
  await later()
  assert.equal(refresh().getAttribute('aria-busy'), 'false')
  assert.doesNotMatch(page.by('id', 'main').textContent, /models-down/)
})

test('the refresh button of My usage task sessions waits for the live and session reads', async t => {
  const later = mockReadDelays(t)
  const paths = ['/portal/api/sessions/live', '/portal/api/sessions']
  const base = { ...answers, '/portal/api/me/limits': { limits: [] },
    '/portal/api/sessions': { sessions: [], total: 0 }, '/portal/api/sessions/live': { sessions: [], total: 0 } }
  const control = { hold: '', fail: '', release: undefined }
  const { page, calls } = await open(t, '/usage?view=sessions', {
    prefs: new Map([['tollarch-lang', 'en']]),
    answers: { ...base, ...Object.fromEntries(paths.map(path => [path, heldAnswer(base, control, 'sessions-down')(path)])) },
  })
  await later()
  const reads = path => calls.filter(c => c.path === path).length
  const refresh = () => button(page, 'data-refresh')
  assert.equal(refresh().getAttribute('aria-busy'), 'false')
  for (const path of paths) {
    control.hold = path
    control.release = undefined
    const before = paths.map(reads)
    await refresh().click()
    await later()
    assert.deepEqual(paths.map(reads), before.map(n => n + 1), path)
    assert.equal(refresh().getAttribute('aria-busy'), 'true', path)
    await act(async () => { control.release() })
    await later()
    assert.equal(refresh().getAttribute('aria-busy'), 'false', path)
  }
  control.hold = ''
  control.fail = '/portal/api/sessions'
  await refresh().click()
  await later()
  assert.match(page.by('id', 'main').textContent, /sessions-down/)
  assert.equal(refresh().getAttribute('aria-busy'), 'false')
})

test('the refresh button of the admin task sessions waits for its list and directory reads', async t => {
  const later = mockReadDelays(t)
  const paths = ['/admin/api/sessions', '/admin/api/directory/names']
  const base = { ...answers, '/admin/api/directory/names': { people: [{ user: 'sam', name: 'Sam' }] } }
  const control = { hold: '', release: undefined }
  const { page, calls } = await open(t, '/traces?view=sessions', {
    prefs: new Map([['tollarch-lang', 'en']]),
    answers: { ...base, ...Object.fromEntries(paths.map(path => [path, heldAnswer(base, control)(path)])) },
  })
  await later()
  const reads = path => calls.filter(c => c.path === path).length
  const refresh = () => button(page, 'data-refresh')
  assert.equal(refresh().getAttribute('aria-busy'), 'false')
  for (const path of paths) {
    control.hold = path
    control.release = undefined
    const before = paths.map(reads)
    await refresh().click()
    await later()
    assert.deepEqual(paths.map(reads), before.map(n => n + 1), path)
    assert.equal(refresh().getAttribute('aria-busy'), 'true', path)
    await act(async () => { control.release() })
    await later()
    assert.equal(refresh().getAttribute('aria-busy'), 'false', path)
  }
})

test('a changed report is read again without the reports of an earlier refresh', async t => {
  const later = mockReadDelays(t)
  const path = '/admin/api/subscription-providers', first = subscriptions[path]
  const of = (account, revision) => ({ ...first, revision, reports: [{ ...first.reports[0], account_ids: [account] }] })
  let held = of('a', 1)
  const { page } = await open(t, '/vendors?subscriptions=usage', { prefs: new Map([['tollarch-lang', 'en']]),
    answers: { ...subscriptions, [path]: ({ method }) => method === 'PUT' ? {} : held } })
  await later()
  const text = () => page.by('data-testid', 'vendors-page').textContent
  held = of('c', 2)
  await button(page, 'data-refresh').click()
  await later()
  const shown = () => page.tags('p').map(n => n.textContent)
  assert.ok(shown().includes('Plan c'), text())
  let answer
  held = new Promise(resolve => { answer = resolve })
  for (let i = 0; i < 2; i++) await page.tags('button').find(n => n.textContent === 'Disconnect report').click()
  await later()
  assert.ok(!shown().includes('Plan a'), 'the report of the first read is back')
  await act(async () => { answer({ ...of('b', 3) }) })
  await later()
  assert.ok(shown().includes('Plan b'))
})

test('a provider entry needs a fresh review when the same payload is signed by a different key', async t => {
  const later = mockReadDelays(t)
  const path = '/admin/api/extensions'
  const offer = {
    id: 'studio.usage', package: 'studio', entry_id: 'usage', kind: 'provider', subtype: 'subscription',
    name: 'Studio', publisher: 'Example', vendor: 'vendor', product: 'team', regions: ['standalone'],
    version: '2.0.0', contract: 1, terms: 'https://example.org/legal', reviewed: '2026-12-27',
    digest: 'd'.repeat(64), capabilities: { 'usage.read': { driver: 'local-report-v1', source: 'export' } },
  }
  let origin = 'a'.repeat(64)
  const { page, calls } = await open(t, '/plugins?kind=provider&subtype=subscription', {
    prefs: new Map([['tollarch-lang', 'en']]),
    answers: { ...answers, [path]: () => ({
      revision: 0, unavailable: false, installed: {}, bindings: {}, managed: [],
      catalog: { configured: true, rejected: 0, offers: [{ ...offer, origin }] },
    }) },
  })
  await later()
  assert.match(button(page, 'data-filter', 'kind').textContent, /Provider/)
  assert.match(button(page, 'data-filter', 'subtype').textContent, /Subscription/)
  const review = () => page.tags('input').find(n => n.type === 'checkbox')
  const install = () => page.tags('button').find(n => n.textContent === 'Install')
  assert.ok(install().disabled)
  await review().click()
  assert.ok(!install().disabled)
  origin = 'b'.repeat(64)
  await button(page, 'data-refresh').click()
  await later()
  assert.ok(page.textContent.includes(origin))
  assert.ok(!review().checked, 'confirmation is bound to the signing key')
  assert.ok(install().disabled)
  assert.equal(calls.filter(c => c.path === path && c.method === 'PUT').length, 0)
})

test('the plugins filter like the other lists, and stay while they are read again', async t => {
  const later = mockReadDelays(t)
  let held
  const catalog = { revision: 0, unavailable: false, installed: {}, bindings: {}, catalog: { configured: true, rejected: 0, offers: [] },
    managed: [{ id: 'docs', name: 'Docs server', kind: 'mcp' }, { id: 'search', name: 'Web search', kind: 'tool' }] }
  const { page, calls } = await open(t, '/plugins', { prefs: new Map([['tollarch-lang', 'en']]),
    answers: { ...answers, '/admin/api/extensions': () => held ?? catalog } })
  await later()
  const names = () => page.by('data-testid', 'plugins-page').tags('h2').map(n => n.textContent)
  assert.deepEqual(names(), ['Docs server', 'Web search'])
  await button(page, 'data-filter', 'installed').click()
  assert.deepEqual(names(), ['Docs server', 'Web search'], 'a plugin of the configuration is installed')
  assert.equal(button(page, 'data-filter', 'installed').getAttribute('aria-pressed'), 'true')
  let answer
  held = new Promise(resolve => { answer = resolve })
  const reads = () => calls.filter(c => c.path === '/admin/api/extensions').length, before = reads()
  await button(page, 'data-refresh').click()
  assert.equal(reads(), before + 1)
  assert.equal(button(page, 'data-refresh').getAttribute('aria-busy'), 'true')
  assert.deepEqual(names(), ['Docs server', 'Web search'])
  await act(async () => { answer({ ...catalog, managed: catalog.managed.slice(1) }) })
  await later()
  assert.deepEqual(names(), ['Web search'])
})

test('Today asks for the day of the selected zone, and a switch asks again for that day on the other clock', async t => {
  const settle = mockReadDelays(t, clock)
  const link = '/traces?range=today&from=2026-12-22T16%3A00%3A00Z&to=2026-12-23T16%3A00%3A00Z'
  const { page, calls } = await open(t, link, { answers, prefs: new Map([['tollarch-lang', 'en']]) })
  const range = () => page.all(n => n.getAttribute('data-filter') === 'range')[0].getAttribute('data-value')
  const asked = () => new URLSearchParams(calls.filter(c => c.path === '/admin/api/audit').at(-1).search)
  assert.equal(range(), 'today')
  assert.match(page.by('id', 'main').textContent, /02:41:07/)
  await zoneSwitch(page).click()
  await settle()
  assert.equal(range(), 'today')
  assert.equal(window.location.searchParams.get('from'), '2026-12-23T00:00:00Z')
  assert.equal(window.location.searchParams.get('to'), '2026-12-24T00:00:00Z')
  assert.equal(asked().get('from'), '2026-12-23T00:00:00Z')
  // In UTC the request was made yesterday.
  assert.doesNotMatch(page.by('id', 'main').textContent, /18:41:07/)
})

test('the overview says that its days are UTC days while another zone is selected, and does not move them', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: Date.parse('2026-12-22T23:00:00Z') })
  const { page, calls } = await open(t, '/overview', { answers, prefs: new Map([['tollarch-lang', 'en']]) })
  const asked = () => calls.filter(c => c.path === '/admin/api/overview').map(c => c.search)
  assert.match(page.by('id', 'main').textContent, /Counted by UTC day/)
  // It is already the 23rd in UTC+8.
  assert.deepEqual([...new Set(asked())], ['?from=2026-12-01&to=2026-12-22'])
  await zoneSwitch(page).click()
  assert.doesNotMatch(page.by('id', 'main').textContent, /Counted by UTC day/)
  assert.deepEqual([...new Set(asked())], ['?from=2026-12-01&to=2026-12-22'])
})

test('a switch on the sessions tab keeps the session filters, and moves the hidden request filter when it is shown again', async t => {
  const settle = mockReadDelays(t, clock)
  const link = '/traces?view=sessions&range=today&from=2026-12-22T16%3A00%3A00Z&to=2026-12-23T16%3A00%3A00Z'
  const { page, calls } = await open(t, link, { answers, prefs: new Map([['tollarch-lang', 'en']]) })
  await settle()
  const asked = path => new URLSearchParams(calls.filter(c => c.path === path).at(-1).search)
  await page.by('data-testid', 'infer').click()
  await settle()
  assert.equal(asked('/admin/api/sessions').get('infer'), '1')
  await zoneSwitch(page).click()
  await settle()
  assert.equal(asked('/admin/api/sessions').get('infer'), '1')
  assert.equal(page.by('data-testid', 'infer').getAttribute('aria-pressed'), 'true')
  // The month up to today, on the other clock.
  assert.equal(asked('/admin/api/sessions').get('from'), '2026-12-01T00:00:00Z')
  await page.tags('button').find(b => b.textContent === 'Individual requests').click()
  await settle()
  assert.equal(window.location.searchParams.get('view'), null)
  assert.equal(window.location.searchParams.get('from'), '2026-12-23T00:00:00Z')
  assert.equal(asked('/admin/api/audit').get('to'), '2026-12-24T00:00:00Z')
})

for (const [name, picked, moved] of [
  ['Today', ['2026-12-23', '2026-12-23'], ['2026-12-22T00:00:00Z', '2026-12-23T00:00:00Z']],
  ['Last 7 days', ['2026-12-17', '2026-12-23'], ['2026-12-16T00:00:00Z', '2026-12-23T00:00:00Z']],
  // Days that somebody picked in the calendar stay these days.
  ['12/19 – 12/20', ['2026-12-19', '2026-12-20'], ['2026-12-19T00:00:00Z', '2026-12-21T00:00:00Z']],
]) test('a switch of the zone keeps the period of the task sessions: ' + name, async t => {
  // It is the 23rd in UTC+8 and still the 22nd in UTC.
  const settle = mockReadDelays(t, Date.parse('2026-12-22T18:00:00Z'))
  const { page, calls } = await open(t, '/traces?view=sessions', { answers, prefs: new Map([['tollarch-lang', 'en']]) })
  await settle()
  const [from, to] = picked
  window.history.state = { sessionView: { filter: { from, to, infer: false }, page: 0 }, originTime: performance.timeOrigin }
  await act(async () => { window.dispatchEvent(new Event('popstate')) })
  await settle()
  const period = () => page.all(n => n.getAttribute('data-filter') === 'range')[0].textContent
  assert.equal(period(), name)
  await zoneSwitch(page).click()
  await settle()
  assert.equal(period(), name)
  const asked = new URLSearchParams(calls.filter(c => c.path === '/admin/api/sessions').at(-1).search)
  assert.deepEqual([asked.get('from'), asked.get('to')], moved)
})

test('the member list names the zone of the month, which the switch does not move', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: clock })
  const people = { people: [{ ...person, limit_state: 'none' }], limits_timezone: 'Asia/Shanghai' }
  const { page } = await open(t, '/people', { answers: { ...answers, '/admin/api/people': people }, prefs: new Map([['tollarch-lang', 'en']]) })
  const columns = () => page.tags('th').map(th => th.textContent)
  assert.deepEqual(columns().slice(1, 5), ['Group', 'Spent this month (UTC+8)', 'Closest limit', 'Last request (UTC+8)'])
  await zoneSwitch(page).click()
  assert.deepEqual(columns().slice(1, 5), ['Group', 'Spent this month (UTC+8)', 'Closest limit', 'Last request (UTC)'])
  // A member without a limit still has an amount, and both calls and amounts are those of one month.
  assert.match(page.by('data-testid', 'member-spent-sam').textContent, /Spent this month.*\$0\.00/)
  assert.match(page.by('data-testid', 'member-usage-sam').textContent, /No limit/)
  assert.ok(page.tags('button').some(b => b.textContent === 'No calls this month (UTC+8) 0'))
})

test('the member list needs no zone beside the same one', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: clock })
  const people = { people: [{ ...person, limit_state: 'none' }] }
  const { page } = await open(t, '/people', { answers: { ...answers, '/admin/api/people': people }, prefs: new Map([['tollarch-lang', 'en']]) })
  assert.ok(page.tags('button').some(b => b.textContent === 'No calls this month (UTC) 0'))
  await zoneSwitch(page).click()
  assert.ok(page.tags('button').some(b => b.textContent === 'No calls this month 0'))
})

test('the models page names the month that it counts', async t => {
  const settle = mockReadDelays(t, clock)
  const daily = { daily: [], month_timezone: 'Asia/Shanghai', by_capability: [{ capability: 'model:m', calls: 1, cost: { USD: 1.23 }, pending_cost_rows: 0 }] }
  const { page } = await open(t, '/connect', { answers: { ...answers, '/portal/api/usage/daily': daily }, prefs: new Map([['tollarch-lang', 'en']]) })
  await settle()
  assert.match(page.by('id', 'main').textContent, /Spent this month \(UTC\+8\): \$1\.23/)
})

test('My usage says so when its month starts at another time than that of the limits', async t => {
  const settle = mockReadDelays(t, clock)
  const usage = { recent: [], matched: 0, month_start: '2026-11-30T16:00:00Z' }
  const { page } = await open(t, '/usage?range=month', { answers: { ...answers, '/portal/api/usage': usage }, prefs: new Map([['tollarch-lang', 'en']]) })
  await settle()
  assert.doesNotMatch(page.by('id', 'main').textContent, /count this month from/)
  await zoneSwitch(page).click()
  await settle()
  assert.match(page.by('id', 'main').textContent, /count this month from 2026-11-30 16:00/)
})

test('the personal month on the models page says that it is the UTC month', async t => {
  const settle = mockReadDelays(t, clock)
  const { page } = await open(t, '/connect', { answers, prefs: new Map([['tollarch-lang', 'en']]) })
  await settle()
  assert.match(page.by('id', 'main').textContent, /No requests yet this month \(UTC\)/)
})

test('a list of events names its zone once', async t => {
  const settle = mockReadDelays(t, clock)
  const event = answers['/admin/api/stats/events'].events[0], change = answers['/admin/api/stats/health-history'].events[0]
  const { page } = await open(t, '/status', { prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers,
    '/admin/api/stats/events': { as_of: at, truncated: false, alerts: [], events: ['a', 'b', 'c'].map(request_id => ({ ...event, request_id })) },
    '/admin/api/stats/health-history': { as_of: at, truncated: false, events: [1, 2, 3].map(id => ({ ...change, id })) } } })
  await settle()
  const text = page.by('id', 'main').textContent
  assert.equal(text.match(/2026-12-23 02:41:07/g).length, 6)
  assert.equal(text.match(/Times and days in UTC\+8/g).length, 2)
  assert.doesNotMatch(text, /2026-12-23 02:41:07 UTC/)
})

test('a time that the browser refuses to copy says so on screen, in its own words', async t => {
  const { TimeDetails } = await load('components/time.tsx')
  const before = Object.getOwnPropertyDescriptor(globalThis, 'navigator')
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: { languages: ['en'], language: 'en', clipboard: { writeText: () => Promise.reject(new Error('refused')) } } })
  t.after(() => Object.defineProperty(globalThis, 'navigator', before))
  const page = await mount(t, TimeDetails, { value: at, now: clock })
  await page.by('aria-label', 'Copy time').click()
  const status = page.by('role', 'status')
  assert.equal(status.textContent, 'Copying was blocked. Select a line and copy it.')
  assert.doesNotMatch(status.getAttribute('class'), /sr-only/)
})

for (const [name, link, bounds] of [
  ['all dates', '/traces?range=all', { from: null, day_start: '2026-12-23T00:00:00.000Z' }],
  // The bar wrote the days of the default period, which move to the other clock.
  ['the default period', '/traces', { from: '2026-12-17T00:00:00Z', day_start: null }],
]) test('with ' + name + ', a switch lets go of the bar that no longer exists', async t => {
  const settle = mockReadDelays(t, clock)
  const { page, calls } = await open(t, link, { answers, prefs: new Map([['tollarch-lang', 'en']]) })
  await settle()
  const asked = () => new URLSearchParams(calls.filter(c => c.path === '/admin/api/audit').at(-1).search)
  await page.tags('button').find(b => b.getAttribute('aria-pressed') === 'false' && /1 requests/.test(b.getAttribute('aria-label'))).click()
  await settle()
  assert.equal(asked().get('since'), '2026-12-22T18:41:00.000Z')
  await zoneSwitch(page).click()
  await settle()
  assert.equal(asked().get('since'), null)
  for (const [key, value] of Object.entries(bounds)) assert.equal(asked().get(key), value, key)
})

test('a browser in UTC has one clock: no switch, and no note that days are UTC days', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: clock })
  const { page } = await open(t, '/overview', { answers, local: 'UTC', prefs: new Map([['tollarch-lang', 'en']]) })
  assert.equal(zoneSwitch(page), undefined)
  assert.equal(page.tags('p').find(p => p.textContent === 'UTC').parentNode.tags('button').length, 2)
  assert.doesNotMatch(page.by('id', 'main').textContent, /Counted by UTC day/)
})

test('a request in My usage and its time are two buttons, side by side', async t => {
  const settle = mockReadDelays(t, clock)
  const { page } = await open(t, '/usage', { answers, prefs: new Map([['tollarch-lang', 'en']]) })
  await settle()
  const time = page.tags('time').find(n => n.textContent === '02:41:07').parentNode
  assert.equal(time.tagName, 'BUTTON')
  for (const button of page.tags('button')) assert.equal(button.tags('button').length, 1, 'a button inside a button')
})

test('the list of keys has one clock, and names the month it counts on a phone', async t => {
  const settle = mockReadDelays(t, clock)
  const start = globalThis.setInterval
  const keys = ['a', 'b', 'c'].map(id => ({ id, name: id, prefix: id, last_used: at, month: { calls: 0, cost: {}, pending_cost_rows: 0 } }))
  const { page } = await open(t, '/keys', { answers: { ...answers, '/portal/api/keys': { keys } }, prefs: new Map([['tollarch-lang', 'en']]) })
  await settle()
  assert.equal(start.mock.calls.filter(c => c.arguments[1] === 30_000).length, 1)
  const month = page.tags('dt').filter(n => n.textContent === 'This month (UTC)')
  assert.equal(month.length, 3)
  // Said once, for a key without use too.
  const unused = month[0].parentNode.textContent
  assert.equal(unused, 'This month (UTC)No requests')
  for (const dt of month) assert.doesNotMatch(dt.getAttribute('class'), /sr-only/)
})

test('a failed comparison of page nodes names them and prints no page', async t => {
  const page = await mount(t, () => h('main', null, h('button', null, 'Save'), h('button', null, 'Cancel')))
  const [save, cancel] = page.tags('button')
  assert.equal(save, save)
  assert.notEqual(save, cancel)
  assert.throws(() => assert.equal(save, undefined, 'no button'), { message: 'no button: <button> "Save", expected undefined' })
  assert.throws(() => assert.equal(save, cancel), { message: 'equal: <button> "Save", expected <button> "Cancel"' })
  assert.throws(() => assert.notStrictEqual(save, save), /notStrictEqual/)
})

test('System health counts a configured provider even without console accounts or routes', async t => {
  const settle = mockReadDelays(t)
  const health_verdict = { state: 'insufficient_samples', from: at, to: at, provider_requests: 0, provider_failures: 0, failure_rate: 0,
    providers: [{ connection: 'file', name: 'File AI', from_config: true, state: 'untested', requests: 0, failures: 0, failure_rate: 0 }] }
  const { page } = await open(t, '/status', { prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers,
    '/admin/api/stats/events': { ...answers['/admin/api/stats/events'], health_verdict } } })
  await settle()
  assert.match(page.by('data-testid', 'status-health-overview').textContent, /Too few requests/)
  assert.match(page.by('data-testid', 'status-upstreams').textContent, /File AI.*Not tested/)
})

const pausedModel = (model, props) => ({
  connection: 'key / 1', name: 'Studio', model, state: 'credential_paused', reason: 'key_invalid',
  remaining_seconds: 0, direct_fails: true, fixed_names: [], backups: [], members_affected: true, ...props,
})
const pausedModels = [
  pausedModel('alpha', { remaining_seconds: 18, fixed_names: [{ name: 'tollarch/coding', served_by: 'reserve' }] }),
  pausedModel('beta', { remaining_seconds: 32, fixed_names: [{ name: 'tollarch/report' }] }),
  ...Array.from({ length: 7 }, (_, i) => pausedModel('model-' + i)),
  pausedModel('beta / 2', { direct_fails: false, backups: [{ connection: 'peer', name: 'Peer' }], members_affected: false }),
]
const dangerMarks = row => row.all(n => /(?:bg|text)-destructive/.test(n.getAttribute('class')))

for (const overview of [false, true]) {
  test('#795 one paused account names each model and its own impact on ' + (overview ? 'Overview' : 'System health'), async t => {
    const View = overview ? (await load('pages/overview/cards.tsx')).StatusLine : (await load('pages/status.tsx')).Alerts
    const props = alerts => overview ? { flows: { alerts } } : { alerts }
    const page = await mount(t, View, props(pausedModels))
    const current = page.by('data-testid', 'paused-account')
    assert.ok(current)
    assert.equal(page.tags('a').filter(a => a.getAttribute('href') === '/vendors?connection=key%20%2F%201').length, 1)
    assert.match(current.textContent, /alpha.*tollarch\/coding switched to a backup: reserve.*beta.*Requests to tollarch\/report fail/)
    assert.doesNotMatch(current.textContent, /model-0|beta \/ 2/)
    if (!overview) {
      const timers = current.all(n => n.getAttribute('data-remaining') != null)
      assert.equal(timers.length, 1)
      assert.equal(Number(timers[0].getAttribute('data-remaining')), 32)
      assert.match(timers[0].textContent, /Pause ends in 0:32/)
    }
    assert.match(current.textContent, /Direct calls fail for 9 models/)
    const more = page.button('Show all 10 models')
    assert.equal(more.getAttribute('aria-expanded'), 'false')
    await more.click()
    assert.equal(more.getAttribute('aria-expanded'), 'true')
    for (const { model } of pausedModels) {
      const row = current.tags('li').find(li => li.tags('code').some(c => c.textContent === model))
      assert.ok(row, model)
      assert.equal(dangerMarks(row).length > 0, model !== 'beta / 2')
      if (!overview) {
        assert.equal(row.all(n => n.getAttribute('data-remaining') != null).length, 0)
        const href = row.by('data-testid', 'status-alert-traces').getAttribute('href')
        assert.equal(new URL(href, window.location.origin).searchParams.get('model'), model)
      }
    }
    assert.match(current.textContent, /beta \/ 2.*Backup available/)
    await page.render(View, props([...pausedModels]))
    assert.match(page.textContent, /model-6/)
    await page.button('Show fewer models').click()
    assert.doesNotMatch(page.textContent, /model-6/)
    await page.render(View, props(pausedModels.slice(0, 2)))
    assert.match(page.textContent, /alpha.*beta/)
    assert.equal(page.by('data-testid', 'more-alert-models'), undefined)
  })
}

test('#795 System health counts one key problem and keeps working backups out of red', async t => {
  const settle = mockReadDelays(t)
  const { page } = await open(t, '/status', { prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers,
    '/admin/api/stats/events': { ...answers['/admin/api/stats/events'], alerts: pausedModels } } })
  await settle()
  assert.equal(page.by('data-testid', 'status-health-overview'), undefined)
  const alerts = page.by('data-testid', 'status-alerts')
  assert.match(alerts.textContent, /Current alerts1/)
  assert.match(alerts.textContent, /Direct calls fail for 9 models/)
})

test('#795 an account with a backup for its only model keeps its impact line out of red on System health', async t => {
  const settle = mockReadDelays(t)
  const { page } = await open(t, '/status', { prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers,
    '/admin/api/stats/events': { ...answers['/admin/api/stats/events'], alerts: [pausedModels.at(-1)] } } })
  await settle()
  const row = page.by('data-testid', 'status-alerts').tags('li')[0]
  assert.match(row.textContent, /Member requests for beta \/ 2 can go to Peer\. Service accounts need approval to use subscriptions\./)
  assert.equal(dangerMarks(row.tags('p')[1]).length, 0)
})

test('#795 Overview reaches a paused account behind an unrelated alert and keeps alerts separate by account ID', async t => {
  const { StatusLine } = await load('pages/overview/cards.tsx')
  const alerts = [
    pausedModel('other', { state: 'cooldown' }),
    pausedModel('alpha'), pausedModel('other-key', { connection: 'key-2' }), pausedModel('beta'),
    pausedModel('no-id-a', { connection: '' }), pausedModel('no-id-b', { connection: '' }),
  ]
  const page = await mount(t, StatusLine, { flows: { alerts }, inboxCount: 1 })
  assert.match(page.textContent, /other.*Cooldown|Cooldown.*other/)
  const more = page.button('Show all 5 alerts')
  assert.equal(more.getAttribute('aria-expanded'), 'false')
  await more.click()
  assert.equal(more.getAttribute('aria-expanded'), 'true')
  assert.match(page.textContent, /other.*alpha.*beta.*other-key.*no-id-a.*no-id-b/)
  assert.equal(page.all(n => n.getAttribute('data-testid') === 'paused-account').length, 1)
  assert.equal(page.tags('a').filter(a => a.getAttribute('href') === '/inbox').length, 1)
  await page.button('Show fewer alerts').click()
  assert.doesNotMatch(page.textContent, /other-key/)
})

// Stop after the browser lookup, before building or starting any child programs.
function shotsPreflight(cwd, env, layout = false) {
  const { join } = require('node:path')
  const args = layout
    ? [join(__dirname, 'test_portal_layout.mjs'), 'missing-server', 'missing-browser', '--shots']
    : [join(__dirname, 'console-shots.mjs')]
  const run = require('node:child_process').spawnSync(process.execPath, args, {
    cwd, env, encoding: 'utf8', timeout: 15000,
  })
  assert.ifError(run.error)
  assert.equal(run.status, 1)
  return run.stderr
}

test('console shots resolve explicit browser paths from the caller and commands on PATH', async t => {
  const { join } = require('node:path')
  const { mkdtemp, mkdir, rm, writeFile } = require('node:fs/promises')
  const cwd = await mkdtemp(join(require('node:os').tmpdir(), 'tollarch-browser-'))
  t.after(() => rm(cwd, { recursive: true, force: true }))
  const bin = join(cwd, 'bin')
  await mkdir(bin)
  await writeFile(join(bin, 'browser'), '', { mode: 0o700 })
  const check = CHROMIUM => shotsPreflight(cwd, { PATH: bin, CHROMIUM })
  assert.match(check('browser'), /Set OUT/)
  assert.match(check(join(bin, 'browser')), /Set OUT/)
  assert.match(check('./bin/browser'), /Set OUT/)
  assert.match(check('./browser'), /Install Chromium/)
  assert.match(check('./bin'), /Install Chromium/)
})

test('console shots reject an invalid timeout before building or launching Chromium', () => {
  const env = { PATH: '', CHROMIUM: process.execPath, SHOTS_TIMEOUT_SECONDS: '0' }
  for (const layout of [false, true]) {
    assert.match(shotsPreflight(__dirname, env, layout), /SHOTS_TIMEOUT_SECONDS must be an integer from 20 to 300/)
  }
})

test('console shots bound startup and browser commands with time for content and pending reads', async () => {
  const { shotTimeouts } = await import('./portal-shots.mjs')
  const limits = value => shotTimeouts({ SHOTS_TIMEOUT_SECONDS: value })
  assert.deepEqual(limits(), { command: 20000, content: 10000, requests: 15000 })
  assert.deepEqual(limits('60'), { command: 60000, content: 30000, requests: 45000 })
  assert.equal(limits('300').command, 300000)
  for (const invalid of ['', '19', '301', '20.5', '2e2', '60s', '-60', ' ']) {
    assert.throws(() => limits(invalid), /SHOTS_TIMEOUT_SECONDS/)
  }
})

// The browser is a stand-in that reports what the case names.
async function shoot(t, { during = {}, baseline = '', signedIn = 'alice' }) {
  const { capture } = await import('./portal-shots.mjs')
  const { mkdtemp, readdir, rm } = require('node:fs/promises')
  const out = await mkdtemp(require('node:path').join(require('node:os').tmpdir(), 'tollarch-shots-test-'))
  const before = { ...process.env }
  Object.assign(process.env, { OUT: out, PAGES: 'people', BASELINE: baseline })
  const events = new (require('node:events'))(), warnings = []
  t.mock.method(console, 'warn', text => warnings.push(text))
  t.mock.method(console, 'log', () => {})
  const step = async name => {
    if (during[name] === 'report') events.emit('Runtime.consoleAPICalled', { params: { type: 'error' } })
    else if (during[name]) throw new Error(during[name])
  }
  let at = ''
  const page = { events, install: step, clearSession: step, leave: step,
    resize: () => step('resize'),
    go: url => { at = url.includes('/auth/login') ? 'landing' : 'page'; return step(at) },
    run: source => source.includes('/portal/api/me') ? Promise.resolve(signedIn) : source === 'location.pathname' ? Promise.resolve('/auth/callback') : step(at + (/^\(async function (\w+)/.exec(source)?.[1] ?? '')),
    send: async method => method === 'Page.captureScreenshot' ? { data: '' } : {} }
  try {
    const failure = await capture(page, 'http://localhost:1').then(() => '', error => error.message)
    return { failure, warnings, files: (await readdir(out)).sort() }
  } finally {
    for (const name of ['OUT', 'PAGES', 'BASELINE']) {
      if (before[name] === undefined) delete process.env[name]
      else process.env[name] = before[name]
    }
    await rm(out, { recursive: true })
  }
}
const pictures = ['people-1440.png', 'people-375.png']

test('console shots blame no page for the errors of the one before', async t => {
  for (const during of [{ landing: 'report' }, { landingwaitForContent: 'missing heading' }, { resize: 'report' }]) {
    for (const baseline of ['', '1']) assert.deepEqual(await shoot(t, { during, baseline }), { failure: '', warnings: [], files: pictures })
  }
})

// No session, or the one of somebody else.
test('console shots stop when the sign-in failed, also in the base version', async t => {
  for (const signedIn of ['', 'bob']) for (const baseline of ['', '1']) {
    assert.deepEqual(await shoot(t, { signedIn, baseline }), { failure: 'alice /auth/callback: sign-in failed', warnings: [], files: [] })
  }
})

test('console shots stop at a defect and only warn about it in the base version', async t => {
  for (const [during, message] of [[{ page: 'report' }, 'console.error'], [{ pageinspect: 'error state' }, 'error state'],
    [{ pagewaitForContent: 'missing heading' }, 'missing heading']]) {
    assert.deepEqual(await shoot(t, { during }), { failure: 'alice /people 1440: ' + message, warnings: [], files: [] })
    const { failure, warnings, files } = await shoot(t, { during, baseline: '1' })
    assert.deepEqual([failure, files], ['', pictures])
    assert.deepEqual(warnings, ['1440', '375'].map(width => 'before, alice /people ' + width + ': ' + message))
  }
})

test('console shots cover every route and menu entry with the right role', async () => {
  const { PAGES, navSections } = await load('lib/routes.ts')
  const shots = require('./fixtures/console-pages.json')
  for (const [user, admin] of [['bob', false], ['alice', true]]) {
    const routes = PAGES.filter(page => page.admin === admin).map(page => page.path)
    assert.deepEqual([...shots[user]].sort(), routes.sort(), user + ' screenshot routes')
    for (const section of navSections(admin)) {
      for (const page of section.pages) assert.ok(shots[page.admin ? 'alice' : 'bob'].includes(page.path), page.path)
    }
  }
})

test('the changes of state come in short pages, without a box that scrolls by itself', async t => {
  const settle = mockReadDelays(t, clock)
  const change = answers['/admin/api/stats/health-history'].events[0]
  let length = 12
  const { page } = await open(t, '/status', { prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers,
    '/admin/api/stats/health-history': () => ({ as_of: at, truncated: false, events: Array.from({ length }, (_, i) => ({ ...change, id: i + 1, model: 'm' + (i + 1) })) }) } })
  await settle()
  const section = page.by('data-testid', 'health-history'), rows = () => section.tags('li').length
  assert.equal(rows(), 10)
  assert.match(section.textContent, /1–10 of 12/)
  assert.doesNotMatch(section.tags('ol')[0].getAttribute('class'), /overflow|max-h/)
  await page.by('data-testid', 'next-health-history').click()
  assert.equal(rows(), 2)
  assert.match(section.textContent, /11–12 of 12.*m11.*m12/)
  length = 3
  await button(page, 'aria-label', 'Refresh').click()
  await settle()
  assert.equal(rows(), 3)
})

test('System health puts the alert first, titles a session by its person, and one refresh reads all of it', async t => {
  const settle = mockReadDelays(t)
  let named = false
  const events = { ...answers['/admin/api/stats/events'], alerts: [{ connection: 'a', name: 'Lab', model: 'm', state: 'disabled', remaining_seconds: 0, direct_fails: false, fixed_names: [], backups: [{ connection: 'b', name: 'Peer' }], members_affected: false }] }
  const buckets = Array.from({ length: 60 }, () => ({ requests: 1, errors: 0, failovers: 0 }))
  const live = { from: '2026-12-23T01:21:00Z', to: '2026-12-23T02:21:00Z', bucket_seconds: 60, overall: buckets, requests: buckets, upstreams: [] }
  const { page } = await open(t, '/status', { prefs: new Map([['tollarch-lang', 'en']]), answers: { ...answers, '/admin/api/stats/events': events,
    '/admin/api/stats/upstreams': live, '/admin/api/directory/names': () => named ? { people: [{ user: 'sam', name: 'Sam Lee' }] } : failure(503, 'req-names'),
    '/admin/api/sessions/live': { sessions: [{ ...session, user: 'sam', client: 'claude-code', state: 'passive_observed', in_flight: 0, cost_pending: false, pause: { revision: 1 } }], total: 1 } } })
  await settle()
  const text = page.by('id', 'main').textContent
  assert.match(text, /Lab.*Disabled.*Member requests for m can go to Peer\. Service accounts need approval to use subscriptions\..*Last 60 minutes/)
  assert.equal(page.by('data-testid', 'status-health-overview'), undefined)
  const row = () => page.by('data-testid', 'live-sessions').tags('li')[0]
  const pause = row().by('data-pause-id', session.id)
  assert.equal(pause.textContent, 'Pause 15 min')
  assert.equal(pause.getAttribute('title'), 'Pause new requests for 15 minutes')
  assert.equal(row().by('data-row-title', '').textContent, 'sam · Claude Code')
  named = true
  const reads = part => globalThis.fetch.mock.calls.filter(call => String(call.arguments[0]).includes(part)).length
  const parts = ['stats/events', 'window=1h', 'sessions/live', 'directory/names', 'connections', 'health-history'], before = parts.map(reads)
  await page.all(n => n.getAttribute('data-refresh') !== null)[0].click()
  await settle()
  assert.deepEqual(parts.map(reads), before.map(n => n + 1))
  assert.equal(row().by('data-row-title', '').textContent, 'Sam Lee · Claude Code')
  assert.equal(row().by('data-pause-id', session.id).getAttribute('aria-label'), 'Pause new requests for 15 minutes · Sam Lee · Claude Code · #task-1')
})

test('plugins page and report connection name each package and report load failure cause (#48)', async t => {
  const later = mockReadDelays(t)
  let held = {
    revision: 0, unavailable: true, installed: {}, bindings: {}, managed: [],
    catalog: { configured: true, load_error: 'invalid_public_key', unreadable: 0, bad_signature: 0, rejected: 0, offers: [] },
  }
  const { page } = await open(t, '/plugins', {
    prefs: new Map([['tollarch-lang', 'en']]),
    answers: { ...answers, '/admin/api/extensions': () => held },
  })
  await later()
  assert.match(page.by('data-testid', 'plugins-page').textContent, /TOLLARCH_EXTENSION_PUBLIC_KEY/)

  held = { ...held, catalog: { ...held.catalog, load_error: 'directory_unreadable' } }
  await button(page, 'data-refresh').click()
  await later()
  assert.match(page.by('data-testid', 'plugins-page').textContent, /TOLLARCH_EXTENSION_DIR/)

  held = { ...held, unavailable: false, catalog: { configured: true, unreadable: 0, bad_signature: 0, rejected: 0, offers: [] } }
  await button(page, 'data-refresh').click()
  await later()
  assert.match(page.by('data-testid', 'plugins-page').textContent, /No signed packages were found/)

  held = { ...held, catalog: { configured: true, unreadable: 2, bad_signature: 3, rejected: 1, offers: [] } }
  await button(page, 'data-refresh').click()
  await later()
  const mixedText = page.by('data-testid', 'plugins-page').textContent
  assert.match(mixedText, /Packages that could not be read · 2/)
  assert.match(mixedText, /signature did not match · 3/)
  assert.match(mixedText, /package manifest is invalid · 1/)
})
