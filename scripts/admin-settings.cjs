const { test } = require('node:test')
const assert = require('node:assert/strict')
const { act, h, load, mount, network, failure, panelHistory, plainPages } = require('./portal-react.cjs')

// The panel of a proxy stands in the page here, without a focus trap.
plainPages.sheet = new RegExp(plainPages.sheet.source + '|components\\/side-panel\\.tsx$')

// The panel of one proxy, or of a new one. `writes` has what it sends for the proxy.
async function proxyPanel(t, row, reply = () => ({})) {
  const { ProxyPanel } = await load('pages/settings/editor.tsx')
  const full = row && { configured: true, read_only: false, connections: [], ...row }
  const calls = network(t, request => request.path === '/admin/api/connections' ? { connections: [] } : reply(request))
  const page = await mount(t, ProxyPanel, {
    panel: { id: row?.id ?? 'new', select() {}, close() {} },
    proxies: { data: { echo_configured: false, proxies: full ? [full] : [] }, reload() {} },
    onUnsaved() {}, done() {}, returnFocus() {},
  })
  return { page, writes: () => calls.filter(c => c.path !== '/admin/api/connections') }
}

async function instance(t, handle, currency = false, catalog) {
  const calls = network(t, request => {
    if (request.path === '/auth/info') return { methods: ['oidc', 'future'] }
    if (request.path === '/portal/api/me') return { public_url: 'https://public.invalid/' }
    if (request.path === '/admin/api/entitlements') return { groups: [] }
    if (request.path === '/admin/api/limits/settings' && !currency) {
      return { revision: 0, settings: { timezone: 'UTC', exchange_rates: {}, display_currency: 'USD' } }
    }
    if (request.path === '/admin/api/catalog') {
      if (catalog) return catalog
      return { providers: 112, models: 4610, source: 'embedded', embedded: true, snapshot_captured_at: '2026-12-19T00:00:00Z', proxy: 'system', proxy_profiles: ['system', 'direct', 'hk-egress'], proxy_labels: { 'hk-egress': 'HK Egress' }, sync_enabled: true }
    }
    return handle(request)
  })
  const { Instance } = await load('pages/settings/instance.tsx')
  const page = await mount(t, Instance)
  return {
    page,
    toggle: () => page.by('role', 'switch'),
    changes: () => calls.filter(c => c.path === '/admin/api/settings/member-visibility'),
  }
}

test('member visibility reads the revision, submits once and trusts the returned state', async t => {
  let resolve
  const pending = new Promise(done => { resolve = done })
  const { page, toggle, changes } = await instance(t, ({ method }) =>
    method === 'GET' ? { revision: 13, show_providers: true } : pending)
  assert.match(page.textContent, /Single sign-on/)
  assert.doesNotMatch(page.textContent, /Password|Gateway key|future/)
  assert.equal(toggle().getAttribute('data-slot'), 'switch')
  assert.equal(toggle().getAttribute('aria-label'), 'Show providers to members')
  assert.equal(toggle().getAttribute('aria-checked'), 'true')
  const live = page.by('role', 'status')
  assert.equal(live?.textContent, '')
  await toggle().click()
  // Not disabled: that would take the keyboard focus away.
  assert.ok(!toggle().disabled)
  assert.equal(toggle().getAttribute('aria-disabled'), 'true')
  assert.equal(toggle().getAttribute('aria-checked'), 'false')
  assert.equal(toggle().getAttribute('aria-busy'), 'true')
  assert.equal(page.by('role', 'status'), live)
  assert.match(live.textContent, /Saving/)
  await toggle().emit('click')
  assert.deepEqual(changes().slice(1).map(c => c.body), [{ revision: 13, show_providers: false }])
  await act(async () => resolve({ revision: 20, show_providers: true }))
  assert.equal(live.textContent, 'Saved')
  assert.equal(toggle().getAttribute('aria-checked'), 'true')
  await toggle().click()
  assert.deepEqual(changes().at(-1).body, { revision: 20, show_providers: false })
})

test('member visibility hides unread values, rolls back failed writes and reloads only by choice', async t => {
  const replies = [
    failure(503, '<read-id>'), { show_providers: true, revision: 2 },
    failure(409, 'conflict-id'), failure(503, 'conflict-reload-id'),
    { show_providers: false, revision: 6 }, failure(503, 'write-id'),
  ]
  const { page, toggle, changes } = await instance(t, () => replies.shift())
  const error = (id, previous) => {
    if (previous === undefined) assert.equal(toggle(), undefined)
    else {
      assert.equal(toggle().getAttribute('aria-checked'), String(previous))
      assert.equal(toggle().getAttribute('aria-busy'), 'false')
      assert.ok(toggle().disabled)
    }
    assert.ok(page.by('role', 'alert').textContent.includes(id))
    assert.doesNotMatch(page.textContent, /private detail|Saved/)
  }
  error('<read-id>')
  await page.button('Try again').click()
  await toggle().click()
  error('conflict-id', true)
  assert.match(page.textContent, /changed/)
  assert.deepEqual(changes().map(c => c.method), ['GET', 'GET', 'PUT'])
  await page.button('Try again').click()
  error('conflict-reload-id')
  await page.button('Try again').click()
  assert.equal(toggle().getAttribute('aria-checked'), 'false')
  await toggle().click()
  error('write-id', false)
  assert.deepEqual(changes().at(-1).body, { revision: 6, show_providers: true })
  assert.deepEqual(changes().map(c => c.method), ['GET', 'GET', 'PUT', 'GET', 'GET', 'PUT'])
})

test('proxy paste keeps credentials out of the page, including invalid input and a failed save', async t => {
  const row = { id: 'east', name: 'Team', scheme: 'https', address: 'office.test:8443', revision: 5, has_auth: true }
  const secret = 'http://marker%40test:private%2Fvalue@proxy.test:443'
  const { page, writes } = await proxyPanel(t, row, () => Response.json({ message: secret }, { status: 409, headers: { 'X-Tollarch-Request-Id': 'conflict-id' } }))
  const form = page.tags('form')[0]
  const address = page.tags('input').find(n => n.name === 'address')
  const paste = async text => {
    const event = await address.emit('paste', { clipboardData: { getData: () => text } })
    assert.ok(event.defaultPrevented)
    assert.doesNotMatch(page.textContent, /marker|private/)
    for (const input of page.tags('input')) assert.doesNotMatch(input.value, /marker|private/)
  }
  await paste(secret + '?invalid')
  assert.equal(address.value, row.address)
  assert.ok(page.button('Save').disabled)
  await form.emit('submit')
  assert.equal(writes().length, 0)
  await paste(secret)
  assert.equal(address.value, 'proxy.test:443')
  assert.ok(!page.button('Save').disabled)
  await form.emit('submit')
  assert.equal(writes().length, 1)
  assert.deepEqual(writes()[0].body, {
    revision: 5, name: 'Team', address: 'proxy.test:443', scheme: 'http',
    auth: { username: 'marker@test', password: 'private/value' },
  })
  assert.match(page.textContent, /conflict-id/)
  assert.doesNotMatch(page.textContent, /marker|private/)
  await form.emit('submit')
  assert.equal(writes().length, 1, 'failed writes forget pasted credentials')
})

// The editor with its fields, a paste into the address and a choice of credentials.
async function proxyEditor(t, row) {
  const { page, writes } = await proxyPanel(t, row)
  const input = name => page.tags('input').find(n => n.name === name)
  const auth = () => page.by('name', 'auth')
  return { page, writes, input, auth, paste: text => input('address').emit('paste', { clipboardData: { getData: () => text } }),
    choose: async value => { auth().value = value; await auth().emit('change') } }
}

test('a pasted proxy address says what it changes about stored credentials', async t => {
  const row = { id: 'east', name: 'Team', scheme: 'http', address: 'office.test:8443', revision: 5, has_auth: true }
  const { page, input, auth, paste, choose } = await proxyEditor(t, row)
  await choose('clear')
  await paste('http://office.test:8443')
  assert.equal(auth().value, 'clear', 'an address without credentials keeps the choice')
  // Half of the credentials, and what they replace, are named without a value.
  await paste('http://mark@office.test:8443')
  assert.match(page.textContent, /has a user name and no password\. Saving replaces the stored credentials\./)
  assert.doesNotMatch(page.textContent, /mark/)
  // A hidden password and other notations are refused, and another field unlocks Save.
  for (const text of ['http://mark:***@office.test:8443', 'http://mark:xxxxx@office.test:8443', 'office.test:8443:mark:password']) {
    await paste(text)
    assert.ok(page.button('Save').disabled, text)
    assert.equal(input('address').value, 'office.test:8443')
    await input('name').input('Team ' + text.length)
    assert.ok(!page.button('Save').disabled, text)
  }
})

test('a new proxy keeps typed credentials and every typed character of the address', async t => {
  const { page, writes, input, auth, paste, choose } = await proxyEditor(t)
  await choose('new')
  await paste('http://proxy.test:8899')
  assert.equal(auth().value, 'new')
  assert.ok(input('username'))
  await input('address').input('')
  let typed = ''
  for (const letter of 'mark@proxy.test:8080') await input('address').input(typed += letter)
  assert.equal(input('address').value, 'mark@proxy.test:8080')
  await page.tags('form')[0].emit('submit')
  assert.equal(writes().length, 0, 'Save refuses the user name in the address')
})

test('currency settings always list supported display currencies, focus an invalid rate on submit and convert 1 USD rates accurately', async t => {
  // Saving sets the console-wide display currency; later tests in this process expect USD.
  t.after(async () => (await load('lib/currency.ts')).setDisplayCurrency(undefined))
  const replies = [
    { revision: 4, settings: { timezone: 'Asia/Shanghai', exchange_rates: { EUR: 1.1 }, display_currency: 'USD' } },
    { revision: 5, settings: { timezone: 'Asia/Shanghai', exchange_rates: { CNY: 0.125, EUR: 1.1 }, display_currency: 'CNY' } },
    { revision: 5, settings: { timezone: 'Asia/Shanghai', exchange_rates: { CNY: 0.125, EUR: 1.1 }, display_currency: 'CNY' } },
  ]
  const calls = []
  const { page } = await instance(t, request => {
    if (request.path === '/admin/api/limits/settings') { calls.push(request); return replies.shift() }
    return { revision: 1, show_providers: true }
  }, true)
  const form = () => page.tags('form')[0]
  const select = () => page.tags('select')[0]
  const rate = code => page.tags('label').find(l => l.textContent.includes('1 USD in ' + code))?.tags('input')[0]

  const options = select().tags('option').map(o => o.getAttribute('value') || o.textContent)
  for (const code of ['USD', 'CNY', 'EUR', 'GBP', 'JPY', 'HKD', 'SGD']) {
    assert.ok(options.includes(code), `missing ${code} in display_currency select`)
  }
  assert.match(page.textContent, /1 USD in CNY/)
  assert.match(page.textContent, /1 USD in EUR/)
  assert.doesNotMatch(page.textContent, /USD per 1 CNY/)

  select().value = 'JPY'
  await select().emit('change')
  assert.ok(rate('JPY'), 'selecting JPY reveals its 1 USD rate input inline')
  assert.notEqual(globalThis.document.activeElement, rate('JPY'), 'selecting a currency must not hijack focus')
  assert.equal(rate('JPY').value, '150', 'a currency without a saved rate is prefilled with its reference rate')
  await rate('JPY').input('')
  await form().emit('submit')
  assert.equal(globalThis.document.activeElement, rate('JPY'), 'submitting with a missing rate focuses that input')
  assert.match(page.by('role', 'alert').textContent, /JPY/)
  assert.equal(calls.filter(c => c.method === 'PUT').length, 0)

  select().value = 'CNY'
  await select().emit('change')
  assert.notEqual(globalThis.document.activeElement, rate('CNY'), 'selecting CNY must not hijack focus')
  await rate('CNY').input('0')
  await form().emit('submit')
  assert.equal(globalThis.document.activeElement, rate('CNY'), 'submitting with an invalid rate focuses that input')
  assert.match(page.by('role', 'alert').textContent, /greater than 0/)
  assert.equal(calls.filter(c => c.method === 'PUT').length, 0)

  await rate('CNY').input('8')
  assert.match(page.textContent, /1 CNY ≈ 0\.125 USD/)
  await form().emit('submit')
  assert.deepEqual(calls.filter(c => c.method === 'PUT').map(c => c.body), [{
    revision: 4, settings: { timezone: 'Asia/Shanghai', exchange_rates: { CNY: 0.125, EUR: 1.1 }, display_currency: 'CNY' },
  }])
  assert.match(page.textContent, /Currency settings saved/)
})

test('model catalog status displays counts and posts selected proxy profile on Sync now', async t => {
  const syncCalls = []
  const { page } = await instance(t, request => {
    if (request.path === '/admin/api/catalog/sync') {
      syncCalls.push(request)
      return { providers: 115, models: 4720, source: 'remote', embedded: false, snapshot_captured_at: '2026-12-20T00:00:00Z', proxy: request.body.proxy, proxy_profiles: ['system', 'direct', 'hk-egress'], proxy_labels: { 'hk-egress': 'HK Egress' }, sync_enabled: true }
    }
    return { revision: 1, show_providers: true }
  })
  assert.match(page.textContent, /112 providers · 4,610 models/)
  const proxySelect = page.by('data-testid', 'catalog-sync-proxy')
  proxySelect.value = 'hk-egress'
  await proxySelect.emit('change')
  await page.by('data-testid', 'catalog-sync-button').click()
  assert.deepEqual(syncCalls.map(c => [c.method, c.path, c.body]), [
    ['POST', '/admin/api/catalog/sync', { proxy: 'hk-egress' }],
  ])
  assert.match(page.textContent, /115 providers · 4,720 models/)
  assert.match(page.textContent, /Model catalog updated/)
})

test('the date of the model catalog and the state of its updates are shown', async t => {
  const status = more => ({ providers: 112, models: 4610, source: 'embedded:models.dev', embedded: true, loaded_at: '2026-12-24T01:00:00Z', snapshot_captured_at: '2026-12-18', ...more })
  for (const [more, updates, date] of [
    [{ sync_enabled: true }, /Updates by itself every 6 hours/, /Built-in snapshot · Snapshot 2026-12-18$/],
    [{ sync_enabled: false }, /Automatic updates are off.*Set TOLLARCH_CATALOG_URL/, /2026-12-18/],
    [{ sync_enabled: true, sync_failed_at: '2026-12-24T02:00:00Z' }, /The update on 2026-12-24 .* failed/, /2026-12-18/],
    [{ sync_enabled: true, embedded: false, source: 'https://models.invalid' }, /every 6 hours/, /Synced from remote · Snapshot 2026-12-24/],
  ]) await t.test(String(updates), async t => {
    const { page } = await instance(t, () => ({ revision: 1, show_providers: true }), false, status(more))
    assert.match(page.by('data-testid', 'catalog-updates').textContent, updates)
    assert.match(page.by('data-testid', 'catalog-date').textContent, date)
  })
})

test('the state of the updates stays after Sync now', async t => {
  const status = { providers: 112, models: 4610, source: 'embedded:models.dev', embedded: true, snapshot_captured_at: '2026-12-18', sync_enabled: true }
  const failed = { ...status, sync_failed_at: '2026-12-24T02:00:00Z' }
  for (const [name, answer, updates, notice] of [
    ['success', { ...status, embedded: false, source: 'https://models.invalid', loaded_at: '2026-12-24T02:00:00Z' }, /Updates by itself every 6 hours/, /Model catalog updated/],
    ['failure', Response.json({ error: { type: 'catalog_sync_failed' }, status: failed }, { status: 502 }), /The update on [0-9-]+ .* failed/, /Remote sync failed/],
  ]) await t.test(name, async t => {
    const { page } = await instance(t, ({ path }) => path === '/admin/api/catalog/sync' ? answer : { revision: 1, show_providers: true }, false, status)
    await page.by('data-testid', 'catalog-sync-button').click()
    assert.match(page.textContent, notice)
    assert.match(page.by('data-testid', 'catalog-updates').textContent, updates)
  })
})

const kind = (category, on = true, more = {}) => ({ category, checked: on, selected: on, can_turn_off: true, ...more })
const guardrailPolicy = (revision, off = []) => ({
  action: 'redact_restore', enable_secrets: true, enable_pii: false, exempt_private_channel: true, off_kinds: off, revision,
  rules: [...['AI_KEY', 'STRIPE_KEY'].map(k => kind(k, !off.includes(k))), kind('TOLLARCH_KEY', true, { can_turn_off: false }), kind('EMAIL', false, { personal: true })],
})

async function guardrails(t, handle) {
  const calls = network(t, handle)
  const { GuardrailsSection } = await load('pages/settings/guardrails.tsx')
  const page = await mount(t, GuardrailsSection)
  const all = node => [node, ...node.children.flatMap(all)]
  const find = (attr, value) => all(page).find(n => n.getAttribute?.(attr) === value)
  return {
    page, calls, find,
    toggle: name => all(find('data-kind', name)).find(n => n.getAttribute?.('role') === 'switch'),
    writes: () => calls.filter(c => c.method === 'PUT').map(c => c.body),
  }
}

test('guardrail kinds are tried and saved together, after the page names what is lost', async t => {
  let saved = guardrailPolicy(7)
  const { page, calls, find, toggle, writes } = await guardrails(t, ({ method, path, body }) => {
    if (path.endsWith('/dry-run')) return { preview: 'x', redacted_count: 0, blocked: false }
    if (method === 'PUT') saved = guardrailPolicy(8, body.off_kinds)
    return saved
  })
  const save = () => page.button('Save guardrail policy')
  assert.ok(save().disabled)
  assert.ok(toggle('TOLLARCH_KEY').disabled)
  const live = find('role', 'status')
  assert.equal(live.textContent, '')
  await toggle('STRIPE_KEY').click()
  assert.equal(toggle('STRIPE_KEY').getAttribute('aria-checked'), 'false')
  assert.match(find('data-testid', 'guardrail-save').textContent, /1 change not saved.*sent to the provider as it is: Stripe key/)
  assert.equal(find('role', 'status'), live, 'the live region stays mounted')
  assert.match(find('data-testid', 'guardrail-not-checked').textContent, /Stripe key/)
  assert.deepEqual(writes(), [])
  // The banner is the policy in force. The list says that it is not yet.
  assert.match(find('data-testid', 'guardrail-state').textContent, /3 kinds of keys/)
  assert.match(find('data-testid', 'guardrail-rules').textContent, /Checked after saving: 2 of 3 kinds of keys/)
  assert.match(find('data-testid', 'guardrail-not-checked').textContent, /^Not checked after saving/)
  assert.match(find('data-kind', 'STRIPE_KEY').textContent, /Not saved.*After saving: sent to the provider/)
  await toggle('EMAIL').click()
  assert.match(find('data-kind', 'EMAIL').textContent, /Email address.*Not saved.*After saving: checked/)
  assert.doesNotMatch(find('data-testid', 'guardrail-not-checked').textContent, /email address/)
  await toggle('EMAIL').click()
  assert.doesNotMatch(find('data-kind', 'EMAIL').textContent, /Not saved|After saving/)

  // The trial uses the choice on the screen.
  await page.tags('textarea')[0].input('sample')
  await page.button('Preview').click()
  assert.deepEqual(calls.find(c => c.path.endsWith('/dry-run')).body.policy, { action: 'redact_restore', enable_secrets: true, enable_pii: false, off_kinds: ['STRIPE_KEY'] })

  await page.button('Discard changes').click()
  assert.equal(toggle('STRIPE_KEY').getAttribute('aria-checked'), 'true')
  assert.ok(save().disabled)

  await toggle('STRIPE_KEY').click()
  await toggle('EMAIL').click()
  await save().click()
  assert.deepEqual(writes(), [{ action: 'redact_restore', enable_secrets: true, enable_pii: true, off_kinds: ['STRIPE_KEY'], exempt_private_channel: true, revision: 7 }])
  // The page shows the answer of the gateway, which kept EMAIL off here.
  assert.equal(toggle('STRIPE_KEY').getAttribute('aria-checked'), 'false')
  assert.equal(toggle('EMAIL').getAttribute('aria-checked'), 'false')
  assert.ok(save().disabled)
})

test('a policy that is not known is not shown, also after a save', async t => {
  let down = true
  const { page, find, toggle } = await guardrails(t, ({ method }) => {
    if (method === 'PUT') { down = true; return guardrailPolicy(8, ['STRIPE_KEY']) }
    return down ? failure(503, 'unread-id') : guardrailPolicy(7)
  })
  const unknown = () => {
    assert.match(page.by('role', 'alert').textContent, /cannot be read at the moment.*unread-id/)
    for (const id of ['guardrail-state', 'guardrail-rules', 'guardrail-save']) assert.equal(find('data-testid', id), undefined)
  }
  unknown()
  down = false
  await page.button('Try again').click()
  assert.ok(find('data-testid', 'guardrail-rules'))
  await toggle('STRIPE_KEY').click()
  await page.button('Save guardrail policy').click()
  unknown()
})

test('a failed trial does not outlive the choice it was made for', async t => {
  const { page, toggle } = await guardrails(t, ({ path }) => path.endsWith('/dry-run') ? failure(400, 'trial-id') : guardrailPolicy(7))
  await page.tags('textarea')[0].input('sample')
  await page.button('Preview').click()
  assert.match(page.textContent, /trial-id/)
  await toggle('STRIPE_KEY').click()
  assert.doesNotMatch(page.textContent, /trial-id/)
})

test('a guardrail save that conflicts keeps draft edits alongside the latest policy until resolved', async t => {
  let saved = guardrailPolicy(7)
  const writes = []
  let conflictId = 'conflict-id'
  const { page, toggle, find } = await guardrails(t, ({ method, body }) => {
    if (method !== 'PUT') return saved
    writes.push(body)
    if (conflictId) {
      saved = guardrailPolicy(saved.revision + 2, ['AI_KEY'])
      const id = conflictId
      conflictId = ''
      return failure(409, id)
    }
    saved = guardrailPolicy(saved.revision + 1, body.off_kinds)
    return saved
  })
  await toggle('STRIPE_KEY').click()
  await page.button('Save guardrail policy').click()
  assert.ok(find('data-testid', 'guardrail-conflict').textContent.includes('conflict-id'))
  assert.equal(toggle('STRIPE_KEY').getAttribute('aria-checked'), 'false', 'draft stays visible')
  assert.equal(toggle('AI_KEY').getAttribute('aria-checked'), 'false', 'latest policy is shown')
  assert.ok(page.button('Save guardrail policy').disabled, 'blind overwrite stays disabled')
  await page.button('Discard changes').click()
  assert.equal(find('data-testid', 'guardrail-conflict'), undefined)
  assert.equal(toggle('STRIPE_KEY').getAttribute('aria-checked'), 'true')
  assert.equal(toggle('AI_KEY').getAttribute('aria-checked'), 'false')

  // Keeping changes on the latest policy rebases cleanly so the next save succeeds.
  conflictId = 'conflict-id-2'
  await toggle('STRIPE_KEY').click()
  await page.button('Save guardrail policy').click()
  assert.ok(find('data-testid', 'guardrail-conflict').textContent.includes('conflict-id-2'))
  assert.ok(page.button('Save guardrail policy').disabled)
  await page.button('Keep changes on latest policy').click()
  assert.equal(find('data-testid', 'guardrail-conflict'), undefined)
  assert.equal(toggle('STRIPE_KEY').getAttribute('aria-checked'), 'false')
  assert.ok(!page.button('Save guardrail policy').disabled)
  await page.button('Save guardrail policy').click()
  assert.equal(writes.at(-1).revision, 11)
  assert.deepEqual(writes.at(-1).off_kinds, ['AI_KEY', 'STRIPE_KEY'])
})

test('grouped personal data switch keeps partly-off kinds until toggled and cycles partly -> on -> off -> partly', async t => {
  let saved = {
    action: 'redact_restore', enable_secrets: true, enable_pii: true, exempt_private_channel: true,
    off_kinds: ['INTL_PHONE', 'US_PHONE'], revision: 3,
    rules: [
      kind('STRIPE_KEY', true),
      kind('TOLLARCH_KEY', true, { can_turn_off: false }),
      kind('CN_PHONE', true, { personal: true, group: 'phone' }),
      kind('INTL_PHONE', false, { personal: true, group: 'phone' }),
      kind('US_PHONE', false, { personal: true, group: 'phone' }),
    ],
  }
  const { page, find, toggle, writes } = await guardrails(t, ({ method, body }) => {
    if (method === 'PUT') {
      saved = {
        ...saved, action: body.action, enable_pii: body.enable_pii, off_kinds: body.off_kinds, revision: saved.revision + 1,
        rules: saved.rules.map(r => r.personal
          ? { ...r, selected: body.enable_pii && !body.off_kinds.includes(r.category), checked: body.action !== 'off' && body.enable_pii && !body.off_kinds.includes(r.category) }
          : { ...r, selected: !body.off_kinds.includes(r.category), checked: body.action !== 'off' && !body.off_kinds.includes(r.category) }),
      }
    }
    return saved
  })
  assert.equal(toggle('phone').getAttribute('aria-checked'), 'false')
  assert.equal(toggle('phone').getAttribute('data-partial'), '')
  assert.match(find('data-kind', 'phone').textContent, /Partly on.*Checks: mainland China mobile number\. Does not check: international phone number, North American phone number\./)
  assert.match(find('data-kind', 'phone').textContent, /The switch turns on every format\./)

  // 只改处理方式并保存时，部分开启的 off_kinds 原样保留。
  await page.tags('input').find(i => i.value === 'block').click()
  await page.button('Save guardrail policy').click()
  assert.equal(writes().at(-1).action, 'block')
  assert.deepEqual(writes().at(-1).off_kinds, ['INTL_PHONE', 'US_PHONE'])

  // 存在另一项未保存改动时，对已保存为部分开启的分组连点三次：部分开启 -> 全开 -> 全关 -> 回到部分开启（仅清理该组草稿）。
  await toggle('STRIPE_KEY').click()
  assert.match(find('data-testid', 'guardrail-save').textContent, /1 change not saved.*Stripe key/)

  // 第 1 次点击：全开
  await toggle('phone').click()
  assert.equal(toggle('phone').getAttribute('aria-checked'), 'true')
  assert.equal(toggle('phone').getAttribute('data-partial'), null)
  assert.match(find('data-kind', 'phone').textContent, /After saving, checks: mainland China mobile number, international phone number, North American phone number\./)
  assert.match(find('data-testid', 'guardrail-save').textContent, /2 changes not saved.*Stripe key.*Will be checked: international phone number, North American phone number/)

  // 第 2 次点击：全关
  await toggle('phone').click()
  assert.equal(toggle('phone').getAttribute('aria-checked'), 'false')
  assert.equal(toggle('phone').getAttribute('data-partial'), null)
  assert.match(find('data-kind', 'phone').textContent, /The switch goes back to the saved choice: mainland China mobile number\./)
  assert.match(find('data-testid', 'guardrail-save').textContent, /2 changes not saved.*Stripe key, mainland China mobile number/)

  // 第 3 次点击：回到已保存的部分开启态，且保留 STRIPE_KEY 的未保存修改
  await toggle('phone').click()
  assert.equal(toggle('phone').getAttribute('aria-checked'), 'false')
  assert.equal(toggle('phone').getAttribute('data-partial'), '')
  assert.equal(find('data-kind', 'phone').getAttribute('data-partial'), 'true')
  assert.match(find('data-kind', 'phone').textContent, /The switch turns on every format\./)
  assert.match(find('data-testid', 'guardrail-save').textContent, /1 change not saved.*Stripe key/)
  assert.doesNotMatch(find('data-testid', 'guardrail-save').textContent, /phone number|mobile number/)

  // 再次点开并保存 -> 全部开启；再点关并保存 -> 全部关闭。
  await toggle('STRIPE_KEY').click()
  await toggle('phone').click()
  await page.button('Save guardrail policy').click()
  assert.deepEqual(writes().at(-1).off_kinds, [])
  await toggle('phone').click()
  await page.button('Save guardrail policy').click()
  assert.equal(writes().at(-1).enable_pii, false)
})

test('refresh keeps the visibility row mounted until a failed read replaces it with the request ID', async t => {
  let finish
  const pending = new Promise(resolve => { finish = resolve })
  const replies = [{ show_providers: true, revision: 2 }, failure(409, 'save-error'), pending]
  const { page, toggle } = await instance(t, () => replies.shift())
  const original = toggle()
  await original.click()
  await page.button('Try again').click()
  assert.ok(toggle() === original)
  assert.ok(page.by('aria-busy', 'true'))
  assert.ok(!page.by('data-state', 'loading'))
  await act(async () => finish(failure(503, 'refresh-error')))
  assert.ok(!toggle())
  assert.match(page.textContent, /refresh-error/)
  // The next try starts empty: a failed read does not bring the old answer back.
  replies.push(new Promise(() => {}))
  await page.button('Try again').click()
  assert.ok(!toggle())
  assert.ok(page.by('data-state', 'loading'))
})

test('a successful refresh clears a failed edit even at the same revision', async t => {
  const read = { show_providers: true, revision: 2 }
  const replies = [read, failure(503, 'save-error'), read]
  const { page, toggle } = await instance(t, () => replies.shift())
  await toggle().click()
  assert.ok(toggle().disabled)
  await page.button('Try again').click()
  assert.ok(!toggle().disabled)
  assert.doesNotMatch(page.textContent, /save-error/)
})

test('a new answer at the same revision ends the error of a failed currency save and keeps the draft', async t => {
  const saved = () => ({ revision: 4, settings: { timezone: 'UTC', exchange_rates: { CNY: 0.125 }, display_currency: 'CNY' } })
  const { page } = await instance(t, ({ path, method }) => {
    if (path !== '/admin/api/limits/settings') return { show_providers: true, revision: 1 }
    return method === 'PUT' ? failure(503, 'currency-error') : saved()
  }, true)
  const rate = () => page.tags('input').find(i => i.value === '8' || i.value === '7.5')
  await rate().input('7.5')
  await page.tags('form')[0].emit('submit')
  assert.match(page.textContent, /currency-error/)
  await page.button('Try again').click()
  assert.doesNotMatch(page.textContent, /currency-error/)
  assert.equal(rate().value, '7.5')
})

test('a new answer updates the model catalog and keeps a proxy that was chosen and not used yet', async t => {
  const { ModelCatalogSection } = await load('pages/settings/instance.tsx')
  const status = { providers: 1, models: 2, embedded: true, snapshot_captured_at: '2026-12-18', sync_enabled: true, proxy: 'system', proxy_profiles: ['hk'] }
  const calls = network(t, () => status)
  const page = await mount(t, ModelCatalogSection, { initial: status })
  const select = page.by('data-testid', 'catalog-sync-proxy')
  select.value = 'hk'
  await select.emit('change')
  await page.render(ModelCatalogSection, { initial: { ...status, sync_failed_at: '2026-12-24T02:00:00Z', proxy_profiles: ['hk', 'eu'] } })
  assert.match(page.by('data-testid', 'catalog-updates').textContent, /failed/)
  assert.ok(page.tags('option').some(o => o.textContent === 'eu'))
  await page.by('data-testid', 'catalog-sync-button').click()
  assert.deepEqual(calls.map(c => c.body), [{ proxy: 'hk' }])
})

test('the proxy of a finished sync is the saved one, and a new answer ends the old message', async t => {
  const { ModelCatalogSection } = await load('pages/settings/instance.tsx')
  const status = { providers: 1, models: 2, embedded: true, snapshot_captured_at: '2026-12-18', sync_enabled: true, proxy: 'system', proxy_profiles: ['hk', 'eu'] }
  let fails = false
  const calls = network(t, ({ body }) => fails ? failure(502, 'sync-failed') : { ...status, ...body })
  const page = await mount(t, ModelCatalogSection, { initial: status })
  const select = page.by('data-testid', 'catalog-sync-proxy')
  const choose = async proxy => { select.value = proxy; await select.emit('change') }
  const sync = () => page.by('data-testid', 'catalog-sync-button').click()
  await choose('hk')
  await sync()
  await page.render(ModelCatalogSection, { initial: { ...status, proxy: 'eu' } })
  await sync()
  assert.deepEqual(calls.map(c => c.body.proxy), ['hk', 'eu'], 'somebody else changed it after the first sync')
  await choose('hk')
  await sync()
  await choose('system')
  await page.render(ModelCatalogSection, { initial: { ...status, proxy: 'hk' } })
  fails = true
  await sync()
  assert.deepEqual(calls.slice(2).map(c => c.body.proxy), ['hk', 'system'], 'chosen after the sync and not used yet')
  assert.match(page.textContent, /sync-failed/)
  await page.render(ModelCatalogSection, { initial: { ...status, proxy: 'hk' } })
  assert.doesNotMatch(page.textContent, /sync-failed/)
})

// The whole page, with an address like in the shell.
async function settingsPage(t, handle, search = '') {
  const calls = network(t, request => handle(request) ?? ({
    '/auth/info': { methods: ['oidc'] },
    '/portal/api/me': { public_url: 'https://public.invalid/' },
    '/admin/api/settings/member-visibility': { revision: 1, show_providers: true },
    '/admin/api/catalog': { providers: 1, models: 2, embedded: true, snapshot_captured_at: '2026-12-18', sync_enabled: true, proxy: 'system', proxy_profiles: [] },
    '/admin/api/limits/settings': rates(4),
    '/admin/api/guardrails': guardrailPolicy(7),
    '/admin/api/proxies': { echo_configured: false, proxies: [] },
  })[request.path])
  globalThis.PopStateEvent = class extends Event {} // Node has none
  t.after(async () => {
    delete globalThis.PopStateEvent
    ;(await load('lib/currency.ts')).setDisplayCurrency(undefined)
  })
  const { default: Settings } = await load('pages/settings.tsx')
  const page = await mount(t, Settings)
  const win = globalThis.window
  panelHistory(win, '/settings' + search)
  await page.render(Settings)
  const tab = id => page.by('data-tab', id)
  // What the shell does for the sidebar, a link and the command list.
  const go = async to => {
    let left = false
    await act(async () => {
      const event = new CustomEvent('tollarch:before-navigate', { cancelable: true, detail: { to, go: () => { left = true } } })
      if (win.dispatchEvent(event)) left = true
    })
    return () => left
  }
  const asks = () => page.by('data-dialog', '')
  return { page, calls, win, tab, go, asks, rate: code => page.tags('input').find(i => i.name === 'rate-' + code) }
}
const rates = (revision, exchange_rates = { CNY: 0.125 }, display_currency = 'USD') => ({ revision, settings: { timezone: 'UTC', exchange_rates, display_currency } })

test('the instance tab has a heading and a note for each domain, with its settings in it', async t => {
  const { page } = await settingsPage(t, () => undefined)
  const sections = page.tags('section').map(s => [s.tags('h2')[0].textContent, s])
  assert.deepEqual(sections.map(([name]) => name), ['Installation', 'Provider visibility', 'Currency and exchange rates', 'Model catalog', 'Export CSV'])
  const text = Object.fromEntries(sections.map(([name, s]) => [name, s.textContent]))
  assert.match(text.Installation, /can only be read here.*Public URL.*TOLLARCH_PUBLIC_URL.*Sign-in methods.*TOLLARCH_OIDC_ISSUER/)
  assert.match(text['Provider visibility'], /take effect immediately.*Show providers to members/)
  assert.match(text['Currency and exchange rates'], /not what is charged.*never changes settled requests.*1 USD in CNY.*1 CNY ≈ 0\.125 USD/)
  assert.match(text['Model catalog'], /1 providers · 2 models.*Sync now/)
  assert.match(text['Export CSV'], /Billing \(FOCUS\).*Request records/)
})

test('the currency form names each change before saving, also a rate that goes away', async t => {
  const { page, rate, tab } = await settingsPage(t, () => undefined)
  const bar = () => page.by('data-testid', 'currency-save')
  assert.doesNotMatch(bar().textContent, /not saved|Discard/)
  await rate('CNY').input('7.5')
  assert.match(bar().textContent, /1 change not saved1 USD = 7\.5 CNY, now 8\. Applies to requests after saving/)
  assert.match(tab('instance').textContent, /Not saved/)
  await rate('CNY').input('')
  assert.match(bar().textContent, /CNY has no rate any more/)
  assert.match(page.textContent, /No rate\. Amounts in CNY are not converted/)
  // The value from before is no change.
  await rate('CNY').input('8')
  assert.doesNotMatch(tab('instance').textContent, /Not saved/)
  const select = page.tags('select')[0]
  select.value = 'CNY'
  await select.emit('change')
  assert.match(bar().textContent, /Amounts are shown in CNY instead of USD/)
  await page.button('Discard changes').click()
  assert.doesNotMatch(bar().textContent, /instead of/)
  assert.doesNotMatch(tab('instance').textContent, /Not saved/)
})

test('a change of tab keeps the drafts of every section and never asks', async t => {
  const { page, rate, tab, go, asks, win } = await settingsPage(t, () => undefined)
  await rate('CNY').input('7.5')
  await tab('guardrails').click()
  await page.by('data-kind', 'STRIPE_KEY').by('role', 'switch').click()
  await tab('proxies').click()
  for (const id of ['instance', 'guardrails']) assert.match(tab(id).textContent, /Not saved/)
  await tab('instance').click()
  assert.equal(rate('CNY').value, '7.5')
  assert.ok((await go('/settings?tab=proxies'))())
  win.location.search = '?tab=proxies'
  assert.ok(win.dispatchEvent(new Event('tollarch:before-popstate', { cancelable: true })), 'Back to another tab')
  assert.equal(asks(), undefined)
})

test('leaving the settings asks once, names the sections and goes on only after a yes', async t => {
  const { page, rate, tab, go, asks, win } = await settingsPage(t, () => undefined)
  const unload = () => win.dispatchEvent(new Event('beforeunload', { cancelable: true }))
  assert.ok((await go('/models'))(), 'nothing to lose')
  assert.ok(unload())
  await rate('CNY').input('7.5')
  await tab('guardrails').click()
  await page.by('data-kind', 'STRIPE_KEY').by('role', 'switch').click()
  assert.equal(unload(), false)
  const left = await go('/models')
  assert.equal(left(), false)
  assert.match(asks().textContent, /Leave without saving\?.*Currency and exchange rates, Safety guardrails/)
  await asks().button('Keep editing').click()
  assert.equal(asks(), undefined)
  assert.equal(left(), false)
  assert.equal(page.by('data-kind', 'STRIPE_KEY').by('role', 'switch').getAttribute('aria-checked'), 'false')

  // Back has changed the address already. It returns until the answer is yes.
  const here = win.location.href
  win.history.pushState(null, '', '/models?tab=catalog')
  const steps = win.history.length
  win.history.pushState(null, '', here)
  await act(async () => win.history.back())
  assert.equal(win.location.href, here)
  await asks().button('Discard changes').click()
  assert.equal(win.location.href, 'https://portal.invalid/models?tab=catalog')
  assert.equal(win.history.length, steps, 'the settings are not left behind as one more step back')
})

test('a retired tab of the settings leads away, so it asks too', async t => {
  const { rate, go, asks, win } = await settingsPage(t, () => undefined)
  await rate('CNY').input('7.5')
  assert.equal((await go('/settings?tab=audit'))(), false)
  await asks().button('Keep editing').click()
  win.location.href = 'https://portal.invalid/settings?tab=audit'
  await act(async () => { assert.equal(win.dispatchEvent(new Event('tollarch:before-popstate', { cancelable: true })), false) })
  assert.ok(asks())
  assert.equal(win.location.href, 'https://portal.invalid/settings')
})

test('closing the proxy panel with edits asks first', async t => {
  const { page, asks, go } = await settingsPage(t, () => undefined)
  await page.by('data-tab', 'proxies').click()
  const field = () => page.tags('input').find(i => i.name === 'name')
  await page.button('Add proxy').click()
  await page.button('Cancel').click()
  assert.equal(field(), undefined, 'an empty panel closes at once')
  await page.button('Add proxy').click()
  await field().input('Team')
  assert.equal((await go('/models'))(), false)
  await asks().button('Keep editing').click()
  await page.button('Cancel').click()
  assert.match(asks().textContent, /These changes will be lost: Network proxies/)
  await asks().button('Keep editing').click()
  assert.ok(field())
  await page.button('Cancel').click()
  await asks().button('Discard changes').click()
  assert.equal(field(), undefined)
  assert.ok((await go('/models'))())
})

const proxy = (id, more) => ({ id, name: 'Exit ' + id, scheme: 'http', address: id + '.test:8080', revision: 3, has_auth: false, configured: true, read_only: false, connections: [], ...more })
const withProxies = (...proxies) => ({ path }) => path === '/admin/api/proxies' ? { echo_configured: false, proxies } :
  path === '/admin/api/connections' ? { connections: [{ id: 'conn-1', name: 'Vendor one' }] } : undefined

test('a proxy opens at once in its panel, with its checks, its providers and an address', async t => {
  const { page, win, tab } = await settingsPage(t, withProxies(proxy('a'), proxy('b', { connections: [{ id: 'conn-1', name: 'Vendor one' }] })))
  await tab('proxies').click()
  const row = id => page.by('data-proxy-id', id)
  assert.equal(row('b').getAttribute('aria-haspopup'), 'dialog')
  assert.equal(row('b').getAttribute('aria-expanded'), 'false')
  assert.equal(row('b').tags('svg').length, 0, 'no chevron')
  await row('b').click()
  assert.equal(win.location.search, '?tab=proxies&proxy=b')
  assert.equal(row('b').getAttribute('aria-expanded'), 'true')
  assert.equal(page.tags('input').find(i => i.name === 'address').value, 'b.test:8080')
  assert.match(page.textContent, /Check this proxy.*Test route.*Providers that use this proxy.*Assign a different proxy/)
  assert.ok(page.tags('a').some(a => a.getAttribute('href') === '/vendors?connection=conn-1'))
  assert.ok(!page.tags('button').some(b => ['Edit', 'Delete'].includes(b.textContent)), 'a proxy in use cannot be deleted')
  assert.doesNotMatch(page.textContent, /Checks use the saved settings/)
  await page.tags('input').find(i => i.name === 'address').input('c.test:8080')
  assert.match(page.textContent, /Checks use the saved settings/)
  // The button outside the form still sends it.
  assert.equal(page.button('Save').getAttribute('form'), page.tags('form')[0].getAttribute('id'))
})

for (const [id, seen] of [['a', /Exit a.*Check this proxy/], ['gone', /This proxy is not here/], ['system', /This proxy is not here/]]) {
  test('the address of the proxy ' + id + ' opens it after a reload, or says that it is not here', async t => {
    const { page, win } = await settingsPage(t, withProxies(proxy('a'), proxy('system', { read_only: true })), '?tab=proxies&proxy=' + id)
    assert.match(page.textContent, seen)
    await act(async () => win.history.back())
    assert.equal(win.location.search, '?tab=proxies')
    assert.doesNotMatch(page.textContent, /Check this proxy|not here/)
  })
}

test('Back asks before the edits of a proxy are lost, in the same words as Close', async t => {
  const { page, win, tab, asks } = await settingsPage(t, withProxies(proxy('a')))
  win.confirm = () => assert.fail('the page has its own question')
  await tab('proxies').click()
  await page.by('data-proxy-id', 'a').click()
  const address = () => page.tags('input').find(i => i.name === 'address')
  await address().input('b.test:8080')
  await act(async () => win.history.back())
  assert.match(asks().textContent, /Network proxies/)
  assert.equal(win.location.search, '?tab=proxies&proxy=a')
  await asks().button('Keep editing').click()
  assert.equal(address().value, 'b.test:8080')
  await page.by('aria-label', 'Close').click()
  assert.ok(asks())
  await asks().button('Discard changes').click()
  assert.ok(!address())
  assert.equal(win.location.search, '?tab=proxies')
  assert.ok(!asks())
})

for (const to of ['/models', '/settings', '/settings/', '/settings?tab=guardrails', '/settings/?tab=proxies&proxy=b']) test('after a jump to ' + to + ' and back, closing the panel leads to the proxies', async t => {
  const { page, win, tab, asks } = await settingsPage(t, withProxies(proxy('a')))
  await tab('proxies').click()
  await page.by('data-proxy-id', 'a').click()
  await page.tags('input').find(i => i.name === 'address').input('b.test:8080')
  win.location = new URL(to, win.location) // over several entries
  await act(async () => { win.dispatchEvent(new Event('tollarch:before-popstate', { cancelable: true })) })
  await asks().button('Keep editing').click()
  assert.equal(win.location.search, '?tab=proxies&proxy=a')
  // The entry before is not the list any more. Close leads there all the same.
  await page.by('aria-label', 'Close').click()
  await asks().button('Discard changes').click()
  assert.equal(win.location.pathname + win.location.search, '/settings?tab=proxies')
  assert.ok(!asks())
})

// Every address that ends on the settings loses the proxy alone; any other loses all sections.
const onSettings = ['', '?tab=guardrails', '?tab=proxies', '?tab=proxies&proxy=b']
  .flatMap(search => ['/settings' + search, '/settings/' + search])
const leavingSettings = ['/plugins', '/plugins/', '/settings?tab=plugins', '/settings/?tab=plugins',
  '/settings?tab=audit', '/settings/?tab=audit']
const steps = onSettings.map(to => [to, /lost: Network proxies/])
  .concat(leavingSettings.map(to => [to, /lost: Currency and exchange rates, Network proxies/]))
for (const slash of ['', '/']) for (const [to, lost] of steps) {
  test('a step from an edited proxy on /settings' + slash + ' to ' + to + ' asks first and names what it loses', async t => {
    const { page, tab, go, asks, rate, win } = await settingsPage(t, withProxies(proxy('a'), proxy('b')))
    await rate('CNY').input('7.5')
    await tab('proxies').click()
    await page.by('data-proxy-id', 'a').click()
    win.history.replaceState(win.history.state, '', '/settings' + slash + '?tab=proxies&proxy=a')
    assert.ok((await go('/settings?tab=proxies&proxy=b'))(), 'nothing to lose yet')
    const address = () => page.tags('input').find(i => i.name === 'address')
    await address().input('c.test:8080')
    assert.ok((await go(win.location.pathname + win.location.search))(), 'the same address loses nothing')
    const left = await go(to)
    assert.equal(left(), false)
    assert.match(asks().textContent, lost)
    await asks().button('Keep editing').click()
    assert.equal(left(), false)
    assert.equal(address().value, 'c.test:8080')
    const again = await go(to)
    await asks().button('Discard changes').click()
    assert.ok(again())
  })
}

test('a proxy without providers is deleted after one question, and a saved one closes its panel without one', async t => {
  const writes = []
  let list = [proxy('a'), proxy('b')]
  const { page, win, tab, asks } = await settingsPage(t, request => {
    if (request.method === 'GET') return withProxies(...list)(request)
    writes.push([request.method, request.path, request.body.revision])
    if (request.method === 'DELETE') { list = [proxy('b')]; return { id: 'a' } }
    return proxy('b', { revision: 4 })
  })
  await tab('proxies').click()
  await page.by('data-proxy-id', 'a').click()
  await page.button('Delete').click()
  assert.match(asks().textContent, /Delete Exit a\?.*saved credentials/)
  assert.equal(writes.length, 0)
  await asks().button('Delete').click()
  assert.equal(win.location.search, '?tab=proxies')
  assert.match(page.textContent, /Proxy deleted/)
  assert.ok(!page.by('data-proxy-id', 'a'))
  await page.by('data-proxy-id', 'b').click()
  assert.doesNotMatch(page.textContent, /Proxy deleted/)
  await page.tags('input').find(i => i.name === 'address').input('new.test:8080')
  await page.tags('form')[0].emit('submit')
  assert.ok(!asks())
  assert.equal(win.location.search, '?tab=proxies')
  assert.match(page.textContent, /Proxy saved/)
  assert.deepEqual(writes, [['DELETE', '/admin/api/proxies/a', 3], ['PUT', '/admin/api/proxies/b', 3]])
})

test('closing the proxy panel names only the proxy, and keeps the other sections', async t => {
  const { page, asks, rate, tab, go } = await settingsPage(t, () => undefined)
  await rate('CNY').input('7.5')
  await tab('proxies').click()
  await page.button('Add proxy').click()
  await page.tags('input').find(i => i.name === 'name').input('Team')
  assert.equal((await go('/models'))(), false)
  assert.match(asks().textContent, /lost: Currency and exchange rates, Network proxies/, 'leaving the page loses both')
  await asks().button('Keep editing').click()
  await page.button('Cancel').click()
  assert.doesNotMatch(asks().textContent, /Currency/)
  await asks().button('Discard changes').click()
  await tab('instance').click()
  assert.equal(rate('CNY').value, '7.5')
})

test('a currency save that conflicts keeps the own changes on top of the newer settings', async t => {
  let saved = rates(4)
  const writes = []
  const { page, rate } = await settingsPage(t, ({ path, method, body }) => {
    if (path !== '/admin/api/limits/settings') return
    if (method === 'GET') return saved
    writes.push(body)
    if (body.revision !== saved.revision) return failure(409, 'conflict-id')
    return saved = { revision: saved.revision + 1, settings: body.settings }
  })
  const submit = () => page.tags('form')[0].emit('submit')
  await rate('CNY').input('10')
  saved = rates(5, { CNY: 0.2, EUR: 1.25 })
  await submit()
  assert.match(page.by('data-testid', 'currency-conflict').textContent, /Someone else changed.*1 USD = 5 CNY · 1 USD = 0\.8 EUR/)
  assert.equal(rate('CNY').value, '10')
  // The rate that the other person added is not shown as removed here.
  assert.match(page.by('data-testid', 'currency-save').textContent, /1 change not saved1 USD = 10 CNY/)
  assert.doesNotMatch(page.by('data-testid', 'currency-save').textContent, /EUR/)
  await submit()
  assert.equal(writes.length, 1, 'nothing is overwritten blindly')
  await page.button('Keep my changes').click()
  await submit()
  assert.deepEqual(writes.at(-1), rates(5, { CNY: 0.1, EUR: 1.25 }))
  assert.match(page.textContent, /Currency settings saved/)
  assert.equal(rate('CNY').value, '10')
})

test('the policy in effect and the chosen mode stand apart, and each loss of protection is marked', async t => {
  const { page, find, toggle } = await guardrails(t, () => guardrailPolicy(7))
  const state = () => find('data-testid', 'guardrail-state').textContent
  const mode = value => page.tags('input').find(i => i.value === value)
  const card = value => mode(value).parentNode.textContent
  const marked = () => find('data-testid', 'guardrail-save').tags('p').filter(p => /text-warning/.test(p.getAttribute('class'))).map(p => p.textContent)
  assert.match(state(), /^In effect now/)
  assert.doesNotMatch(card('redact_restore'), /In effect now/)
  await mode('audit').click()
  assert.match(state(), /^Still in effect until you saveReversible redaction is on/)
  assert.match(card('redact_restore'), /In effect now/)
  assert.match(card('audit'), /Not saved/)
  await toggle('STRIPE_KEY').click()
  assert.deepEqual(marked(), ['Will not be checked, sent to the provider as it is: Stripe key', 'What is found is only recorded. The provider receives it.'])
  await page.button('Discard changes').click()
  await toggle('EMAIL').click()
  assert.match(find('data-testid', 'guardrail-save').textContent, /Will be checked: email address/)
  assert.deepEqual(marked(), [], 'more protection is no warning')
})

test('a mode that finds nothing is not marked as the one in effect', async t => {
  const { page, find } = await guardrails(t, () => {
    const policy = guardrailPolicy(7)
    return { ...policy, rules: policy.rules.map(r => ({ ...r, checked: false, selected: false })) }
  })
  await page.tags('input').find(i => i.value === 'audit').click()
  assert.match(find('data-testid', 'guardrail-state').textContent, /Nothing is checked/)
  for (const value of ['redact_restore', 'block', 'audit', 'off']) {
    assert.doesNotMatch(page.tags('input').find(i => i.value === value).parentNode.textContent, /In effect now/)
  }
})

test('the shell asks the page before every step of the user, and never before one of its own', () => {
  const read = file => require('node:fs').readFileSync(require('node:path').join(__dirname, '../web/src', file), 'utf8')
  const source = read('App.tsx')
  const navigate = source.slice(source.indexOf('const navigate ='), source.indexOf('React.useEffect(() => {\n    const onPop'))
  assert.match(navigate, /if \(replace\) go\(\)\s+else leavePage\(to, go\)/)
  assert.match(source, /import \{ leavePage \} from "@\/lib\/use-page-leave"/)
  assert.match(read('lib/use-page-leave.ts'), /export function leavePage\(to: string, go: \(\) => void\) \{\s+if \(window\.dispatchEvent\(new CustomEvent\("tollarch:before-navigate".*\)\)\) go\(\)\s+\}/)
  assert.equal(source.split('pushState').length, 2, 'no other way out of a page')
})

for (const failed of [true, false]) test('#676 a late delete ' + (failed ? 'failure' : 'success') + ' belongs to its proxy', async t => {
  const reply = Promise.withResolvers()
  const { page, win, tab, asks, calls } = await settingsPage(t, request => request.method === 'DELETE'
    ? reply.promise : withProxies(proxy('a'), proxy('b'))(request))
  await tab('proxies').click()
  await page.by('data-proxy-id', 'a').click()
  await page.button('Delete').click()
  await asks().button('Delete').click()
  assert.ok(page.button('Save').disabled)
  await act(async () => win.history.back())
  await page.by('data-proxy-id', 'b').click()
  assert.equal(page.button('Save').disabled, false)
  const address = page.tags('input').find(i => i.name === 'address')
  address.focus()
  await address.input('edited.test:1234')
  const reads = () => calls.filter(c => c.path === '/admin/api/proxies').length
  const before = reads()
  await act(async () => reply.resolve(failed ? failure(503, 'late-delete') : { id: 'a' }))
  assert.equal(win.location.search, '?tab=proxies&proxy=b')
  assert.ok(address === document.activeElement && address.isConnected)
  assert.equal(address.value, 'edited.test:1234')
  assert.equal(page.button('Save').disabled, false)
  if (failed) {
    const alert = page.by('data-state', 'error')
    assert.match(alert.textContent, /late-delete/)
    assert.match(alert.parentNode.textContent, /Exit a/)
  } else {
    assert.equal(reads(), before)
    await page.button('Cancel').click()
    await asks().button('Discard changes').click()
    assert.equal(reads(), before + 1)
  }
})

test('#676 leaving Settings while deleting keeps the error in that sign-in only', async t => {
  const reply = Promise.withResolvers()
  network(t, request => request.method === 'DELETE' ? reply.promise : withProxies(proxy('a'), proxy('b'))(request) ?? failure(503, 'other'))
  const { default: Settings } = await load('pages/settings.tsx')
  const { SessionContext, useSessionReads } = await load('lib/portal.ts')
  const me = { principal: { user: 'admin', admin: true } }
  function Shell({ away, user = me }) {
    return h(SessionContext.Provider, { value: useSessionReads(user) }, away ? null : h(Settings))
  }
  const page = await mount(t, Shell, { away: true })
  panelHistory(window, '/settings?tab=proxies&proxy=a')
  await page.render(Shell, {})
  await page.button('Delete').click()
  await page.by('data-dialog', '').button('Delete').click()
  await page.render(Shell, { away: true })
  await act(async () => reply.resolve(failure(503, 'while-away')))
  panelHistory(window, '/settings?tab=proxies')
  await page.render(Shell, {})
  assert.match(page.textContent, /Exit a.*while-away/)
  await page.render(Shell, { away: true })
  await page.render(Shell, { user: { principal: { user: 'another', admin: true } } })
  assert.doesNotMatch(page.textContent, /while-away/)
})

test('#676 proxy edits use the revision that filled the form', async t => {
  const { ProxyPanel } = await load('pages/settings/editor.tsx')
  const calls = network(t, () => failure(409, 'proxy-conflict'))
  const page = await mount(t, () => null)
  const show = revision => page.render(ProxyPanel, {
    panel: { id: 'a', select() {}, close() {} },
    proxies: { data: { echo_configured: false, proxies: [proxy('a', { revision })] }, reload() {} },
    onUnsaved() {}, done() {}, returnFocus() {},
  })
  await show(3)
  await page.tags('input').find(i => i.name === 'address').input('edited.test:1234')
  await show(4)
  await page.tags('form')[0].emit('submit')
  assert.equal(calls.find(c => c.method === 'PUT').body.revision, 3)
})

test('#676 late failure names the new proxy', async t => {
  const reply = Promise.withResolvers()
  const { page, tab, win, asks } = await settingsPage(t, r => r.method === 'POST' ? reply.promise : undefined)
  await tab('proxies').click()
  await page.button('Add proxy').click()
  await page.tags('input').find(i => i.name === 'name').input('Team West')
  await page.tags('input').find(i => i.name === 'address').input('west.test:8080')
  await page.tags('form')[0].emit('submit')
  await act(async () => win.history.back())
  await asks().button('Discard changes').click()
  await act(async () => reply.resolve(failure(503, 'create-failed')))
  assert.match(page.textContent, /Team West.*create-failed/)
})

test('#676 a late save refreshes the same proxy after reopening', async t => {
  const reply = Promise.withResolvers()
  let row = proxy('a')
  const { page, tab, win, asks, calls } = await settingsPage(t, request =>
    request.method === 'PUT' ? reply.promise : withProxies(row)(request))
  await tab('proxies').click()
  const open = () => page.by('data-proxy-id', 'a').click()
  const address = () => page.tags('input').find(i => i.name === 'address')
  await open()
  await address().input('new.test:9000')
  await page.tags('form')[0].emit('submit')
  await act(async () => win.history.back())
  await asks().button('Discard changes').click()
  await open()
  row = proxy('a', { address: 'new.test:9000', revision: 4 })
  await act(async () => reply.resolve(row))
  assert.equal(address().value, row.address)
  await page.tags('form')[0].emit('submit')
  assert.equal(calls.filter(c => c.method === 'PUT')[1].body.revision, 4)
})

for (const deleting of [true, false]) test('#494 a proxy opened again says that its ' + (deleting ? 'delete' : 'save') + ' still runs', async t => {
  const reply = Promise.withResolvers()
  const { page, tab, win, asks } = await settingsPage(t, request =>
    request.method === (deleting ? 'DELETE' : 'PUT') ? reply.promise : withProxies(proxy('a'))(request))
  await tab('proxies').click()
  const open = () => page.by('data-proxy-id', 'a').click()
  await open()
  if (deleting) {
    await page.button('Delete').click()
    await asks().button('Delete').click()
    await act(async () => win.history.back())
  } else {
    await page.tags('input').find(i => i.name === 'address').input('new.test:9000')
    await page.tags('form')[0].emit('submit')
    await act(async () => win.history.back())
    await asks().button('Discard changes').click()
  }
  await open()
  const line = page.all(n => n.getAttribute('role') === 'status').find(n => /still running/.test(n.textContent))
  assert.equal(line?.textContent, deleting
    ? 'Your delete of this proxy is still running. Closing this panel does not stop it.'
    : 'Your last save of this proxy is still running. Closing this panel does not stop it. You can edit again when it has finished.')
  assert.doesNotMatch(line.getAttribute('class') ?? '', /muted/)
  await act(async () => reply.resolve(failure(503, 'ends-the-test')))
})

test('#494 a refused late save names its proxy, and the proxy opened again shows what is stored after a refresh', async t => {
  const reply = Promise.withResolvers()
  let row = proxy('a')
  const { page, tab, win, asks, calls } = await settingsPage(t, request =>
    request.method === 'PUT' ? reply.promise : withProxies(row, proxy('b'))(request))
  await tab('proxies').click()
  const address = () => page.tags('input').find(i => i.name === 'address')
  const reads = () => calls.filter(c => c.path === '/admin/api/proxies' && c.method === 'GET').length
  await page.by('data-proxy-id', 'a').click()
  await address().input('mine.test:1')
  await page.tags('form')[0].emit('submit')
  await act(async () => win.history.back())
  await asks().button('Discard changes').click()
  await page.by('data-proxy-id', 'b').click()
  // Somebody else has saved it in between.
  row = proxy('a', { address: 'fresh.test:9000', revision: 4 })
  await act(async () => reply.resolve(failure(409, 'late-conflict')))
  const block = () => page.by('data-state', 'error').parentNode
  assert.match(block().textContent, /^Saving Exit a failedExit a has newer values than the ones you edited, so nothing was saved\. Reload the page to see them\..*late-conflict.*Dismiss$/)
  // The form of that proxy has a step of its own that reads it again.
  await act(async () => win.history.back())
  await page.by('data-proxy-id', 'a').click()
  assert.equal(address().value, 'a.test:8080')
  const before = reads()
  await page.button('Refresh').click()
  assert.equal(reads(), before + 1)
  assert.match(page.by('data-latest', '').textContent, /fresh\.test:9000/)
})

test('#494 dismissing the failure of another proxy takes only the message, and keeps the edits of the open form', async t => {
  const reply = Promise.withResolvers()
  const { page, tab, win, asks, calls } = await settingsPage(t, request =>
    request.method === 'PUT' ? reply.promise : withProxies(proxy('a'), proxy('b'))(request))
  await tab('proxies').click()
  const input = name => page.tags('input').find(i => i.name === name)
  const reads = () => calls.filter(c => c.path === '/admin/api/proxies' && c.method === 'GET').length
  await page.by('data-proxy-id', 'a').click()
  await input('address').input('mine.test:1')
  await page.tags('form')[0].emit('submit')
  await act(async () => win.history.back())
  await asks().button('Discard changes').click()
  await page.by('data-proxy-id', 'b').click()
  await input('name').input('Draft B')
  await act(async () => reply.resolve(failure(409, 'late-conflict')))
  const before = reads()
  await page.button('Dismiss').click()
  assert.doesNotMatch(page.textContent, /late-conflict/)
  // No read of the list: one that fails, or that no longer has this proxy, would take the form away.
  assert.equal(reads(), before)
  assert.equal(input('name').value, 'Draft B')
  assert.equal(win.location.search, '?tab=proxies&proxy=b')
})

for (const lost of ['no answer', 'an answer that cannot be read']) test('#494 a late first save with ' + lost + ' is not called failed', async t => {
  const reply = Promise.withResolvers()
  const { page, tab, win, asks } = await settingsPage(t, r => r.method === 'POST' ? reply.promise : undefined)
  await tab('proxies').click()
  await page.button('Add proxy').click()
  await page.tags('input').find(i => i.name === 'name').input('Office')
  await page.tags('input').find(i => i.name === 'address').input('west.test:8080')
  await page.tags('form')[0].emit('submit')
  await act(async () => win.history.back())
  await asks().button('Discard changes').click()
  // The proxy can exist by now: the server may have written it before the answer was lost.
  await act(async () => lost === 'no answer' ? reply.reject(new TypeError('fetch failed')) : reply.resolve(new Response('<html>', { status: 200 })))
  const block = page.by('data-state', 'error').parentNode.textContent
  assert.match(block, /^The save of Office was not confirmedIt may have gone through\. Reload the page and check the list of proxies before you try again\./)
  assert.doesNotMatch(block, /failed|Try again\./)
})

test('#676 each Add proxy form owns its own request', async t => {
  const reply = Promise.withResolvers()
  const { page, tab, win, asks } = await settingsPage(t, r => r.method === 'POST' ? reply.promise : undefined)
  await tab('proxies').click()
  await page.button('Add proxy').click()
  await page.tags('input').find(i => i.name === 'name').input('First office')
  await page.tags('input').find(i => i.name === 'address').input('west.test:8080')
  await page.tags('form')[0].emit('submit')
  await act(async () => win.history.back())
  await asks().button('Discard changes').click()
  await page.button('Add proxy').click()
  assert.equal(page.button('Save').disabled, false)
  await act(async () => reply.resolve(failure(503, 'first-error')))
  assert.match(page.by('data-state', 'error').parentNode.textContent, /First office/)
  assert.equal(page.button('Save').disabled, false)
})

test('#676 dismissing a seen proxy error clears it from the list and next visit', async t => {
  const { page, tab, asks } = await settingsPage(t, r => r.method === 'PUT' ? failure(503, 'seen-error') : withProxies(proxy('a'))(r))
  await tab('proxies').click()
  await page.by('data-proxy-id', 'a').click()
  await page.tags('input').find(i => i.name === 'address').input('west.test:8080')
  await page.tags('form')[0].emit('submit')
  assert.match(page.textContent, /seen-error/)
  await page.button('Cancel').click()
  await asks().button('Discard changes').click()
  assert.doesNotMatch(page.textContent, /seen-error/)
  await page.by('data-proxy-id', 'a').click()
  assert.doesNotMatch(page.textContent, /seen-error/)
})

test('#676 review a newer proxy before keeping an edited address', async t => {
  let row = proxy('a')
  const { page, tab, calls } = await settingsPage(t, r => {
    if (r.method !== 'PUT') return withProxies(row)(r)
    row = proxy('a', { revision: 4, name: 'Other office' })
    return failure(409, 'conflict')
  })
  await tab('proxies').click()
  await page.by('data-proxy-id', 'a').click()
  await page.tags('input').find(i => i.name === 'address').input('west.test:8080')
  await page.tags('form')[0].emit('submit')
  assert.match(page.by('data-latest', '').textContent, /Other office/)
  await page.by('data-keep-draft', '').click()
  await page.tags('form')[0].emit('submit')
  const second = calls.filter(c => c.method === 'PUT')[1].body
  assert.equal(second.revision, 4)
  assert.equal(second.name, 'Other office')
  assert.equal(second.address, 'west.test:8080')
})

test('#676 keep edits made while a reopened proxy reads the late save', async t => {
  const reply = Promise.withResolvers()
  const refresh = Promise.withResolvers()
  let saving = false
  const { page, tab, win, asks } = await settingsPage(t, r => {
    if (r.method === 'PUT') {
      saving = true
      return reply.promise
    }
    if (saving && r.path === '/admin/api/proxies') return refresh.promise
    return withProxies(proxy('a'))(r)
  })
  await tab('proxies').click()
  const open = () => page.by('data-proxy-id', 'a').click()
  const address = () => page.tags('input').find(i => i.name === 'address')
  await open()
  await address().input('east.test:9090')
  await page.tags('form')[0].emit('submit')
  await act(async () => win.history.back())
  await asks().button('Discard changes').click()
  await open()
  const row = proxy('a', { address: 'east.test:9090', revision: 4 })
  await act(async () => reply.resolve(row))
  await address().input('west.test:9090')
  await act(async () => refresh.resolve({ echo_configured: false, proxies: [row] }))
  assert.match(page.by('data-latest', '').textContent, /east.test:9090/)
  await page.by('data-keep-draft', '').click()
  assert.equal(address().value, 'west.test:9090')
})

for (const used of [false, true]) test('#676 refused proxy deletion stays visible, used=' + used, async t => {
  let row = proxy('a')
  const { page, tab, asks } = await settingsPage(t, r => {
    if (r.method !== 'DELETE') return withProxies(row)(r)
    row = proxy('a', used ? { connections: [{ id: 'lab', name: 'Research' }] } : { revision: 4, name: 'New office' })
    return failure(409, 'delete-id')
  })
  await tab('proxies').click()
  await page.by('data-proxy-id', 'a').click()
  await page.button('Delete').click()
  await asks().button('Delete').click()
  assert.match(page.textContent, /Proxy not deleted.*delete-id/)
  assert.doesNotMatch(page.textContent, /Someone saved|Your edits/)
  assert.equal(page.button('Save').disabled, false)
  if (used) {
    assert.match(page.textContent, /Research/)
    assert.doesNotMatch(page.textContent, /No provider uses it/)
    assert.ok(!page.tags('button').some(b => b.textContent === 'Delete'))
  } else assert.equal(page.tags('input').find(i => i.name === 'name').value, 'New office')
  await page.button('Cancel').click()
  assert.doesNotMatch(page.textContent, /delete-id/)
})

for (const change of [{ scheme: 'socks5' }, { address: 'elsewhere.test:9999' }]) test('#676 credentials stay at their destination ' + JSON.stringify(change), async t => {
  let row = proxy('a')
  const { page, tab, calls } = await settingsPage(t, r => {
    if (r.method !== 'PUT') return withProxies(row)(r)
    row = proxy('a', { revision: 4, ...change })
    return failure(409, 'save-id')
  })
  await tab('proxies').click()
  await page.by('data-proxy-id', 'a').click()
  const input = name => page.tags('input').find(i => i.name === name)
  const select = name => page.by('name', name)
  // The test DOM does not clear the previous option in a single select.
  for (const option of select('auth').options) option.selected = option.value === 'new'
  select('auth').value = 'new'
  await select('auth').emit('change')
  await input('username').input('office')
  await input('password').input('DUMMY')
  await page.tags('form')[0].emit('submit')
  await page.by('data-keep-draft', '').click()
  assert.equal(input('username').value, '')
  assert.equal(input('password').value, '')
  assert.ok(select('scheme').options.find(o => o.value === row.scheme).selected)
  assert.equal(calls.find(r => r.method === 'PUT').body.auth.password, 'DUMMY')
  assert.equal(input('address').value, row.address)
  assert.match(page.textContent, /Enter proxy credentials/)
  await page.tags('form')[0].emit('submit')
  assert.equal(calls.filter(r => r.method === 'PUT').length, 1)
})

test('#676 a late refused deletion reads the users and shows the same reason on reopening', async t => {
  const reply = Promise.withResolvers()
  let row = proxy('a')
  const { page, tab, asks, win } = await settingsPage(t, r => r.method === 'DELETE' ? reply.promise : withProxies(row)(r))
  await tab('proxies').click()
  const open = () => page.by('data-proxy-id', 'a').click()
  await open()
  await page.button('Delete').click()
  await asks().button('Delete').click()
  await act(async () => win.history.back())
  row = proxy('a', { connections: [{ id: 'lab', name: 'Research' }] })
  await act(async () => reply.resolve(failure(409, 'late-id')))
  const reason = page.by('data-state', 'error').textContent
  assert.match(reason, /Proxy not deleted.*still uses it/)
  await open()
  assert.equal(page.by('data-state', 'error').textContent, reason)
  assert.match(page.textContent, /Research/)
  assert.doesNotMatch(page.textContent, /No provider uses it/)
})

for (const [has_auth, credentials] of [[false, /Credentials · None/], [true, /8080Credentials saved/]]) test('#676 a refused deletion with edits offers the new revision, credentials ' + has_auth, async t => {
  let row = proxy('a', { has_auth })
  const { page, tab, asks, calls } = await settingsPage(t, r => {
    if (r.method !== 'DELETE') return withProxies(row)(r)
    row = proxy('a', { revision: 4, name: 'North office', has_auth })
    return failure(409, 'delete-id')
  })
  await tab('proxies').click()
  await page.by('data-proxy-id', 'a').click()
  const address = () => page.tags('input').find(i => i.name === 'address')
  await address().input('west.test:9000')
  const remove = async () => { await page.button('Delete').click(); await asks().button('Delete').click() }
  await remove()
  assert.match(page.by('data-latest', '').textContent, /North office/)
  assert.match(page.by('data-latest', '').textContent, credentials)
  await page.by('data-keep-draft', '').click()
  assert.equal(address().value, 'west.test:9000')
  await remove()
  assert.equal(calls.filter(c => c.method === 'DELETE')[1].body.revision, 4)
})

for (const key of ['scheme', 'address']) test('#676 editing proxy ' + key + ' explains cleared credentials', async t => {
  const { page } = await proxyPanel(t, proxy('a'))
  const auth = page.by('name', 'auth')
  auth.value = 'new'
  await auth.emit('change')
  const password = () => page.tags('input').find(i => i.name === 'password')
  await password().input('DUMMY')
  if (key === 'scheme') {
    const scheme = page.by('name', 'scheme')
    scheme.value = 'https'
    await scheme.emit('change')
  } else await page.tags('input').find(i => i.name === 'address').input('west.test:9090')
  assert.equal(password().value, '')
  assert.match(page.textContent, /credentials were cleared/)
})
