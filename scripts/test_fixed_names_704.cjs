const { test } = require('node:test')
const assert = require('node:assert/strict')
const { load, mount, network, failure, settle, h } = require('./portal-react.cjs')

const path = '/admin/api/slots'
const original = { name: 'tollarch/coding', revision: 41, primary_model: 'old', fallback_models: ['new', 'extra'], review_supported: true }
const change = { name: original.name, revision: 41, primary_model: 'new', fallback_models: ['extra'] }
const target = model => ({ model, ready: true, exempt: false, groups: ['Research'], routes: [{
  id: 'private', name: 'West', ready: true, context: 64000,
  price: { input: model === 'old' ? 2 : 1, output: 6, source: 'rate_card', currency: 'USD' },
}] })
const chain = body => [body.primary_model, ...body.fallback_models].map(target)
const review = (body, allowed = true) => ({
  name: original.name, revision: body.revision, token: 'opaque-' + body.revision, allowed,
  reasons: allowed ? [] : ['tools'], current: chain(body.rollback ? change : original), proposed: chain(body),
  checks: { tools: allowed ? 'verified' : 'incompatible', streaming: 'unknown', context: 'verified', continuation: 'unused', access: 'verified' },
  max_input: 24000, traffic: { members: 8, services: 2, failures: 0, callers: [
    { name: 'Report bot', service: true, client: 'openai-sdk', requests: 28 },
    { name: 'Sam', service: false, client: 'codex', requests: 10, raw: 'old' },
  ] },
})
const by = (page, id) => page.by('data-testid', id)
const ack = (page, key) => by(page, 'slot-ack-' + key)
async function models(t, answer, edit = false, subscriptionModels) {
  const { SlotsPanel } = await load('pages/models/slots.tsx')
  const requests = network(t, answer)
  const models = ['old', 'new', 'extra'].map(key => ({ key, s: { status: 'ready', retired: key === 'old', successor_model: 'new' } }))
  const props = { models, slots: [original], subscriptionModels, loading: false, error: null, reload() {} }
  const page = await mount(t, SlotsPanel, props)
  await by(page, edit ? 'slot-edit-' + original.name : 'slot-upgrade-successor').click()
  return { page, requests, refresh: () => page.render(SlotsPanel, { ...props, turn: 1 }), writes: () => requests.filter(r => r.method === 'PUT').map(r => r.body) }
}

test('#704 an available successor incompatible with tools cannot replace a live name', async t => {
  const { page, requests } = await models(t, ({ body }) => review(body, false))
  assert.deepEqual(requests.map(r => [r.method, r.path, r.body]), [['POST', path + '/review', change]])
  const text = by(page, 'slot-binding-review').textContent
  for (const fact of ['8 members', '2 service accounts', 'Incompatible', 'tool calls', 'Unknown', 'Verified', 'Report bot',
    'Service account', 'OpenAI SDK', 'Codex', 'Sam', '$2.00', '$1.00', 'Research', 'West', '24,000']) assert.ok(text.includes(fact), fact)
  assert.match(text, /tool check failed/)
  assert.match(text, /old → new/)
  assert.doesNotMatch(page.textContent, /Add fixed model name/)
  assert.doesNotMatch(text, /opaque-|private/)
  assert.ok(!by(page, 'slot-confirm-bind'))
  await by(page, 'slot-cancel-bind').click()
  assert.equal(requests.length, 1)
})

test('#704 only the reviewed order is saved and rollback needs a new review of the previous order', async t => {
  let failed = false
  const { page, requests, writes, refresh } = await models(t, ({ body, method }) => {
    if (method === 'PUT') return { ...body, revision: body.revision + 1 }
    const result = review(body)
    if (failed) Object.assign(result.traffic, { failures: 1, last_failure: 'error/704' })
    return result
  })
  await ack(page, 'streaming').click()
  await by(page, 'slot-confirm-bind').click()
  assert.deepEqual(writes(), [{ ...change, review_token: 'opaque-41', acknowledged_checks: ['streaming'] }])
  const rollback = { name: original.name, revision: 42, primary_model: 'old', fallback_models: ['new', 'extra'], rollback: true }
  assert.deepEqual(requests.at(-1).body, rollback)
  assert.ok(!ack(page, 'streaming').checked)
  assert.ok(by(page, 'slot-confirm-rollback').disabled)
  await ack(page, 'streaming').click()
  assert.ok(!by(page, 'slot-confirm-rollback').disabled)
  failed = true
  await refresh()
  assert.ok(page.by('href', '/traces?id=error%2F704'))
  assert.ok(!ack(page, 'streaming').checked)
  assert.ok(by(page, 'slot-confirm-rollback').disabled)
  assert.equal(writes().length, 1)
  await ack(page, 'streaming').click()
  await by(page, 'slot-confirm-rollback').click()
  assert.deepEqual(writes()[1], { ...rollback, review_token: 'opaque-42', acknowledged_checks: ['streaming'] })
  assert.ok(!by(page, 'slot-confirm-rollback'))
})

test('#704 changing only fallback order still goes through review', async t => {
  const { page, requests, writes } = await models(t, ({ body }) => review(body), true)
  const editor = page.tags('details')[0]
  t.mock.method(editor, 'querySelectorAll', selector => editor.all(n => n.getAttribute('data-fallback') === selector.split('"')[1]))
  await page.by('data-fallback', 'down').click()
  await page.tags('form')[0].emit('submit')
  assert.equal(writes().length, 0)
  assert.doesNotMatch(page.textContent, /HTTP 400/)
  assert.deepEqual(requests[0].body, { ...change, primary_model: 'old', fallback_models: ['extra', 'new'] })
  assert.ok(by(page, 'slot-confirm-bind'))
})

test('#704 incomplete evidence and stale saves cannot be retried as an unreviewed write', async t => {
  let read = 0
  const { page, writes } = await models(t, ({ method, body }) => {
    if (method === 'PUT') return failure(409, 'stale-review')
    const result = review(body)
    if (!read++) result.proposed.reverse()
    return result
  })
  assert.ok(!by(page, 'slot-confirm-bind'))
  await page.button('Try again').click()
  await ack(page, 'streaming').click()
  await by(page, 'slot-confirm-bind').click()
  assert.match(page.textContent, /stale-review/)
  assert.ok(!by(page, 'slot-direct-save'))
  assert.ok(!by(page, 'slot-confirm-bind'))
  assert.equal(writes().length, 1)
})

test('#704 a successful provider test does not bypass the fixed name check or guarantee rollback', async t => {
  const { Results } = await load('pages/vendors/results.tsx')
  const requests = network(t, ({ path: url, method, body }) => {
    if (url.endsWith('/channels')) return { model_summaries: { new: { status: 'ready' } } }
    if (method === 'GET') return { slots: [original] }
    if (method === 'PUT') return { ...body, revision: 42 }
    const result = review(body)
    if (!body.rollback) return result
    result.proposed[0].ready = false
    return { ...result, allowed: false, reasons: ['unavailable', 'rollback_unverified'] }
  })
  const row = { public_model: 'new', upstream_model: 'new', groups_status: 'applied', groups: [], deployments: [{ status: 'enabled', protocol: 'chat' }] }
  const page = await mount(t, Results, { directory: { protocols: [] }, done() {}, reports: [{ name: 'Demo', results: [row] }] })
  await by(page, 'vendor-bind-slot-open-new').click()
  await by(page, 'slot-option-' + original.name).click()
  assert.equal(requests.at(-1).path, path + '/review')
  await ack(page, 'streaming').click()
  await by(page, 'slot-confirm-bind').click()
  assert.equal(requests.at(-1).body.rollback, true)
  assert.match(page.textContent, /Cannot restore/)
  assert.match(page.textContent, /old is unavailable.*new remains/)
  assert.ok(page.by('href', '/vendors'))
  assert.ok(!by(page, 'slot-confirm-rollback'))
  assert.deepEqual(requests.filter(r => r.method === 'PUT').map(r => r.body), [{ ...change, review_token: 'opaque-41', acknowledged_checks: ['streaming'] }])
})

test('#704 a late answer cannot replace a newer review or trigger a paid feature test', async t => {
  let answer
  const { page, requests } = await models(t, ({ body }) => {
    if (!answer) return new Promise(resolve => { answer = () => resolve(review(body)) })
    const result = review(body, false)
    result.checks.tools = 'unknown'
    return result
  })
  assert.ok(!by(page, 'slot-confirm-bind'))
  await by(page, 'slot-cancel-bind').click()
  assert.ok(requests[0].signal.aborted)
  await by(page, 'slot-upgrade-successor').click()
  answer()
  await settle()
  assert.ok(!by(page, 'slot-confirm-bind'))
  assert.match(page.textContent, /Tests may incur charges/)
  assert.doesNotMatch(page.textContent, /tool check failed/)
  assert.ok(page.by('href', '/models/new'))
  assert.deepEqual(requests.map(r => r.path), [path + '/review', path + '/review'])
})

test('#704 reopening the last change reads a fresh rollback decision for the current binding', async t => {
  const { SlotsPanel } = await load('pages/models/slots.tsx')
  const previous = { primary_model: 'old', fallback_models: ['new', 'extra'] }
  const slots = [{ ...change, review_supported: true, revision: 42, previous }]
  let blocked = true
  const requests = network(t, ({ body, method }) => {
    if (method === 'PUT') return { ...body, revision: 43 }
    const result = review(body)
    result.traffic.failures = 2
    return blocked ? { ...result, allowed: false, reasons: ['evidence', 'pending'] } : result
  })
  const page = await mount(t, SlotsPanel, { models: [], slots, loading: false, error: null, reload() {} })
  const rollback = { name: original.name, revision: 42, ...previous, rollback: true }
  await by(page, 'slot-last-change-' + original.name).click()
  assert.deepEqual(requests.map(r => [r.method, r.body]), [['POST', rollback]])
  assert.match(page.textContent, /30-day review window/)
  assert.match(page.textContent, /A request is still in progress/)
  assert.ok(!by(page, 'slot-confirm-rollback'))
  await by(page, 'slot-cancel-bind').click()
  blocked = false
  await by(page, 'slot-last-change-' + original.name).click()
  await ack(page, 'streaming').click()
  await by(page, 'slot-confirm-rollback').click()
  assert.deepEqual(requests.map(r => r.method), ['POST', 'POST', 'PUT'])
  assert.deepEqual(requests.at(-1).body, { ...rollback, review_token: 'opaque-42', acknowledged_checks: ['streaming'] })
})

test('#704 a subscription approval cannot follow a replaced name', async t => {
  const { page, writes } = await models(t, ({ body }) => {
    const result = review(body, false)
    result.checks.access = 'incompatible'
    result.checks.tools = 'verified'
    result.reasons = ['subscription']
    return result
  })
  const text = by(page, 'slot-binding-review').textContent
  assert.match(text, /subscription approval/i)
  assert.match(text, /keep the current/i)
  assert.ok(!by(page, 'slot-confirm-bind'))
  assert.deepEqual(writes(), [])
})

test('#704 rollback explains a missing approval even when the previous route is marked unavailable', async t => {
  const { SlotsPanel } = await load('pages/models/slots.tsx')
  const previous = { primary_model: 'old', fallback_models: ['new', 'extra'] }
  const slots = [{ ...change, review_supported: true, revision: 42, previous }]
  const requests = network(t, ({ body }) => {
    const result = review(body, false)
    result.checks.access = 'incompatible'
    result.checks.tools = 'verified'
    result.proposed[0].ready = false
    result.reasons = ['subscription', 'rollback_unverified']
    return result
  })
  const page = await mount(t, SlotsPanel, { models: [], slots, loading: false, error: null, reload() {} })
  await by(page, 'slot-last-change-' + original.name).click()
  assert.match(page.textContent, /subscription approval/i)
  assert.ok(!by(page, 'slot-confirm-rollback'))
  assert.deepEqual(requests.map(r => r.method), ['POST'])
})


test('#704 every unknown check needs its own acknowledgement, reset on reopening the same change', async t => {
  const names = ['access', 'tools', 'streaming', 'context', 'continuation']
  const { page, writes } = await models(t, ({ method, body }) => {
    if (method === 'PUT') return { ...body, revision: 42 }
    return { ...review(body), checks: Object.fromEntries(names.map(k => [k, 'unknown'])) }
  })
  const confirm = () => by(page, 'slot-confirm-bind')
  assert.match(page.textContent, /pinned to old.*HTTP 400/)
  assert.match(page.textContent, /Tests may incur charges/)
  assert.ok(confirm().disabled)
  assert.ok(!by(page, 'slot-direct-save'))
  for (const [i, label] of ['Caller access', 'Tool calls', 'Streaming', 'Context limit', 'Conversation continuation'].entries()) {
    const box = ack(page, names[i])
    assert.equal(box.closest('label').textContent.trim(), label)
    assert.equal(box.checked, false)
    assert.ok(confirm().disabled)
    await box.click()
  }
  assert.ok(!confirm().disabled)
  await ack(page, 'tools').click()
  assert.ok(confirm().disabled)
  await by(page, 'slot-cancel-bind').click()
  await by(page, 'slot-upgrade-successor').click()
  assert.ok(confirm().disabled)
  for (const k of names.toReversed()) {
    assert.ok(!ack(page, k).checked)
    await ack(page, k).click()
  }
  assert.deepEqual(writes(), [])
  await confirm().click()
  assert.deepEqual(writes(), [{ ...change, review_token: 'opaque-41', acknowledged_checks: names }])
})

test('#704 confirmed checks need no extra acknowledgement', async t => {
  const { page, writes } = await models(t, ({ method, body }) => {
    if (method === 'PUT') return { ...body, revision: 42 }
    const result = review(body)
    result.checks.streaming = 'verified'
    return result
  })
  assert.equal(by(page, 'slot-binding-review').tags('input').length, 0)
  await by(page, 'slot-confirm-bind').click()
  assert.deepEqual(writes(), [{ ...change, review_token: 'opaque-41' }])
})

test('#704 a direct edit is a separate warned action and never reuses a blocked review', async t => {
  const { page, writes, requests } = await models(t, ({ method, body }) =>
    method === 'PUT' ? { ...body, revision: 42 } : review(body, false), true, ['new'])
  const editor = page.tags('details')[0]
  t.mock.method(editor, 'querySelectorAll', selector => editor.all(n => n.getAttribute('data-fallback') === selector.split('"')[1]))
  assert.ok(!by(page, 'slot-direct-save'))
  await page.by('data-fallback', 'remove').click()
  await page.button('new').click()
  await page.tags('form')[0].emit('submit')
  assert.ok(!by(page, 'slot-confirm-bind'))
  assert.ok(!by(page, 'slot-direct-save'))
  assert.match(page.textContent, /tool check failed/)
  await by(page, 'slot-cancel-bind').click()
  const save = by(page, 'slot-direct-save')
  const direct = save.closest('details')
  assert.equal(direct.tags('summary')[0].textContent.trim(), 'Skip review')
  assert.match(direct.textContent, /access.*spending limits/)
  assert.match(direct.textContent, /Review the subscription again/)
  assert.match(direct.textContent, /pinned to old.*HTTP 400/)
  assert.deepEqual(writes(), [])
  await save.click()
  assert.deepEqual(requests.map(r => r.method), ['POST', 'PUT'])
  assert.deepEqual(writes(), [change])
})

test('#704 a newer check unknown to this editor cannot be silently omitted from a review', async t => {
  const { page, writes } = await models(t, ({ body }) => {
    const result = review(body)
    result.checks.new_feature = 'unknown'
    return result
  })
  assert.ok(!by(page, 'slot-confirm-bind'))
  assert.ok(!by(page, 'slot-direct-save'))
  assert.deepEqual(writes(), [])
})

for (const action of ['direct', 'reviewed']) {
  test('#704 a stale ' + action + ' save keeps the draft but needs review against the new target', async t => {
    const { SlotsPanel } = await load('pages/models/slots.tsx')
    const latest = { ...original, revision: 43, primary_model: 'other' }
    let reloads = 0
    const requests = network(t, ({ method, body }) => {
      if (method === 'PUT') return failure(409, 'stale-draft')
      const result = review(body)
      if (body.revision === latest.revision) result.current = chain(latest)
      return result
    })
    const props = { models: ['old', 'new', 'extra', 'other'].map(key => ({ key, s: { status: 'ready' } })),
      slots: [original], loading: false, error: null, reload: () => { reloads++ } }
    const page = await mount(t, SlotsPanel, props)
    await by(page, 'slot-edit-' + original.name).click()
    const editor = page.tags('details')[0]
    t.mock.method(editor, 'querySelectorAll', selector => editor.all(n => n.getAttribute('data-fallback') === selector.split('"')[1]))
    await page.by('data-fallback', 'remove').click()
    await page.button('new').click()
    if (action === 'direct') await by(page, 'slot-direct-save').click()
    else {
      await page.tags('form')[0].emit('submit')
      await ack(page, 'streaming').click()
      await by(page, 'slot-confirm-bind').click()
      assert.match(page.textContent, /stale-draft/)
      await page.button('Try again').click()
    }
    assert.equal(reloads, 1)
    await page.render(SlotsPanel, { ...props, loading: true })
    assert.ok(!by(page, 'slot-confirm-bind'))
    assert.ok(!by(page, 'slot-direct-save'))
    assert.match(by(page, 'slot-draft').textContent, /new → extra/)
    await page.render(SlotsPanel, { ...props, slots: [{ ...change, revision: 42, review_supported: true }] })
    assert.match(by(page, 'slot-draft').textContent, /already in use/)
    assert.doesNotMatch(by(page, 'slot-draft').textContent, /Review change/)
    await page.render(SlotsPanel, { ...props, slots: [latest] })
    await by(page, 'slot-draft').button('Review change').click()
    assert.deepEqual(requests.at(-1).body, { ...change, revision: latest.revision })
    assert.equal(requests.at(-1).method, 'POST')
    assert.match(page.textContent, /other → new/)
    assert.ok(!ack(page, 'streaming').checked)
    assert.ok(by(page, 'slot-confirm-bind').disabled)
    assert.equal(requests.filter(r => r.method === 'PUT').length, 1)
  })
}

test('#704 cancel a stale review without reopening the outdated direct save button', async t => {
  const { page, writes } = await models(t, ({ method, body }) => method === 'PUT'
    ? failure(409, 'stale-draft') : review(body), true)
  const editor = page.tags('details')[0]
  t.mock.method(editor, 'querySelectorAll', selector => editor.all(n => n.getAttribute('data-fallback') === selector.split('"')[1]))
  await page.by('data-fallback', 'down').click()
  await page.tags('form')[0].emit('submit')
  await ack(page, 'streaming').click()
  await by(page, 'slot-confirm-bind').click()
  assert.match(page.textContent, /stale-draft/)
  await by(page, 'slot-cancel-bind').click()
  assert.ok(!by(page, 'slot-direct-save'))
  assert.equal(writes().length, 1)
})

const header = page => {
  const controls = page.all(n => n.getAttribute('data-refresh') !== null)
  assert.equal(controls.length, 1)
  return controls[0]
}

async function fullPage(t, server, provider = false) {
  const { default: Page } = await load(provider ? 'pages/vendors.tsx' : 'pages/models.tsx')
  const { SessionContext, useSessionReads } = await load('lib/portal.ts')
  const me = { principal: { user: 'admin', admin: true } }
  const directory = {
    channels: [], groups: [], protocols: [{ id: 'chat', name: 'Chat' }], stats_30d: { available: false },
    channel_status: {}, route_stats: {}, model_clients: {}, model_summaries: {},
    presets: [{ id: 'lab', name: 'Lab', group: 'other', model_catalog: true, deployments: [
      { protocol: 'chat', base_url: 'https://lab.invalid/v1', model: 'new' },
    ] }], proxy_profiles: ['system', 'direct'],
  }
  for (const key of ['old', 'new', 'extra']) {
    directory.channels.push({ id: key, name: key, public_model: key, upstream_model: key, protocol: 'chat', enabled: true,
      base_url: 'https://lab.invalid/v1', priority: 1, revision: 1 })
    directory.model_summaries[key] = { public_model: key, status: 'ready', providers: ['Lab'], member_groups: [],
      retired: key === 'old', successor_model: key === 'old' ? 'new' : undefined }
    directory.model_clients[key] = { model: key, protocols: ['chat'] }
    directory.channel_status[key] = { state: 'ready', connection_id: 'lab' }
    directory.route_stats[key] = {}
  }
  const calls = network(t, req => {
    if (req.path.startsWith(path)) return server(req)
    if (req.method === 'GET') {
      if (req.path === '/portal/api/me') return me
      if (req.path.endsWith('/entitlements')) return { groups: [], default_groups: [] }
      if (req.path.endsWith('/model-catalog')) return { available: true, models: [] }
      if (req.path.endsWith('/channels')) return directory
      if (req.path.endsWith('/connections')) return { connections: [] }
      if (req.path.endsWith('/budget-pools')) return { pools: [] }
      return failure(503, 'unused')
    }
    if (req.path.endsWith('/connections')) return { id: req.body.id, name: 'Lab', provider: 'lab', revision: 1,
      base_url: 'https://lab.invalid/v1', has_secret: true, default_groups: [], auto_sync: false, proxy: 'direct', deployments: [] }
    if (req.path.endsWith('/publish')) return { connection: { id: req.path.split('/')[4], name: 'Lab', provider: 'lab', revision: 2,
      base_url: 'https://lab.invalid/v1', has_secret: true, default_groups: [], auto_sync: false, proxy: 'direct', deployments: [] },
      results: [{ public_model: 'new', upstream_model: 'new', deployments: [{ protocol: 'chat', status: 'enabled' }] }] }
    assert.fail(req.path)
  })
  const page = await mount(t, () => null)
  window.location.href = new URL(provider ? '/vendors/new' : '/models?tab=aliases', window.location)
  const View = () => h(SessionContext.Provider, { value: useSessionReads(me) }, h(Page, { hash: '' }))
  await page.render(View, {})
  await settle()
  if (provider) {
    await page.by('id', 'provider-key').input('EXAMPLE')
    await page.by('data-model-id', 'new').tags('input')[0].click()
    await page.tags('form')[0].emit('submit')
    await settle()
    assert.ok(by(page, 'vendor-bind-slot-open-new'), page.textContent.slice(-380))
    await by(page, 'vendor-bind-slot-open-new').click()
    await by(page, 'slot-option-' + original.name).click()
  }
  return { page, calls }
}

for (const provider of [false, true]) {
  test('#704 page header renews the ' + (provider ? 'provider result' : 'fixed name') + ' review and post-save evidence', async t => {
    let live = original, verdicts = 0, reply, write
    const { page, calls } = await fullPage(t, ({ method, body }) => {
      if (method === 'GET') return { slots: [live] }
      if (method === 'PUT') return new Promise(resolve => {
        write = () => {
          live = { ...change, revision: 42, review_supported: true, previous: original }
          resolve(live)
        }
      })
      const result = { ...review(body), token: 'proof-' + ++verdicts }
      if (verdicts === 2) return new Promise(resolve => { reply = () => resolve(result) })
      if (verdicts > 3) Object.assign(result.traffic, { failures: 1, last_failure: 'refreshed-error' })
      return result
    }, provider)
    if (!provider) await by(page, 'slot-upgrade-successor').click()
    await ack(page, 'streaming').click()
    assert.ok(!by(page, 'slot-confirm-bind').disabled)
    await header(page).click()
    assert.equal(verdicts, 2)
    assert.ok(!by(page, 'slot-confirm-bind') || by(page, 'slot-confirm-bind').disabled)
    reply()
    await settle()
    assert.ok(!ack(page, 'streaming').checked)
    assert.ok(by(page, 'slot-confirm-bind').disabled)
    await ack(page, 'streaming').click()
    await by(page, 'slot-confirm-bind').click()
    await header(page).click()
    assert.equal(verdicts, 2)
    write()
    await settle()
    assert.equal(verdicts, 3)
    assert.ok(!by(page, 'slot-refresh-result'))
    await ack(page, 'streaming').click()
    await header(page).click()
    assert.equal(verdicts, 4)
    assert.ok(!ack(page, 'streaming').checked)
    assert.ok(by(page, 'slot-confirm-rollback').disabled)
    assert.ok(page.by('href', '/traces?id=refreshed-error'))
    assert.deepEqual(calls.filter(r => r.method === 'PUT').map(r => r.body), [
      { ...change, review_token: 'proof-2', acknowledged_checks: ['streaming'] },
    ])
    if (provider) assert.equal(calls.filter(r => r.path.endsWith('/publish')).length, 1)
  })
}

test('#704 page refresh keeps the draft if a newer binding replaces an open editor', async t => {
  let live = original
  const { page, calls } = await fullPage(t, () => ({ slots: [live] }))
  await by(page, 'slot-edit-' + original.name).click()
  const editor = page.tags('details')[0]
  t.mock.method(editor, 'querySelectorAll', selector => editor.all(n => n.getAttribute('data-fallback') === selector.split('"')[1]))
  await page.by('data-fallback', 'down').click()
  live = { ...original, revision: 42, fallback_models: [] }
  await header(page).click()
  assert.match(by(page, 'slot-draft').textContent, /old → extra → new/)
  assert.ok(!by(page, 'slot-direct-save'))
  assert.ok(calls.every(r => r.method === 'GET'))
})

test('#704 page header refresh locks a reopened rollback while the list is unavailable and discards late evidence', async t => {
  let down = false, delayed, reads = 0
  const live = { ...change, revision: 42, review_supported: true, previous: original }
  const { page, calls } = await fullPage(t, ({ method, body }) => {
    if (method === 'GET') return down ? failure(503, 'list-unavailable') : { slots: [live] }
    const result = review(body)
    if (++reads === 2) return new Promise(resolve => { delayed = () => resolve(result) })
    result.traffic.last_failure = 'failure-' + reads
    return result
  })
  await by(page, 'slot-last-change-' + original.name).click()
  await ack(page, 'streaming').click()
  down = true
  await header(page).click()
  assert.match(page.textContent, /list-unavailable/)
  assert.ok(by(page, 'slot-binding-review'))
  assert.ok(!by(page, 'slot-confirm-rollback') || by(page, 'slot-confirm-rollback').disabled)
  down = false
  await header(page).click()
  assert.equal(reads, 3)
  assert.ok(by(page, 'slot-confirm-rollback').disabled)
  delayed()
  await settle()
  assert.ok(page.by('href', '/traces?id=failure-3'))
  assert.ok(!ack(page, 'streaming').checked)
  assert.ok(calls.every(r => r.method !== 'PUT'))
})

test('#704 page refresh keeps the provider choice after 409 and cannot turn it into an unreviewed write', async t => {
  let live = original
  const { page, calls } = await fullPage(t, ({ method, body }) => {
    if (method === 'GET') return { slots: live ? [live] : [] }
    if (method === 'PUT' || body.revision !== live?.revision) return failure(409, 'provider-conflict')
    return { ...review(body), current: chain(live) }
  }, true)
  await ack(page, 'streaming').click()
  await by(page, 'slot-confirm-bind').click()
  assert.match(page.textContent, /provider-conflict/)
  live = { ...original, revision: 42, fallback_models: [] }
  await header(page).click()
  const last = () => calls.filter(r => r.path === path + '/review').at(-1)
  assert.deepEqual(last().body, { ...change, revision: 42, fallback_models: [] })
  assert.ok(!ack(page, 'streaming').checked)
  assert.ok(by(page, 'slot-confirm-bind').disabled)
  live = undefined
  await header(page).click()
  assert.match(page.textContent, /provider-conflict/)
  await header(page).click()
  assert.ok(!by(page, 'slot-confirm-bind'))
  assert.ok(by(page, 'slot-name-picker'))
  assert.equal(calls.filter(r => r.method === 'PUT').length, 1)
})

test('#704 subscription impact follows the direction of a reviewed change and its rollback', async t => {
  const { page } = await models(t, ({ body, method }) =>
    method === 'PUT' ? { ...body, revision: body.revision + 1 } : review(body), false, ['old'])
  assert.match(by(page, 'slot-binding-review').textContent, /will stop using the subscription/)
  await ack(page, 'streaming').click()
  await by(page, 'slot-confirm-bind').click()
  const current = by(page, 'slot-binding-review').textContent
  assert.match(current, /Review the subscription again/)
  assert.doesNotMatch(current, /will stop using the subscription/)
})
