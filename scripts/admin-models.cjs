const { test } = require('node:test')
const assert = require('node:assert/strict')
const { h, load, mount, network, markup, failure, settle, panelHistory, act, plainPages } = require('./portal-react.cjs')
plainPages.popover = new RegExp(plainPages.popover.source + '|components/filters\\.tsx$')

const owner = { id: 'team<1>', name: 'R&D <Lab>' }
const price = { currency: 'USD', input: 1.25, output: 10, cache_read: .125, cache_write: 0, source: 'rate_card' }
const routes = [3, 2, 1].map(i => ({
  id: 'r' + i, priority: 10, revision: i, name: 'Route ' + i, public_model: 'alias', upstream_model: 'lab/model-' + i,
  enabled: true, protocol: 'anthropic', base_url: 'https://models.invalid', weight: 5,
}))
const model = { key: 'alias', routes, s: {
  public_model: 'alias', status: 'ready', providers: ['lab', 'custom'], member_groups: ['design', 'ops'], mixed_upstreams: true,
  speed_samples: 5, ttft_p50_ms: 420, output_tps_p50: 187.8,
  tool_call: true, reasoning: false, modalities: { input: ['text', 'image'] }, price, requests_30d: 60, context: 400000,
} }
const d = {
  channels: routes, model_summaries: { alias: model.s },
  protocols: [{ id: 'anthropic', name: 'Messages' }], groups: ['design', 'ops', 'admin'].map(name => ({ name, admin: name === 'admin' })),
  channel_status: Object.fromEntries(routes.map(r => [r.id, { state: 'ready', connection_id: owner.id }])),
  route_stats: Object.fromEntries(routes.map(r => [r.id, { requests: 90, price }])),
  model_clients: { alias: { model: 'alias', protocols: ['anthropic'], claude_code: true } },
  stats_30d: { available: false, requests: 0, cost: { USD: 0 } },
}
const props = { d, model, accounts: [owner], initial: true }

async function workspace(t, name, component, handle, extra) {
  const { useChanges } = await load('pages/models/changes.tsx')
  const View = (await load('pages/models/' + name + '.tsx'))[component]
  const requests = network(t, handle)
  let refreshed = 0
  function Workspace() {
    const changes = useChanges(() => { refreshed++ })
    return h('section', null, changes.feedback, h(View, { ...props, ...extra, changes }))
  }
  const page = await mount(t, Workspace)
  window.location.pathname = '/models'
  window.history = { replaceState: (_, __, url) => { window.location.href = new URL(url, window.location) } }
  globalThis.PopStateEvent = Event
  t.after(() => { delete globalThis.PopStateEvent })
  return { page, requests, refreshed: () => refreshed }
}
const save = ({ body }) => ({ ...body, revision: body.revision + 1 })

test('model and provider bookmarks stay in the authorized view', async () => {
  const { hashToLocation, navSections } = await load('lib/routes.ts')
  for (const [hash, page] of [
    ['#channels', 'vendors'], ['#channels?proxies', 'settings'], ['#channels?model=alias', 'models'],
    ['#vendors?model=alias', 'models'], ['#channels?connection=team', 'vendors'],
  ]) assert.equal(hashToLocation(hash).page, page)
  for (const id of ['vendors', 'models']) {
    assert.ok(navSections(true).some(section => section.pages.some(p => p.id === id && p.nav && p.admin)))
    assert.ok(!navSections(false).some(section => section.pages.some(p => p.id === id)))
  }
})

test('System health links to escaped providers, also to one that is off', async () => {
  const { ProviderHealth } = await load('pages/status/upstreams.tsx')
  const provider = { connection: owner.id, name: owner.name, state: 'cooldown', models: 1, failing: 0, requests: 0, failures: 0, failure_rate: 0, p50_latency_ms: null, p95_latency_ms: null }
  const verdict = (state) => ({ state: 'unreachable', from: '2026-12-24T10:00:00Z', to: '2026-12-25T10:00:00Z', provider_requests: 0, provider_failures: 0, failure_rate: 0, providers: [{ ...provider, state }] })
  assert.match(markup(ProviderHealth, { verdict: verdict('disabled') }), /href="\/vendors\/team%3C1%3E".*Disabled/)
  const html = markup(ProviderHealth, { verdict: verdict('cooldown') })
  assert.match(html, /R&amp;D &lt;Lab&gt;/)
  assert.match(html, /href="\/vendors\/team%3C1%3E"/)
  assert.doesNotMatch(html, /R&amp;amp;D/)
})

test('capabilities distinguish no, yes and unknown, with safe local artwork and explicit zero prices', async () => {
  const { Features, Mark, Rates } = await load('pages/models/facts.tsx')
  const html = markup(Features, { s: model.s })
  assert.match(html, /aria-label="Tool use"/)
  assert.match(html, /aria-label="Image input"/)
  assert.match(html, /aria-label="Structured output · Unknown"/)
  assert.doesNotMatch(html, /aria-label="Reasoning|Audio input|Document input/)
  assert.match(markup(Features, { s: {} }), /Unknown/)
  assert.match(markup(Mark, { s: { public_model: 'internal', canonical_model_id: 'anthropic/claude-sonnet-5-5' } }), /model-icons\/claude\.svg/)
  assert.doesNotMatch(markup(Mark, { s: { public_model: '../unknown' } }), /<img/)
  assert.equal(markup(Rates, { price: null }), 'Unpriced')
  assert.equal(markup(Rates, { price: { ...price, output: null } }), 'Unpriced')
  assert.equal(markup(Rates, { price: { ...price, input: 0 } }), '$0.00 / $10.00')
})

test('model detail honors provider visibility, mixed-model warning, measured prices and reported protocols', async t => {
  const facts = await load('pages/models/facts.tsx')
  const activity = { ...model.s, requests: 60, successful: 60, failed: 0, cost: {}, from: '2026-01-01T00:00:00Z', to: '2026-01-08T00:00:00Z' }
  const selection = { model: model.key, account: '' }
  const Facts = ({ model, d }) => h('div', null, h(facts.Facts, { activity, selection, mixed: model.s.mixed_upstreams }), h(facts.FactsAdvanced, { model, d }))
  const input = { model, d }
  const before = markup(Facts, input)
  assert.doesNotMatch(before, /lab\/alias|custom\/alias/)
  const requests = network(t, () => ({ show_providers: true, revision: 5 }))
  const page = await mount(t, Facts, input)
  assert.equal(requests[0].path, '/admin/api/settings/member-visibility')
  const text = page.textContent
  for (const label of ['lab/alias', 'custom/alias', 'limit failover', 'Providers use different models', 'Messages', 'Claude Code',
    '$0.125', '$0.00', '60', '5 of 20 samples']) assert.ok(text.includes(label), label)
  assert.doesNotMatch(text, /OpenAI|lab\/model-1/)
  const copied = []
  Object.defineProperty(navigator, 'clipboard', { value: { writeText: value => copied.push(value) }, configurable: true })
  t.after(() => { delete navigator.clipboard })
  await page.by('data-copy-name', 'lab/alias').click()
  await page.by('data-copy-name', 'custom/alias').click()
  assert.deepEqual(copied, ['lab/alias', 'custom/alias'])
  assert.doesNotMatch(page.by('data-cache-prices', '').textContent, /custom/)
  const changed = { ...d, route_stats: { ...d.route_stats, r2: { price: { ...price, cache_read: 1.50 } } },
    channel_status: { ...d.channel_status, r2: { ...d.channel_status.r2, supplier_name: 'custom' } } }
  await page.render(Facts, { ...input, d: changed })
  assert.match(page.by('data-cache-prices', '').textContent, /custom.*\$1\.50/)
})

test('API formats are grouped by the gateway verdict, separately from Claude Code', async () => {
  const { FactsAdvanced } = await load('pages/models/facts.tsx')
  const protocols = [{ id: 'anthropic', name: 'Anthropic Messages' }, { id: 'openai-chat', name: 'Chat Completions' },
    { id: 'openai-responses', name: 'Responses' }, { id: 'gemini', name: 'Google Gemini' }]
  const render = (native, converted) => {
    const alias = { model: 'alias', protocols: [...native, ...converted], claude_code: native.includes('anthropic'),
      native_protocols: native, converted_protocols: converted }
    const html = markup(FactsAdvanced, { model, d: { ...d, protocols, model_clients: { alias } } })
    const formats = html.match(/<dl[^>]*>(.*?)<\/dl>/)?.[1]
    assert.ok(formats, html)
    assert.doesNotMatch(formats, /Claude Code/)
    return { formats: formats.replace(/<[^>]+>/g, ' '), html }
  }
  const native = render(['anthropic'], [])
  assert.match(native.formats, /Native.*Anthropic Messages/)
  assert.doesNotMatch(native.formats, /Converted/)
  assert.match(native.html, /Claude Code.*native/)
  const converted = render([], ['anthropic'])
  assert.match(converted.formats, /Converted by the gateway.*Anthropic Messages/)
  assert.doesNotMatch(converted.formats, /Native/)
  assert.match(converted.html, /Claude Code.*beta/)
  const mixed = render(['openai-chat', 'anthropic'], ['openai-responses', 'gemini'])
  assert.match(mixed.formats, /Native.*Chat Completions.*Anthropic Messages.*Converted by the gateway.*Responses.*Google Gemini/)
})

test('unavailable accounts and 30-day totals cannot imply no activity or free calls', async t => {
  const { default: Models } = await load('pages/models.tsx')
  network(t, ({ path }) => path.endsWith('channels') ? d : failure(503, 'account-read'))
  const page = await mount(t, Models, { hash: '#models' })
  assert.match(page.textContent, /account-read/)
  assert.match(page.textContent, /USD per million tokens/)
  assert.doesNotMatch(page.by('data-model-row', model.key).textContent, /team<1>/)
  assert.doesNotMatch(page.textContent, /private detail|\$0\.00|0 \/ 0/)
  assert.deepEqual(page.tags('dl')[0].tags('dd').map(n => n.textContent), ['0 / 1', '—', '—', '—'])
  const row = page.by('data-model-row', model.key)
  // No verdict from the gateway reads as unknown, never as working.
  assert.match(row.textContent, /Unknown/)
  assert.doesNotMatch(row.textContent, /Working|Available/)
})

// One account supplies the model in two API formats; another account is the first choice.
const twoFormats = [
  { ...routes[0], id: 'a-chat', protocol: 'anthropic', upstream_model: 'lab/model', priority: 5 },
  { ...routes[1], id: 'a-resp', protocol: 'openai-responses', upstream_model: 'lab/model', priority: 5 },
  { ...routes[2], id: 'b-chat', protocol: 'anthropic', upstream_model: 'other/model', priority: 9, name: '<img src=x onerror=1>' },
]
const other = { id: 'peer', name: '<b>Peer</b>' }
const refused = { route_id: 'a-resp', protocol: 'openai-responses', ok: false, test: true, at: '2026-12-22T08:00:00Z', elapsed_ms: 412,
  request_id: 'req<1>', http_status: 403, reason: 'http_error', message: 'Your plan does not include <b>this model</b>.' }
const status = (model, connection_id, upstream_model, state, formats) =>
  ({ model, connection_id, upstream_model, status: state, test_requests: formats.length, formats })
const format = (route_id, protocol, state, failure) => ({ route_id, protocol, enabled: state !== 'disabled', status: state, failure })
const suppliers = [
  status('alias', other.id, 'other/model', 'working', [format('b-chat', 'anthropic', 'working')]),
  status('alias', owner.id, 'lab/model', 'working', [format('a-chat', 'anthropic', 'working'), format('a-resp', 'openai-responses', 'failing', refused)]),
]
const first_supplier = { connection_id: other.id, upstream_model: 'other/model' }
const rowDirectory = {
  ...d, channels: twoFormats, suppliers, model_summaries: { alias: { ...model.s, first_supplier } },
  protocols: [{ id: 'anthropic', name: 'Messages' }, { id: 'openai-responses', name: 'Responses' }],
  channel_status: { 'a-chat': { state: 'ready', connection_id: owner.id }, 'a-resp': { state: 'ready', connection_id: owner.id },
    'b-chat': { state: 'ready', connection_id: other.id } },
  route_stats: Object.fromEntries(twoFormats.map(r => [r.id, { requests: 9, price }])),
}
const fullAccount = (a, deployments) => ({ ...a, base_url: 'https://models.invalid', revision: 7, default_groups: [], auto_sync: false,
  weight: 1, has_secret: true, provider: 'lab', deployments })
const accounts = [fullAccount(owner, twoFormats.slice(0, 2)), fullAccount(other, twoFormats.slice(2))]
const rowModel = { ...model, routes: twoFormats, s: { ...model.s, supplier_status: 'working', supplier_note: 'backup_failing', first_supplier } }
const refs = [{ id: 'a-chat', revision: 3 }, { id: 'a-resp', revision: 2 }]

// The provider list of one model, as the page builds it.
async function supplierList(t, handle, { d = rowDirectory, model = rowModel, slots, focused } = {}) {
  const { rowEditorKey, useBindingEditor } = await load('pages/models/binding-editor.ts')
  const { useChanges } = await load('pages/models/changes.tsx')
  const { SupplierRow } = await load('pages/models/supplier-row.tsx')
  const { rowName, suppliersOf } = await load('pages/models/suppliers.ts')
  const { TooltipProvider } = await load('components/ui/tooltip.tsx')
  // The question before a removal reads the fixed names itself. They are kept apart from the other requests.
  const requests = [], slotReads = []
  network(t, request => {
    const names = request.path === '/admin/api/slots'
    ;(names ? slotReads : requests).push(request)
    return names ? slots?.(slotReads.length) ?? { slots: [] } : handle(request)
  })
  let refreshed = 0
  const refresh = () => { refreshed++ }
  function List({ d, model }) {
    const changes = useChanges(refresh)
    const editor = useBindingEditor()
    const list = suppliersOf(model, d, accounts)
    const activeSupplier = editor.active ? list.find(s => rowEditorKey(s.row) === editor.active.key) : undefined
    return h(TooltipProvider, null, changes.feedback, h('ol', null, list.map((s, index) => {
      const rowKey = rowEditorKey(s.row)
      const isActive = editor.active?.key === rowKey
      const isPending = editor.pendingSwitch?.key === rowKey
      return h(SupplierRow, {
        key: rowKey, d, model, suppliers: list, index, changes, refresh, focused: focused === s.row.connection,
        editorPanel: isActive ? editor.active.mode : undefined,
        focusEditorOnMount: isActive ? editor.active.focusOnMount : undefined,
        onRequestEdit: mode => editor.requestOpen(rowKey, mode, { busy: changes.busy }),
        onCloseEdit: editor.close,
        onDirtyChange: isActive ? editor.setDirty : undefined,
        pendingSwitchFrom: isPending && activeSupplier ? rowName(activeSupplier) : undefined,
        pendingAction: isPending ? editor.pendingSwitch.mode : undefined,
        hasPendingSwitch: !!editor.pendingSwitch,
        onConfirmSwitch: editor.confirmSwitch,
        onCancelSwitch: editor.cancelSwitch,
      })
    })))
  }
  const page = await mount(t, List, { d, model })
  window.location.pathname = '/models/alias'
  window.history = { replaceState: (_, __, url) => { window.location.href = new URL(url, window.location) } }
  globalThis.PopStateEvent = Event
  t.after(() => { delete globalThis.PopStateEvent })
  const row = connection => page.all(n => n.getAttribute('data-supplier')?.startsWith(connection + '\u0000'))[0]
  return { page, requests, slotReads, row, show: next => page.render(List, { d, model, ...next }), refreshed: () => refreshed }
}
const outcome = (...results) => ({ passed: results.every(r => r.ok), works: results.some(r => r.ok), results })
const passed = { route_id: 'a-chat', protocol: 'anthropic', ok: true, test: true, at: '2026-12-22T08:00:00Z', elapsed_ms: 1840, request_id: 'req-ok' }

test('one account with two API formats is one provider with one set of actions', async t => {
  const { page, row } = await supplierList(t, () => ({}))
  assert.equal(page.all(n => n.attrs.has('data-supplier')).length, 2)
  for (const action of ['data-test-supplier', 'data-edit-supplier', 'data-switch', 'data-remove'])
    assert.equal(row(owner.id).all(n => n.attrs.has(action)).length, 1, action)
  // The higher priority comes first and is the first choice.
  assert.deepEqual(page.all(n => n.attrs.has('data-place')).map(n => n.textContent), ['First choice', 'Backup'])
  assert.match(row(other.id).textContent, /<b>Peer<\/b>/)
  assert.equal(page.tags('b').length + page.tags('img').length, 0)
  // A provider that works in every format never names one.
  assert.doesNotMatch(row(other.id).textContent, /Messages|Responses|route|Priority|Weight/i)
})

test('a format that fails is named with the status, the exact message and what still works', async t => {
  const { row, show } = await supplierList(t, () => ({}))
  const text = row(owner.id).textContent
  for (const part of ['Working', 'Responses · HTTP 403', refused.message, '412 ms', 'Still working through Messages']) assert.ok(text.includes(part), part)
  assert.ok(row(owner.id).by('href', '/traces?id=req%3C1%3E'))

  // The same refusal in both formats is one failure, without a format name.
  const both = [format('a-chat', 'anthropic', 'failing', { ...refused, route_id: 'a-chat' }), format('a-resp', 'openai-responses', 'failing', refused)]
  await show({ d: { ...rowDirectory, suppliers: [suppliers[0], status('alias', owner.id, 'lab/model', 'failing', both)] } })
  assert.equal(row(owner.id).getAttribute('data-status'), 'failing')
  assert.equal(row(owner.id).all(n => n.attrs.has('data-failure')).length, 1)
  assert.doesNotMatch(row(owner.id).textContent, /Messages|Responses|Still working/)
})

test('each kind of failure shows its own cause and no guess', async t => {
  const { row, show } = await supplierList(t, () => ({}))
  for (const [failure, expected] of [
    [{ http_status: undefined, reason: 'timeout', message: '' }, 'No complete reply in time'],
    [{ http_status: undefined, reason: 'connect', message: '' }, "Could not connect to the provider's address"],
    [{ http_status: 401, reason: 'key_invalid', message: 'Incorrect API key provided.' }, 'HTTP 401 · Invalid key'],
    [{ http_status: undefined, reason: 'limit', message: '', request_id: '' }, 'A spending limit is reached; nothing was sent'],
    [{ http_status: 200, reason: 'unusable_reply', message: '' }, 'HTTP 200 · No usable answer in the reply'],
    [{ http_status: 502, reason: 'http_error', message: '', reply_format: 'html' }, "The provider's reply was not JSON."],
    [{ http_status: undefined, reason: 'never_seen_before', message: '' }, 'The gateway recorded no cause'],
  ]) {
    const only = [format('a-chat', 'anthropic', 'failing', { ...refused, route_id: 'a-chat', ...failure })]
    await show({ d: { ...rowDirectory, suppliers: [suppliers[0], status('alias', owner.id, 'lab/model', 'failing', only)] } })
    const text = row(owner.id).by('data-failure', 'a-chat').textContent
    assert.ok(text.includes(expected), expected + ' in ' + text)
    assert.doesNotMatch(text, /check|contact|top up|never_seen_before/i)
  }
})

test('a provider without a verdict is unknown, and one skipped for now says until when', async t => {
  const until = '2026-12-22T12:00:30Z'
  const { row, show } = await supplierList(t, () => ({}), { d: { ...rowDirectory, suppliers: undefined } })
  assert.match(row(owner.id).textContent, /Unknown/)
  assert.doesNotMatch(row(owner.id).textContent, /Working/)
  await show({ d: { ...rowDirectory, suppliers: [suppliers[0], { ...suppliers[1], skipped: true, skipped_until: until }] } })
  const local = new Intl.DateTimeFormat('en', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).format(new Date(until))
  assert.ok(row(owner.id).by('data-skipped', '').textContent.includes(local))
  assert.match(row(owner.id).textContent, /Working/)
})

test('testing sends the whole provider once and shows a result only for this provider', async t => {
  let reply
  const { page, requests, row, refreshed } = await supplierList(t, () => new Promise(resolve => { reply = resolve }))
  const button = row(owner.id).by('data-test-supplier', '')
  assert.match(button.getAttribute('aria-description'), /one request in each of 2 API formats; a small charge may apply/)
  await button.click()
  assert.match(row(owner.id).textContent, /Testing/)
  assert.equal(button.disabled, true)
  assert.equal(row(other.id).by('data-test-supplier', '').disabled, false)
  await act(async () => reply(outcome(passed, { ...passed, route_id: 'a-resp', protocol: 'openai-responses', elapsed_ms: 2100 })))
  assert.deepEqual(requests.map(r => [r.method, r.path, r.body]), [['POST', '/admin/api/suppliers/test', { routes: refs }]])
  assert.match(row(owner.id).textContent, /Test passed · 2,100 ms/)
  // Each API format has a record of its own.
  const records = row(owner.id).all(n => n.attrs.has('data-test-record'))
  assert.equal(records.length, 2)
  assert.deepEqual([...new Set(records.map(n => n.getAttribute('href')))], ['/traces?id=req-ok'])
  assert.match(records[0].textContent, /^View request record \(.+\)$/)
  assert.equal(row(other.id).all(n => n.tagName === 'P' && !n.textContent && n.getAttribute('role') !== 'status').length, 0)
  assert.doesNotMatch(row(other.id).textContent, /Test passed/)
  assert.equal(refreshed(), 1)
  assert.doesNotMatch(page.textContent, /Saved/)
})

test('a test that passed in one API format links that record beside the failure', async t => {
  const { row } = await supplierList(t, () => outcome(passed, { ...refused, request_id: 'req-bad' }))
  await row(owner.id).by('data-test-supplier', '').click()
  assert.deepEqual(row(owner.id).all(n => n.attrs.has('data-test-record')).map(n => n.getAttribute('href')), ['/traces?id=req-ok'])
  assert.equal(row(owner.id).all(n => n.getAttribute?.('href') === '/traces?id=req-bad').length, 1)
})

test('a test the gateway refused shows the cause although no request record exists', async t => {
  const limit = { ...refused, request_id: '', http_status: undefined, message: '', reason: 'limit' }
  const { row } = await supplierList(t, () => outcome({ ...limit, route_id: 'a-chat' }, limit))
  await row(owner.id).by('data-test-supplier', '').click()
  assert.match(row(owner.id).textContent, /A spending limit is reached; nothing was sent/)
  assert.doesNotMatch(row(owner.id).textContent, /Test passed/)
})

test('moving a provider orders every API format of both rows in one write', async t => {
  const { page, requests, row, refreshed } = await supplierList(t, () => ({ ok: true }))
  assert.equal(row(other.id).by('data-move', 'first'), undefined)
  await row(owner.id).by('data-move', 'first').click()
  assert.deepEqual(requests.map(({ method, path }) => [method, path]), [['POST', '/admin/api/channels/order']])
  assert.deepEqual(requests[0].body.routes.map(r => [r.id, r.revision, r.priority]), [['a-chat', 3, 1], ['a-resp', 2, 1], ['b-chat', 1, 0]])
  assert.equal(refreshed(), 1)
  assert.match(page.textContent, /Saved/)
})

test('a refused order changes nothing and shows the request ID', async t => {
  const { page, row, refreshed } = await supplierList(t, () => failure(409, 'order-409'))
  await row(owner.id).by('data-move', 'first').click()
  assert.equal(refreshed(), 1)
  assert.match(page.textContent, /order-409/)
  assert.doesNotMatch(page.textContent, /private detail|Saved/)
})

test('disabling writes all API formats at once and asks first when nobody else works', async t => {
  const { requests, row, show } = await supplierList(t, () => ({ ok: true }))
  await row(owner.id).by('data-switch', 'off').click()
  assert.deepEqual(requests.map(r => [r.method, r.path, r.body]), [['PUT', '/admin/api/suppliers', { routes: refs, enabled: false }]])
  await show({ d: { ...rowDirectory, suppliers: [{ ...suppliers[0], status: 'disabled' }, suppliers[1]] } })
  await row(owner.id).by('data-switch', 'off').click()
  assert.equal(requests.length, 1)
  assert.match(row(owner.id).by('data-confirm', '').textContent, /No other provider is on\. Clients can no longer call alias/)
  await row(other.id).by('data-switch', 'on').click()
  assert.deepEqual(requests[1].body, { routes: [{ id: 'b-chat', revision: 1 }], enabled: true })
})

test('removing a provider says what happens and archives every API format of it', async t => {
  const { requests, slotReads, row } = await supplierList(t, () => ({ ok: true }))
  await row(owner.id).by('data-remove', '').click()
  await settle()
  assert.equal(slotReads.length, 0) // another provider remains
  const text = row(owner.id).by('data-confirm', '').textContent
  assert.match(text, /Clients can no longer call alias through R&D <Lab>\. Past usage stays/)
  assert.doesNotMatch(text, /tollarch\/fast/)
  assert.deepEqual(requests, [])
  await row(owner.id).button('Remove from this provider').click()
  assert.deepEqual(requests.map(({ method, path }) => [method, path]), [['POST', '/admin/api/channels/archive']])
  assert.deepEqual(requests[0].body.routes.map(r => [r.id, r.revision]), [['a-chat', 3], ['a-resp', 2]])
  assert.equal(window.location.pathname, '/models/alias')
})

test('removing the last provider names the fixed model names that stop working and returns to the list (#311)', async t => {
  const own = twoFormats.slice(0, 2)
  const { row } = await supplierList(t, () => ({ ok: true }), {
    d: { ...rowDirectory, channels: own, suppliers: suppliers.slice(1) }, model: { ...rowModel, routes: own },
    slots: () => ({ slots: [{ name: 'tollarch/fast', primary_model: 'alias', revision: 1 }, { name: 'tollarch/safe', primary_model: 'x', fallback_models: ['alias'], revision: 1 }] }),
  })
  assert.equal(row(owner.id).all(n => n.attrs.has('data-place') || n.attrs.has('data-move')).length, 0)
  await row(owner.id).by('data-remove', '').click()
  await settle()
  assert.match(row(owner.id).by('data-fixed-names', '').textContent, /tollarch\/fast and tollarch\/safe/)
  await row(owner.id).button('Remove from this provider').click()
  assert.equal(window.location.pathname, '/models')
})

test('removing the last provider confirms exactly the groups the gateway will revoke', async t => {
  const own = twoFormats.slice(0, 2)
  const groups = ['design', 'Lab <West>']
  const { row, requests } = await supplierList(t, () => ({ ok: true }), {
    d: { ...rowDirectory, channels: own, suppliers: suppliers.slice(1) },
    model: { ...rowModel, routes: own, s: { ...rowModel.s, removal_groups: groups } },
  })
  await row(owner.id).by('data-remove', '').click()
  await settle()
  const text = row(owner.id).by('data-confirm', '').textContent
  assert.match(text, /design.*Lab <West>/)
  assert.doesNotMatch(text, /ops/)
  await row(owner.id).button('Remove from this provider').click()
  assert.deepEqual(requests[0].body.removal_groups, groups)
})

test('settings show what differs, test without saving, and save every API format in one write', async t => {
  const stats = { ...rowDirectory.route_stats, 'a-resp': { requests: 1, price: { ...price, input: 3 } } }
  const { page, requests, row } = await supplierList(t, ({ path }) => path.endsWith('/test') ? outcome(passed) : { ok: true }, { d: { ...rowDirectory, route_stats: stats } })
  assert.match(row(owner.id).textContent, /Prices differ/)
  await row(owner.id).by('data-edit-supplier', '').click()
  const form = page.tags('form')[0]
  const field = name => form.all(n => n.name === name)[0]
  assert.match(form.by('data-difference', '').textContent, /Messages \$1\.25.*Responses \$3\.00/)
  assert.match(form.textContent, /Saving takes effect immediately/)
  await field('upstream_model').input('lab/next')
  assert.match(form.textContent, /Not tested yet/)
  await form.by('data-test-draft', '').click()
  assert.deepEqual([requests[0].path, requests[0].body], ['/admin/api/suppliers/test', { routes: refs, settings: { upstream_model: 'lab/next' } }])
  assert.match(form.textContent, /Test passed · 1,840 ms, not saved yet/)
  // A result belongs to the values that were tested.
  await field('input').input('2')
  assert.doesNotMatch(form.textContent, /Test passed/)
  await form.emit('submit')
  assert.equal(requests.length, 2)
  assert.deepEqual([requests[1].method, requests[1].path], ['PUT', '/admin/api/suppliers'])
  assert.deepEqual(requests[1].body.routes, refs)
  assert.equal(requests[1].body.settings.upstream_model, 'lab/next')
  assert.equal(requests[1].body.settings.rate_card.input_microdollars_per_1m, 2000000)
  assert.equal(requests[1].body.settings.rate_card.cache_read_microdollars_per_1m, 125000)
  assert.equal(page.tags('form').length, 0)
})

test('a failed draft test keeps the form and shows the cause; unchanged fields are never written', async t => {
  const { page, requests, row } = await supplierList(t, ({ path }) => path.endsWith('/test') ? outcome({ ...refused, route_id: 'a-chat' }, refused) : failure(409, 'save-409'))
  await row(owner.id).by('data-edit-supplier', '').click()
  const form = page.tags('form')[0]
  await form.all(n => n.name === 'image')[0].click()
  await form.by('data-test-draft', '').click()
  assert.ok(form.textContent.includes(refused.message))
  assert.match(form.textContent, /Test failed, not saved yet/)
  await form.emit('submit')
  assert.deepEqual(requests[1].body.settings, { inputs: { image: false } })
  assert.match(page.textContent, /save-409/)
  assert.equal(page.tags('form').length, 1)
})

test('video is turned on by itself and the note says what a spending limit does', async t => {
  const own = twoFormats.map(r => ({ ...r, input_modalities: r.id === 'a-chat' ? ['text', 'image'] : ['text'] }))
  const { page, requests, row } = await supplierList(t, () => ({ ok: true }), { d: { ...rowDirectory, channels: own }, model: { ...rowModel, routes: own } })
  await row(owner.id).by('data-edit-supplier', '').click()
  const form = page.tags('form')[0]
  const field = name => form.all(n => n.name === name)[0]
  assert.match(form.textContent, /Allowed inputs differ by API format: Messages Text and Images · Responses Text/)
  assert.deepEqual([field('image').checked, field('video').checked], [false, false])
  assert.doesNotMatch(form.textContent, /spending limit/)
  await field('video').click()
  assert.match(form.textContent, /For a member with a spending limit.*longest input of the model/)
  assert.doesNotMatch(form.textContent, /audio and files are refused/)
  await form.emit('submit')
  assert.deepEqual(requests[0].body.settings, { inputs: { video: true } })
})

test('turning a kind off where nothing was restricted says what else stops', async t => {
  const { page, row } = await supplierList(t, () => ({ ok: true }))
  await row(owner.id).by('data-edit-supplier', '').click()
  const form = page.tags('form')[0]
  const video = form.all(n => n.name === 'video')[0]
  assert.equal(video.checked, true)
  await video.click()
  assert.match(form.textContent, /audio and files are refused too/)
})

test('same-named accounts and two models of one account are told apart', async () => {
  const { suppliersOf } = await load('pages/models/suppliers.ts')
  const details = (routes, accounts) => suppliersOf({ key: 'alias', routes }, { ...rowDirectory, suppliers: undefined,
    channel_status: Object.fromEntries(routes.map(r => [r.id, { connection_id: r.account }])) }, accounts).map(s => s.detail)
  const route = (id, account, upstream_model) => ({ ...routes[0], id, account, upstream_model })
  assert.deepEqual(details([route('1', 'a', 'one'), route('2', 'b', 'two')], [{ id: 'a', name: 'A' }, { id: 'b', name: 'B' }]), [undefined, undefined])
  assert.deepEqual(details([route('1', 'a', 'one'), route('2', 'a', 'two')], [{ id: 'a', name: 'A' }]), ['one', 'two'])
  const twins = ['eu', 'us'].map(id => ({ id, name: 'Lab', base_url: `https://${id}.example.com/v1` }))
  assert.deepEqual(details([route('1', 'eu', 'one'), route('2', 'us', 'one')], twins), ['one · eu.example.com', 'one · us.example.com'])
})

async function modelRowWithTooltip() {
  const { ModelRow } = await load('pages/models/list.tsx')
  const { TooltipProvider } = await load('components/ui/tooltip.tsx')
  return props => h(TooltipProvider, null, h(ModelRow, props))
}

test('model rows name the first account, count other accounts once and keep unknown activity distinct', async () => {
  const ModelRow = await modelRowWithTooltip()
  const { catalog } = await load('pages/models/data.ts')
  const [item] = catalog(rowDirectory, accounts)
  const render = (summary, locale) => markup(ModelRow, { d: rowDirectory, accounts, model: { ...item, s: { ...item.s, ...summary } } }, locale)
  const shown = render({ requests_30d: 844, success_rate_30d: .7 })
  assert.match(shown, /&lt;b&gt;Peer&lt;\/b&gt; \+1/)
  // The name is a link to a page, so the browser can open it beside the list.
  const link = markup(ModelRow, { d: rowDirectory, accounts, model: { ...item, key: 'org/a b?x=1' } }).match(/<a [^>]*data-row-title[^>]*>/)[0]
  assert.match(link, /href="\/models\/org(%2F|\/)a%20b%3Fx%3D1"/)
  assert.doesNotMatch(link, /aria-haspopup/)
  assert.match(shown, /844 requests.*70% succeeded/)
  assert.match(render({ requests_30d: 1, success_rate_30d: 0 }), /1 request[^s].*0% succeeded/)
  assert.match(render({ requests_30d: 0, success_rate_30d: null }), /0 requests/)
  assert.doesNotMatch(render({ requests_30d: null, success_rate_30d: null }), /0 requests|% succeeded/)
  assert.match(render({ requests_30d: 2, success_rate_30d: .5 }, 'zh-CN'), /2 次请求.*成功率 50%/)
})

test('list prices keep conversions, unconverted currencies and genuine zero output distinct from input only', async t => {
  const ModelRow = await modelRowWithTooltip()
  const { setDisplayCurrency } = await load('lib/currency.ts')
  t.after(() => setDisplayCurrency(undefined))
  setDisplayCurrency({ display: 'CNY', rates: { CNY: .125 } })
  const render = (model_type, price) => markup(ModelRow, {
    d: rowDirectory, accounts, model: { ...rowModel, owners: 2, s: { ...rowModel.s, model_type, price } },
  })
  const rate = { currency: 'USD', input: .1175, output: 0 }
  assert.match(render('chat', rate), /0\.94 \/ 0\.00/)
  for (const output of [0, null]) {
    const embedding = render('embedding', { ...rate, output })
    assert.match(embedding, /0\.94.*input only/)
    assert.doesNotMatch(embedding, /0\.00/)
  }
  assert.match(render('chat', { ...rate, currency: 'EUR' }), /0\.118 \/ 0\.00 EUR/)
  assert.match(render('chat', { ...rate, output: null }), /Unpriced/)
  assert.match(render('embedding', { ...rate, input: null }), /Unpriced/)
})

test('a rerank model has no output price in the list unless its provider charges one', async () => {
  const ModelRow = await modelRowWithTooltip()
  const render = (model_type, output) => markup(ModelRow, {
    d: rowDirectory, accounts, model: { ...rowModel, owners: 2, s: { ...rowModel.s, model_type, price: { currency: 'USD', input: .12, output } } },
  })
  assert.match(render('rerank', 0), /0\.12.*input only/)
  assert.doesNotMatch(render('rerank', 0), /0\.00/)
  for (const type of ['rerank', 'embedding']) {
    assert.match(render(type, .13), /0\.12 \/ 0\.13/)
    assert.doesNotMatch(render(type, .13), /input only/)
  }
})

test('a test in the list runs at once and shows the first choice in place', async t => {
  const ModelRow = await modelRowWithTooltip()
  const replies = [outcome({ ...passed, route_id: 'b-chat' }), outcome({ ...refused, route_id: 'b-chat', protocol: 'anthropic' }), failure(503, 'x')]
  const requests = network(t, () => replies.shift())
  let opened = 0
  const timed = { ...rowModel, s: { ...rowModel.s, total_p50_ms: 720, non_stream_tps_p50: 138 } }
  const page = await mount(t, ModelRow, { d: rowDirectory, model: timed, accounts, refresh() {}, open() { opened++ } })
  assert.equal(page.by('data-total-time', '').textContent, 'Total time 720 ms')
  assert.doesNotMatch(page.textContent, /138 tokens|5 of 20 samples/)
  const result = () => page.by('data-row-result', '').textContent
  assert.match(result(), /First choice working, backup failing/)
  const button = page.by('data-quick-test', 'alias')
  await button.click()
  assert.deepEqual([requests[0].path, requests[0].body], ['/admin/api/suppliers/test', { routes: [{ id: 'b-chat', revision: 1 }] }])
  assert.match(result(), /Test passed · 1,840 ms.*View request record/)
  assert.ok(page.by('href', '/traces?id=req-ok'))
  await button.click()
  assert.match(result(), /First choice HTTP 403 · 412 ms/)
  assert.ok(page.by('href', '/traces?id=req%3C1%3E'))
  await button.click()
  assert.match(result(), /The test could not be started/)
  assert.equal(opened, 0)
})

test('the list names a provider that is off or in trouble beside one that works', async t => {
  const ModelRow = await modelRowWithTooltip()
  const row = (state, summary) => markup(ModelRow, { accounts, model: { ...rowModel, s: { ...rowModel.s, supplier_note: undefined, ...summary } },
    d: { ...rowDirectory, suppliers: [suppliers[0], { ...suppliers[1], status: state }] } })
  const named = html => [...html.matchAll(/data-other-state="(\w+)".*?<\/div>/g)].map(([part, state]) => state + ': ' + part.replace(/^[^>]*>|<[^>]+>/g, ''))
  assert.deepEqual(named(row('disabled')), ['disabled: Disabled · R&amp;D &lt;Lab&gt;'])
  assert.deepEqual(named(row('degraded')), ['degraded: Failing often · R&amp;D &lt;Lab&gt;'])
  for (const state of ['working', 'untested', 'unknown']) assert.deepEqual(named(row(state)), [], state)
  // Said once: by the note of the gateway, or by the state of the model.
  assert.deepEqual(named(row('failing', { supplier_note: 'backup_failing' })), [])
  assert.deepEqual(named(row('disabled', { supplier_status: 'disabled' })), [])
})

test('the list names each disabled provider beside either backup note, once per provider', async () => {
  const ModelRow = await modelRowWithTooltip()
  const { catalog, validDirectory } = await load('pages/models/data.ts')
  const backup = { ...twoFormats[2], id: 'backup', priority: 8 }
  const second = { ...twoFormats[0], id: 'second', enabled: false }
  const channels = [...twoFormats.map(r => r.id === 'b-chat' ? r : { ...r, enabled: false }), backup, second]
  const providers = [fullAccount(owner, channels.slice(0, 2)), accounts[1], fullAccount({ id: 'reserve', name: 'Reserve' }, [backup]),
    fullAccount({ id: 'twin', name: owner.name }, [second])]
  providers[0].base_url = 'https://login:private@models.invalid/hidden?token=secret'
  for (const [first, next, note, locale, expected, disabled] of [
    ['working', 'failing', 'backup_failing', 'en', 'First choice working, backup failing', 'Disabled'],
    ['failing', 'working', 'backup_working', 'zh-CN', '首选异常，备用正常', '已停用'],
  ]) {
    const directory = { ...rowDirectory, channels,
      model_summaries: { alias: { ...rowModel.s, supplier_status: first, supplier_note: note } },
      channel_status: Object.fromEntries(providers.flatMap(a => a.deployments.map(r =>
        [r.id, { state: r.enabled ? 'ready' : 'disabled', connection_id: a.id }]))),
      route_stats: Object.fromEntries(channels.map(r => [r.id, { requests: 0, price }])),
      suppliers: [
        status('alias', other.id, 'other/model', first, [format('b-chat', 'anthropic', first)]),
        status('alias', 'reserve', 'other/model', next, [format('backup', 'anthropic', next)]),
        status('alias', owner.id, 'lab/model', 'disabled', [format('a-chat', 'anthropic', 'disabled'), format('a-resp', 'openai-responses', 'disabled')]),
        status('alias', 'twin', 'lab/model', 'disabled', [format('second', 'anthropic', 'disabled')]),
      ] }
    assert.ok(validDirectory(directory))
    const [item] = catalog(directory, providers)
    const html = markup(ModelRow, { d: directory, model: item, accounts: providers }, locale)
    assert.ok(html.includes(expected))
    assert.equal(html.match(/data-other-state=/g)?.length, 2)
    assert.equal(html.split(disabled + ' · R&amp;D &lt;Lab&gt; (lab/model · models.invalid)').length - 1, 2)
    assert.doesNotMatch(html, /login|private|\/hidden|token=|secret|team&lt;1&gt;|twin/)
  }
})

test('the list tells the first choice and a namesake apart by model, then by host', async () => {
  const ModelRow = await modelRowWithTooltip()
  const providers = accounts.map((a, i) => ({ ...a, name: 'Lab', base_url: 'https://' + (i ? 'east' : 'west') + '.example.com/v1' }))
  const render = (upstream_model, accounts = providers) => {
    const routes = twoFormats.map(r => r.id === 'b-chat' ? r : { ...r, upstream_model, enabled: false })
    const off = status('alias', owner.id, upstream_model, 'disabled', routes.slice(0, 2).map(r => format(r.id, r.protocol, 'disabled')))
    return markup(ModelRow, { d: { ...rowDirectory, channels: routes, suppliers: [suppliers[0], off] }, accounts,
      model: { ...rowModel, owners: 2, routes, s: { ...rowModel.s, supplier_note: undefined } } })
  }
  const distinct = render('lab/model')
  assert.match(distinct, /Lab \(other\/model\) \+1/)
  assert.match(distinct, /Disabled · Lab \(lab\/model\)/)
  const same = render('other/model')
  assert.match(same, /Lab \(other\/model · east\.example\.com\) \+1/)
  assert.match(same, /Disabled · Lab \(other\/model · west\.example\.com\)/)
  // Older browsers have the URL constructor but no static URL.parse.
  const parse = Object.getOwnPropertyDescriptor(URL, 'parse')
  try {
    delete URL.parse
    const twins = providers.map((p, i) => i ? p : { ...p, name: 'L\u200bab' })
    const older = render('other/model', twins)
    assert.match(older, /Lab \(other\/model · east\.example\.com\) \+1/)
    assert.match(older, /Disabled · L\u200bab \(other\/model · west\.example\.com\)/)
    const invalid = render('other/model', [{ ...twins[0], base_url: 'invalid-supplier-address' }, twins[1]])
    assert.match(invalid, /Disabled · L\u200bab \(other\/model\)/)
    assert.doesNotMatch(invalid.replace(/<[^>]+>/g, ''), /invalid|\/v1/)
    assert.doesNotMatch(invalid, /invalid-supplier-address|\/v1/)
  } finally {
    if (parse) Object.defineProperty(URL, 'parse', parse)
  }
  const unnamed = render('lab/model', [])
  assert.match(unnamed, /Disabled/)
  assert.doesNotMatch(unnamed, /team&lt;1&gt;|peer/)
})

for (const { rows, note, locale, expectedNote, labels, scenario } of [
  {
    rows: [['Lab', 'live-v1', 'working'], ['Lab', 'standby-v2', 'disabled'], ['Lab (standby-v2)', 'standby-v3', 'disabled']],
    locale: 'en', expectedNote: '',
    labels: ['Lab +2 Model live-v1', 'Disabled · Lab Model standby-v2', 'Disabled · Lab (standby-v2) Model standby-v3'],
  },
  {
    rows: [['Primary', 'live-v1', 'working'], ['Reserve', 'fallback', 'failing'],
      ['Café', 'standby-v2', 'disabled'], ['Cafe\u0301', 'standby-v3', 'disabled']],
    note: 'backup_failing', locale: 'en', expectedNote: 'First choice working, backup failing',
    labels: ['Primary +3', 'Disabled · Café (standby-v2)', 'Disabled · Cafe\u0301 (standby-v3)'],
    scenario: 'visually identical disabled names',
  },
  {
    rows: [['Lab', 'sharéd', 'failing'], ['Reserve', 'fallback', 'working'], ['L\u200bab', 'share\u0301d', 'disabled']],
    note: 'backup_working', locale: 'en', expectedNote: 'First choice failing, backup working',
    labels: ['Lab (sharéd · east.test) +2', 'Disabled · L\u200bab (share\u0301d · west.test)'],
    scenario: 'visually identical names and upstreams',
  },
  {
    rows: [['Café', 'live-v1', 'working'], ['Café', 'standby-v2', 'disabled'], ['Cafe\u0301 (standby-v2)', 'standby-v3', 'disabled']],
    locale: 'en', expectedNote: '',
    labels: ['Café +2 Model live-v1', 'Disabled · Café Model standby-v2', 'Disabled · Cafe\u0301 (standby-v2) Model standby-v3'],
    scenario: 'equivalent Unicode spellings',
  },
  {
    rows: [['Lab', 'live-v1', 'working'], ['Lab', 'standby-v2', 'disabled'], ['Lab\u200b  (standby-v2)', 'standby-v3', 'disabled']],
    locale: 'en', expectedNote: '',
    labels: ['Lab +2 Model live-v1', 'Disabled · Lab Model standby-v2', 'Disabled · Lab\u200b  (standby-v2) Model standby-v3'],
    scenario: 'invisible and repeated spaces',
  },
  {
    rows: [['Lab (standby-v2)', 'live-v1', 'working'], ['Reserve', 'fallback', 'failing'],
      ['Lab', 'standby-v2', 'disabled'], ['Lab', 'standby-v3', 'disabled']],
    note: 'backup_failing', locale: 'zh-CN', expectedNote: '首选正常，备用异常',
    labels: ['Lab (standby-v2) +3 模型 live-v1', '已停用 · Lab 模型 standby-v2', '已停用 · Lab 模型 standby-v3'],
  },
  {
    rows: [['Lab', 'shared', 'failing'], ['Reserve', 'fallback', 'working'],
      ['Lab', 'shared', 'disabled'], ['Lab (shared · east.test)', 'standby-v3', 'disabled']],
    note: 'backup_working', locale: 'en', expectedNote: 'First choice failing, backup working',
    labels: ['Lab +3 Model shared · east.test', 'Disabled · Lab Model shared · west.test', 'Disabled · Lab (shared · east.test) Model standby-v3'],
  },
]) test('the list separates a literal name from another provider’s model details: ' + (scenario ?? note ?? 'no note'), async () => {
  const ModelRow = await modelRowWithTooltip()
  const { catalog, validAccounts, validDirectory } = await load('pages/models/data.ts')
  const channels = rows.map(([, upstream_model, state], i) => ({
    ...routes[0], id: 'route-' + i, priority: 10 - i, upstream_model, enabled: state !== 'disabled',
    base_url: 'https://' + (i ? 'west' : 'east') + '.test/private',
  }))
  const providers = rows.map(([name], i) => ({
    ...fullAccount({ id: 'account-' + i, name }, [channels[i]]), base_url: channels[i].base_url,
  }))
  const summary = { ...model.s, first_supplier: { connection_id: providers[0].id, upstream_model: rows[0][1] },
    supplier_status: rows[0][2], supplier_note: note }
  const directory = { ...d, channels, model_summaries: { alias: summary },
    channel_status: Object.fromEntries(channels.map((r, i) =>
      [r.id, { state: r.enabled ? 'ready' : 'disabled', connection_id: providers[i].id, supplier_name: providers[i].name }])),
    route_stats: Object.fromEntries(channels.map(r => [r.id, { requests: 0, price }])),
    suppliers: rows.map(([, upstream, state], i) => status('alias', providers[i].id, upstream, state,
      [format(channels[i].id, channels[i].protocol, state)])) }
  assert.ok(validDirectory(directory))
  assert.ok(validAccounts({ connections: providers }))
  const [item] = catalog(directory, providers)
  const html = markup(ModelRow, { d: directory, accounts: providers, model: item }, locale)
  const first = html.match(/data-row-main=.*?<p\b[^>]*>(.*?)<\/p>/)[1]
  const disabled = [...html.matchAll(/data-other-state="disabled"[^>]*>(.*?)<\/div>/g)].map(m => m[1])
  assert.deepEqual([first, ...disabled].map(value => value.replace(/<[^>]+>/g, '')), labels)
  assert.equal(html.match(/data-row-result=""[^>]*>(.*?)<\/p>/)[1], expectedNote)
  assert.doesNotMatch(html, /private|account-\d|route-\d/)
})

test('an old address opens the model at the provider that holds the route', async t => {
  const { default: Models } = await load('pages/models.tsx')
  network(t, ({ path }) => path.endsWith('/channels') ? { ...rowDirectory, model_summaries: { alias: rowModel.s } }
    : path.endsWith('/connections') ? { connections: accounts } : failure(503, 'other'))
  // The address still carries the name the model had before.
  const page = await mount(t, Models, { hash: '#models?model=old-name&channel=a-resp' })
  const row = page.all(n => n.getAttribute('data-supplier')?.startsWith(owner.id))[0]
  assert.ok(row, 'provider row')
  assert.equal(document.activeElement, row)
  assert.equal(row.getAttribute('href'), '/models/alias?channel=a-resp')
  assert.equal(page.by('data-edit-supplier', ''), undefined)
})

// One period of the model page, as the gateway sends it.
const activity = {
  from: '2026-12-18T00:00:00Z', to: '2026-12-25T10:00:00Z', requests: 60, successful: 58, failed: 2, canceled: 0, rejected: 0, unsent: 0, running: 0, failovers: 0, cache_input_reports: 0, cost: { USD: 1.5 }, pending_cost_rows: 0,
  total_p50_ms: 2100, total_p95_ms: 75000, cached_input_share: null, median_cost_microdollars: null, members: [], causes: [], accounts: [], rows: [], failed_rows: [],
  buckets: [{ time: '2026-12-18T00:00:00Z', end: '2026-12-25T10:00:00Z', calls: 60, failed: 2, cost: { USD: 1.5 }, pending_cost_rows: 0 }],
}
async function modelPage(t, { report, summary, states = {}, unread, address = '#models?model=alias' } = {}) {
  const { default: Models } = await load('pages/models.tsx')
  const directory = { ...rowDirectory, model_summaries: { alias: { ...rowModel.s, ...summary } },
    suppliers: suppliers.map(s => ({ ...s, status: states[s.connection_id] ?? s.status })) }
  const requests = network(t, ({ path }) => path.endsWith('/channels') ? unread ?? directory
    : path.endsWith('/connections') ? { connections: accounts }
    : path.endsWith('/stats/model') ? { ...activity, ...report } : failure(503, 'other'))
  return { page: await mount(t, Models, { hash: address }), requests }
}

test('the page of an embedding model names no output price', async t => {
  const embedding = { ...price, input: .02, output: 0 }
  const { page } = await modelPage(t, { summary: { model_type: 'embedding', price: embedding } })
  const text = page.by('data-model-price', '').textContent
  assert.match(text, /\$0\.02 · input only per million tokens/)
  assert.doesNotMatch(text, /0\.00|input \/ output/)
})

test('the page of a chat model says which price is which', async t => {
  const { page } = await modelPage(t)
  assert.match(page.by('data-model-price', '').textContent, /\$1\.25 \/ \$10\.00 input \/ output per million tokens/)
})

test('the bars are days of the reader and the answer keeps its own period', async t => {
  const { requests } = await modelPage(t)
  const asked = new URLSearchParams(requests.find(r => r.path.endsWith('/stats/model')).search)
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
  assert.equal(asked.get('from'), null)
  assert.equal(asked.getAll('day_start').length, zone === 'UTC' ? 0 : 10)
  for (const at of asked.getAll('day_start')) assert.match(at, /T00:00:00\.000[+-]/)
})

test('a former name says that requests are recorded under it', async t => {
  const { page } = await modelPage(t, { address: '#models?model=before' })
  assert.match(page.textContent, /no longer listed\. Showing requests recorded under it/)
})

test('a name without requests does not claim any', async t => {
  const { page } = await modelPage(t, { address: '#models?model=never-there', report: { requests: 0, successful: 0, failed: 0 } })
  assert.doesNotMatch(page.textContent, /no longer listed|recorded under it/)
  assert.match(page.textContent, /This model no longer exists/)
  assert.match(page.textContent, /No requests in this period/)
})

test('recent requests name their members without the directory of all members', async t => {
  const record = (request_id, user, name) => ({ request_id, user, name, time: '2026-12-25T09:00:00Z', capability: 'model:managed/alias', requested_model: 'alias', status: 'ok' })
  const report = { rows: [record('req-1', 'u-13', 'Noa Lind'), record('req-2', 'gone')],
    members: [{ user: 'u-1', name: 'Ada Park', requests: 58, cost: {}, pending_cost_rows: 0 }] }
  const { page, requests } = await modelPage(t, { report })
  const recent = page.by('data-model-recent', '').textContent
  assert.match(recent, /Noa Lind/)
  assert.match(recent, /gone/) // a former member has no name
  assert.match(page.textContent, /Ada Park/)
  assert.doesNotMatch(page.textContent, /u-1/)
  assert.equal(requests.some(r => r.path.endsWith('/people')), false)
})

test('the chart has its dates where its bars are, and no count of failures without one', async t => {
  const { page } = await modelPage(t, { report: { successful: 60, failed: 0, buckets: [{ ...activity.buckets[0], failed: 0 }] } })
  const chart = page.tags('figure')[0]
  const scrolled = chart.all(n => /\boverflow-x-auto\b/.test(n.getAttribute('class')))[0].textContent
  assert.match(scrolled, /Dec 18.*Dec 25/)
  assert.equal(chart.textContent.match(/Dec 18/g).length, 1)
  assert.doesNotMatch(page.textContent, /0 failed/)
})

test('the chart says how many requests its red bars stand for', async t => {
  const { page } = await modelPage(t)
  assert.match(page.tags('figcaption')[0].textContent, /2 failed/)
})

test('the numbers of a member keep one right edge above a line on unknown costs', async t => {
  const { page } = await modelPage(t, { report: { members: [{ user: 'u-1', name: 'Ada Park', requests: 58, cost: { USD: 1 }, pending_cost_rows: 3 }] } })
  const amounts = page.tags('span').find(n => /^58 · /.test(n.textContent))
  assert.match(amounts.textContent, /3 cost unknown/)
  assert.match(amounts.getAttribute('class'), /\btext-right\b/)
})

test('the figures of a model stay when the directory of the models cannot be read', async t => {
  const { page } = await modelPage(t, { unread: failure(503, 'channels') })
  assert.match(page.textContent, /channels/)
  assert.match(page.textContent, /Success rate96\.7%/)
  assert.match(page.textContent, /Recent requests/)
  assert.doesNotMatch(page.textContent, /no longer/) // nothing is known about the list
})

// The other account is the first choice. The model has the state of that one.
for (const [first, backup, want] of [
  ['working', 'failing', ['working:First choice', 'failing:undefined']],
  ['warning', 'degraded', ['degraded:undefined', 'warning:First choice']],
  ['degraded', 'failing', ['failing:undefined', 'degraded:First choice']],
  ['degraded', 'working', ['degraded:First choice', 'working:undefined']],
]) {
  test(`providers with trouble come first, the worst on top: ${first}, then ${backup}`, async t => {
    const { page } = await modelPage(t, { summary: { supplier_status: first }, states: { [other.id]: first, [owner.id]: backup } })
    assert.deepEqual(page.all(n => n.attrs.has('data-supplier')).map(n => n.getAttribute('data-status') + ':' + n.by('data-place', '0')?.textContent), want)
    assert.equal(/Providers with problems come first/.test(page.textContent), first !== 'working')
  })
}

for (const path of ['/models/alias', '/models']) {
  test('closing a reloaded add panel returns focus without scrolling ' + path, async t => {
    const { default: Models } = await load('pages/models.tsx')
    network(t, ({ path }) => path.endsWith('/channels') ? { ...rowDirectory, model_summaries: { alias: rowModel.s } }
      : path.endsWith('/connections') ? { connections: accounts } : failure(503, 'other'))
    const page = await mount(t, () => null)
    window.location.href = new URL(path + '?add=1', window.location)
    window.history = { replaceState: (_, __, url) => { window.location.href = new URL(url, window.location) } }
    globalThis.PopStateEvent = Event
    t.after(() => { delete globalThis.PopStateEvent })

    await page.render(Models, { hash: '#models?add=1' })
    const detail = path === '/models/alias'
    assert.equal(!!page.by('data-testid', 'model-detail-page'), detail)
    assert.equal(!!page.by('data-model-row', 'alias'), !detail)
    const opener = detail ? page.by('data-open-add', '') : page.button('Add model')
    const focus = t.mock.method(opener, 'focus')
    const close = document.body.by('aria-label', 'Close')
    close.focus()
    await close.click()
    assert.equal(window.location.pathname + window.location.search, path)
    await page.render(Models, { hash: '#models' })
    assert.ok(!close.isConnected)
    assert.ok(opener.isConnected && document.activeElement === opener, 'focus returns to the same button')
    assert.deepEqual(focus.mock.calls.at(-1).arguments, [{ preventScroll: true }])
  })
}

async function renameForm(t, handle, extra) {
  const { RenameForm } = await load('pages/models/rename.tsx')
  const requests = network(t, handle)
  const done = []
  const page = await mount(t, RenameForm, { slots: [], reloadSlots() {}, d: rowDirectory, model: rowModel, models: [rowModel], groupNames: new Map(),
    refresh: () => done.push('refresh'), close: () => done.push('close'), ...extra })
  window.history = { replaceState: (_, __, url) => { window.location.href = new URL(url, window.location) } }
  globalThis.PopStateEvent = Event
  t.after(() => { delete globalThis.PopStateEvent })
  return { page, requests, done, name: page.tags('input').find(i => i.name === 'name'), form: page.tags('form')[0] }
}

test('renaming sends every provider in one write and offers to update fixed names', async t => {
  const { page, requests, done, name, form } = await renameForm(t, () => ({ ok: true }), { slots: [{ name: 'tollarch/fast', primary_model: 'alias', revision: 1 }] })
  assert.match(page.textContent, /Also update the fixed model names that use it: tollarch\/fast/)
  await name.input('next')
  await form.emit('submit')
  assert.deepEqual(requests.map(r => [r.method, r.path]), [['POST', '/admin/api/models/rename']])
  assert.deepEqual(requests[0].body, { model: 'alias', name: 'next', merge: false, update_fixed_names: true, fixed_names: ['tollarch/fast'],
    routes: twoFormats.map(({ id, revision }) => ({ id, revision })) })
  assert.deepEqual(done, ['close', 'refresh'])
})

for (const state of ['loading', 'failed']) {
  test('rename cannot submit while fixed names are ' + state, async t => {
    let retries = 0
    const { page, requests, name, form } = await renameForm(t, () => ({ ok: true }), {
      slotsLoading: state === 'loading', slotsError: state === 'failed' ? new Error() : null,
      reloadSlots: () => retries++,
    })
    await name.input('next')
    assert.ok(page.button('Rename').disabled)
    await form.emit('submit')
    assert.equal(requests.length, 0)
    if (state === 'failed') {
      assert.match(page.textContent, /Could not read the fixed model names/)
      await page.button('Try again').click()
      assert.equal(retries, 1)
    }
  })
}

test('rename keeps the edit and reads the names again on conflict', async t => {
  let reloads = 0
  const { page, requests, name, form } = await renameForm(t, () => failure(409, 'changed'), { reloadSlots: () => reloads++ })
  assert.match(page.textContent, /No fixed model names/)
  await name.input('next')
  await form.emit('submit')
  assert.equal(reloads, 1)
  assert.equal(name.value, 'next')
  assert.deepEqual(requests[0].body.fixed_names, [])
})

test('taking the name of another model says whose access applies before it merges', async t => {
  const target = { ...model, key: 'taken', routes: [{ ...routes[0], id: 't1', public_model: 'taken' }], s: { ...model.s, member_groups: ['ops'] } }
  const { page, requests, name, form } = await renameForm(t, () => failure(409, 'rename-409'), { models: [rowModel, target] })
  assert.equal(page.by('data-merge', ''), undefined)
  await name.input('taken')
  assert.match(page.by('data-merge', '').textContent, /the access of taken applies: ops/i)
  assert.ok(page.button('Rename and merge'))
  await form.emit('submit')
  assert.equal(requests[0].body.merge, true)
  assert.match(page.textContent, /rename-409/)
})

test('adding a provider asks for no API format and never repeats a provider model', async t => {
  const reply = { results: [{ public_model: 'alias', groups_status: 'kept', deployments: [{ status: 'enabled' }] }] }
  const { page, requests } = await workspace(t, 'add', 'AddRoute', () => reply, { d: rowDirectory, model: rowModel, accounts, initial: owner.id })
  assert.doesNotMatch(page.textContent, /Messages|Responses|Provider API|Priority/)
  const field = page.tags('input').find(i => i.name === 'upstream_model')
  await field.input('lab/model')
  await page.tags('form')[0].emit('submit')
  assert.deepEqual(requests, [])
  assert.match(page.textContent, /already supplies alias/)
  await field.input('lab/fresh')
  await page.tags('form')[0].emit('submit')
  assert.deepEqual(requests.map(r => [r.method, r.path]), [['POST', '/admin/api/connections/team%3C1%3E/publish']])
  assert.deepEqual(requests[0].body, { revision: 7, models: [{ upstream_model: 'lab/fresh', public_model: 'alias' }] })
})

test('feature tests run in each API format and keep every request ID', async t => {
  const { FeatureTests } = await load('pages/models/features.tsx')
  const evidence = (channel_id, protocol, revision, request_ids) => ({ channel_id, revision, protocol, current: true, status: 'passed',
    feature: 'tool_call', checked_at: '2026-06-12T12:00:00Z', request_ids })
  const saved = {}
  const requests = network(t, ({ method, path, body }) => {
    const id = path.split('/').at(-2)
    if (method === 'POST') saved[id] = evidence(id, body.protocol, body.revision, [id + '&1', id + '#2'])
    return method === 'POST' ? { result: saved[id] } : { channel_id: id, revision: 1, results: saved[id] ? [saved[id]] : [] }
  })
  const page = await mount(t, FeatureTests, { routes: twoFormats.slice(0, 2), name: id => id, close() {} })
  await page.by('data-run-feature', '').click()
  assert.deepEqual(requests.filter(r => r.method === 'POST').map(r => r.body), [
    { revision: 3, protocol: 'anthropic', feature: 'tool_call' }, { revision: 2, protocol: 'openai-responses', feature: 'tool_call' }])
  for (const id of ['a-chat%261', 'a-chat%232', 'a-resp%261', 'a-resp%232']) assert.ok(page.by('href', '/traces?id=' + id), id)
})

test('inherited grants stay locked and a conflict never overwrites a model policy', async t => {
  const policy = { revision: 9, groups: ['design', 'admin'], inherited_groups: ['admin'] }
  const latest = { ...policy, revision: 10, groups: ['admin', 'qa'] }
  const replies = [policy, failure(409, 'grant-409'), latest, { ...latest, revision: 11, groups: ['admin', 'qa', 'ops'] }]
  const { page, requests } = await workspace(t, 'groups', 'Groups', () => replies.shift())
  const boxes = page.tags('input')
  assert.deepEqual(boxes.map(n => [n.checked, n.disabled]), [[true, false], [false, false], [true, true]])
  await boxes[1].click()
  await page.by('data-save-groups', '').click()
  assert.equal(requests.filter(c => c.method === 'PUT').length, 1)
  assert.equal(requests[1].path, '/admin/api/model-access/alias')
  assert.deepEqual(requests[1].body, { groups: ['design', 'ops', 'admin'], revision: 9 })
  assert.match(page.textContent, /grant-409/)
  assert.doesNotMatch(page.textContent, /private detail|Saved/)
  assert.ok(page.by('data-review-groups', ''))
  assert.deepEqual(page.tags('input').map(n => n.checked), [false, true, true])
  await page.by('data-save-groups', '').click()
  assert.deepEqual(requests.map(c => c.method), ['GET', 'PUT', 'GET', 'PUT'])
  assert.deepEqual(requests[3].body, { groups: ['qa', 'ops', 'admin'], revision: 10 })
  assert.match(page.textContent, /Saved/)
})

// Start the second read while the original controls are still mounted.
async function refreshing(t, View, path, initial) {
  const { SessionContext, useSessionReads } = await load('lib/portal.ts')
  const me = { principal: { user: 'admin', admin: true } }
  let reads, response = initial
  const requests = network(t, ({ method }) => method === 'GET' ? response : failure(403, 'write-refused'))
  function SignedIn() {
    reads = useSessionReads(me)
    return h(SessionContext.Provider, { value: reads }, h(View))
  }
  const page = await mount(t, SignedIn)
  async function refresh() {
    const { promise, resolve } = Promise.withResolvers()
    response = promise
    await act(async () => reads.reload(path))
    return data => act(async () => resolve(data))
  }
  return { page, refresh, writes: () => requests.filter(r => r.method !== 'GET').map(r => [r.method, r.body]) }
}

test('an open settings form cannot be saved over newer settings', async t => {
  const { page, requests, row, show } = await supplierList(t, () => ({ ok: true }))
  await row(owner.id).by('data-edit-supplier', '').click()
  const field = () => page.tags('input').find(i => i.name === 'upstream_model')
  await field().input('my-draft')
  await show({})
  assert.equal(field().value, 'my-draft')
  const channels = twoFormats.map(r => r.id === 'a-resp' ? { ...r, revision: 9 } : r)
  await show({ d: { ...rowDirectory, channels }, model: { ...rowModel, routes: channels } })
  // The draft stays (#639), but it cannot be sent before the new settings were reviewed.
  assert.equal(field().value, 'my-draft')
  const form = page.tags('form')[0]
  await form.emit('submit')
  assert.deepEqual(requests, [])
  await form.by('data-keep-draft', '').click()
  await field().input('reviewed')
  await form.emit('submit')
  assert.deepEqual(requests.map(r => r.body.routes), [[{ id: 'a-chat', revision: 3 }, { id: 'a-resp', revision: 9 }]])
})

const slot = { name: 'old-slot', revision: 2, primary_model: 'alias' }
async function slotStrip(t) {
  const { SlotsPanel, useModelSlots } = await load('pages/models/slots.tsx')
  return refreshing(t, () => {
    const q = useModelSlots()
    return h(SlotsPanel, {
      models: [{ ...model, s: { ...model.s, status: 'ready' } }, { key: 'alternate', s: { status: 'ready' } }],
      slots: q.list, loading: q.loading, error: q.error, reload: q.reload,
    })
  }, '/admin/api/slots', { slots: [slot] })
}

test('slot removal requires fresh consent for a different name or revision', async t => {
  const { page, refresh, writes } = await slotStrip(t)
  const renamed = { ...slot, name: 'other-slot' }
  const latest = { ...renamed, revision: 34 }
  for (const next of [renamed, latest]) {
    await page.by('aria-label', 'Remove fixed model name').click()
    const confirm = page.button('Remove fixed model name')
    assert.equal(confirm.disabled, false)
    const finish = await refresh()
    assert.equal(confirm.disabled, true)
    await confirm.emit('click')
    assert.deepEqual(writes(), [])
    await finish({ slots: [next] })
    assert.ok(!page.tags('button').includes(confirm))
    // A queued event targeting the old control must not authorize the new slot.
    await confirm.emit('click')
    assert.deepEqual(writes(), [])
    assert.doesNotMatch(page.textContent, /Tools that use this name/)
  }
  await page.by('aria-label', 'Remove fixed model name').click()
  await page.button('Remove fixed model name').click()
  assert.deepEqual(writes(), [['DELETE', { name: latest.name, revision: latest.revision }]])
})

test('a pending model switch cannot be applied to a refreshed slot', async t => {
  const { page, refresh, writes } = await slotStrip(t)
  await page.by('data-testid', 'slot-edit-old-slot').click()
  await page.all(n => n.getAttribute('data-option') === 'alternate')[0].click()
  assert.equal(page.button('Switch model').disabled, false)
  const finish = await refresh()
  assert.equal(page.button('Switch model').disabled, true)
  await page.tags('form')[0].emit('submit')
  assert.deepEqual(writes(), [])
  await finish({ slots: [{ ...slot, revision: 3 }] })
  assert.equal(page.tags('form').length, 0)
  assert.deepEqual(writes(), [])
})

test('a fixed name opened during refresh needs a current binding before confirmation', async t => {
  const { page, refresh, writes } = await slotStrip(t)
  const finish = await refresh()
  await page.by('aria-label', 'Remove fixed model name').click()
  assert.equal(page.button('Remove fixed model name').disabled, true)
  await finish({ slots: [slot] })
  assert.equal(page.button('Remove fixed model name').disabled, false)
  await page.button('Cancel').click()
  const reread = await refresh()
  await page.by('data-testid', 'slot-edit-old-slot').click()
  await page.all(n => n.getAttribute('data-option') === 'alternate')[0].click()
  assert.equal(page.button('Switch model').disabled, true)
  await reread({ slots: [slot] })
  assert.equal(page.button('Switch model').disabled, false)
  assert.deepEqual(writes(), [])
})

// The provider of the model as the gateway describes its price.
const priceList = (shown, extra, effect) => ({
  d: { ...rowDirectory, suppliers: [{ ...suppliers[0], ...extra }, suppliers[1]], route_stats: { ...rowDirectory.route_stats, 'b-chat': { requests: 1, price: shown } } },
  model: { ...rowModel, s: { ...rowModel.s, price: shown, unpriced_effect: effect } },
})
const cny = { currency: 'CNY', input: 12, output: 36, cache_read: 1.5, cache_write: 15, source: 'catalog' }
const peerRef = [{ id: 'b-chat', revision: 1 }]

test('a converted official price distinguishes the contract from the display currency', async t => {
  const { setDisplayCurrency } = await load('lib/currency.ts')
  t.after(() => setDisplayCurrency(undefined))
  const price = { currency: 'CNY', input: 19.44, output: 97.2, source: 'official', cost_factor_bps: 9000,
    list: { id: 'anthropic', name: 'Anthropic', official: true }, official_pricing: { currency: 'CNY', from: 'USD', rate_micros: 7200000, list_price: { input: 3, output: 15 } } }
  for (const [name, display, rates] of [['converted', 'USD', { CNY: 0.14 }], ['native', 'CNY', { CNY: 0.14 }], ['no rate', 'USD', {}]]) {
    await t.test(name, async t => {
      setDisplayCurrency({ display, rates })
      const { row } = await supplierList(t, () => ({}), priceList(price))
      const line = row(other.id).by('data-price-source', 'official').textContent
      assert.match(line, /3\.00 \/ 15\.00 USD\) × 0\.9 × 7\.2/)
      if (name === 'converted') {
        assert.match(row(other.id).textContent, /\$2\.72.*\$13\.61/)
        assert.match(line, /= 19\.44 \/ 97\.20 CNY · Displayed in USD/)
      } else {
        assert.doesNotMatch(line, /=|Displayed in/)
      }
    })
  }
})

test('a price names its source and its cache prices, and an unknown one is left out', async t => {
  for (const [source, extra, label] of [
    ['rate_card', {}, 'Custom'], ['provider', { read_at: '2026-12-24T01:00:00Z' }, 'From the provider · December 2'], ['catalog', {}, 'Public catalog'],
    // The date of the catalog is a day in UTC, in every zone.
    ['catalog', { read_at: '2026-12-24T00:00:00Z' }, 'Public catalog · December 24'],
    ['base_model', { base_model: 'other/max' }, 'Priced as other/max'], ['plan', {}, 'Included in the plan'],
    // A cost factor stands beside the source and never replaces it.
    ['base_model', { base_model: 'other/max', cost_factor_bps: 8000 }, 'Priced as other/max · contract multiplier 0.8 applied'],
    ['catalog', { cost_factor_bps: 12500 }, 'Public catalog · contract multiplier 1.25 applied'],
    ['provider', { cost_factor_bps: 0 }, 'From the provider · contract multiplier 0 applied'],
  ]) await t.test(label, async t => {
    const { row } = await supplierList(t, () => ({}), priceList({ ...cny, source, ...extra }))
    assert.ok(row(other.id).by('data-price-source', source).textContent.startsWith(label), source)
    assert.match(row(other.id).by('data-price', '').textContent, /12\.00.*36\.00 CNY.*Cache hit 1\.50 CNY · Cache creation 15\.00 CNY/)
  })
  const { row } = await supplierList(t, () => ({}), priceList({ ...cny, cache_read: null, cache_write: null }))
  assert.doesNotMatch(row(other.id).by('data-price', '').textContent, /Cache|0\.00 CNY · /)
})

test('the provider of an embedding model shows no output price, in use and on offer', async t => {
  const typed = (shown, extra, effect) => {
    const list = priceList(shown, extra, effect)
    return { ...list, model: { ...list.model, s: { ...list.model.s, model_type: 'embedding' } } }
  }
  const price = { ...cny, output: 0, cache_read: null, cache_write: null }
  await t.test('in use', async t => {
    const { row } = await supplierList(t, () => ({}), typed(price))
    const text = row(other.id).by('data-price', '').textContent
    assert.match(text, /Input 12\.00 CNY per million tokens/)
    assert.doesNotMatch(text, /output|0\.00 CNY per/)
  })
  await t.test('on offer', async t => {
    const { row } = await supplierList(t, () => ({}), typed(null, { unpriced: true, price_offer: { model: 'other/embed', price } }, 'refused'))
    const text = row(other.id).by('data-price-offer', 'other/embed').textContent
    assert.match(text, /Input 12\.00 CNY per million tokens/)
    assert.doesNotMatch(text, /output/)
  })
  await t.test('with an output price', async t => {
    const { row } = await supplierList(t, () => ({}), typed({ ...price, output: 3 }))
    assert.match(row(other.id).by('data-price', '').textContent, /Input 12\.00 · output 3\.00 CNY per million tokens/)
  })
})

test('a price in a currency without a rate is announced beside the price', async t => {
  const ModelRow = await modelRowWithTooltip()
  const row = missing_rate => markup(ModelRow, { d: rowDirectory, accounts, model: { ...rowModel, s: { ...rowModel.s, price: cny, missing_rate } } })
  assert.match(row('CNY'), /12\.00 \/ 36\.00.*No exchange rate for CNY/)
  assert.doesNotMatch(row(), /exchange rate/)
  const list = priceList(cny, { missing_rate: 'CNY' })
  const { row: provider } = await supplierList(t, () => ({}), list)
  const notice = provider(other.id).by('data-missing-rate', 'CNY')
  assert.match(notice.textContent, /There is no exchange rate for CNY\. Requests from members with a spending limit cannot use this price\./)
  assert.equal(notice.tags('a')[0].getAttribute('href'), '/settings')
  assert.equal(provider(owner.id).by('data-missing-rate', 'CNY'), undefined)
})

test('a provider without a price says what follows, and an offer is used only when accepted', async t => {
  const offer = { model: 'other/model-max', price: { ...cny, read_at: '2026-12-24T00:00:00Z' } }
  await t.test('from the list of the provider', async t => {
    const { row } = await supplierList(t, () => ({}), priceList(null, { unpriced: true, price_offer: { ...offer, price: { ...cny, source: 'provider', read_at: '2026-12-22T12:00:00Z' } } }, 'refused'))
    assert.match(row(other.id).by('data-price-offer', offer.model).textContent, /Input 12\.00 · output 36\.00 CNY per million tokens.*From the provider · December 2/)
  })
  const { page, requests, row } = await supplierList(t, () => ({ ok: true }), priceList(null, { unpriced: true, price_offer: offer }, 'refused'))
  const text = row(other.id).textContent
  assert.match(text, /Unpriced/)
  assert.match(text, /Members with a spending limit cannot see or call this model\./)
  assert.match(text, /Price of other\/model-max\s*Input 12\.00 · output 36\.00 CNY per million tokens\s*Cache hit 1\.50 CNY · Cache creation 15\.00 CNY\s*Public catalog · December 24/)
  // Each provider can have an offer, so none of its buttons is the main one of the page.
  for (const name of ['data-accept-price', 'data-set-price']) assert.equal(row(other.id).by(name, '').getAttribute('data-variant'), 'outline', name)
  assert.equal(page.all(n => n.attrs.has('data-price-offer')).length, 1)
  // The answers follow the warning, before the other actions of the row, and each names its provider.
  const order = ['data-price', 'data-price-offer', 'data-accept-price', 'data-set-price', 'data-test-supplier', 'data-edit-supplier']
  assert.deepEqual(row(other.id).all(n => order.some(name => n.attrs.has(name))).map(n => order.find(name => n.attrs.has(name))), order)
  const provider = row(other.id).by('data-set-price', '').getAttribute('aria-label').replace('Set a price for ', '')
  assert.ok(provider)
  assert.equal(row(other.id).by('data-accept-price', '').getAttribute('aria-label'), 'Use this price for ' + provider)
  assert.equal(requests.length, 0)
  await row(other.id).by('data-accept-price', '').click()
  assert.deepEqual([requests[0].method, requests[0].path, requests[0].body], ['PUT', '/admin/api/suppliers', { routes: peerRef, settings: { base_model: 'other/model-max' } }])
  // The button is gone after the save, so the focus stays in the row.
  assert.equal(document.activeElement, row(other.id).by('data-edit-supplier', ''))
})

test('without an offer the price is set by hand, and each effect has its own text', async t => {
  for (const [effect, text] of [['skipped', /skip providers without a price/], ['unknown_cost', /Spending limits do not apply/]]) await t.test(effect, async t => {
    const { row } = await supplierList(t, () => ({ ok: true }), priceList(null, { unpriced: true }, effect))
    assert.match(row(other.id).textContent, text)
  })
  // An effect that this version of the console does not know is not guessed.
  await t.test('later', async t => {
    const { row } = await supplierList(t, () => ({ ok: true }), priceList(null, { unpriced: true }, 'later'))
    assert.match(row(other.id).by('data-price', '').textContent, /^Unpriced$/)
  })
  const { page, requests, row } = await supplierList(t, () => ({ ok: true }), priceList(null, { unpriced: true }, 'refused'))
  assert.equal(page.all(n => n.attrs.has('data-accept-price')).length, 0)
  await row(other.id).by('data-set-price', '').click()
  const form = page.tags('form')[0]
  const field = name => form.all(n => n.name === name)[0]
  assert.match(form.by('data-cache-hint', '').textContent, /the cost of requests with cached tokens stays unknown/)
  for (const [name, value] of [['input', '12'], ['output', '36'], ['cacheRead', '1.5']]) await field(name).input(value)
  await form.emit('submit')
  assert.deepEqual(requests[0].body.settings.rate_card, { currency: 'USD', input_microdollars_per_1m: 12000000, output_microdollars_per_1m: 36000000, cache_read_microdollars_per_1m: 1500000 })
})

test('the price that applies next is named before the own price is removed', async t => {
  for (const [extra, shown, then, label, settings] of [
    [{ own_price: true, price_without_own: cny }, price, /this price applies: 12\.00 \/ 36\.00 CNY · Public catalog/, 'Remove custom price', { clear_rate_card: true }],
    [{ own_price: true, unpriced_effect: 'refused' }, price, /no price at this provider\. Members with a spending limit cannot see or call this model/, 'Remove custom price', { clear_rate_card: true }],
    [{}, { ...cny, source: 'base_model', base_model: 'other/max' }, /The model is unpriced then/, 'Stop pricing as other/max', { base_model: '' }],
    [{}, { ...cny, source: 'base_model', base_model: 'other/max', cost_factor_bps: 8000 }, /The model is unpriced then/, 'Stop pricing as other/max', { base_model: '' }],
  ]) await t.test(label + ' ' + then, async t => {
    const { page, requests, row } = await supplierList(t, () => ({ ok: true }), priceList(shown, extra))
    await row(other.id).by('data-edit-supplier', '').click()
    assert.match(page.by(extra.own_price ? 'data-price-empty' : 'data-price-then', '').textContent, then)
    assert.equal(page.by('data-reset-price', '').textContent, label)
    await page.by('data-reset-price', '').click()
    assert.equal(requests.length, 0)
    await page.tags("form")[0].emit("submit")
    assert.deepEqual(requests[0].body, { routes: peerRef, settings })
  })
  // A price from the catalog has nothing to remove.
  const { page, row } = await supplierList(t, () => ({}), priceList(cny))
  await row(other.id).by('data-edit-supplier', '').click()
  assert.equal(page.all(n => n.attrs.has('data-reset-price')).length, 0)
})

// Two sites of one maker that publish different prices, and the choice between them.
const onList = (id, site, input, output) => ({ model: 'glm-9', list: { id, site, name: id, official: true }, price: { currency: 'USD', source: 'official', input, output, cache_read: 0.1, cache_write: null, list: { id, site, name: id, official: true }, base_model: 'glm-9' } })
const sites = [onList('zai', 'global', 1.4, 4.4), onList('zhipuai', 'china', 1.2, 4.2)]

test('an official price is chosen by an administrator, with the amounts of each site', async t => {
  const open = async (t, shown, extra) => {
    const ui = await supplierList(t, () => ({ ok: true }), priceList(shown, { official_offers: sites, ...extra }, shown ? undefined : 'refused'))
    const { row, page } = ui
    const offered = row(other.id).by('data-official-available', '')?.textContent
    await row(other.id).by('data-edit-supplier', '').click()
    const form = page.tags('form')[0]
    const radios = () => form.all(n => n.type === 'radio')
    return { ...ui, offered, form, radios, choose: value => radios().find(n => n.value === value).click(), field: name => form.all(n => n.name === name)[0] }
  }
  await t.test('nothing is chosen before, and the choice is what is sent', async t => {
    const { offered, radios, form, choose, requests, field } = await open(t, null, { unpriced: true, unpriced_effect: 'refused' })
    assert.match(offered, /The maker publishes a price for this model: zai \(Global\), zhipuai \(China\)/)
    assert.deepEqual(radios().map(n => [n.value, n.checked]), [['list:zai/glm-9', false], ['list:zhipuai/glm-9', false], ['own', false], ['none', true]])
    assert.match(form.textContent, /Official price of zai \(Global\)\$1\.40 \/ \$4\.40.*Official price of zhipuai \(China\)\$1\.20 \/ \$4\.20.*A reseller may charge a different amount/)
    assert.equal(field('input'), undefined)
    await choose('list:zhipuai/glm-9')
    await form.emit('submit')
    assert.deepEqual(requests[0].body, { routes: peerRef, settings: { official_price: { list: 'zhipuai', model: 'glm-9' } } })
  })
  await t.test('an own price stays until another one is chosen', async t => {
    const { page, form, radios, requests } = await open(t, price, { own_price: true, unpriced_effect: 'refused' })
    assert.equal(radios().find(n => n.checked).value, 'own')
    assert.equal(page.all(n => n.attrs.has('data-reset-price')).length, 0)
    await form.emit('submit')
    assert.equal(requests.length, 0)
  })
  await t.test('the current choice is named, and leaving it clears it', async t => {
    const { row, form, radios, choose, requests } = await open(t, sites[1].price, { official_price: sites[1], price_without_own: { ...cny, source: 'provider' } })
    assert.equal(row(other.id).by('data-price-source', 'official').textContent, 'Official price of zhipuai (China)')
    assert.equal(radios().find(n => n.checked).value, 'list:zhipuai/glm-9')
    assert.match(form.textContent, /Automatic12\.00 \/ 36\.00 CNY · From the provider/)
    await choose('none')
    await form.emit('submit')
    assert.deepEqual(requests[0].body.settings, { clear_official_price: true })
  })
  await t.test('own amounts start from the official ones', async t => {
    const { form, choose, field, requests } = await open(t, sites[1].price, { official_price: sites[1] })
    await choose('own')
    assert.deepEqual(['input', 'output', 'cacheRead', 'cacheWrite'].map(n => field(n).value), ['1.2', '4.2', '0.1', ''])
    await field('input').input('1')
    await form.emit('submit')
    assert.deepEqual(requests[0].body.settings, { rate_card: { currency: 'USD', input_microdollars_per_1m: 1000000, output_microdollars_per_1m: 4200000, cache_read_microdollars_per_1m: 100000 } })
  })
  await t.test('another provider model comes without the prices of the saved one', async t => {
    const { form, radios, choose, field, requests } = await open(t, null, { unpriced: true })
    await choose('list:zai/glm-9')
    await field('upstream_model').input('glm-10')
    assert.equal(radios().length, 0)
    assert.match(form.by('data-official-later', '').textContent, /Save the new model first/)
    await form.emit('submit')
    assert.deepEqual(requests[0].body.settings, { upstream_model: 'glm-10' })
  })
  await t.test('a choice that left the catalog is announced', async t => {
    const { row, form } = await open(t, null, { unpriced: true, official_offers: undefined, official_price: { ...sites[0], price: null } })
    assert.match(form.textContent, /no longer in the public catalog/)
    assert.equal(row(other.id).by('data-official-gone', ''), undefined) // the form says it
  })
  await t.test('when one format has no price, the row does not say gone and Save sends the same choice again', async t => {
    const ui = await supplierList(t, () => ({ ok: true }), priceList(null, { unpriced: true, official_offers: sites, official_price: sites[1] }, 'refused'))
    assert.equal(ui.row(other.id).by('data-official-gone', '')?.textContent, undefined)
    await ui.row(other.id).by('data-edit-supplier', '').click()
    const form = ui.page.tags('form')[0]
    await form.emit('submit')
    assert.deepEqual(ui.requests[0]?.body, { routes: peerRef, settings: { official_price: { list: 'zhipuai', model: 'glm-9' } } })
  })
  await t.test('the row says no longer in the catalog only when official_price.price is empty', async t => {
    const ui = await supplierList(t, () => ({ ok: true }), priceList(null, { unpriced: true, official_offers: [sites[1]], official_price: { ...sites[0], price: null } }, 'refused'))
    assert.match(ui.row(other.id).by('data-official-gone', '')?.textContent ?? '', /no longer in the public catalog/)
  })
})

// What an empty price means depends on the account, so the form asks nobody to
// leave it empty for an official price that may not exist (#609).
test('an empty price is an answer, and the form says before which one', async t => {
  const own = { own_price: true, price_without_own: cny }
  const open = async (t, shown, extra, effect) => {
    const ui = await supplierList(t, () => ({ ok: true }), priceList(shown, extra, effect))
    await ui.row(other.id).by('data-edit-supplier', '').click()
    const form = ui.page.tags('form')[0]
    return { ...ui, form, says: form.by('data-price-empty', '')?.textContent, field: name => form.all(n => n.name === name)[0] }
  }
  await t.test('it names the price that applies, or what follows without one', async t => {
    for (const [shown, extra, says] of [
      [price, own, /this price applies: 12\.00 \/ 36\.00 CNY · Public catalog$/],
      [price, { own_price: true, price_without_own: { ...cny, source: 'rate_card' } }, /12\.00 \/ 36\.00 CNY · Provider account price$/],
      [cny, {}, /this price applies: 12\.00 \/ 36\.00 CNY · Public catalog$/],
      [{ ...cny, source: 'provider', cost_factor_bps: 8000 }, {}, /From the provider · contract multiplier 0\.8 applied$/],
      [price, { own_price: true, unpriced_effect: 'skipped' }, /has no price at this provider\. Requests from members with a spending limit skip providers without a price\.$/],
      [null, { unpriced: true, unpriced_effect: 'refused' }, /has no price at this provider\. Members with a spending limit cannot see or call this model\.$/],
      [null, { unpriced: true, unpriced_effect: 'unknown_cost' }, /has no price at this provider\. Spending limits do not apply to this model/],
    ]) await t.test(String(says), async t => {
      const { form, says: text } = await open(t, shown, extra)
      assert.match(text, says)
      assert.doesNotMatch(form.textContent, /official/i)
    })
  })
  await t.test('in Chinese no space stands between the two sentences', async () => {
    const { PriceFields } = await load('pages/models/price-form.tsx')
    const html = markup(PriceFields, { draft: { input: '', output: '', cacheRead: '', cacheWrite: '' }, change() {}, currency: 'USD', otherwise: { effect: 'refused' } }, 'zh-CN')
    assert.match(html, /此模型在这个供应商没有价格。有支出限额的成员看不到此模型/)
  })
  await t.test('empty input and output remove the own price', async t => {
    const { form, requests, field } = await open(t, price, own)
    for (const name of ['input', 'output']) await field(name).input(' ')
    await form.emit('submit')
    assert.deepEqual(requests[0].body, { routes: peerRef, settings: { clear_rate_card: true } })
  })
  await t.test('without an own price they close the form and write nothing', async t => {
    for (const [shown, extra] of [[null, { unpriced: true }], [cny, {}]]) await t.test(shown ? 'priced' : 'unpriced', async t => {
      const { page, form, requests, field } = await open(t, shown, extra)
      for (const name of ['input', 'output']) await field(name).input('')
      await form.emit('submit')
      assert.equal(requests.length, 0)
      assert.equal(page.tags('form').length, 0)
    })
  })
  await t.test('a cache price alone is an error, not a saved form', async t => {
    for (const [shown, extra] of [[null, { unpriced: true }], [price, own]]) await t.test(shown ? 'with an own price' : 'unpriced', async t => {
      const { form, requests, field } = await open(t, shown, extra)
      for (const name of ['input', 'output']) await field(name).input('')
      await field('cacheRead').input('0.25')
      await form.emit('submit')
      assert.match(form.by('role', 'alert').textContent, /The input price is missing/)
      assert.equal(field('cacheRead').value, '0.25')
      assert.equal(requests.length, 0)
    })
  })
  await t.test('one empty field is an error that names it', async t => {
    for (const [name, other, says] of [['input', 'output', /The input price is missing/], ['output', 'input', /The output price is missing/]]) await t.test(name, async t => {
      const { form, requests, field } = await open(t, price, own)
      await field(name).input('')
      await form.emit('submit')
      assert.match(form.by('role', 'alert').textContent, says)
      assert.equal(field(name).getAttribute('aria-invalid'), 'true')
      assert.equal(field(other).getAttribute('aria-invalid'), null)
      await field(name).input('x')
      await form.emit('submit')
      assert.match(form.by('role', 'alert').textContent, /number with up to six decimal places/)
      assert.equal(requests.length, 0)
    })
  })
})

// Two accounts share a priority. The gateway says which one takes requests
// first; the page must not sort the accounts by itself (INV-14).
test('one row of the list names, prices and tests the provider that the gateway names first', async t => {
  const ModelRow = await modelRowWithTooltip()
  const { suppliersOf } = await load('pages/models/suppliers.ts')
  const tied = [other, owner].map((a, i) => ({ ...twoFormats[0], id: ['a-route', 'z-route'][i], connection: a.id, upstream_model: 'shared' }))
  const directory = { ...rowDirectory, channels: tied,
    suppliers: tied.map(r => status('alias', r.connection, 'shared', 'working', [format(r.id, 'anthropic', 'working')])),
    channel_status: Object.fromEntries(tied.map(r => [r.id, { state: 'ready', connection_id: r.connection }])),
    route_stats: Object.fromEntries(tied.map(r => [r.id, { requests: 1, price }])) }
  // "peer" sorts before "team<1>", so take the accounts the other way round too.
  for (const [routes, first] of [[tied, other], [tied.toReversed(), owner]]) {
    const item = { ...rowModel, routes, owners: 2, s: { ...rowModel.s, first_supplier: { connection_id: first.id, upstream_model: 'shared' } } }
    assert.equal(suppliersOf(item, directory, accounts)[0].row.connection, first.id)
    await t.test(first.id, async t => {
      const requests = network(t, () => outcome(passed))
      const page = await mount(t, ModelRow, { d: directory, model: item, accounts, refresh() {}, open() {} })
      assert.ok(page.by('data-model-row', 'alias').textContent.includes(first.name + ' +1'))
      await page.by('data-quick-test', 'alias').click()
      assert.deepEqual(requests[0].body.routes.map(r => r.id), [routes[0].id])
    })
  }
  // Without a verdict no provider is named.
  const html = markup(ModelRow, { d: directory, accounts, model: { ...rowModel, routes: tied, owners: 2, s: { ...rowModel.s, first_supplier: undefined } } })
  assert.match(html, /2 providers/)
  assert.doesNotMatch(html, /Peer|R&amp;D/)
})

test('the list marks models without a price and the address from the inbox filters them', async t => {
  const { default: Models } = await load('pages/models.tsx')
  const second = { ...twoFormats[2], id: 'free', public_model: 'free' }
  let effect = 'refused'
  const directory = { ...rowDirectory, channels: [...twoFormats, second], suppliers: [],
    get model_summaries() { return { alias: rowModel.s, free: { ...rowModel.s, public_model: 'free', price: null, unpriced_effect: effect } } },
    model_clients: { alias: d.model_clients.alias, free: { ...d.model_clients.alias, model: 'free' } },
    channel_status: { ...rowDirectory.channel_status, free: { state: 'ready', connection_id: other.id } },
    route_stats: { ...rowDirectory.route_stats, free: { requests: 1, price: null } } }
  const answer = ({ path }) => path.endsWith('channels') ? directory : path.endsWith('connections') ? { connections: accounts } : failure(503, 'x')
  const open = async (t, search) => {
    network(t, answer)
    const page = await mount(t, () => null)
    window.location.search = search
    await page.render(Models, { hash: '#models' })
    return page
  }
  const rows = page => page.all(n => n.attrs.has('data-model-row')).map(n => n.getAttribute('data-model-row'))
  await t.test('all', async t => {
    const page = await open(t, '')
    assert.deepEqual(rows(page).sort(), ['alias', 'free'])
    assert.match(page.by('data-model-row', 'free').textContent, /Unpriced.*Hidden and blocked by spending limits/)
    assert.doesNotMatch(page.by('data-model-row', 'alias').textContent, /Unpriced|blocked/)
  })
  await t.test('filtered', async t => assert.deepEqual(rows(await open(t, '?show=unpriced')), ['free']))
  await t.test('an unknown effect', async t => {
    effect = 'later'
    const text = (await open(t, '')).by('data-model-row', 'free').textContent
    assert.match(text, /Unpriced/)
    assert.doesNotMatch(text, /limit/)
  })
})

test('#639 removal belongs to the draft, including model and input edits', async t => {
  const { page, requests, row } = await supplierList(t, () => ({ ok: true }), priceList(price, { own_price: true }))
  for (const cancel of [true, false]) {
    await row(other.id).by('data-edit-supplier', '').click()
    const form = page.tags('form')[0]
    await form.all(n => n.name === 'upstream_model')[0].input('my/model')
    await form.all(n => n.name === 'image')[0].click()
    await form.by('data-reset-price', '').click()
    assert.equal(requests.length, 0)
    if (cancel) await form.button('Cancel').click()
    else await form.emit('submit')
  }
  assert.deepEqual(requests.map(r => r.body), [{ routes: peerRef, settings: {
    clear_rate_card: true, upstream_model: 'my/model', inputs: { image: false },
  } }])
})

test('#639 a 409 locks the draft until the new settings have been reviewed', async t => {
  const { page, requests, row, show } = await supplierList(t, () => failure(409, 'conflict'))
  await row(owner.id).by('data-edit-supplier', '').click()
  const form = page.tags('form')[0]
  await form.all(n => n.name === 'upstream_model')[0].input('my/model')
  await form.emit('submit')
  await form.emit('submit')
  assert.equal(requests.length, 1)
  const routes = twoFormats.map(r => ({ ...r, revision: 19, input_modalities: ['text'] }))
  await show({ model: { ...rowModel, routes }, d: { ...rowDirectory, channels: routes } })
  assert.ok(page.tags('form')[0] === form)
  assert.equal(form.all(n => n.name === 'upstream_model')[0].value, 'my/model')
  assert.ok(form.by('data-latest', '').textContent.includes(routes[0].upstream_model))
  await form.emit('submit')
  assert.equal(requests.length, 1)
  await form.by('data-keep-draft', '').click()
  assert.equal(requests.length, 1)
  await form.emit('submit')
  assert.deepEqual(requests[1].body.settings, { upstream_model: 'my/model' })
  assert.ok(requests[1].body.routes.every(r => r.revision === 19))
})

test('#639 the group link opens group access', async t => {
  const { page } = await modelPage(t, { address: '#models?model=alias&groups=1' })
  assert.equal(page.by('data-edit-groups', '').getAttribute('aria-expanded'), 'true')
})

test('the link to the exchange rates keeps the way back to the inbox', async t => {
  const { MissingRate } = await load('pages/models/facts.tsx')
  const page = await mount(t, () => null)
  for (const [address, to] of [['/models/alias?from=%2Finbox', '/settings?from=%2Finbox'], ['/models/alias', '/settings']]) {
    window.location.href = new URL(address, window.location)
    await page.render(MissingRate, { currency: 'EUR', link: true })
    assert.equal(page.tags('a')[0].getAttribute('href'), to)
  }
})

test('a link to a fixed name scrolls to it, not to where the model list was left', async t => {
  const { default: Models } = await load('pages/models.tsx')
  const directory = { ...rowDirectory, model_summaries: { alias: rowModel.s } }
  network(t, ({ path }) => path.endsWith('/channels') || path.includes('/channels?') ? directory : path.endsWith('/connections') ? { connections: accounts }
    : path.endsWith('/slots') ? { slots: [{ name: 'fast', revision: 1, primary_model: 'alias' }] } : path.endsWith('/stats/model') ? activity : failure(503, 'other'))
  const page = await mount(t, () => null)
  panelHistory(window, '/models')
  const popState = globalThis.PopStateEvent
  globalThis.PopStateEvent = class extends Event {}
  const css = globalThis.CSS
  globalThis.CSS = { escape: s => s }
  t.after(() => { Object.assign(globalThis, { PopStateEvent: popState, CSS: css }) })
  // The shell renders the page again for every address.
  const shown = async () => { await page.render(Models, { hash: '' }); await settle() }
  const go = async to => {
    await act(async () => {
      window.history.pushState(null, '', to)
      window.dispatchEvent(new Event('popstate'))
    })
    await shown()
  }
  await shown()
  const view = page.by('data-testid', 'models-page')
  view.scrollTop = 700
  await page.by('data-model', 'alias').emit('click', { button: 0 })
  await shown()
  assert.equal(window.location.pathname, '/models/alias')
  assert.equal(view.scrollTop, 0)
  t.mock.method(Object.getPrototypeOf(view), 'scrollIntoView', function () { if (this.getAttribute('data-slot-name') === 'fast') view.scrollTop = 42 })
  await go('/models?tab=aliases&slot=fast')
  assert.equal(view.scrollTop, 42)
  // Back over the model, the list is where it was left.
  await go('/models/alias')
  await go('/models')
  assert.equal(view.scrollTop, 700)
})

// The whole page of the model, with answers that a test can change.
async function openPage(t, answers) {
  const { default: Models } = await load('pages/models.tsx')
  const directory = { ...rowDirectory, model_summaries: { alias: rowModel.s } }
  const requests = network(t, request => answers(request, directory) ?? (request.path.endsWith('/channels') ? directory
    : request.path.endsWith('/connections') ? { connections: accounts }
    : request.path.endsWith('/stats/model') ? activity : failure(503, 'other')))
  const page = await mount(t, Models, { hash: '#models?model=alias&groups=1' })
  const row = connection => page.all(n => n.getAttribute('data-supplier')?.startsWith(connection + '\u0000'))[0]
  return { page, row, show: hash => page.render(Models, { hash }), writes: () => requests.filter(r => r.method === 'PUT') }
}

test('the icon beside the title copies the name that clients send', async t => {
  const { page } = await openPage(t, ({ path }, directory) => path.endsWith('/channels')
    ? { ...directory, model_clients: { alias: { ...directory.model_clients.alias, model: 'team/alias' } } } : undefined)
  const copied = []
  Object.defineProperty(navigator, 'clipboard', { value: { writeText: value => copied.push(value) }, configurable: true })
  t.after(() => { delete navigator.clipboard })
  const icon = page.by('data-copy-name', 'team/alias')
  assert.equal(icon.parentNode.tags('h1')[0].textContent, 'alias')
  await icon.click()
  assert.deepEqual(copied, ['team/alias'])
})

test('#639 a failed read after a conflict keeps the draft, locked, until the settings are read again', async t => {
  let channels
  const { page, row, writes } = await openPage(t, ({ method, path }) => method === 'PUT' ? failure(409, 'conflict')
    : path.endsWith('/channels') ? channels : undefined)
  await row(owner.id).by('data-edit-supplier', '').click()
  const form = page.by('data-supplier-settings', '')
  await form.all(n => n.name === 'upstream_model')[0].input('my/model')
  channels = failure(503, 'channels-down')
  await form.emit('submit')
  assert.ok(page.by('data-supplier-settings', '') === form)
  assert.equal(form.all(n => n.name === 'upstream_model')[0].value, 'my/model')
  const review = form.by('data-draft-review', 'unread')
  assert.match(review.textContent, /could not be read/)
  // The page shows the error once, and offers no other write on the old data.
  assert.equal(page.textContent.match(/channels-down/g).length, 1)
  const writers = [['data-rename', page], ['data-open-add', page], ['data-edit-supplier', row(other.id)]].map(([name, at]) => at.by(name, ''))
  assert.deepEqual(writers.map(n => n.disabled), [true, true, true])
  assert.ok(document.activeElement === review)
  await form.emit('submit')
  assert.equal(writes().length, 1)
  const newer = twoFormats.map(r => ({ ...r, revision: 19 }))
  channels = { ...rowDirectory, channels: newer, model_summaries: { alias: rowModel.s } }
  await form.button('Try again').click()
  assert.deepEqual(writers.map(n => n.disabled), [false, false, false])
  await form.by('data-keep-draft', '').click()
  await form.emit('submit')
  assert.deepEqual(writes()[1].body, { routes: refs.map(r => ({ ...r, revision: 19 })), settings: { upstream_model: 'my/model' } })
  // Without the draft the page is empty after a failed read, as before.
  channels = failure(503, 'channels-down')
  await page.button('Try again').click()
  assert.ok(row(owner.id))
  await form.by('data-discard-draft', '').click()
  assert.ok(!row(owner.id))
})

test('#639 the draft of the group access stays when the address no longer asks for it', async t => {
  const { page, show } = await openPage(t, ({ path }) => path.includes('/model-access/') ? { revision: 9, groups: ['design'], inherited_groups: [] } : undefined)
  await page.tags('input').filter(n => n.type === 'checkbox')[1].click()
  assert.equal(page.by('data-save-groups', '').disabled, false)
  await show('#models?model=alias')
  assert.equal(page.by('data-save-groups', '').disabled, false)
})

test('#639 the last provider cannot be removed before the fixed names are known, and each question reads them again', async t => {
  const own = twoFormats.slice(0, 2)
  const named = name => ({ slots: [{ name, primary_model: 'alias', revision: 1 }] })
  let release
  const { slotReads, row } = await supplierList(t, () => ({ ok: true }), {
    d: { ...rowDirectory, channels: own, suppliers: suppliers.slice(1) }, model: { ...rowModel, routes: own },
    slots: n => n === 2 ? named('tollarch/read-2') : new Promise(done => { release = done }),
  })
  const remove = () => row(owner.id).button('Remove from this provider')
  await row(owner.id).by('data-remove', '').click()
  await settle()
  assert.match(row(owner.id).textContent, /Checking which fixed model names/)
  assert.equal(remove().disabled, true)
  await act(async () => release(failure(503, 'slots-down')))
  await settle()
  assert.match(row(owner.id).textContent, /Could not check which fixed model names.*slots-down/)
  assert.equal(remove().disabled, true)
  await row(owner.id).button('Try again').click()
  await settle()
  assert.match(row(owner.id).by('data-fixed-names', '').textContent, /tollarch\/read-2/)
  assert.equal(remove().disabled, false)
  await row(owner.id).by('data-cancel', '').click()
  await row(owner.id).by('data-remove', '').click()
  await settle()
  assert.equal(slotReads.length, 3)
  assert.equal(remove().disabled, true) // the earlier answer does not count
  await act(async () => release(named('tollarch/read-3')))
  await settle()
  assert.match(row(owner.id).by('data-fixed-names', '').textContent, /tollarch\/read-3/)
})

const official = { list: { id: 'zhipuai', name: 'Zhipu AI' }, model: 'glm-9', price: { currency: 'USD', input: 2, output: 8, source: 'official' } }

test('#639 a price that nobody can remove any more is not removed after a review', async t => {
  const { page, requests, row, show } = await supplierList(t, () => ({ ok: true }), priceList(price, { own_price: true }))
  await row(other.id).by('data-edit-supplier', '').click()
  const form = page.tags('form')[0]
  await form.all(n => n.name === 'upstream_model')[0].input('my/model')
  await form.by('data-reset-price', '').click()
  assert.ok(document.activeElement === form.button('Undo removal'))
  await form.button('Undo removal').click()
  assert.ok(document.activeElement === form.by('data-reset-price', ''))
  await form.by('data-reset-price', '').click()
  const next = priceList(official.price, { official_price: official, official_offers: [official] })
  const routes = twoFormats.map(r => ({ ...r, revision: 19 }))
  await show({ d: { ...next.d, channels: routes }, model: { ...next.model, routes } })
  assert.ok(document.activeElement === form.by('data-draft-review', 'newer'))
  await form.by('data-keep-draft', '').click()
  assert.ok(document.activeElement === form)
  assert.doesNotMatch(form.textContent, /Save to remove this price/)
  await form.emit('submit')
  assert.deepEqual(requests[0].body.settings, { upstream_model: 'my/model' })
})

test('#639 "No price" stays chosen and shown when the provider model changes', async t => {
  const { page, requests, row } = await supplierList(t, () => ({ ok: true }), priceList(price, { own_price: true, official_offers: [official] }))
  await row(other.id).by('data-edit-supplier', '').click()
  const form = page.tags('form')[0]
  await form.all(n => n.type === 'radio').at(-1).click()
  await form.all(n => n.name === 'upstream_model')[0].input('my/model')
  assert.match(form.textContent, /Save to remove this price/)
  await form.button('Undo removal').click()
  assert.doesNotMatch(form.textContent, /Save to remove this price/)
  assert.ok(document.activeElement === form)
  await form.all(n => n.name === 'upstream_model')[0].input('other/model')
  await form.all(n => n.type === 'radio').at(-1).click()
  await form.all(n => n.name === 'upstream_model')[0].input('my/model')
  await form.emit('submit')
  assert.deepEqual(requests[0].body.settings, { upstream_model: 'my/model', clear_rate_card: true })
})

test('#639 the menu cannot replace open settings and their draft', async t => {
  const { row } = await supplierList(t, () => ({}))
  const items = ['data-features', 'data-remove', 'data-switch'].map(name => row(owner.id).all(n => n.attrs.has(name))[0])
  assert.deepEqual(items.map(n => n.disabled), [false, false, false])
  await row(owner.id).by('data-edit-supplier', '').click()
  assert.deepEqual(items.map(n => n.disabled), [true, true, true])
})

test('#639 the saved settings of a model with input only name no output price', async t => {
  const { page, row, show } = await supplierList(t, () => ({}))
  await row(owner.id).by('data-edit-supplier', '').click()
  const stats = Object.fromEntries(twoFormats.map(r => [r.id, { requests: 1, price: { ...price, input: .02, output: 0 } }]))
  const routes = twoFormats.map(r => ({ ...r, revision: 19 }))
  await show({ d: { ...rowDirectory, channels: routes, route_stats: stats, model_summaries: { alias: { ...rowModel.s, model_type: 'embedding' } } }, model: { ...rowModel, routes } })
  const latest = page.by('data-latest', '').textContent
  assert.match(latest, /\$0\.02/)
  assert.doesNotMatch(latest, /\/ \$0\.00/)
})

test('#639 the question before a removal does not use the fixed names that another page has read', async t => {
  const { ConfirmRemoval } = await load('pages/models/removal-warning.tsx')
  const { SessionContext, usePortal, useSessionReads } = await load('lib/portal.ts')
  let reads = 0
  network(t, () => ({ slots: [{ name: 'tollarch/read-' + ++reads, primary_model: 'alias', revision: 1 }] }))
  const me = { principal: { user: 'admin', admin: true } }
  const Other = () => usePortal('/admin/api/slots').data?.slots[0].name ?? null
  const Page = ({ ask }) => h(SessionContext.Provider, { value: useSessionReads(me) }, h('p', { id: 'other' }, h(Other)),
    ask && h(ConfirmRemoval, { model: 'alias', provider: 'Lab', others: false, busy: false, run() {}, cancel() {} }))
  const page = await mount(t, Page)
  assert.equal(page.by('id', 'other').textContent, 'tollarch/read-1')
  await page.render(Page, { ask: true })
  await settle()
  assert.match(page.by('data-fixed-names', '').textContent, /tollarch\/read-2/)
})

test('#639 a person who signed in with a key can remove the last provider and stays signed in', async t => {
  const { setPortalKey } = await load('lib/portal.ts')
  setPortalKey('private-marker')
  t.after(() => setPortalKey(''))
  const own = twoFormats.slice(0, 2)
  const { row, requests, slotReads } = await supplierList(t, () => ({ ok: true }), {
    d: { ...rowDirectory, channels: own, suppliers: suppliers.slice(1) }, model: { ...rowModel, routes: own } })
  await row(owner.id).by('data-remove', '').click()
  await settle()
  assert.equal(slotReads.length, 0)
  const question = row(owner.id).by('data-confirm', '')
  assert.match(question.textContent, /signed in with a key/)
  assert.doesNotMatch(question.textContent, /Try again|Checking/)
  await question.button('Remove from this provider').click()
  assert.equal(requests[0].path, '/admin/api/channels/archive')
})

test('#639 a provider without a known account does not count as another provider', async t => {
  const { row, slotReads } = await supplierList(t, () => ({ ok: true }), {
    d: { ...rowDirectory, channel_status: { ...rowDirectory.channel_status, 'b-chat': { state: 'ready' } } } })
  await row(owner.id).by('data-remove', '').click()
  await settle()
  assert.equal(slotReads.length, 1)
})

// Opens the settings of the other provider, edits them, lets somebody else save, and keeps the draft.
async function keptOver(t, first, edit, second) {
  const ui = await supplierList(t, () => ({ ok: true }), first)
  await ui.row(other.id).by('data-edit-supplier', '').click()
  const form = ui.page.tags('form')[0]
  const field = name => form.all(n => n.name === name)[0]
  await edit({ form, field })
  const routes = twoFormats.map(r => ({ ...r, revision: 19 }))
  await ui.show({ d: { ...second.d, channels: routes }, model: { ...second.model, routes } })
  await form.by('data-keep-draft', '').click()
  return { ...ui, form, field }
}
const withOffer = { official_offers: [official] }

test('#639 kept settings never carry an amount into another currency', async t => {
  const { form, field, requests } = await keptOver(t, priceList(cny, { own_price: true }), async ({ field }) => {
    await field('input').input('14')
    await field('upstream_model').input('my/model')
  }, priceList({ ...price, input: 2, output: 4 }, { own_price: true }))
  assert.equal(field('input').value, '2')
  assert.match(form.by('data-new-currency', '').textContent, /from CNY to USD/)
  await form.emit('submit')
  assert.deepEqual(requests[0].body.settings, { upstream_model: 'my/model' })
})

test('#639 an edited own price stays visible and is saved after somebody chose an official one', async t => {
  const { form, field, requests } = await keptOver(t, priceList(price, { own_price: true, ...withOffer }), ({ field }) => field('input').input('14'),
    priceList(official.price, { official_price: official, ...withOffer }))
  // The other amounts stay those of the own price too: no mixture of two prices.
  assert.deepEqual(['input', 'output', 'cacheRead', 'cacheWrite'].map(name => field(name).value), ['14', '10', '0.125', '0'])
  await form.emit('submit')
  const { currency, input_microdollars_per_1m: input, output_microdollars_per_1m: output, cache_read_microdollars_per_1m: read, cache_write_microdollars_per_1m: write } = requests[0].body.settings.rate_card
  assert.deepEqual([currency, input, output, read, write], ['USD', 14e6, 10e6, .125e6, 0])
})

test('#639 an edited own price is not mixed with the price that applies after somebody removed it', async t => {
  const { field } = await keptOver(t, priceList(price, { own_price: true }), ({ field }) => field('input').input('14'),
    priceList({ currency: 'USD', input: 2, output: 4, source: 'catalog' }, { own_price: false }))
  assert.deepEqual(['input', 'output', 'cacheRead', 'cacheWrite'].map(name => field(name).value), ['14', '10', '0.125', '0'])
})

for (const [name, edit] of [
  ['"No price"', ({ form }) => form.all(n => n.type === 'radio').at(-1).click()],
  ['an emptied price', async ({ field }) => { for (const key of ['input', 'output']) await field(key).input('') }],
]) test('#639 ' + name + ' for an own price does not remove the official one chosen meanwhile', async t => {
  const { page, form, requests } = await keptOver(t, priceList(price, { own_price: true, ...withOffer }), edit,
    priceList(official.price, { official_price: official, ...withOffer }))
  assert.equal(form.all(n => n.type === 'radio')[0].checked, true)
  await form.emit('submit')
  assert.equal(requests.length, 0)
  assert.equal(page.tags('form').length, 0)
})

test('#619 single-row binding editor prompts before discarding unsaved edits and keeps at most one solid Save button', async t => {
  const { page, row } = await supplierList(t, () => ({ ok: true }))
  // Clean switch moves directly to the second row with only one Save button.
  await row(owner.id).by('data-edit-supplier', '').click()
  assert.equal(page.all(n => n.attrs.has('data-save-supplier')).length, 1)
  await row(other.id).by('data-edit-supplier', '').click()
  assert.equal(page.all(n => n.attrs.has('data-save-supplier')).length, 1)
  assert.equal(row(owner.id).all(n => n.attrs.has('data-supplier-settings')).length, 0)
  assert.equal(row(other.id).all(n => n.attrs.has('data-supplier-settings')).length, 1)

  // Dirty switch asks before discarding and preserves the draft when cancelled.
  const field = () => row(other.id).tags('input').find(i => i.name === 'upstream_model')
  await field().input('unsaved-peer-model')
  await row(owner.id).by('data-edit-supplier', '').click()
  assert.equal(row(owner.id).all(n => n.getAttribute('data-testid') === 'confirm-switch-editor').length, 1)
  assert.equal(row(other.id).all(n => n.attrs.has('data-supplier-settings')).length, 1)
  assert.equal(field().value, 'unsaved-peer-model')

  // Cancelling keeps the current draft intact.
  await row(owner.id).by('data-cancel', '').click()
  assert.equal(row(owner.id).all(n => n.getAttribute('data-testid') === 'confirm-switch-editor').length, 0)
  assert.equal(field().value, 'unsaved-peer-model')

  // Confirming switches to the target row and keeps a single solid Save button.
  await row(owner.id).by('data-edit-supplier', '').click()
  await row(owner.id).by('data-testid', 'confirm-switch-editor').click()
  assert.equal(row(owner.id).all(n => n.attrs.has('data-supplier-settings')).length, 1)
  assert.equal(row(other.id).all(n => n.attrs.has('data-supplier-settings')).length, 0)
  assert.equal(page.all(n => n.attrs.has('data-save-supplier')).length, 1)
})

test('#619 saving and discarding return the focus to Settings once it can take it', async t => {
  const settings = ui => ui.row(other.id).by('data-edit-supplier', '')
  const open = async ui => {
    await settings(ui).click()
    const form = ui.row(other.id).tags('form')[0]
    await form.tags('input').find(i => i.name === 'upstream_model').input('new-model')
    return form
  }
  const ui = await supplierList(t, () => ({ ok: true }))
  await (await open(ui)).emit('submit')
  assert.equal(ui.row(other.id).tags('form').length, 0)
  assert.ok(document.activeElement === settings(ui), 'after a save')

  await open(ui)
  await settings(ui).click()
  document.activeElement = null
  await ui.row(other.id).by('data-testid', 'confirm-switch-editor').click()
  assert.equal(ui.row(other.id).tags('form').length, 0)
  assert.ok(document.activeElement === settings(ui), 'after Discard and close')
})

test('#619 a slow save leaves the focus with someone who moved on', async t => {
  let release
  const { page, row } = await supplierList(t, () => new Promise(done => { release = () => done({ ok: true }) }))
  await row(other.id).by('data-edit-supplier', '').click()
  const form = row(other.id).tags('form')[0]
  await form.tags('input').find(i => i.name === 'upstream_model').input('new-model')
  await form.emit('submit')
  const elsewhere = row(owner.id).by('data-test-supplier', '')
  elsewhere.focus()
  await act(async () => { release(); await new Promise(r => setTimeout(r, 20)) })
  assert.equal(page.tags('form').length, 0)
  assert.ok(document.activeElement === elsewhere)
})

test('#619 a factor in the price in use is shown once beside prices to choose from', async t => {
  const priced = { ...official.price, cost_factor_bps: 8000 }
  const ui = await supplierList(t, () => ({ ok: true }), priceList({ ...priced, list: official.list }, {
    official_price: { ...official, price: priced }, official_offers: [{ ...official, price: priced }],
  }))
  await ui.row(other.id).by('data-edit-supplier', '').click()
  const editor = ui.row(other.id).by('data-supplier-settings', '')
  assert.ok(editor.tags('input').some(i => i.type === 'radio'), 'the choice of prices is shown')
  assert.equal(editor.by('data-price-chain', '').textContent.match(/0\.80/g)?.length, 1)
  assert.equal(editor.textContent.match(/multiplier of this provider/g)?.length, 1)
  assert.equal(editor.all(n => n.getAttribute('href')?.includes('?edit=1')).length, 1)
})

test('#619 the question before a switch tells two rows of one provider apart', async () => {
  const { rowName } = await load('pages/models/suppliers.ts')
  assert.equal(rowName({ name: 'Acme' }), 'Acme')
  assert.equal(rowName({ name: 'Acme', detail: 'small-model' }), 'Acme (small-model)')
})

test('#619 test action hierarchy separates collapsed Test, active Test draft, and menu Test features', async t => {
  const { row } = await supplierList(t, () => ({ ok: true }))
  // Collapsed row exposes saved-route Test and keeps Test features in the overflow menu.
  assert.equal(row(owner.id).all(n => n.attrs.has('data-test-supplier')).length, 1)
  assert.equal(row(owner.id).all(n => n.attrs.has('data-features')).length, 1)
  assert.equal(row(owner.id).all(n => n.attrs.has('data-test-draft')).length, 0)

  // Editing hides collapsed Test and gives Test draft the only outline beside the solid Save.
  await row(owner.id).by('data-edit-supplier', '').click()
  assert.equal(row(owner.id).all(n => n.attrs.has('data-test-supplier')).length, 0)
  assert.equal(row(owner.id).by('data-save-supplier', '').getAttribute('data-variant'), 'default')
  assert.equal(row(owner.id).by('data-test-draft', '').getAttribute('data-variant'), 'outline')
  assert.equal(row(owner.id).all(n => n.attrs.has('data-features')).length, 1)
})

test('#619 effective price trace reflects backend source layer and factor without duplication', async t => {
  const priced = priceList({ currency: 'USD', source: 'rate_card', input: 3, output: 15 }, {
    own_price: true,
    official_offers: [{ ...official, price: { ...official.price, cost_factor_bps: 8000 } }],
    price_without_own: { currency: 'USD', source: 'base_model', base_model: 'gpt-4o', input: 2, output: 10 },
  })
  const ui = await supplierList(t, () => ({ ok: true }), priced)
  await ui.row(other.id).by('data-edit-supplier', '').click()
  const trace = ui.row(other.id).by('data-price-chain', '')
  assert.equal(trace.getAttribute('data-price-layer'), 'own')
  assert.match(trace.textContent, /Custom price/)
  assert.doesNotMatch(trace.textContent, /Custom price · Custom/)
  // The gateway charges a stated price as it is; the factor concerns only the maker's prices to choose from.
  assert.doesNotMatch(trace.textContent, /0\.80/)
  assert.match(ui.row(other.id).by('data-supplier-settings', '').textContent, /0\.80/)
  assert.doesNotMatch(trace.textContent, /\$3(\.0+)?/)
  assert.doesNotMatch(trace.textContent, /If removed/)
  // Change factor link appears only once inside the editor.
  assert.equal(ui.row(other.id).by('data-supplier-settings', '').all(n => n.attrs.has('href') && n.getAttribute('href').includes('?edit=1')).length, 1)
})

test('#619 effective price trace shows unpriced when backend marks unpriced', async t => {
  const unpriced = priceList(null, { unpriced: true, unpriced_effect: 'refused' }, 'refused')
  const ui = await supplierList(t, () => ({ ok: true }), unpriced)
  await ui.row(other.id).by('data-edit-supplier', '').click()
  const trace = ui.row(other.id).by('data-price-chain', '')
  assert.equal(trace.getAttribute('data-price-layer'), 'unpriced')
  assert.match(trace.textContent, /Unpriced/)
  assert.doesNotMatch(trace.textContent, /\$0(\.0+)?/)
})

test('#619 effective price trace shows unknown when incomplete without backend unpriced flag', async t => {
  const unknown = priceList(null, { unpriced: false })
  const ui = await supplierList(t, () => ({ ok: true }), unknown)
  await ui.row(other.id).by('data-edit-supplier', '').click()
  const trace = ui.row(other.id).by('data-price-chain', '')
  assert.equal(trace.getAttribute('data-price-layer'), 'unknown')
  assert.match(trace.textContent, /Unknown/)
  assert.doesNotMatch(trace.textContent, /Unpriced/)
})

test('#619 effective price trace reports differing protocol prices', async t => {
  const differStats = { ...rowDirectory.route_stats, 'a-resp': { requests: 1, price: { ...price, input: 9 } } }
  const ui = await supplierList(t, () => ({ ok: true }), { d: { ...rowDirectory, route_stats: differStats } })
  await ui.row(owner.id).by('data-edit-supplier', '').click()
  const trace = ui.row(owner.id).by('data-price-chain', '')
  assert.equal(trace.getAttribute('data-price-layer'), 'differ')
  assert.match(trace.textContent, /Prices differ/)
})

test('#619 ProviderModel combobox accepts custom IDs and keeps Escape inside the popover', async t => {
  const { useState } = require('../web/node_modules/react')
  const { ProviderModelCombobox } = await load('pages/models/provider-model-combobox.tsx')
  const account = {
    ...accounts[0],
    sync_state: { upstream: [{ id: 'gpt-4o', status: 'active' }, { id: 'gpt-4.1', status: 'active' }, { id: 'absent', status: 'unchecked' }] },
  }
  function Harness() {
    const [val, setVal] = useState('gpt-4o')
    return h(ProviderModelCombobox, { account, value: val, onChange: setVal })
  }
  const page = await mount(t, Harness)
  const input = page.tags('input')[0]
  assert.equal(input.getAttribute('role'), 'combobox')
  assert.equal(input.getAttribute('aria-expanded'), 'false')

  // Opening via toggle shows catalog options.
  await page.by('data-model-picker-toggle', '').click()
  assert.equal(input.getAttribute('aria-expanded'), 'true')
  assert.equal(page.all(n => n.getAttribute('role') === 'option').length, 2)

  // Typing a custom ID outside the catalog updates the value and shows custom hint.
  await input.input('my-custom-endpoint-id')
  assert.equal(input.value, 'my-custom-endpoint-id')
  assert.equal(page.all(n => n.getAttribute('role') === 'option').length, 0)
  assert.equal(page.all(n => n.attrs.has('data-custom-model-hint')).length, 1)

  // Escape closes popover without propagating and keeps focus on input.
  let stopped = false
  await input.emit('keydown', { key: 'Escape', preventDefault() {}, stopPropagation() { stopped = true } })
  assert.equal(stopped, true)
  assert.equal(input.getAttribute('aria-expanded'), 'false')
})

test('#619 combobox dismissal does not steal focus back and Tab closes popover without blocking default', async t => {
  const { useState } = require('../web/node_modules/react')
  const { ProviderModelCombobox } = await load('pages/models/provider-model-combobox.tsx')
  const account = {
    ...accounts[0],
    sync_state: { upstream: [{ id: 'abc-model', status: 'active' }] },
  }
  function Harness() {
    const [val, setVal] = useState('')
    return h('div', null,
      h(ProviderModelCombobox, { account, value: val, onChange: setVal }),
      h('input', { name: 'price_target', 'data-price-target': '' }))
  }
  const page = await mount(t, Harness)
  const modelInput = page.tags('input').find(i => i.name === 'upstream_model')
  const priceInput = page.by('data-price-target', '')
  await modelInput.input('abc')
  assert.equal(modelInput.getAttribute('aria-expanded'), 'true')
  // Move focus to price input and dismiss popover with Tab (must not preventDefault or steal focus back).
  priceInput.focus()
  let tabPrevented = false
  await modelInput.emit('keydown', { key: 'Tab', preventDefault() { tabPrevented = true }, stopPropagation() {} })
  assert.equal(tabPrevented, false)
  assert.equal(modelInput.getAttribute('aria-expanded'), 'false')
  assert.equal(document.activeElement === priceInput, true, 'expected focus to remain on price input')
})

test('#619 combobox Enter while open prevents form submit and picks active option or closes', async t => {
  const { useState } = require('../web/node_modules/react')
  const { ProviderModelCombobox } = await load('pages/models/provider-model-combobox.tsx')
  const account = {
    ...accounts[0],
    sync_state: { upstream: [{ id: 'gpt-4o', status: 'active' }, { id: 'gpt-4.1', status: 'active' }] },
  }
  let submitted = 0
  function Harness() {
    const [val, setVal] = useState('gpt-')
    return h('form', { onSubmit: e => { e.preventDefault(); submitted++ } },
      h(ProviderModelCombobox, { account, value: val, onChange: setVal }))
  }
  const page = await mount(t, Harness)
  const input = page.tags('input')[0]
  await input.input('gpt-4')
  assert.equal(input.getAttribute('aria-expanded'), 'true')

  // Pressing Enter with no active option prevents submit and only closes popover.
  let prevented = false
  await input.emit('keydown', { key: 'Enter', preventDefault() { prevented = true }, stopPropagation() {} })
  assert.equal(prevented, true)
  assert.equal(submitted, 0)
  assert.equal(input.getAttribute('aria-expanded'), 'false')
  assert.equal(input.value, 'gpt-4')

  // ArrowDown opens and highlights first option; Enter picks it without submitting.
  await input.emit('keydown', { key: 'ArrowDown', preventDefault() {}, stopPropagation() {} })
  assert.equal(input.getAttribute('aria-expanded'), 'true')
  let preventedPick = false
  await input.emit('keydown', { key: 'Enter', preventDefault() { preventedPick = true }, stopPropagation() {} })
  assert.equal(preventedPick, true)
  assert.equal(submitted, 0)
  assert.equal(input.value, 'gpt-4o')
  assert.equal(input.getAttribute('aria-expanded'), 'false')
})

test('#619 upstream_model rename during 409 refresh keeps open draft and conflict review', async t => {
  const { page, row, show } = await supplierList(t, () => failure(409, 'conflict-rename'))
  await row(owner.id).by('data-edit-supplier', '').click()
  const field = () => page.tags('input').find(i => i.name === 'upstream_model')
  await field().input('my-unsaved-model')
  await page.tags('form')[0].emit('submit')

  // Another admin renames upstream_model and bumps revision on the same route IDs.
  const renamedRoutes = twoFormats.map(r => r.id.startsWith('a-') ? { ...r, upstream_model: 'lab/renamed-model', revision: r.revision + 5 } : r)
  const renamedSuppliers = [suppliers[0], { ...suppliers[1], upstream_model: 'lab/renamed-model' }]
  await show({
    d: { ...rowDirectory, channels: renamedRoutes, suppliers: renamedSuppliers },
    model: { ...rowModel, routes: renamedRoutes },
  })
  // Editor must stay open with draft intact and DraftReview visible.
  assert.equal(page.tags('form').length, 1)
  assert.equal(field().value, 'my-unsaved-model')
  assert.ok(page.by('data-keep-draft', ''))
})

test('#619 late save response from row A does not close row B and busy blocks switching', async t => {
  let resolveSave
  const { page, row } = await supplierList(t, req => req.method === 'PUT' ? new Promise(r => { resolveSave = r }) : { ok: true })
  await row(owner.id).by('data-edit-supplier', '').click()
  const field = () => row(owner.id).tags('input').find(i => i.name === 'upstream_model')
  await field().input('edited-owner')
  await row(owner.id).tags('form')[0].emit('submit')

  // While save is in flight, switching to row B is disabled.
  assert.equal(row(other.id).by('data-edit-supplier', '').disabled, true)
  assert.equal(row(other.id).all(n => n.attrs.has('data-supplier-settings')).length, 0)

  await act(async () => resolveSave({ ok: true }))
  assert.equal(page.tags('form').length, 0)
  // Row B can now be opened cleanly.
  assert.equal(row(other.id).by('data-edit-supplier', '').disabled, false)
  await row(other.id).by('data-edit-supplier', '').click()
  assert.equal(row(other.id).all(n => n.attrs.has('data-supplier-settings')).length, 1)
})

test('#619 useBindingEditor close scoped by row key ignores late close from another row', async t => {
  const { useBindingEditor } = await load('pages/models/binding-editor.ts')
  let editor
  function Harness() {
    editor = useBindingEditor()
    return null
  }
  await mount(t, Harness)
  await act(async () => editor.requestOpen('["a"]', 'settings'))
  assert.equal(editor.active?.key, '["a"]')
  await act(async () => editor.requestOpen('["b"]', 'settings'))
  assert.equal(editor.active?.key, '["b"]')
  // A stale close callback from row A must NOT close row B.
  let closed = true
  await act(async () => { closed = editor.close('["a"]') })
  assert.equal(closed, false)
  assert.equal(editor.active?.key, '["b"]')
  await act(async () => { closed = editor.close('["b"]') })
  assert.equal(closed, true)
  assert.equal(editor.active, null)
})

test('#619 dirty same-row Settings prompts before closing while Cancel closes directly', async t => {
  const { page, row } = await supplierList(t, () => ({ ok: true }))
  await row(owner.id).by('data-edit-supplier', '').click()
  await row(owner.id).tags('input').find(i => i.name === 'upstream_model').input('dirty-model')

  // Clicking same row's Settings asks before discarding & closing.
  await row(owner.id).by('data-edit-supplier', '').click()
  assert.equal(row(owner.id).all(n => n.getAttribute('data-testid') === 'confirm-switch-editor').length, 1)
  assert.equal(row(owner.id).all(n => n.attrs.has('data-supplier-settings')).length, 1)

  // Cancelling the prompt keeps editor open and returns focus to Settings button.
  await row(owner.id).by('data-cancel', '').click()
  assert.equal(row(owner.id).all(n => n.getAttribute('data-testid') === 'confirm-switch-editor').length, 0)
  assert.equal(document.activeElement, row(owner.id).by('data-edit-supplier', ''))

  // Explicit Cancel button inside form closes directly without prompt.
  await row(owner.id).by('data-supplier-settings', '').button('Cancel').click()
  assert.equal(page.tags('form').length, 0)
})

test('#619 switch prompt Cancel restores focus, Discard focuses new editor, and hides other confirms', async t => {
  const { page, row } = await supplierList(t, () => ({ ok: true }))
  await row(owner.id).by('data-edit-supplier', '').click()
  await row(owner.id).tags('input').find(i => i.name === 'upstream_model').input('dirty-owner')

  // Trigger switch prompt on peer row.
  await row(other.id).by('data-edit-supplier', '').click()
  assert.equal(row(other.id).all(n => n.getAttribute('data-testid') === 'confirm-switch-editor').length, 1)

  // Cancel returns focus to the button that triggered the switch.
  await row(other.id).by('data-cancel', '').click()
  assert.equal(document.activeElement, row(other.id).by('data-edit-supplier', ''))

  // Confirming switches and moves focus into the newly opened editor form.
  await row(other.id).by('data-edit-supplier', '').click()
  await row(other.id).by('data-testid', 'confirm-switch-editor').click()
  assert.equal(row(other.id).all(n => n.attrs.has('data-supplier-settings')).length, 1)
  assert.equal(document.activeElement, row(other.id).by('data-supplier-settings', ''))
  assert.equal(page.all(n => n.attrs.has('data-save-supplier')).length, 1)
})

test('#675 a closed rename only refreshes after success', async t => {
  const reply = Promise.withResolvers()
  const { page, done, name, form } = await renameForm(t, () => reply.promise)
  const before = window.location.href
  await name.input('next')
  await form.emit('submit')
  await page.render(() => null)
  await act(async () => reply.resolve({ ok: true }))
  assert.deepEqual(done, ['refresh'])
  assert.equal(window.location.href, before)
})

for (const fails of [false, true]) test('#675 conflict wins over a pending read, failure=' + fails, async t => {
  const { SessionContext, useSessionReads } = await load('lib/portal.ts')
  const { useModelSlots } = await load('pages/models/slots.tsx')
  const { RenameForm } = await load('pages/models/rename.tsx')
  const me = { principal: { user: 'admin', admin: true } }
  const reply = Promise.withResolvers(), read = Promise.withResolvers()
  let count = 0, reload
  const stale = { slots: [{ name: 'old', primary_model: 'alias', revision: 1 }] }
  const calls = network(t, r => r.method === 'POST' ? reply.promise : ++count === 1 ? stale : read.promise)
  function Form() {
    const slots = useModelSlots()
    reload = slots.reload
    return h(RenameForm, { model: rowModel, models: [rowModel], d: rowDirectory, groupNames: new Map(),
      slots: slots.list, slotsLoading: slots.loading, slotsError: slots.error, reloadSlots: slots.reload })
  }
  const page = await mount(t, () => h(SessionContext.Provider, { value: useSessionReads(me) }, h(Form)))
  const name = page.tags('input').find(i => i.name === 'name')
  await name.input('next')
  const submit = () => page.tags('form')[0].emit('submit')
  await submit()
  await act(async () => reload())
  await act(async () => reply.resolve(Response.json({ error: { code: 'fixed_names_changed', fixed_names: ['team/new'] } }, { status: 409 })))
  await act(async () => read.resolve(fails ? failure(503, 'down') : stale))
  assert.match(page.textContent, /Fixed model names changed/)
  assert.match(page.textContent, /team\/new/)
  assert.equal(name.value, 'next')
  await submit()
  assert.deepEqual(calls.filter(c => c.method === 'POST')[1].body.fixed_names, ['team/new'])
})

test('#675 useModelSlots reports a shared refresh even with a cached list', async t => {
  const { SessionContext, useSessionReads } = await load('lib/portal.ts')
  const { useModelSlots } = await load('pages/models/slots.tsx')
  const me = { principal: { user: 'admin', admin: true } }
  let slots, reads = 0
  const next = Promise.withResolvers()
  network(t, () => ++reads === 1 ? { slots: [] } : next.promise)
  function Form() { slots = useModelSlots(); return null }
  await mount(t, () => h(SessionContext.Provider, { value: useSessionReads(me) }, h(Form)))
  assert.equal(slots.loading, false)
  await act(async () => slots.reload())
  assert.deepEqual(slots.list, [])
  assert.equal(slots.loading, true)
  await act(async () => next.resolve({ slots: [] }))
  assert.equal(slots.loading, false)
})

// #125 item 3: the built-in default group is offered before anyone is in it.
const zeroGroups = [
  { name: 'selfhost', admin: false, member_count: 0 },
  { name: 'design', admin: false, member_count: 0 },
  { name: 'root', admin: true, member_count: 1 },
]

test('#125 the model page offers the default group with no members and saves it', async t => {
  let policy = { revision: 4, groups: ['design'], inherited_groups: [] }
  const { page, writes } = await openPage(t, (request, directory) => {
    if (request.path.endsWith('/channels')) return { ...directory, groups: zeroGroups }
    if (request.path === '/admin/api/model-access/alias') {
      if (request.method === 'PUT') policy = { groups: request.body.groups, inherited_groups: [], revision: request.body.revision + 1 }
      return policy
    }
  })
  const boxes = page.tags('input').filter(n => n.type === 'checkbox')
  assert.deepEqual(boxes.map(n => n.parentNode.textContent.trim()), ['Default group', 'Design', 'Root'])
  await page.by('data-group-picker-trigger', '').click()
  const listed = page.all(n => n.attrs.has('data-group-option')).map(n => [n.getAttribute('data-group-option'), n.textContent])
  assert.deepEqual(listed.map(([id]) => id), ['selfhost', 'design', 'root'])
  assert.match(listed[0][1], /Default group.*0 members/)
  await page.by('data-group-option', 'selfhost').click()
  assert.match(page.by('data-group-tag', 'selfhost').textContent, /Default group/)
  await page.by('data-save-groups', '').click()
  await settle()
  assert.deepEqual(writes().map(({ path, body }) => [path, body]), [
    ['/admin/api/model-access/alias', { groups: ['design', 'selfhost'], revision: 4 }],
  ])
  assert.match(page.textContent, /Saved/)
})

test('#125 the add model picker lists the default group and hides admin groups', async t => {
  const reply = { results: [{ public_model: 'lab:new-model', groups_status: 'applied', deployments: [] }] }
  const { page, requests } = await workspace(t, 'add', 'AddRoute', () => reply, {
    d: { ...rowDirectory, groups: zeroGroups }, model: undefined, accounts, initial: owner.id,
  })
  await page.by('data-group-picker-trigger', '').click()
  const listed = page.all(n => n.attrs.has('data-group-option')).map(n => [n.getAttribute('data-group-option'), n.textContent])
  assert.deepEqual(listed.map(([id]) => id), ['selfhost', 'design'])
  assert.match(listed[0][1], /Default group.*0 members/)
  await page.by('data-group-option', 'selfhost').click()
  assert.match(page.by('data-group-tag', 'selfhost').textContent, /Default group/)
  const upstream = page.tags('input').find(i => i.name === 'upstream_model')
  await upstream.input('lab/new-model')
  await page.tags('form')[0].emit('submit')
  await settle()
  const publish = requests.find(r => r.path.endsWith('/publish'))
  assert.ok(publish, 'publish request')
  assert.deepEqual(publish.body, { revision: 7, groups: ['selfhost'], models: [{ upstream_model: 'lab/new-model', public_model: 'lab:new-model' }] })
})

test('#125 the models list offers the default group in its group filter', async t => {
  const { default: Models } = await load('pages/models.tsx')
  const directory = { ...rowDirectory, groups: zeroGroups, model_summaries: { alias: rowModel.s } }
  network(t, ({ path }) => path.endsWith('/channels') || path.includes('/channels?') ? directory
    : path.endsWith('/connections') ? { connections: accounts }
    : path.endsWith('/budget-pools') ? { pools: [] }
    : path.endsWith('/slots') ? { slots: [] }
    : failure(503, 'other'))
  const page = await mount(t, Models, { hash: '#models' })
  await settle()
  await page.by('data-filter', 'group').click()
  const listed = page.tags('button').filter(n => n.attrs.has('data-value') && n.attrs.has('aria-selected'))
    .map(n => [n.getAttribute('data-value'), n.textContent.trim()])
  assert.deepEqual(listed, [['selfhost', 'Default group'], ['design', 'Design']])
})

test('#125 the default group is named in the reader language', async t => {
  const { LOCALE_KEY } = await load('lib/prefs.ts')
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: key => key === LOCALE_KEY ? 'zh-CN' : null, setItem() {}, removeItem() {},
  } })
  t.after(() => previous ? Object.defineProperty(globalThis, 'localStorage', previous) : delete globalThis.localStorage)
  const { page } = await workspace(t, 'add', 'AddRoute', () => ({}), {
    d: { ...rowDirectory, groups: zeroGroups }, model: undefined, accounts, initial: owner.id,
  })
  await settle()
  await page.by('data-group-picker-trigger', '').click()
  const listed = page.all(n => n.attrs.has('data-group-option')).map(n => [n.getAttribute('data-group-option'), n.textContent])
  assert.deepEqual(listed.map(([id]) => id), ['selfhost', 'design'])
  assert.match(listed[0][1], /默认分组.*0 位成员/)
})
