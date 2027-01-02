const { test } = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const nodePath = require('node:path')
const sealEnvKey = fs.readFileSync(nodePath.join(__dirname, '..', 'internal', 'seal', 'seal.go'), 'utf8').match(/\bEnvSealKey\s*=\s*"(TOLLARCH_[A-Z0-9_]+)"/)[1]
const { h, load, mount, network, markup, failure, settle, act, plainPages } = require('./portal-react.cjs')
plainPages.sheet = new RegExp(plainPages.sheet.source + '|pages/vendors\\.tsx$')

plainPages.dialog = new RegExp(plainPages.dialog.source + '|pages/vendors/catalog\\.tsx$')
plainPages.select = /\/src\/pages\/(models|tools|cli|reference|keys|people\/(group|panel|member))|pages\/vendors\/catalog\.tsx$/

const presets = Array.from({ length: 24 }, (_, i) => ({
  id: 'lab' + i, name: 'Lab ' + i, model_catalog: true,
  group: ['other', 'cloud', 'aggregator'][i % 3],
  deployments: [{ model: 'suggestion', protocol: 'openai-chat', base_url: 'https://lab' + i + '.invalid/v1' }],
}))
const directory = {
  presets, protocols: [{ id: 'openai-chat', name: 'Chat' }, { id: 'anthropic', name: 'Messages' }],
  channels: [], proxy_profiles: ['system', 'direct'], channel_status: {}, groups: [],
}
// A dropdown keeps a hidden native select in the form; it takes the choice here.
async function choose(page, label, value) {
  const select = page.tags('label').find(n => n.textContent === label).parentNode.tags('select')[0]
  select.value = value
  await select.emit('change')
}
// Nothing is ticked at first, so a test that saves picks its model.
const pick = (page, id = 'suggestion') => page.by('data-model-id', id).tags('input')[0].click()
const route = {
  name: 'Messages', id: 'saved', revision: 3, priority: 1, protocol: 'anthropic',
  base_path: '/messages', public_model: 'model', upstream_model: 'lab/model', weight: 2, enabled: true,
}
const account = {
  id: 'lab', name: 'Research <Lab>', revision: 17, base_url: 'https://lab0.invalid/v1',
  provider: 'lab0', has_secret: true, masked_hint: 'mask-123', default_groups: ['ops'], proxy: 'direct',
  weight: 3, auto_sync: true, deployments: [route, { ...route, id: 'second', protocol: 'openai-chat', base_path: '' }],
}

async function editor(t, props = {}, handle) {
  const calls = network(t, request => {
    if (request.path === '/admin/api/entitlements') return props.entitlements ?? {
      groups: [{ name: 'research' }, { name: 'ops' }, { name: 'admins', admin: true }], default_groups: ['research'],
    }
    if (request.path === '/auth/info') return props.auth ?? { password: true }
    if (request.path === '/admin/api/model-catalog') return { available: true, models: [] }
    return handle(request)
  })
  const { AccountEditor } = await load('pages/vendors/editor.tsx')
  const reports = []
  const page = await mount(t, AccountEditor, {
    directory, accounts: [], completed: list => reports.push(...list), ...props,
  })
  return {
    page, reports, calls, key: page.by('id', 'provider-key'), inputs: page.tags('input'),
    submit: () => page.tags('form')[0].emit('submit'),
    writes: () => calls.filter(c => c.method !== 'GET'),
  }
}

async function sharedEditor(t, handle) {
  const { AccountEditor } = await load('pages/vendors/editor.tsx')
  const { SessionContext, useSessionReads } = await load('lib/portal.ts')
  const me = { principal: { user: 'admin', admin: true } }
  const reports = []
  const calls = network(t, request => {
    if (request.path === '/portal/api/me') return me
    if (request.path === '/admin/api/entitlements') return { groups: [], default_groups: [] }
    if (request.path === '/auth/info') return { password: true }
    if (request.path === '/admin/api/model-catalog') return { available: true, models: [] }
    return handle(request)
  })
  function SignedIn() {
    return h(SessionContext.Provider, { value: useSessionReads(me) },
      h(AccountEditor, { directory, accounts: [], completed: list => reports.push(...list) }))
  }
  const page = await mount(t, SignedIn)
  await page.by('id', 'provider-key').input('DRAFT_MARKER')
  return { page, reports, writes: () => calls.filter(c => c.method !== 'GET') }
}

test('shared entitlement refresh keeps the draft and discovered models in the account editor', async t => {
  const { page, writes } = await sharedEditor(t, () => ({ model_cards: [{ id: 'live' }], truncated: false }))
  await page.by('data-testid', 'vendor-discover').click()
  assert.deepEqual(writes().map(c => [c.method, c.path]), [['POST', '/admin/api/provider-models/lab0']])
  assert.ok(page.by('data-model-id', 'live'))
  assert.equal(page.by('id', 'provider-key').value, 'DRAFT_MARKER')
  assert.doesNotMatch(page.textContent, /DRAFT_MARKER/)
})

test('shared entitlement refresh allows a saved account to publish and report its result exactly once', async t => {
  let saved
  const { page, reports, writes } = await sharedEditor(t, ({ path, body }) => {
    if (path === '/admin/api/connections') {
      saved = { ...account, id: body.id, auto_sync: false, revision: 1, deployments: [] }
      return saved
    }
    return {
      connection: { ...saved, revision: 2 },
      results: [{ upstream_model: 'suggestion', deployments: [{ protocol: 'openai-chat', status: 'enabled' }] }],
    }
  })
  await pick(page)
  await page.tags('form')[0].emit('submit')
  assert.deepEqual(writes().map(c => [c.method, c.path]), [
    ['POST', '/admin/api/connections'], ['POST', '/admin/api/connections/' + saved.id + '/publish'],
  ])
  assert.deepEqual(writes()[1].body, { models: ['suggestion'], groups: 'inherit', revision: 1, probe: true })
  assert.equal(reports.length, 1)
  assert.equal(reports[0].results[0].deployments[0].status, 'enabled')
  assert.equal(page.by('id', 'provider-key').value, '')
})

test('#126 provider results offer invitations only for local accounts with a member group', async () => {
  const { canInviteMembers } = await load('pages/vendors/results.tsx')
  assert.equal(canInviteMembers({ password: true }, [{ admin: false }]), true)
  assert.equal(canInviteMembers({ password: true }, [{ admin: true }]), false)
  assert.equal(canInviteMembers({ password: false }, [{ admin: false }]), false)
  assert.equal(canInviteMembers({}, [{ admin: false }]), false)
})

test('#126 provider results hook asks for local auth when a member group exists', async t => {
  const { useInviteAvailable } = await load('pages/vendors/results.tsx')
  const calls = network(t, ({ path }) => path === '/auth/info' ? { password: true } : failure(404, 'other'))
  let seen
  function LocalProbe({ groups }) { seen = useInviteAvailable({ ...directory, groups }); return null }
  await mount(t, LocalProbe, { groups: [{ name: 'eng', admin: false }] })
  await settle()
  assert.equal(seen, true)
  assert.deepEqual(calls.map(c => c.path), ['/auth/info'])
})

test('#126 provider results hook hides invitations for OIDC deployments', async t => {
  const { useInviteAvailable } = await load('pages/vendors/results.tsx')
  const calls = network(t, ({ path }) => path === '/auth/info' ? { oidc: true } : failure(404, 'other'))
  let seen
  function OidcProbe({ groups }) { seen = useInviteAvailable({ ...directory, groups }); return null }
  await mount(t, OidcProbe, { groups: [{ name: 'eng', admin: false }] })
  await settle()
  assert.equal(seen, false)
  assert.deepEqual(calls.map(c => c.path), ['/auth/info'])
})

test('#126 the Add provider form offers the default group and opens new models to it by default', async t => {
  let saved
  const { page, submit, writes, key } = await editor(t, {
    entitlements: { groups: [{ name: 'selfhost' }, { name: 'ops' }, { name: 'admins', admin: true }], default_groups: [] },
  }, ({ path, body }) => {
    if (path === '/admin/api/connections') {
      saved = { ...account, id: body.id, default_groups: body.default_groups, revision: 1, deployments: [] }
      return saved
    }
    return { connection: { ...saved, revision: 2 }, results: [{ upstream_model: 'suggestion', public_model: 'model',
      groups_status: 'applied', groups: ['selfhost'], deployments: [{ protocol: 'openai-chat', status: 'enabled' }] }] }
  })
  await settle()
  const trigger = page.by('data-group-picker-trigger', '')
  assert.match(page.by('data-group-tag', 'selfhost').textContent, /Default group/)
  assert.match(page.by('data-testid', 'vendor-draft-summary').textContent, /Default group/)
  assert.equal(page.tags('input').find(i => i.name === 'groups' && i.value === 'selfhost').checked, true)
  await trigger.click()
  const options = page.all(n => n.attrs.has('data-group-option')).map(n => [n.getAttribute('data-group-option'), n.textContent])
  assert.deepEqual(options.map(([id]) => id), ['selfhost', 'ops'])
  assert.match(options[0][1], /Default group/)
  await key.input('DRAFT_MARKER')
  await pick(page)
  await submit()
  assert.deepEqual(writes().slice(0, 2).map(({ path }) => path), ['/admin/api/connections', '/admin/api/connections/' + saved.id + '/publish'])
  assert.deepEqual(writes()[0].body.default_groups, ['selfhost'])
  assert.deepEqual(writes()[1].body.groups, 'inherit')
})

test('#126 provider results and draft review name the built-in default group', async () => {
  const { Results } = await load('pages/vendors/results.tsx')
  const { LatestAccount } = await load('pages/vendors/latest-account.tsx')
  const reports = [{ name: account.name, account, results: [{ public_model: 'model', upstream_model: 'model',
    groups_status: 'applied', groups: ['selfhost'], deployments: [{ protocol: 'openai-chat', status: 'enabled' }] }] }]
  const en = markup(Results, { directory, reports })
  assert.match(en, /Default group/)
  assert.doesNotMatch(en, /selfhost/)
  const zh = markup(Results, { directory, reports }, 'zh-CN')
  assert.match(zh, /默认分组/)
  assert.doesNotMatch(zh, /selfhost/)
  const latest = markup(LatestAccount, { before: { ...account, default_groups: [] }, current: { ...account, default_groups: ['selfhost'] }, directory })
  assert.match(latest, /Default group/)
  assert.doesNotMatch(latest, /Selfhost/)
})

test('admin_3field_minimal_surface', async t => {
  const { page, key, inputs, writes } = await editor(t)
  await act(() => new Promise(done => setTimeout(done, 230)))
  const advanced = page.tags('summary').find(n => n.textContent === 'More settings').parentNode
  assert.equal(advanced.getAttribute('open'), null)
  assert.equal(key.type, 'password')
  assert.equal(key.closest('details'), null)
  const visible = page.tags('input').filter(input => !input.closest('details'))
  assert.equal(visible.filter(i => i.name === 'preset').length, 6)
  assert.deepEqual(visible.filter(i => i !== key && i.name !== 'preset').map(i => i.type), ['search', 'checkbox'])
  assert.equal(page.by('data-model-id', 'suggestion').tags('input')[0].checked, false)
  assert.equal(page.by('data-testid', 'vendor-submit').disabled, true)
  await pick(page)
  assert.equal(page.by('data-testid', 'vendor-submit').disabled, false)
  assert.ok(page.by('data-testid', 'vendor-discover'))
  assert.equal(page.by('data-testid', 'vendor-submit').closest('footer'), page.button('Cancel').closest('footer'))
  for (const label of ['Base URL', 'Outbound proxy', 'Weight', 'Credential environment variable', 'Default prices', 'Default groups'])
    assert.ok(advanced.textContent.includes(label), label)
  assert.ok(page.by('aria-label', 'Model ID at the provider').closest('details'))
  const groups = inputs.filter(i => i.name === 'groups')
  assert.deepEqual(groups.map(i => [i.value, i.checked]), [['research', true], ['ops', false]])
  await page.by('data-group-picker-trigger', '').click()
  await page.by('data-group-option', 'ops').click()
  assert.ok(page.by('data-group-tag', 'ops'))
  assert.equal(groups.find(i => i.value === 'ops').checked, true)
  await page.by('data-group-remove', 'ops').click()
  assert.equal(groups.find(i => i.value === 'ops').checked, false)
  assert.ok(globalThis.document.activeElement === page.by('data-group-picker-trigger', ''), 'the focus stays in the picker')
  assert.deepEqual(writes(), [])
})

test('a full-page provider editor sets the focus margin from the sticky footer height', async t => {
  let observed, notify
  const Observer = globalThis.ResizeObserver
  globalThis.ResizeObserver = class {
    constructor(callback) { notify = callback }
    observe(node) { observed = node }
    disconnect() { observed = undefined }
  }
  t.after(() => { globalThis.ResizeObserver = Observer })
  const { page } = await editor(t, { fullPage: true })
  await settle()
  const form = page.tags('form')[0]
  const fieldset = page.tags('fieldset')[0]
  const footer = page.tags('footer')[0]
  assert.equal(observed, footer)
  assert.equal(form.style['--vendor-footer-space'], 'calc(0px + 0.5rem)')
  assert.match(fieldset.getAttribute('class'), /max-sm:\[&_button\]:scroll-mb-\(--vendor-footer-space\)/)
  assert.match(fieldset.getAttribute('class'), /max-sm:\[&_input\]:scroll-mb-\(--vendor-footer-space\)/)
  assert.match(fieldset.getAttribute('class'), /max-sm:\[&_button\]:scroll-mt-\(--vendor-focus-top\)/)
  assert.match(fieldset.getAttribute('class'), /max-sm:\[&_input\]:scroll-mt-\(--vendor-focus-top\)/)
  footer.getBoundingClientRect = () => ({ height: 237.4 })
  await act(async () => notify())
  assert.equal(form.style['--vendor-footer-space'], 'calc(238px + 0.5rem)')
})

test('the API key placeholder fits a phone and keeps the full paste hint below the field', async t => {
  const assertKeyField = (page, hints, placeholder = 'Paste a key') => {
    const key = page.by('id', 'provider-key')
    const expected = Array.isArray(hints) ? hints : [hints]
    assert.equal(key.getAttribute('placeholder'), placeholder)
    const describedby = key.getAttribute('aria-describedby')
    assert.ok(describedby, 'the hints describe the key field')
    assert.deepEqual(describedby.split(/\s+/).map(id => page.by('id', id)?.textContent ?? null), expected)
  }
  const preset = (id, name) => ({ ...presets[0], id, name })
  const bedrock = preset('amazon-bedrock', 'Amazon Bedrock')
  const vertex = preset('google-vertex', 'Google Vertex AI')
  const bedrockHint = 'Bedrock API key or AWS IAM credentials (AKIA...:secret, JSON, or AWS_ACCESS_KEY_ID block)'
  const vertexHint = 'Paste Service Account JSON directly'
  const keepHint = 'Leave blank to keep the saved key.'
  const credErrHint = 'Existing key cannot be decrypted — enter a new key to overwrite it.'
  const bedrockAccount = { ...account, provider: 'amazon-bedrock' }
  const vertexAccount = { ...account, provider: 'google-vertex' }
  const credErrDirectory = (presetsList) => ({
    ...directory, presets: presetsList, channel_status: { saved: { state: 'credential_error' } },
  })
  await t.test('new provider', async t => {
    const { page } = await editor(t)
    assertKeyField(page, 'Paste a key, .env, Claude/Codex config, or cURL')
  })
  await t.test('custom endpoint', async t => {
    const { page } = await editor(t, { directory: { ...directory, presets: [] } })
    assertKeyField(page, 'Paste a key or cURL command, or leave blank if no key is required')
  })
  await t.test('Bedrock', async t => {
    const { page } = await editor(t, { directory: { ...directory, presets: [bedrock] } })
    assertKeyField(page, bedrockHint)
  })
  await t.test('Vertex', async t => {
    const { page } = await editor(t, { directory: { ...directory, presets: [vertex] } })
    assertKeyField(page, vertexHint)
  })
  await t.test('saved key', async t => {
    const { page } = await editor(t, { account })
    assertKeyField(page, keepHint)
  })
  await t.test('credential error', async t => {
    const { page } = await editor(t, {
      account, directory: { ...directory, channel_status: { saved: { state: 'credential_error' } } },
    })
    assertKeyField(page, credErrHint)
  })
  await t.test('saved Bedrock key keeps its format hint', async t => {
    const { page } = await editor(t, { account: bedrockAccount, directory: { ...directory, presets: [bedrock] } })
    assertKeyField(page, [keepHint, bedrockHint])
  })
  await t.test('saved Vertex key keeps its format hint', async t => {
    const { page } = await editor(t, { account: vertexAccount, directory: { ...directory, presets: [vertex] } })
    assertKeyField(page, [keepHint, vertexHint])
  })
  await t.test('credential-error Bedrock account keeps its format hint', async t => {
    const { page } = await editor(t, {
      account: bedrockAccount, directory: credErrDirectory([bedrock]),
    })
    assertKeyField(page, [credErrHint, bedrockHint])
  })
  await t.test('credential-error Vertex account keeps its format hint', async t => {
    const { page } = await editor(t, {
      account: vertexAccount, directory: credErrDirectory([vertex]),
    })
    assertKeyField(page, [credErrHint, vertexHint])
  })
  await t.test('Chinese copy', async t => {
    const { LOCALE_KEY } = await load('lib/prefs.ts')
    const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
    Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
      getItem: key => key === LOCALE_KEY ? 'zh-CN' : null, setItem() {}, removeItem() {},
    } })
    t.after(() => previous ? Object.defineProperty(globalThis, 'localStorage', previous) : delete globalThis.localStorage)
    const { page } = await editor(t)
    await settle()
    assertKeyField(page, '粘贴密钥、.env、Claude/Codex 配置或 cURL 命令', '粘贴密钥')
  })
  await t.test('Chinese saved Bedrock key keeps both hints', async t => {
    const { LOCALE_KEY } = await load('lib/prefs.ts')
    const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
    Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
      getItem: key => key === LOCALE_KEY ? 'zh-CN' : null, setItem() {}, removeItem() {},
    } })
    t.after(() => previous ? Object.defineProperty(globalThis, 'localStorage', previous) : delete globalThis.localStorage)
    const { page } = await editor(t, { account: bedrockAccount, directory: { ...directory, presets: [bedrock] } })
    await settle()
    assertKeyField(page, [
      '留空可保留已存密钥。',
      'Bedrock API 密钥或 AWS IAM 凭证（AKIA...:secret、JSON 或粘贴 AWS_ACCESS_KEY_ID 配置块）',
    ], '粘贴密钥')
  })
})

test('Escape and Tab close the list of groups and leave from the picker', async t => {
  const { page } = await editor(t)
  const trigger = page.by('data-group-picker-trigger', '')
  const search = () => page.all(n => n.getAttribute('role') === 'combobox' && n.getAttribute('aria-expanded') === 'true' && n.tagName === 'INPUT')[0]
  for (const event of [{ key: 'Escape' }, { key: 'Tab', shiftKey: true }]) {
    await trigger.click()
    search().focus()
    await search().emit('keydown', event)
    assert.ok(!search(), event.key + ' closes the list')
    assert.ok(globalThis.document.activeElement === trigger, event.key + ' goes on from the picker')
  }
  // The name says what the field is and what no choice means.
  for (const g of page.all(n => n.getAttribute('data-group-remove'))) await g.click()
  assert.match(trigger.getAttribute('aria-label'), /Admins only/)
  assert.ok(trigger.getAttribute('aria-label').includes(trigger.textContent))
  // The arrows bring the marked group into view.
  await trigger.click()
  const seen = []
  for (const option of page.all(n => n.getAttribute('data-group-option'))) option.scrollIntoView = () => seen.push(option.getAttribute('data-group-option'))
  for (const key of ['ArrowDown', 'ArrowUp']) await search().emit('keydown', { key })
  assert.deepEqual(seen, ['ops', 'research'])
  await search().emit('keydown', { key: 'Escape' })
  // Forward, "select all" comes between the search and the field after the picker.
  await trigger.click()
  const all = page.by('data-group-bulk', '')
  search().focus()
  await search().emit('keydown', { key: 'Tab' })
  assert.ok(search(), 'Tab goes to "select all" first')
  all.focus()
  await all.emit('keydown', { key: 'Tab', shiftKey: true })
  assert.ok(search(), 'and back to the search')
  await all.emit('keydown', { key: 'Tab' })
  assert.ok(!search(), 'then it leaves the list')
  assert.ok(globalThis.document.activeElement === trigger)
})

test('nothing is ticked until the administrator picks, and suggestions stay listed', async t => {
  const { page, writes } = await editor(t, {}, () => ({ model_cards: [{ id: 'live' }], truncated: false }))
  const box = id => page.by('data-model-id', id)?.tags('input')[0]
  const chips = () => page.all(n => n.attrs.has('data-chip')).map(n => n.getAttribute('data-chip'))
  assert.equal(box('suggestion').checked, false)
  assert.deepEqual(chips(), [])
  await pick(page)
  assert.deepEqual(chips(), ['suggestion'])
  await page.tags('input').find(i => i.value === 'lab1').click()
  assert.equal(box('suggestion').checked, false)
  assert.deepEqual(chips(), [])
  // The provider's own list replaces the suggestions and is not ticked either.
  await page.by('id', 'provider-key').input('DRAFT_MARKER')
  await page.by('data-testid', 'vendor-discover').click()
  assert.equal(box('suggestion'), undefined)
  assert.equal(box('live').checked, false)
  assert.deepEqual(chips(), [])
  assert.equal(writes().length, 1)
})

test('provider selection keeps six native radios, grouped search and a final custom choice', async t => {
  const { page, inputs, writes } = await editor(t, { accounts: [account] })
  const radios = inputs.filter(i => i.name === 'preset')
  assert.ok(radios.every(i => i.type === 'radio'))
  assert.deepEqual(radios.map(i => i.value).sort(), presets.map(p => p.id).sort())
  assert.deepEqual(radios.filter(i => i.checked).map(i => i.value), ['lab1'])
  assert.deepEqual(page.tags('h4').map(n => n.textContent), ['Model labs', 'Cloud platforms', 'Aggregators'])
  const search = page.by('aria-label', 'Find a provider')
  assert.ok(search.closest('details'))
  await search.input('lab 22')
  const found = search.closest('details').tags('input').filter(i => i.type === 'radio')
  assert.deepEqual(found.map(i => i.value), ['lab22'])
  await found[0].click()
  assert.ok(page.textContent.includes('https://lab22.invalid/v1'))
  assert.deepEqual(writes(), [])
  await page.by('data-testid', 'vendor-custom').click()
  assert.equal(page.by('data-testid', 'vendor-discover').disabled, true)
  assert.equal(page.tags('input').find(i => i.type === 'url').closest('details'), null)
  assert.equal(page.all(n => n.attrs.has('data-model-id')).length, 0)
})

test('pasting a command and changing providers never probe or retain a prior credential', async t => {
  // The steps are quicker than the catalog read delay; a slow machine must not change that.
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { page, key, inputs, writes, calls } = await editor(t, {}, () =>
    ({ model_cards: [{ id: 'live' }], truncated: false }))
  const command = 'curl https://lab1.invalid/v1/chat/completions -H "Authorization: Bearer PRIVATE_MARKER" -d \'{"model":"beta"}\''
  const paste = await key.emit('paste', { clipboardData: { getData: () => command } })
  assert.ok(paste.defaultPrevented)
  assert.equal(key.value, 'PRIVATE_MARKER')
  assert.doesNotMatch(page.textContent, /PRIVATE_MARKER/)
  await inputs.find(i => i.value === 'lab2').click()
  assert.equal(key.value, '')
  await key.input('NEW_MARKER')
  await page.by('aria-label', 'Find a model').input('live')
  assert.deepEqual(writes(), [])
  assert.ok(calls.every(c => !/MARKER|invalid/.test(c.search)))
  await page.by('data-testid', 'vendor-discover').click()
  assert.equal(writes().length, 1)
  assert.equal(writes()[0].path, '/admin/api/provider-models/lab2')
  assert.deepEqual(writes()[0].body, { base_url: 'https://lab2.invalid/v1', proxy: 'system', api_key: 'NEW_MARKER' })
  assert.ok(page.by('data-model-id', 'live'))
  assert.equal(page.by('data-model-id', 'suggestion'), undefined)
})

test('renaming preserves proxy, groups, protocol siblings and revisions without sending saved secrets or prices', async t => {
  const rate_card = { currency: 'USD', input_microdollars_per_1m: 270049, output_microdollars_per_1m: 75000 }
  const { page, inputs, key, submit, writes } = await editor(t, {
    account: { ...account, api_key: 'HIDDEN', rate_card },
  }, ({ body }) => ({ ...body, revision: 18 }))
  assert.equal(key.value, '')
  assert.doesNotMatch(page.textContent, /HIDDEN/)
  assert.match(page.textContent, /Re-encrypt saved key/)
  assert.equal(inputs.find(i => i.name === 'input_microdollars_per_1m').value, '0.270049')
  await inputs.find(i => i.value === account.name).input('Renamed')
  await submit()
  assert.equal(writes().length, 1)
  const { path, method, body } = writes()[0]
  assert.equal(path, '/admin/api/connections/lab')
  assert.equal(method, 'PUT')
  assert.equal(body.name, 'Renamed')
  assert.equal(body.proxy, 'direct')
  assert.equal(body.revision, 17)
  assert.deepEqual(body.default_groups, ['ops'])
  assert.deepEqual(body.deployments, account.deployments)
  assert.doesNotMatch(JSON.stringify(body), /masked_hint|api_key|rate_card|HIDDEN|rotate_key/)
})

test('origin changes clear typed keys, require replacement and confirm the impact before rotation', async t => {
  const { page, inputs, key, submit, writes } = await editor(t, { account }, ({ body }) => ({ ...body, revision: 18 }))
  await key.input('OLD_MARKER')
  await inputs.find(i => i.type === 'url').input('https://new.invalid')
  assert.equal(key.value, '')
  await submit()
  assert.deepEqual(writes(), [])
  await key.input('NEW_MARKER')
  await submit()
  assert.deepEqual(writes(), [])
  assert.ok(page.by('role', 'alert'))
  await submit()
  assert.equal(writes().length, 1)
  const { body } = writes()[0]
  assert.equal(body.api_key, 'NEW_MARKER')
  assert.equal(body.rotate_key, true)
  assert.equal(body.weight, 3)
  assert.equal(body.deployments[0].weight, 2)
  assert.equal(key.value, '')
})

test('custom addresses precede the key, never query a preset and redact blocked network details', async t => {
  const blocked = Response.json({ error: { type: 'egress_address_blocked', message: 'private detail' } }, {
    status: 403, headers: { 'X-Tollarch-Request-Id': 'blocked-id' },
  })
  const { page, calls, key } = await editor(t, { directory: { ...directory, presets: [] } }, () => blocked)
  const fields = page.tags('input')
  const address = fields.find(n => n.type === 'url')
  assert.ok(fields.indexOf(address) < fields.indexOf(key))
  const probe = page.by('data-testid', 'vendor-discover')
  assert.ok(probe.disabled)
  await address.input('https://custom.invalid/v1')
  await key.input('PRIVATE_MARKER')
  await probe.click()
  assert.deepEqual(calls.map(c => c.path), ['/admin/api/entitlements', '/admin/api/provider-models/custom'])
  assert.match(page.textContent, /TOLLARCH_EGRESS_ALLOW_CIDRS/)
  assert.match(page.textContent, /blocked-id/)
  assert.doesNotMatch(page.textContent, /private detail|PRIVATE_MARKER/)
  const slug = fields.find(n => n.name === 'provider')
  const pattern = new RegExp('^(?:' + slug.getAttribute('pattern') + ')$', 'v')
  assert.ok(pattern.test('relay-team'))
  for (const invalid of ['x', 'Upper', 'vendor/name', 'a'.repeat(33)]) assert.ok(!pattern.test(invalid))
})

const detected = (id, rate = {}) => ({ id, suggested_rate_card: { currency: 'USD',
  input_microdollars_per_1m: 0, output_microdollars_per_1m: 2500001, ...rate } })

async function offerEditor(t, cards) {
  let saved
  const { page, key, writes, submit, reports } = await editor(t, {}, ({ path, method, body }) => {
    if (path.endsWith('/lab0')) return { model_cards: cards, truncated: false }
    if (path.endsWith('/connections')) return saved = { ...body, revision: 1, auto_sync: false }
    if (method === 'PUT') return saved = { ...body, revision: body.revision + 1 }
    const deployments = body.models.map(id => ({ ...route, id, upstream_model: id, enabled: body.probe }))
    saved = { ...saved, deployments, revision: saved.revision + 1 }
    return { connection: saved, results: body.models.map(id => ({ upstream_model: id, groups_status: 'unchanged',
      deployments: [{ status: body.probe ? 'reenabled' : 'staged' }] })) }
  })
  const action = name => page.by('data-testid', 'vendor-' + name)
  await key.input('DRAFT_MARKER')
  await action('discover').click()
  return { page, action, writes, submit, reports }
}

test('#28 ten selected models, one price review across filters, one ordinary save and test', async t => {
  const cards = Array.from('abcdefghij', c => detected('orbit-' + c))
  cards[0] = detected(cards[0].id, { currency: 'CNY', cache_read_microdollars_per_1m: 0, cache_write_microdollars_per_1m: 312500 })
  const { page, action, writes, submit, reports } = await offerEditor(t, cards)
  assert.ok(!action('review-suggestions'))
  await action('select-filtered').click()
  const search = page.by('aria-label', 'Find a model')
  await search.input('orbit-b')
  assert.equal(page.all(n => n.attrs.has('data-model-id')).length, 1)
  assert.ok(action('review-suggestions'), 'expected review for all ten eligible picks despite the filter')
  await action('review-suggestions').click()
  const reviewed = () => page.all(n => n.attrs.has('data-suggestion'))
  assert.deepEqual(reviewed().map(n => n.getAttribute('data-suggestion')).sort(), cards.map(m => m.id))
  const first = page.by('data-suggestion', 'orbit-a').textContent
  assert.match(first, /CNY/)
  assert.match(first, /Input\s*0.*Output\s*2\.500001.*Cache read\s*0.*Cache write\s*0\.3125/)
  assert.doesNotMatch(page.by('data-suggestion', 'orbit-b').textContent, /Cache/)
  assert.match(page.by('data-dialog', '').textContent, /custom prices.*group access/i)
  await action('cancel-suggestions').click()
  assert.equal(reviewed().length, 0)
  assert.ok(action('adopt-suggested-rate'))
  await action('review-suggestions').click()
  await action('apply-suggestions').click()
  assert.equal(writes().length, 1)
  assert.equal(search.value, 'orbit-b')
  assert.ok(!action('review-suggestions'))
  await search.input('')
  assert.equal(action('model-list').tags('input').filter(n => n.checked).length, 10)
  assert.ok(!action('adopt-suggested-rate'))
  await submit()
  const [, create, stage, edit, publish] = writes()
  assert.equal(writes().length, 5)
  assert.deepEqual(create.body.deployments, [])
  assert.deepEqual(stage.body, { models: cards.map(m => m.id), groups: 'inherit', revision: 1, probe: false })
  assert.equal(edit.method, 'PUT')
  assert.deepEqual(edit.body.deployments.map(d => [d.upstream_model, d.rate_card]), cards.map(m => [m.id, m.suggested_rate_card]))
  assert.deepEqual(publish.body, { ...stage.body, revision: 3, probe: true })
  assert.equal(reports[0].results.filter(r => r.groups_status === 'review').length, 10)
  assert.ok(reports[0].results.every(r => r.deployments.every(d => d.status === 'enabled')), 'a new model enabled for the first time says so')
})

test('#126 a recognized compatible model prefills its catalog price and cache prices', async t => {
  const card = { id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6', release_date: '2025-09-29',
    suggested_rate_card: { source: 'catalog', currency: 'USD', input_microdollars_per_1m: 3_000_000,
      output_microdollars_per_1m: 15_000_000, cache_read_microdollars_per_1m: 300_000, cache_write_microdollars_per_1m: 3_750_000 } }
  const { page, writes, submit } = await offerEditor(t, [card])
  const row = page.by('data-model-id', card.id)
  assert.match(row.textContent, /3\.00 \/ 15\.00/)
  assert.equal(row.by('data-testid', 'vendor-adopt-suggested-rate'), undefined)
  await row.tags('input')[0].click()
  await submit()
  const [, create, stage, edit, publish] = writes()
  assert.equal(writes().length, 5)
  assert.equal(create.body.deployments.length, 0)
  assert.equal(stage.body.probe, false)
  assert.deepEqual(edit.body.deployments.map(d => [d.upstream_model, d.rate_card]), [[card.id, {
    currency: 'USD', input_microdollars_per_1m: 3_000_000, output_microdollars_per_1m: 15_000_000,
    cache_read_microdollars_per_1m: 300_000, cache_write_microdollars_per_1m: 3_750_000 }]])
  assert.equal(publish.body.probe, true)
})

test('#126 a removed prefilled price stays removed and can be adopted again', async t => {
  const card = { id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6', release_date: '2025-09-29',
    suggested_rate_card: { source: 'catalog', currency: 'USD', input_microdollars_per_1m: 3_000_000,
      output_microdollars_per_1m: 15_000_000, cache_read_microdollars_per_1m: 300_000, cache_write_microdollars_per_1m: 3_750_000 } }
  const { page, writes, submit } = await offerEditor(t, [card])
  const row = () => page.by('data-model-id', card.id)
  assert.ok(row().all(n => n.textContent === 'Custom').length)
  await row().by('data-testid', 'vendor-price').click()
  await row().by('data-reset-price', '').click()
  await settle()
  assert.equal(row().all(n => n.textContent === 'Custom').length, 0)
  const adopt = row().by('data-testid', 'vendor-adopt-suggested-rate')
  assert.ok(adopt, 'removing the prefilled price offers the catalog price again')
  assert.match(adopt.textContent, /Use detected/)
  await adopt.click()
  await settle()
  assert.ok(row().all(n => n.textContent === 'Custom').length)
  await row().tags('input')[0].click()
  await submit()
  const [, create, stage, edit] = writes()
  assert.equal(writes().length, 5)
  assert.equal(create.body.deployments.length, 0)
  assert.equal(stage.body.probe, false)
  assert.deepEqual(edit.body.deployments.find(d => d.upstream_model === card.id).rate_card, {
    currency: 'USD', input_microdollars_per_1m: 3_000_000, output_microdollars_per_1m: 15_000_000,
    cache_read_microdollars_per_1m: 300_000, cache_write_microdollars_per_1m: 3_750_000 })
})

test('#126 a provider default withdraws untouched prefilled prices and clearing it restores them', async t => {
  const card = { id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6', release_date: '2025-09-29',
    suggested_rate_card: { source: 'catalog', currency: 'USD', input_microdollars_per_1m: 3_000_000,
      output_microdollars_per_1m: 15_000_000, cache_read_microdollars_per_1m: 300_000, cache_write_microdollars_per_1m: 3_750_000 } }
  const { page, writes, submit } = await offerEditor(t, [card])
  const row = () => page.by('data-model-id', card.id)
  const hasCustom = () => row().all(n => n.textContent === 'Custom').length > 0
  const input = page.tags('input').find(n => n.name === 'input_microdollars_per_1m')
  const output = page.tags('input').find(n => n.name === 'output_microdollars_per_1m')
  assert.ok(hasCustom())
  await input.input('2')
  await output.input('8')
  await settle()
  assert.equal(hasCustom(), false)
  await input.input('')
  await output.input('')
  await settle()
  assert.equal(hasCustom(), true)
  await input.input('2')
  await output.input('8')
  await settle()
  assert.equal(hasCustom(), false)
  await row().tags('input')[0].click()
  await submit()
  const [, create, publish] = writes()
  assert.equal(writes().length, 3, 'an untouched prefilled price is not marked reviewed')
  assert.deepEqual(create.body.rate_card, { currency: 'USD', input_microdollars_per_1m: 2_000_000, output_microdollars_per_1m: 8_000_000 })
  assert.equal(publish.body.probe, true)
})

test('#126 a prefilled catalog price keeps tiers and cache lifetime rules through edits', async t => {
  const tiers = [{ above_tokens: 200_000, input_microdollars_per_1m: 10_000_000,
    output_microdollars_per_1m: 37_500_000, cache_read_microdollars_per_1m: 1_000_000, cache_write_microdollars_per_1m: 12_500_000 }]
  const card = { id: 'claude-opus-5', name: 'Claude Opus 5', release_date: '2026-01-01',
    suggested_rate_card: { source: 'catalog', currency: 'USD', input_microdollars_per_1m: 5_000_000,
      output_microdollars_per_1m: 25_000_000, cache_read_microdollars_per_1m: 500_000,
      cache_write_microdollars_per_1m: 6_250_000, explicit_cache_read_bps: 1_000,
      cache_write_1h_bps: 20_000, tiers } }
  const { page, writes, submit } = await offerEditor(t, [card])
  const row = () => page.by('data-model-id', card.id)
  assert.ok(row().all(n => n.textContent === 'Custom').length)
  await row().by('data-testid', 'vendor-price').click()
  await row().all(n => n.name === 'input')[0].input('6')
  await row().by('data-testid', 'vendor-save-price').click()
  await row().tags('input')[0].click()
  await submit()
  const [, create, stage, edit] = writes()
  assert.equal(writes().length, 5)
  assert.equal(create.body.deployments.length, 0)
  assert.equal(stage.body.probe, false)
  assert.deepEqual(edit.body.deployments.find(d => d.upstream_model === card.id).rate_card, {
    currency: 'USD', input_microdollars_per_1m: 6_000_000, output_microdollars_per_1m: 25_000_000,
    cache_read_microdollars_per_1m: 500_000, cache_write_microdollars_per_1m: 6_250_000,
    explicit_cache_read_bps: 1_000, cache_write_1h_bps: 20_000, tiers })
})

test('#28 later defaults cannot silently change missing or zero cache prices', async t => {
  for (const repair of ['clear', 'edit', 'uncheck']) await t.test(repair, async st => {
    const cards = [detected('a', { cache_read_microdollars_per_1m: 0 }), detected('b'), detected('manual')]
    const { page, action, submit, writes } = await offerEditor(st, cards)
    await action('select-filtered').click()
    await setDraftRate(page, 'manual')
    await action('review-suggestions').click()
    await action('apply-suggestions').click()
    const field = name => page.tags('input').find(n => n.name === name + '_microdollars_per_1m')
    const block = async () => {
      await submit()
      assert.equal(writes().length, 1, 'stop before creating an account or testing any model')
      assert.match(page.textContent, /would change.*cache prices/i)
      assert.match(page.textContent, /Nothing was saved or tested\./)
    }
    if (repair === 'clear') {
      await field('cache_read').input('0.5')
      await block()
      await field('cache_read').input('0')
      await block() // changes only the missing cache price on b
      await field('cache_read').input('')
    }
    await field('input').input('2')
    await block() // would remove the explicit zero on a
    if (repair === 'clear') await field('input').input('')
    if (repair === 'edit') await setDraftRate(page, 'a', '') // explicitly remove the cache price
    if (repair === 'uncheck') await pick(page, 'a')
    assert.doesNotMatch(page.textContent, /would change.*cache prices/i)
    await submit()
    assert.equal(writes().length, 5)
    const put = writes().find(w => w.method === 'PUT')
    const prices = Object.fromEntries(put.body.deployments.map(d => [d.upstream_model, d.rate_card]))
    assert.deepEqual(prices.manual, { currency: 'USD', input_microdollars_per_1m: 1e6, output_microdollars_per_1m: 3e6 })
    assert.deepEqual(prices.b, cards[1].suggested_rate_card)
    assert.deepEqual(prices.a, repair === 'clear' ? cards[0].suggested_rate_card : repair === 'edit' ? prices.manual : undefined)
  })
})

test('#28 editing a reviewed price still protects the cache amounts at save', async t => {
  for (const edit of ['change cache read', 'keep zero', 'enter zero for cache write']) await t.test(edit, async st => {
    const cards = [detected('a', { cache_read_microdollars_per_1m: 0 }), detected('b')]
    const { page, action, submit, writes } = await offerEditor(st, cards)
    await action('select-filtered').click()
    await action('review-suggestions').click()
    await action('apply-suggestions').click()
    const defaults = () => page.tags('input').find(n => n.name === 'input_microdollars_per_1m')
    const blocked = async () => {
      await submit()
      assert.equal(writes().length, 1, 'no writes after discovery')
      assert.match(page.textContent, /Nothing was saved or tested\./)
    }
    await defaults().input('2')
    await blocked()
    const row = page.by('data-model-id', 'a')
    await row.by('data-testid', 'vendor-price').click()
    const field = name => row.all(n => n.name === name)[0]
    assert.equal(field('cacheRead').value, '0')
    const expected = { ...cards[0].suggested_rate_card }
    if (edit === 'change cache read') {
      await field('cacheRead').input('0.25')
      expected.cache_read_microdollars_per_1m = 250000
    } else if (edit === 'keep zero') {
      await field('input').input('4')
      expected.input_microdollars_per_1m = 4e6
    } else {
      await field('cacheRead').input('')
      await field('cacheWrite').input('0')
      delete expected.cache_read_microdollars_per_1m
      expected.cache_write_microdollars_per_1m = 0
    }
    await row.by('data-testid', 'vendor-save-price').click()
    await blocked()
    await pick(page, 'a')
    await pick(page, 'a')
    await blocked()
    const key = () => page.by('id', 'provider-key')
    await key().emit('paste', { clipboardData: { getData: () => 'OPENAI_API_KEY=local-demo-only\nOPENAI_BASE_URL=https://other.invalid/v1' } })
    await page.button('Undo').click()
    await key().input('DRAFT_MARKER')
    await defaults().input('2')
    await blocked()
    await defaults().input('')
    await submit()
    assert.equal(writes().length, 5)
    const put = writes().find(w => w.method === 'PUT')
    const prices = Object.fromEntries(put.body.deployments.map(d => [d.upstream_model, d.rate_card]))
    assert.deepEqual(prices, { a: expected, b: cards[1].suggested_rate_card })
  })
})

test('#28 a catalog model binding rules out batch adoption for that provider ID', async t => {
  const { page, action } = await offerEditor(t, ['a', 'b', 'c'].map(id => detected(id)))
  await addBound(page, 'a', 'gpt-5.4')
  await action('select-filtered').click()
  await action('review-suggestions').click()
  assert.deepEqual(page.all(n => n.attrs.has('data-suggestion')).map(n => n.getAttribute('data-suggestion')).sort(), ['b', 'c'])
  await action('apply-suggestions').click()
  const bound = page.by('data-model-id', 'a')
  assert.match(bound.textContent, /gpt-5\.4/)
  assert.equal(bound.by('data-testid', 'vendor-adopt-suggested-rate'), undefined)
  assert.doesNotMatch(bound.textContent, /Use detected/)
})

test('#28 filtering and folding preserve unsaved edits through a batch, cancel discards them', async t => {
  const { page, action, writes } = await offerEditor(t, ['a', 'b', 'c', 'd'].map(id => detected('orbit-' + id)))
  await action('select-filtered').click()
  const row = id => page.by('data-model-id', 'orbit-' + id)
  const toggle = id => row(id).by('data-testid', 'vendor-price').click()
  const field = (id, name) => row(id).all(n => n.name === name)[0]
  await toggle('a')
  await field('a', 'input').input('7.25')
  await field('a', 'cacheRead').input('0')
  await toggle('d')
  await field('d', 'output').input('13.')
  const fold = () => action('model-list').tags('button').find(b => b.textContent.startsWith('Orbit')).click()
  await fold()
  assert.ok(!row('a'))
  await fold()
  assert.equal(field('d', 'output').value, '13.')
  const search = page.by('aria-label', 'Find a model')
  await search.input('orbit-b')
  assert.ok(!row('a'))
  await action('review-suggestions').click()
  assert.deepEqual(page.all(n => n.attrs.has('data-suggestion')).map(n => n.getAttribute('data-suggestion')).sort(), ['orbit-b', 'orbit-c'])
  await action('apply-suggestions').click()
  await search.input('')
  assert.equal(field('a', 'input').value, '7.25')
  assert.equal(field('a', 'cacheRead').value, '0')
  assert.equal(field('d', 'output').value, '13.')
  await toggle('a')
  await toggle('a')
  assert.equal(field('a', 'input').value, '')
  assert.equal(field('d', 'output').value, '13.')
  assert.equal(writes().length, 1)
})

test('#28 review explains row prices, currency, missing cache prices and group access', async t => {
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  const complete = id => detected(id, { cache_read_microdollars_per_1m: 0, cache_write_microdollars_per_1m: 0 })
  const props = { draft: true, base: '', prices: new Map(), selected: ['a', 'b'], change() {}, setPrices() {},
    snapshot: [complete('a'), detected('b', { cache_read_microdollars_per_1m: 0 })] }
  const page = await mount(t, CatalogPicker, props)
  await page.by('data-testid', 'vendor-review-suggestions').click()
  const message = () => page.by('data-dialog', '').textContent
  assert.match(message(), /row.*detected prices.*custom prices.*currencies/i)
  assert.match(message(), /group access after .*Save and test/i)
  assert.match(message(), /missing cache prices.*omitted.*cost.*unknown/i)
  await page.render(CatalogPicker, { ...props, snapshot: props.selected.map(complete) })
  assert.doesNotMatch(message(), /missing cache prices/i)
})

test('#28 review preserves overrides and live edits, skips unavailable or priced models and follows changes while open', async t => {
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  const snapshot = [detected('a'), detected('b'), detected('c'), detected('custom'), detected('editing'), detected('other'),
    detected('configured'), { ...detected('unsupported'), gateway_supported: false }, { ...detected('retired'), retired: true },
    { ...detected('listed'), input_per_mtok: 0 }, { ...detected('partial'), output_per_mtok: 1 },
    { id: 'missing' }, detected('incomplete', { output_microdollars_per_1m: null }), detected('bad', { currency: 'US' }),
    detected('negative', { cache_read_microdollars_per_1m: -1 }), detected('unsafe', { input_microdollars_per_1m: 2 ** 53 })]
  const selected = snapshot.map(m => m.id).filter(id => id !== 'other')
  const own = { currency: 'USD', input_microdollars_per_1m: 9e6, output_microdollars_per_1m: 9e6 }
  const prices = new Map([['custom', own]])
  const updates = []
  const props = { draft: true, base: '', snapshot, selected, configured: new Set(['configured']), prices,
    change() { assert.fail('changed picks') }, setPrices(next) { updates.push(next) } }
  const page = await mount(t, CatalogPicker, props)
  const editing = page.by('data-model-id', 'editing')
  await editing.by('data-testid', 'vendor-price').click()
  const input = editing.all(n => n.name === 'input')[0]
  await input.input('7')
  const review = page.by('data-testid', 'vendor-review-suggestions')
  assert.ok(review, 'expected only the eligible rows to be offered')
  await review.click()
  const reviewed = () => page.all(n => n.attrs.has('data-suggestion')).map(n => n.getAttribute('data-suggestion')).sort()
  assert.deepEqual(reviewed(), ['a', 'b', 'c'])
  const fresh = detected('a', { output_microdollars_per_1m: 3e6 })
  await page.render(CatalogPicker, { ...props, selected: selected.filter(id => id !== 'b'), snapshot: [fresh, ...snapshot.slice(1)] })
  assert.deepEqual(reviewed(), ['a', 'c'])
  await page.by('data-testid', 'vendor-apply-suggestions').click()
  assert.deepEqual(updates, [new Map([['custom', own], ['a', fresh.suggested_rate_card], ['c', snapshot[2].suggested_rate_card]])])
  assert.equal(prices.size, 1)
  assert.equal(input.value, '7')
  for (const change of [{ draft: false }, { selected: ['a'] }, { billing: { billing_mode: 'free_pool' } },
    { account: { ...account, official_pricing: { currency: 'USD', rate_micros: 1e6 } } }]) {
    await page.render(CatalogPicker, { ...props, ...change })
    assert.ok(!page.by('data-testid', 'vendor-review-suggestions'))
  }
})

test('#28 a provider default blocks batch adoption until cleared or a different provider is chosen', async t => {
  const { page, key, writes } = await editor(t, {}, () => ({ model_cards: [detected('a'), detected('b')] }))
  const action = name => page.by('data-testid', 'vendor-' + name)
  async function discover() {
    await key.input('DRAFT_MARKER')
    await action('discover').click()
    await action('select-filtered').click()
  }
  await discover()
  assert.ok(action('review-suggestions'))
  const field = page.tags('input').find(n => n.name === 'cache_write_microdollars_per_1m')
  await field.input('0')
  assert.ok(!action('review-suggestions'))
  await field.input('')
  assert.ok(action('review-suggestions'))
  await field.input('1')
  await page.tags('input').find(n => n.value === 'lab1').click()
  await discover()
  assert.ok(action('review-suggestions'))
  assert.equal(writes().length, 2)
})

test('native publish applies inline output edits to staged protocols, preserves cache rates and syncs once', async t => {
  const rate = { currency: 'USD', input_microdollars_per_1m: 270049, output_microdollars_per_1m: 100000,
    cache_read_microdollars_per_1m: 50000, cache_write_microdollars_per_1m: 0 }
  const live = { id: 'suggestion', context: 65536, tool_call: true, reasoning: true,
    structured_output: true, modalities: { input: ['image'] }, catalog_rate_card: { ...rate, source: 'catalog' } }
  const staged = account.deployments.map(r => ({ ...r, upstream_model: live.id, enabled: false }))
  let saved
  const { page, submit, writes, key, reports } = await editor(t, {}, ({ path, method, body }) => {
    if (path.startsWith('/admin/api/provider-models/')) return { model_cards: [live], truncated: false }
    if (path.endsWith('/connections')) return saved = { ...body, revision: 2 }
    if (path.endsWith('/sync')) return { sync_state: { upstream: [live] }, diff: { truncated: false } }
    if (method === 'PUT') return saved = { ...body, revision: body.revision + 1 }
    saved = { ...saved, revision: saved.revision + 1, deployments: staged.map(r => ({ ...r, enabled: body.probe })) }
    return { connection: saved, results: [{
      upstream_model: live.id, public_model: 'model', groups_status: 'unchanged',
      deployments: staged.map(r => ({ protocol: r.protocol, status: body.probe ? 'reenabled' : 'staged' })),
    }] }
  })
  await key.input('PRIVATE_MARKER')
  await page.by('data-testid', 'vendor-discover').click()
  await pick(page)
  const row = page.by('data-model-id', live.id)
  assert.match(row.textContent, /0\.27 \/ 0\.10/)
  await row.by('data-testid', 'vendor-price').click()
  const output = row.all(n => n.name === 'output')[0]
  await output.input('0.0000001')
  await row.by('data-testid', 'vendor-save-price').click()
  assert.ok(row.by('role', 'alert'))
  await output.input('0.075')
  await row.by('data-testid', 'vendor-save-price').click()
  assert.equal(writes().length, 1)
  await submit()
  const [, create, stage, edit, enable, sync] = writes()
  assert.deepEqual(create.body.deployments, [])
  assert.deepEqual(create.body.default_groups, ['research'])
  const path = '/admin/api/connections/' + create.body.id
  assert.deepEqual(writes().slice(2).map(c => c.path), [path + '/publish', path, path + '/publish', path + '/sync'])
  assert.deepEqual(stage.body, { models: ['suggestion'], groups: 'inherit', revision: 2, probe: false })
  assert.equal(edit.body.revision, 3)
  assert.deepEqual(edit.body.deployments, staged.map(r => ({ ...r, rate_card: { ...rate, output_microdollars_per_1m: 75000 } })))
  assert.deepEqual(enable.body, { ...stage.body, revision: 4, probe: true })
  assert.equal(sync.method, 'POST')
  assert.equal(reports[0].results[0].deployments.length, 2)
  assert.equal(reports[0].results[0].groups_status, 'review')
  const { Results } = await load('pages/vendors/results.tsx')
  assert.match(markup(Results, { directory, reports }), /vendor-retry-groups/)
})

test('a discovery response cannot populate a different destination after its request was aborted', async t => {
  let finish
  const pending = new Promise(done => { finish = done })
  const { page, key, writes, inputs } = await editor(t, {}, () => pending)
  await key.input('PRIVATE_MARKER')
  await page.by('data-testid', 'vendor-discover').click()
  assert.equal(writes()[0].signal.aborted, false)
  await inputs.find(i => i.value === 'lab1').click()
  assert.equal(writes()[0].signal.aborted, true)
  await act(async () => finish({ model_cards: [{ id: 'stale-model' }], truncated: false }))
  assert.doesNotMatch(page.textContent, /stale-model/)
  assert.equal(key.value, '')
})

test('preset and custom HTML patterns compile under the browser v flag', async () => {
  const { AccountOptions, EndpointFields } = await load('pages/vendors/options.tsx')
  const { AddRoute } = await load('pages/models/add.tsx')
  const html = markup(AccountOptions, { directory, entitlements: { default_groups: [], groups: [] }, base: '', name: '', env: '', proxy: 'system', protocol: 'openai-chat' })
    + markup(EndpointFields, { pattern: 'https://{workspace}.invalid/{project}', workspace: '', project: '' })
    + markup(AddRoute, { accounts: [account], d: directory, changes: { busy: false } })
  const patterns = [...html.matchAll(/ pattern="([^"]+)"/g)].map(m => m[1])
  assert.ok(patterns.length >= 6)
  for (const pattern of patterns) assert.doesNotThrow(() => new RegExp('^(?:' + pattern + ')$', 'v'), pattern)
})

test('saved icons retain shape, color and source while malformed art falls back locally', async t => {
  const { Mark, IconPicker } = await load('pages/vendors/artwork.tsx')
  const mark = icon => markup(Mark, { provider: 'openai', icon })
  const shapes = ['circle', 'square', 'triangle', 'diamond', 'hexagon', 'ring', 'spark', 'layers']
  const colors = ['slate', 'indigo', 'blue', 'teal', 'emerald', 'amber', 'coral', 'plum']
  const variants = new Set()
  for (const shape of shapes) for (const color of colors) {
    const html = mark('shape:' + shape + ':' + color)
    assert.match(html, /viewBox="0 0 24 24"/)
    assert.doesNotMatch(html, /<img|style=/)
    variants.add(html)
  }
  assert.equal(variants.size, 64)
  for (const icon of ['shape:circle:blue:extra', 'shape:Circle:blue', 'shape:circle:red', 'shape:<img src=x>:blue',
    'shape:__proto__:blue', 'javascript:alert(1)', 'data:image/svg+xml;base64,PHN2Zy8+']) {
    assert.match(mark(icon), /openai\.svg/)
    assert.doesNotMatch(mark(icon), /javascript:|<img src=x|data:image/)
  }
  assert.match(mark('brand:zro'), /href="\/provider-icons\/catalog\/z\.svg#zro"/)
  assert.match(mark('brand:fireworks-ai'), /href="\/provider-icons\/catalog\/f\.svg#fireworks-ai"/)
  assert.doesNotMatch(mark('brand:../remote'), /<img|href=/)
  assert.match(markup(IconPicker, { presets, icon: 'brand:lab1' }), /aria-label="Lab 1"/)
  assert.match(markup(IconPicker, { presets, icon: 'data:image/png;base64,iVBORw0KGgoA' }), /type="file"/)
  const { page, inputs } = await editor(t)
  await page.by('aria-label', 'Teal').click()
  await page.by('aria-label', 'Triangle').click()
  assert.equal(inputs.find(i => i.name === 'icon').value, 'shape:triangle:teal')
  await page.button('Reset').click()
  assert.equal(inputs.find(i => i.name === 'icon').value, '')
})

test('live model selection uses only server verdicts, escapes labels and bounds a 500-model snapshot', async () => {
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  const snapshot = [
    { id: 'a', name: '<img src=x onerror=1>', status: 'new', input_per_mtok: 0 },
    { id: 'b', status: 'retired' }, { id: 'c', status: 'configured' }, { id: 'd', status: 'surprise' },
    { id: 'gone', status: 'unchecked' },
    ...Array.from({ length: 500 }, (_, n) => ({ id: 'model' + n })),
  ]
  const html = markup(CatalogPicker, { snapshot, selected: ['model499'], prices: new Map() })
  assert.match(html, /&lt;img src=x onerror=1&gt;/)
  assert.doesNotMatch(html, /<img src=x|surprise/)
  assert.doesNotMatch(html, /data-model-id="gone"/)
  assert.match(html, /0\.00 \/ —/)
  for (const [id, state] of [['b', 'Retired'], ['c', 'Added'], ['d', 'Unknown']])
    assert.ok(html.slice(html.indexOf(`data-model-id="${id}"`)).split('data-model-id=')[1].includes(state), state)
  assert.equal(html.match(/data-model-id="/g).length, 504)
  // A model that was never added is an ordinary row and carries no label.
  assert.doesNotMatch(html, /Unpublished/)
  assert.equal(html.match(/data-model-id="model499"/g).length, 1)
  assert.equal(html.match(/<input[^>]*disabled=""/g).length, 3)
  const order = selected => [...markup(CatalogPicker, { snapshot, selected, prices: new Map() }).matchAll(/data-model-id="([^"]+)"/g)].map(m => m[1])
  assert.deepEqual(order(['model499']), order([]))
})

test('the picker says nothing about a model before the directory answers', async t => {
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  const preset = { id: 'lab0', name: 'Lab', deployments: [{ model: 'suggested-model' }] }
  const own = new Map([['own-price', { currency: 'USD', input_microdollars_per_1m: 2e6, output_microdollars_per_1m: 8e6 }]])
  const invented = /Not in the catalog|Unpriced|Release date unknown/
  const read = () => new Promise(done => setTimeout(done, 260))
  const open = async (t, answer) => {
    network(t, request => request.path === '/admin/api/model-catalog' ? answer() : assert.fail(request.path))
    const page = await mount(t, CatalogPicker, { preset, base: 'https://lab0.invalid/v1', selected: ['own-price'], prices: own, change() {}, setPrices() {} })
    return { page, row: id => page.by('data-model-id', id).textContent }
  }
  await t.test('while it loads, after a failure and without a catalog', async t => {
    for (const answer of [() => failure(503, 'catalog-id'), () => ({ available: false, models: [] })]) await t.test(String(answer), async t => {
      const { page, row } = await open(t, answer)
      for (const wait of [async () => {}, () => act(read)]) {
        await wait()
        assert.doesNotMatch(page.textContent, invented)
        assert.match(row('suggested-model'), /suggested-modelReleased —Input \/ output per million tokens —/)
        // What the administrator entered is known.
        assert.match(row('own-price'), /2\.00 \/ 8\.00/)
      }
    })
  })
  await t.test('after it answers', async t => {
    const { page, row } = await open(t, () => ({ available: true, models: [] }))
    await act(read)
    assert.match(page.textContent, /Not in the catalog/)
    assert.match(row('suggested-model'), /Release date unknown.*Unpriced/)
  })
})

test('account detail trusts saved prices, exact model context and explicitly available call names', async () => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const snapshot = { upstream: [{ id: 'lab/model', context: 131072, input_per_mtok: 99 }, { id: 'other', context: 42 }] }
  const saved = { ...account, sync_state: snapshot, deployments: [route], api_key: 'PRIVATE_MARKER' }
  const data = {
    ...directory, channel_status: { saved: { state: 'ready', provider_id: 'lab0' } },
    proxy_labels: { direct: 'Office & Lab' }, model_summaries: { model: { providers: ['lab0'] } },
    route_stats: { saved: { price: null } },
  }
  const render = () => markup(AccountDetail, { account: saved, directory: data })
  const html = render()
  assert.match(html, /Office &amp; Lab/)
  assert.match(html, /mask-123/)
  assert.doesNotMatch(html, /PRIVATE_MARKER|&amp;amp;/)
  const detail = html.slice(html.indexOf('<li'), html.indexOf('</ul>')).replace(/<[^>]+>/g, '')
  assert.match(detail, /131,072/)
  assert.match(detail, /lab0\/model/)
  assert.doesNotMatch(detail, /99\.00| · 42|PRIVATE_MARKER/)
  data.route_stats.saved.price = { currency: 'USD', input: 7, output: 9 }
  assert.match(render(), /\$7\.00 \/ \$9\.00/)
  data.model_summaries = {}
  assert.doesNotMatch(render(), /lab0\/model/)
})

test('an embedding model has no output price on the provider page and in the picker', async () => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  const detail = (model_type, extra = {}) => markup(AccountDetail, {
    account: { ...account, deployments: [{ ...route, ...extra }], sync_state: { upstream: [{ id: 'lab/model', input_per_mtok: .02, output_per_mtok: 0 }] } },
    directory: { ...directory, channel_status: { saved: { state: 'ready', provider_id: 'lab0' } },
      model_summaries: { model: { providers: ['lab0'], model_type } }, route_stats: { saved: { price: { currency: 'USD', input: .02, output: 0 } } } },
  })
  const html = detail('embedding')
  assert.match(html, /\$0\.02 · input only/)
  assert.doesNotMatch(html, /\$0\.00/)
  assert.match(detail('chat'), /\$0\.02 \/ \$0\.00/)

  const row = (type, output_per_mtok) => markup(CatalogPicker, { selected: [], prices: new Map(),
    snapshot: [{ id: 'one', status: 'new', gateway_supported: true, model_type: type, input_per_mtok: .02, output_per_mtok }] })
  for (const type of ['embedding', 'rerank']) {
    assert.match(row(type, 0), /0\.02.*input only/)
    assert.doesNotMatch(row(type, 0), /0\.00/)
    assert.match(row(type, .03), /0\.02 \/ 0\.03/)
  }
  assert.match(row('chat', 0), /0\.02 \/ 0\.00/)
  // The name is no source for the price: the saved row reads the type that the gateway gives.
  const unnamed = markup(CatalogPicker, { selected: [], prices: new Map(),
    snapshot: [{ id: 'text-embedding-one', status: 'new', gateway_supported: true, input_per_mtok: .02, output_per_mtok: 0 }] })
  assert.match(unnamed, /0\.02 \/ 0\.00/)
})

test('the price form of the provider page takes empty fields as an answer, as the page of the model does', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const usd = { currency: 'USD', input_microdollars_per_1m: 8e6, output_microdollars_per_1m: 4e7 }
  const listed = { currency: 'USD', input: 2, output: 8, source: 'catalog' }
  const writes = calls => calls.filter(c => c.method !== 'GET')
  const open = async (t, supplier, own) => {
    // The account write returns the account with the price.
    const calls = network(t, c => c?.path?.startsWith('/admin/api/connections') ? { ...account, revision: 18, deployments: [{ ...route, rate_card: usd }] } : { ok: true })
    let refreshed = 0
    const saved = { ...route, ...(own && { rate_card: usd }) }
    const page = await mount(t, AccountDetail, { account: { ...account, deployments: [saved] }, changed() {}, saved() {}, refresh() { refreshed++ },
      directory: { ...directory, channel_status: { saved: { state: 'ready' } }, route_stats: { saved: { price: own ? { currency: 'USD', input: 8, output: 40, source: 'rate_card' } : supplier.unpriced ? null : listed } },
        suppliers: [{ model: 'model', connection_id: 'lab', upstream_model: 'lab/model', status: 'working', test_requests: 1, formats: [{ route_id: 'saved', protocol: 'anthropic', enabled: true, status: 'working' }], ...supplier }] } })
    await page.by('data-testid', 'vendor-price').click()
    const form = page.by('data-supplier-settings', '')
    const field = name => form.all(n => n.name === name)[0]
    return { page, calls, form, field, save: () => form.emit('submit'), refreshed: () => refreshed }
  }
  await t.test('an own price is removed, and the page is read again', async t => {
    const { form, field, save, calls, page, refreshed } = await open(t, { own_price: true, unpriced_effect: 'refused' }, true)
    assert.match(form.by('data-price-empty', '').textContent, /has no price at this provider\. Members with a spending limit cannot see or call this model\./)
    for (const name of ['input', 'output']) await field(name).input('')
    await save()
    assert.deepEqual(writes(calls).map(c => [c.method, c.path, c.body]), [['PUT', '/admin/api/suppliers', { routes: [{ id: 'saved', revision: route.revision }], settings: { clear_rate_card: true } }]])
    assert.equal(refreshed(), 1)
    assert.equal(page.by('data-supplier-settings', ''), undefined)
  })
  await t.test('without one the form closes', async t => {
    for (const supplier of [{}, { unpriced: true, unpriced_effect: 'skipped' }]) await t.test(supplier.unpriced ? 'unpriced' : 'priced', async t => {
      const { form, field, save, calls, page } = await open(t, supplier, false)
      assert.match(form.by('data-price-empty', '').textContent, supplier.unpriced ? /skip providers without a price/ : /this price applies: \$2\.00 \/ \$8\.00 · Public catalog/)
      for (const name of ['input', 'output']) await field(name).input('')
      await save()
      assert.deepEqual(writes(calls), [])
      assert.equal(page.by('data-supplier-settings', ''), undefined)
    })
  })
  await t.test('an unchanged price is not made an own one', async t => {
    const { save, calls, page } = await open(t, {}, false)
    await save()
    assert.deepEqual(writes(calls), [])
    assert.equal(page.by('data-supplier-settings', ''), undefined)
  })
  // The maker publishes a price that an administrator can choose.
  const list = { id: 'openai', name: 'OpenAI', official: true }
  const offer = { list, model: 'model', price: { currency: 'USD', input: 5, output: 30, source: 'official', list, base_model: 'model' } }
  const chosen = [['PUT', '/admin/api/suppliers', { routes: [{ id: 'saved', revision: route.revision }], settings: { official_price: { list: 'openai', model: 'model' } } }]]
  await t.test('the official price is chosen here as well', async t => {
    for (const own of [false, true]) await t.test(own ? 'instead of an own price' : 'without a price', async t => {
      const { page, form, save, calls, refreshed } = await open(t, { official_offers: [offer], unpriced_effect: 'refused', ...(own ? { own_price: true } : { unpriced: true }) }, own)
      const radios = form.all(n => n.type === 'radio')
      assert.deepEqual(radios.map(n => [n.value, n.checked]), [['list:openai/model', false], ['own', own], ['none', !own]])
      assert.equal(form.by('data-reset-price', ''), undefined)
      await radios[0].click()
      await save()
      assert.deepEqual(writes(calls).map(c => [c.method, c.path, c.body]), chosen)
      assert.equal(refreshed(), 1)
      assert.equal(page.by('data-supplier-settings', ''), undefined)
    })
  })
  await t.test('a price chosen after an own one is not called custom', async t => {
    const { page, form, field, save, calls } = await open(t, { official_offers: [offer], unpriced: true, unpriced_effect: 'refused' }, false)
    await form.all(n => n.value === 'own')[0].click()
    await field('input').input('1')
    await field('output').input('2')
    await save()
    assert.deepEqual(writes(calls).at(-1).body.settings.rate_card, { currency: 'USD', input_microdollars_per_1m: 1e6, output_microdollars_per_1m: 2e6 })
    await page.by('data-testid', 'vendor-price').click()
    await page.by('data-supplier-settings', '').all(n => n.value === 'list:openai/model')[0].click()
    await page.by('data-supplier-settings', '').emit('submit')
    assert.deepEqual(writes(calls).at(-1).body.settings, { official_price: { list: 'openai', model: 'model' } })
    assert.doesNotMatch(page.by('data-testid', 'vendor-price').textContent, /Custom/)
  })
  await t.test('one empty field is an error that names it', async t => {
    const { form, field, save, calls } = await open(t, { own_price: true }, true)
    await field('output').input('')
    await save()
    assert.match(form.by('role', 'alert').textContent, /The output price is missing/)
    assert.deepEqual(writes(calls), [])
  })
})

test('an account charges official prices only after the effect on each model was shown', async t => {
  const { AccountEditor } = await load('pages/vendors/editor.tsx')
  const terms = { currency: 'CNY', rate_micros: 7200000 }
  const price = (input, extra) => ({ currency: 'CNY', source: 'official', list: { id: 'openai', name: 'OpenAI', official: true }, base_model: 'gpt', input, output: input * 4,
    cost_factor_bps: 9000, official_pricing: { ...terms, from: 'USD', list_price: { input: 3, output: 12, cache_read: 0.3 } }, ...extra })
  const effect = { missing_rate: 'CNY', models: [
    { route_id: 'g1', protocol: 'openai-chat', model: 'gpt', upstream_model: 'gpt', enabled: true, result: 'official', price: price(19.44, { cache_read: 1.944 }), before: null },
    { route_id: 'g2', protocol: 'anthropic', model: 'gpt', upstream_model: 'gpt', enabled: true, result: 'official', price: price(19.44, { cache_read: 1.944 }), before: null },
    { model: 'qwen', upstream_model: 'qwen', enabled: true, result: 'official', before: null,
      price: price(10.8, { base_model: 'qwen', list: { id: 'alibaba-cn', name: 'Alibaba', site: 'china', official: true }, official_pricing: { ...terms, from: 'CNY', list_price: { input: 12, output: 48 } } }) },
    { model: 'mine', upstream_model: 'mine', enabled: true, result: 'own', price: price(3, { source: 'rate_card', list: undefined, cost_factor_bps: undefined, official_pricing: undefined }), before: null },
    { model: 'listed', upstream_model: 'listed', enabled: true, result: 'other', price: price(1.8, { currency: 'USD', source: 'catalog', list: undefined, official_pricing: undefined }), before: null },
    { model: 'yuan', upstream_model: 'yuan', enabled: true, result: 'unmatched', price: null, before: null, published_in: ['CNY'] },
    { model: 'dated', upstream_model: 'gpt-1017', enabled: true, result: 'unmatched', price: null, before: null },
    { model: 'house', upstream_model: 'house', enabled: true, result: 'unmatched', price: null, before: null },
  ] }
  const open = async (t, saved = account, answer = () => effect) => {
    // An answer waits until the test asks for it, however slow the machine is.
    let release, answered = new Promise(done => { release = done })
    const calls = network(t, async r => r.method === 'GET' ? { groups: [], default_groups: [] } : r.path.endsWith('/official-pricing/preview') ? (await answered, answer(r))
      : { ...saved, revision: saved.revision + 1 })
    const page = await mount(t, AccountEditor, { accounts: [saved], account: saved, directory, groupNames: new Map(), completed() {} })
    const field = name => page.tags('input').find(i => i.name === name)
    const shown = async () => {
      release()
      for (let i = 0; i < 100 && !page.by('data-official-preview', '') && !page.by('data-state', 'error'); i++) { await new Promise(done => setTimeout(done, 50)); await settle() }
      answered = new Promise(done => { release = done })
    }
    return { page, field, shown, submit: () => page.tags('form')[0].emit('submit'), preview: () => page.by('data-official-preview', ''),
      hints: () => page.all(n => n.attrs?.has('data-missing')).map(n => n.textContent),
      previews: () => calls.filter(c => c.path.endsWith('/preview')), writes: () => calls.filter(c => c.method === 'PUT') }
  }
  // What decides a price in the save is what the gateway was asked about, value by value.
  const same = (asked, saved) => {
    const keys = ['base_url', 'provider', 'credential_env', 'billing_mode', 'cost_factor_bps', 'preferred_currency', 'official_pricing', 'revision']
    assert.deepEqual(Object.fromEntries(keys.map(k => [k, asked[k]])), Object.fromEntries(keys.map(k => [k, saved[k]])))
    assert.deepEqual(Object.keys(asked).filter(k => !keys.includes(k)), [])
  }
  await t.test('off, a save says nothing about it', async t => {
    const { page, field, submit, writes } = await open(t)
    assert.equal(field('official_pricing').checked, false)
    assert.equal(page.by('data-official-pricing', ''), undefined)
    assert.ok(field('input_microdollars_per_1m'))
    await submit()
    assert.deepEqual(['official_pricing', 'clear_rate_card'].filter(k => k in writes()[0].body), [])
  })
  await t.test('each missing number is asked for beside its field, and never filled in', async t => {
    const { page, field, hints, submit, writes, previews, shown } = await open(t)
    await field('official_pricing').click()
    assert.deepEqual(hints().map(h => h.split(':')[0].split('.')[0]), ['Enter the multiplier', 'Choose the currency that the provider charges'])
    await field('cost_factor').input('0.9')
    assert.deepEqual(hints(), ['Choose the currency that the provider charges.'])
    await choose(page, 'Charged in', 'CNY')
    assert.match(hints().join(), /^Enter how many CNY your contract counts for 1 USD/)
    await new Promise(done => setTimeout(done, 350))
    await settle()
    await submit()
    assert.match(page.textContent, /Choose a currency, and enter a multiplier above 0/)
    assert.deepEqual([previews(), writes()], [[], []])
    await choose(page, 'Charged in', 'USD')
    assert.deepEqual([hints(), field('official_rate')], [[], undefined])
    await shown()
    assert.deepEqual(previews()[0].body.official_pricing, { currency: 'USD', rate_micros: 1000000 })
  })
  for (const [on, inputs, want] of [[true, ['101', '0.12345', '0', ''], /Enter the multiplier: above 0 and up to 100, with at most 4 decimals\. Enter 1 for the full official price\./], [false, ['101'], /Enter a contract multiplier between 0 and 100 \(up to four decimal places\), or leave blank\./]])
    for (const value of inputs) await t.test(`a multiplier of "${value}" with the switch ${on ? 'on' : 'off'}`, async t => {
      const { page, field, submit, writes } = await open(t)
      if (on) {
        await field('official_pricing').click()
        await choose(page, 'Charged in', 'USD')
      }
      await field('cost_factor').input(value)
      await submit()
      const said = page.all(n => n.getAttribute('role') === 'status').map(n => n.textContent).join()
      assert.match(said, want)
      if (on) assert.doesNotMatch(page.textContent, /leave blank/)
      assert.deepEqual(writes(), [])
    })
  await t.test('the effect of saved terms is shown, with the source and the currency of each price', async t => {
    const { page, field, submit, writes, previews, shown, preview } = await open(t, { ...account, cost_factor_bps: 10000, official_pricing: terms })
    assert.equal(field('cost_factor').value, '1')
    assert.equal(field('official_rate').value, '7.2')
    await submit()
    assert.match(page.textContent, /Check the price of each model first/)
    assert.deepEqual(writes(), [])
    await shown()
    const text = preview().textContent
    assert.match(text, /After saving: 2 at the official price, 2 at another price\. Without a price: 3\./)
    assert.match(text, /no exchange rate for CNY.*yuan.*publishes a price in CNY only.*dated.*no official price that fits this name\. After saving, select “Set price”.*house.*no official price that fits this name\. After saving, select “Set price” in the row of this model on the provider page/)
    assert.doesNotMatch(text, /to confirm|Confirm official prices/)
    assert.match(text, /gptInput 19\.44 CNY · Output 77\.76 CNY · Cache hit 1\.94 CNY · per million tokensOfficial price of OpenAI \(3\.00 \/ 12\.00 · Cache hit 0\.30 USD\) × 0\.9 × 7\.2 · gpt/)
    assert.match(text, /qwenInput 10\.80 CNY.*Official price of Alibaba \(China\) \(12\.00 \/ 48\.00 CNY\) × 0\.9 · qwen/)
    assert.match(text, /mineInput 3\.00 CNY.*The price you set stays/)
    assert.match(text, /listedInput 1\.80 USD.*No official price is used\. After saving, the amounts above are charged\. Source: Public catalog · contract multiplier 0\.9 applied/)
    assert.equal(preview().all(n => /overflow-y/.test(n.getAttribute('class') ?? '')).length, 0)
    await field('official_rate').input('7.1')
    await settle()
    assert.equal(preview(), undefined)
    await shown()
    await submit()
    assert.deepEqual([writes()[0].body.cost_factor_bps, writes()[0].body.official_pricing], [10000, { currency: 'CNY', rate_micros: 7100000 }])
    same(previews().at(-1).body, writes()[0].body)
  })
  await t.test('the formats of a model share a line only with the same price from the same source', async t => {
    const [chat, messages] = effect.models
    const { page, shown, preview } = await open(t, { ...account, cost_factor_bps: 9000, official_pricing: terms }, () => ({ models: [chat, messages,
      { ...chat, route_id: 't1', model: 'two', result: 'own', price: price(33, { currency: 'USD', source: 'rate_card', list: undefined, cost_factor_bps: undefined, official_pricing: undefined }) },
      { ...messages, route_id: 't2', model: 'two' }] }))
    await shown()
    const lines = page.all(n => n.attrs?.has('data-official-result')).map(n => n.textContent)
    assert.equal(lines.length, 3)
    assert.match(lines[0], /^gptInput 19\.44 CNY/)
    assert.match(lines[1], /^twogptMessagesInput 19\.44 CNY/)
    assert.match(lines[2], /^twogptChatInput 33\.00 USD/)
    assert.ok(preview())
    assert.equal(preview().tags('li').length, 2)
    assert.equal(preview().by('role', 'status').textContent, 'Models: 2. After saving: 1 at the official price, 0 at another price. Official and other prices on different formats: 1.')
  })
  await t.test('two custom prices for one model count once and both formats show their amounts', async t => {
    const [chat, messages] = effect.models
    const own = effect.models.find(m => m.result === 'own').price
    const { shown, preview } = await open(t, { ...account, cost_factor_bps: 9000, official_pricing: terms }, () => ({ models: [
      { ...chat, result: 'own', price: own }, { ...messages, result: 'own', price: { ...own, input: 6 } }] }))
    await shown()
    assert.equal(preview().by('role', 'status').textContent, 'Models: 1. After saving: 0 at the official price, 1 at another price.')
    assert.equal(preview().tags('li').length, 1)
    assert.match(preview().tags('li')[0].textContent, /ChatInput 3\.00 CNY.*MessagesInput 6\.00 CNY/)
  })
  for (const [chatOn, messagesOn] of [[true, false], [false, false], [true, true]]) {
    await t.test(`a missing price on Messages counts only for formats in use or an entirely disabled model (Chat ${chatOn}, Messages ${messagesOn})`, async t => {
      const [chat, messages] = effect.models
      const { shown, preview } = await open(t, { ...account, cost_factor_bps: 9000, official_pricing: terms }, () => ({ models: [
        { ...chat, enabled: chatOn }, { ...messages, enabled: messagesOn, result: 'unmatched', price: null }] }))
      await shown()
      const status = preview().by('role', 'status').textContent
      if (chatOn && !messagesOn) {
        assert.equal(status, 'Models: 1. After saving: 1 at the official price, 0 at another price.')
        assert.doesNotMatch(preview().textContent, /Set price/)
      } else {
        assert.equal(status, 'Models: 1. After saving: 0 at the official price, 0 at another price. Missing a price on at least one format: 1.')
        assert.match(preview().textContent, /Set price/)
      }
      assert.equal(preview().tags('li').length, 1)
      assert.match(preview().textContent, /Chat.*Input 19\.44 CNY/)
      assert.match(preview().textContent, messagesOn ? /MessagesNo price yet/ : /Messages · DisabledNo price yet/)
    })
  }
  await t.test('a model without a price counts once in the summary, as on the provider page', async t => {
    const dated = effect.models.find(m => m.model === 'dated')
    const { shown, preview } = await open(t, { ...account, cost_factor_bps: 9000, official_pricing: terms }, () => ({ models: [
      { ...dated, route_id: 'd1', protocol: 'openai-chat' }, { ...dated, route_id: 'd2', protocol: 'anthropic' }] }))
    await shown()
    assert.match(preview().textContent, /Without a price: 1/)
  })
  await t.test('the whole draft is previewed, and any field that changes a price asks again', async t => {
    const { page, field, submit, writes, previews, shown, preview } = await open(t, { ...account, provider: 'own-lab', base_url: 'https://own.invalid/v1', billing_mode: 'free_pool', rate_card: { currency: 'USD', input_microdollars_per_1m: 1000000, output_microdollars_per_1m: 1000000 } })
    assert.equal(field('official_pricing'), undefined)
    await choose(page, 'Settlement mode', 'paygo')
    assert.ok(field('input_microdollars_per_1m'))
    await field('official_pricing').click()
    // The gateway does not use the default prices then, and keeps them because the save leaves them out.
    assert.equal(field('input_microdollars_per_1m'), undefined)
    assert.match(page.by('data-default-rates-off', '').textContent, /default prices of the provider are not used.*Your saved default prices apply again when you turn this setting off/)
    await field('cost_factor').input('0.9')
    await choose(page, 'Charged in', 'CNY')
    await field('official_rate').input('7.2')
    await shown()
    assert.ok(preview())
    assert.equal(previews().at(-1).body.billing_mode, 'paygo')
    for (const [change, key, value] of [
      [() => page.tags('input').find(i => i.type === 'url').input('https://own.invalid/v2'), 'base_url', 'https://own.invalid/v2'],
      [() => field('provider').input('own-lab-2'), 'provider', 'own-lab-2'],
    ]) {
      await change()
      await settle()
      assert.equal(preview(), undefined, key)
      await submit()
      assert.deepEqual(writes(), [], key)
      await shown()
      assert.equal(previews().at(-1).body[key], value)
    }
    await submit()
    await page.by('data-testid', 'vendor-confirm-submit').closest('form').emit('submit')
    assert.deepEqual(['rate_card', 'clear_rate_card'].filter(k => k in writes()[0].body), [])
    same(previews().at(-1).body, writes()[0].body)
  })
  const on = { ...account, cost_factor_bps: 9000, official_pricing: terms }
  await t.test('nothing is saved when the effect could not be read', async t => {
    const { page, submit, writes, shown } = await open(t, on, () => failure(500, 'server_error'))
    await shown()
    await submit()
    assert.deepEqual(writes(), [])
    assert.ok(page.by('data-state', 'error'))
  })
  await t.test('turning it off is said', async t => {
    const { field, submit, writes } = await open(t, on)
    await field('official_pricing').click()
    await submit()
    assert.equal(writes()[0].body.official_pricing, null)
  })
  await t.test('the provider page shows the same amounts in the currency of the contract', async t => {
    const { AccountDetail } = await load('pages/vendors/detail.tsx')
    network(t, () => ({}))
    const page = await mount(t, AccountDetail, { account: { ...on, deployments: [{ ...route, public_model: 'gpt', upstream_model: 'gpt' }] }, changed() {}, saved() {}, refresh() {},
      directory: { ...directory, channel_status: { saved: { state: 'ready' } }, route_stats: { saved: { price: effect.models[0].price } } } })
    assert.match(page.textContent, /This provider charges official prices\./)
    assert.match(page.by('data-testid', 'vendor-price').textContent, /^Input 19\.44 CNY · Output 77\.76 CNY · per million tokens · Official price of OpenAI \(3\.00 \/ 12\.00 USD\) × 0\.9 × 7\.2/)
  })
  await t.test('a preview without a price does not predict what a spending limit will do', async t => {
    const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
    const card = { id: 'house', status: 'new' }
    network(t, () => ({ models: [{ protocol: 'openai-chat', model: card.id, upstream_model: card.id, result: 'unmatched', price: null }] }))
    const page = await mount(t, CatalogPicker, { base: on.base_url, snapshot: [card], selected: [], change() {}, prices: new Map(), setPrices() {}, billing: on, account: on })
    await page.by('data-model-id', card.id).by('data-testid', 'vendor-price').click()
    for (let i = 0; i < 100 && !page.by('data-price-empty', ''); i++) { await new Promise(done => setTimeout(done, 20)); await settle() }
    const empty = page.by('data-price-empty', '').textContent
    assert.match(empty, /has no price at this provider/)
    assert.match(empty, /public catalog has no official price/)
    assert.doesNotMatch(empty, /spending limit|skip providers|cannot see or call|unknown cost/)
  })
  await t.test('before a model is added, only the gateway states its price', async t => {
    const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
    const card = { id: 'moonshotai/kimi-k3', status: 'new', input_per_mtok: 0.19, output_per_mtok: 15.9 }
    const calls = network(t, () => ({ models: [{ ...effect.models[0], model: card.id, upstream_model: card.id }] }))
    const show = saved => mount(t, CatalogPicker, { base: saved.base_url, snapshot: [card], selected: [], change() {}, prices: new Map(), setPrices() {}, billing: saved, account: saved })
    const page = await show(on)
    const row = page.by('data-model-id', card.id)
    assert.match(row.textContent, /By provider settings/)
    assert.doesNotMatch(row.textContent, /0\.19|15\.9|\$/)
    await row.by('data-testid', 'vendor-price').click()
    for (let i = 0; i < 100 && !page.by('data-price-empty', ''); i++) { await new Promise(done => setTimeout(done, 20)); await settle() }
    assert.deepEqual(calls.map(c => [c.method, c.path, c.body]), [['POST', '/admin/api/connections/lab/official-pricing/preview', { revision: account.revision, models: [card.id] }]])
    assert.match(page.by('data-price-empty', '').textContent, /this price applies: Input 19\.44 CNY · Output 77\.76 CNY.*Official price of OpenAI \(3\.00 \/ 12\.00 · Cache hit 0\.30 USD\) × 0\.9 × 7\.2/)
    assert.deepEqual(page.by('data-price-form', '').tags('input').map(i => i.value), ['', '', '', ''])
    assert.doesNotMatch(page.textContent, /0\.19|15\.9|\$/)
  })
  // The gateway stores and charges a typed price in the currency that the write names.
  await t.test('changing an input type leaves the four prefilled official prices automatic', async t => {
    const { SupplierSettings } = await load('pages/models/supplier-settings.tsx')
    const calls = network(t, () => ({ ok: true }))
    const status = { model: route.public_model, connection_id: 'lab', upstream_model: route.upstream_model, status: 'untested', test_requests: 1, formats: [] }
    const quote = price(19.44, { cache_read: 1.944, cache_write: 24.3 })
    const page = await mount(t, SupplierSettings, { d: { ...directory, channels: [route], route_stats: { saved: { price: quote } }, channel_status: {}, model_summaries: {} }, close() {}, refresh() {},
      supplier: { key: 'k', name: 'Lab', place: 0, status, account: { ...on, deployments: [route] }, row: { key: 'k', connection: 'lab', upstream: route.upstream_model, priority: 0, enabled: 'all', routes: [route] } },
      changes: { busy: false, save: action => action() } })
    const field = key => page.tags('input').find(i => i.name === key)
    assert.deepEqual(['input', 'output', 'cacheRead', 'cacheWrite'].map(key => field(key).value), ['19.44', '77.76', '1.944', '24.3'])
    await field('image').click()
    await page.tags('form')[0].emit('submit')
    assert.deepEqual(calls.at(-1).body.settings, { inputs: { image: false } })
  })
  await t.test('a typed price is saved in the currency beside its fields, the one of the contract', async t => {
    const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
    const answer = () => ({ models: [{ ...effect.models[0], model: 'house', upstream_model: 'house', result: 'unmatched', price: null }] })
    let typed = new Map()
    const show = t => (network(t, answer), mount(t, CatalogPicker, { base: on.base_url, snapshot: [{ id: 'house', status: 'new' }], selected: [], change() {}, prices: typed, setPrices(next) { typed = next }, billing: on, account: on }))
    await t.test('typing it', async t => {
      const page = await show(t)
      await page.by('data-testid', 'vendor-price').click()
      for (let i = 0; i < 100 && !page.by('data-price-form', ''); i++) { await new Promise(done => setTimeout(done, 20)); await settle() }
      const form = page.by('data-price-form', '')
      assert.match(form.textContent, /CNY per million tokens/)
      assert.doesNotMatch(form.textContent, /USD/)
      const field = name => form.tags('input').find(i => i.name === name)
      await field('input').input('2')
      await field('output').input('8')
      await page.by('data-testid', 'vendor-save-price').click()
      assert.deepEqual([...typed], [['house', { currency: 'CNY', input_microdollars_per_1m: 2000000, output_microdollars_per_1m: 8000000 }]])
    })
    await t.test('the row shows it as it is charged', async t => assert.match((await show(t)).by('data-testid', 'vendor-price').textContent, /Input 2\.00 CNY · Output 8\.00 CNY/))
    for (const [name, saved, unit] of [['no currency, because its rows name their own', on, undefined], ['the display currency at another account', account, 'USD']]) await t.test('the head of the column names ' + name, async t => {
      const page = await mount(t, CatalogPicker, { snapshot: [{ id: 'house', status: 'new' }], selected: [], change() {}, prices: typed, setPrices() {}, billing: saved, account: saved })
      const head = page.tags('span').find(n => n.textContent.startsWith('Input / output price'))
      assert.equal(head.textContent.match(/USD|CNY/)?.[0], unit)
    })
  })
  await t.test('the editor of a saved model does the same, and never converts a typed price', async t => {
    const { SupplierSettings } = await load('pages/models/supplier-settings.tsx')
    for (const [name, saved, stats, unit, want] of [
      ['without a price', undefined, null, 'CNY', { currency: 'CNY', input_microdollars_per_1m: 2000000, output_microdollars_per_1m: 8000000 }],
      ['priced in USD by the catalog', undefined, { currency: 'USD', source: 'catalog', input: 1.8, output: 3 }, 'CNY', { currency: 'CNY', input_microdollars_per_1m: 2000000, output_microdollars_per_1m: 8000000 }],
      ['typed in USD before', { currency: 'USD', input_microdollars_per_1m: 1000000, output_microdollars_per_1m: 3000000 }, { currency: 'USD', source: 'rate_card', input: 1, output: 3 }, 'USD', { currency: 'USD', input_microdollars_per_1m: 2000000, output_microdollars_per_1m: 8000000 }],
    ]) await t.test(name, async t => {
      const calls = network(t, () => ({ ok: true }))
      const one = { ...route, rate_card: saved }
      const status = { model: route.public_model, connection_id: 'lab', upstream_model: route.upstream_model, status: 'untested', test_requests: 1, formats: [], ...(saved ? { own_price: true } : { unpriced: !stats }) }
      const page = await mount(t, SupplierSettings, { d: { ...directory, channels: [one], route_stats: { saved: { price: stats } }, channel_status: {}, model_summaries: {} }, close() {}, refresh() {},
        supplier: { key: 'k', name: 'Lab', place: 0, status, account: { ...on, deployments: [one] }, row: { key: 'k', connection: 'lab', upstream: route.upstream_model, priority: 0, enabled: 'all', routes: [one] } },
        changes: { busy: false, save: action => action() } })
      const field = key => page.tags('input').find(i => i.name === key)
      assert.match(page.textContent, new RegExp(unit + ' per million tokens'), name)
      assert.equal(field('input').value, saved ? '1' : '', name)
      await field('input').input('2')
      await field('output').input('8')
      await page.tags('form')[0].emit('submit')
      assert.deepEqual(calls.at(-1).body.settings, { rate_card: want }, name)
    })
  })
  await t.test('each saved row says why it has no official price and what to do, and the numbers match the rows', async t => {
    const { AccountDetail } = await load('pages/vendors/detail.tsx')
    const all = ['matched', 'listed', 'typed', 'dated', 'house', 'yuan']
    const routes = names => names.map((name, i) => ({ ...route, id: name, revision: i + 1, name, public_model: name, upstream_model: name, ...(name === 'typed' && { rate_card: { currency: 'CNY', input_microdollars_per_1m: 2000000, output_microdollars_per_1m: 8000000 } }) }))
    const offers = [{ model: 'gpt', list: { id: 'openai', name: 'OpenAI', official: true }, price: price(19.44) }]
    const about = { matched: { official_offers: offers }, dated: { unpriced: true, official_offers: offers }, house: { unpriced: true }, yuan: { unpriced: true, published_in: ['CNY'] },
      listed: { official_offers: offers }, typed: { own_price: true, official_offers: offers } }
    const charged = { matched: price(19.44), listed: { currency: 'USD', source: 'catalog', input: 0.72, output: 1.44, cost_factor_bps: 9000 }, typed: { currency: 'CNY', source: 'rate_card', input: 2, output: 8 } }
    const open = async (t, saved, names = all, { answer = () => ({ ok: true }), refresh = () => {} } = {}) => {
      const calls = network(t, answer)
      const props = () => ({ account: { ...saved, deployments: routes(names) }, changed() {}, saved() {}, refresh,
        directory: { ...directory, channel_status: Object.fromEntries(names.map(n => [n, { state: 'ready' }])), route_stats: Object.fromEntries(names.map(n => [n, { price: charged[n] ?? null }])),
          suppliers: names.map(n => ({ model: n, connection_id: 'lab', upstream_model: n, status: 'untested', test_requests: 1, formats: [{ route_id: n, protocol: 'anthropic', enabled: true, status: 'untested' }], ...about[n] })) } })
      const page = await mount(t, AccountDetail, props())
      return { calls, page, again: () => page.render(AccountDetail, props()) }
    }
    await t.test('a disabled format alone cannot mark an active priced model as unpriced', async t => {
      network(t, () => ({}))
      const active = { ...routes(['matched'])[0], protocol: 'openai-chat', enabled: true }
      const inactive = { ...active, id: 'disabled', protocol: 'anthropic', enabled: false }
      const deployments = [active, inactive]
      const supplier = { model: 'matched', connection_id: 'lab', upstream_model: 'matched', status: 'untested',
        formats: deployments.map(d => ({ route_id: d.id, protocol: d.protocol, enabled: d.enabled, status: d.enabled ? 'untested' : 'disabled' })) }
      const page = await mount(t, AccountDetail, { account: { ...on, deployments }, changed() {}, saved() {}, refresh() {},
        directory: { ...directory, channel_status: { matched: { state: 'ready' }, disabled: { state: 'disabled' } },
          route_stats: { matched: { price: charged.matched }, disabled: { price: null } }, suppliers: [supplier] } })
      assert.equal(page.all(n => n.attrs?.has('data-official-why')).length, 0)
      assert.doesNotMatch(page.textContent, /Models without a price/)
    })
    await t.test('at an account that charges official prices', async t => {
      const { page, calls } = await open(t, on)
      const row = name => page.all(n => n.attrs?.get?.('data-testid') === 'vendor-row' || n.dataset?.testid === 'vendor-row').find(n => n.textContent.startsWith(name))
      const why = name => row(name).by('data-official-why', 'set')?.textContent
      assert.equal(why('matched'), undefined)
      assert.equal(why('dated'), why('house'))
      assert.equal(why('house'), 'No price yet. The public catalog has no official price that fits this name. Select “Set price”.')
      assert.equal(why('yuan'), 'No price yet. The maker publishes a price in CNY only, which this contract cannot use. Select “Set price”.')
      assert.equal(why('listed'), undefined)
      assert.equal(why('typed'), undefined)
      assert.equal(page.by('data-official-open', ''), undefined)
      assert.deepEqual(['dated', 'house'].map(n => row(n).by('data-testid', 'vendor-price').textContent), ['—Set price', '—Set price'])
      assert.deepEqual(calls, [])
      assert.match(row('typed').by('data-testid', 'vendor-price').textContent, /Input 2\.00 CNY · Output 8\.00 CNY/)
      assert.match(page.textContent, /Models without a price: 3\. Their rows say why/)

    })
    await t.test('another account keeps the list of the models without a price', async t => {
      const other = (await open(t, account)).page
      assert.equal(other.by('data-official-open', '').textContent, 'Choose official prices for models without a price (1)')
      assert.equal(other.all(n => n.attrs?.has('data-official-why')).length, 0)
    })
  })
})

test('several models without a price get the official one, each ticked by the administrator', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const row = (id, model, revision) => ({ ...route, id, revision, name: model, public_model: model, upstream_model: model })
  const deployments = [row('a1', 'gpt', 4), { ...row('a2', 'gpt', 5), protocol: 'openai-chat', base_path: '' }, row('b', 'glm', 6), row('c', 'mine', 7), row('d', 'raw', 8)]
  const offer = (id, name, input, site, extra) => ({ model: name, list: { id, name: id, site, official: true }, price: { currency: 'USD', source: 'official', input, output: input * 4 }, ...extra })
  const supplier = (model, ids, extra) => ({ model, connection_id: 'lab', upstream_model: model, status: 'untested', test_requests: 1, formats: ids.map(id => ({ route_id: id, protocol: 'anthropic', enabled: true, status: 'untested' })), unpriced: true, ...extra })
  const open = async (t, answer = () => ({ ok: true })) => {
    const calls = network(t, answer)
    let read = 0
    const page = await mount(t, AccountDetail, { account: { ...account, deployments }, changed() {}, saved() {}, refresh() { read++ },
      directory: { ...directory, channel_status: Object.fromEntries(deployments.map(d => [d.id, { state: 'ready' }])), suppliers: [
        supplier('gpt', ['a1', 'a2'], { official_offers: [offer('openai', 'gpt', 5)] }),
        supplier('glm', ['b'], { official_offers: [offer('zai', 'glm', 1.4, 'global'), offer('zhipuai', 'glm', 1.2, 'china', { peak_only: true })] }),
        supplier('mine', ['c'], { unpriced: undefined, own_price: true, official_offers: [offer('openai', 'mine', 3)] }),
        supplier('raw', ['d'], {}),
      ] } })
    assert.equal(page.by('data-official-open', '').textContent, 'Choose official prices for models without a price (2)')
    await page.by('data-official-open', '').click()
    assert.equal(document.activeElement?.textContent, 'Official prices for models without a price')
    const panel = page.by('data-official-prices', '')
    const boxes = () => panel.all(n => n.type === 'checkbox')
    return { page, panel, calls, read: () => read, boxes, ticked: () => boxes().filter(n => n.checked).map(n => n.value), box: list => boxes().find(n => n.value === list), apply: () => panel.by('data-official-apply', '') }
  }
  await t.test('nothing is ticked in advance, and own or unknown prices are not in the list', async t => {
    const { panel, boxes, ticked, apply, calls } = await open(t)
    assert.deepEqual(boxes().map(n => n.value), ['openai', 'zai', 'zhipuai'])
    assert.deepEqual(ticked(), [])
    assert.equal(apply().disabled, true)
    assert.equal(apply().textContent, 'Use for 0 models')
    assert.match(panel.textContent, /glm.*Official price of zai \(Global\)\$1\.40 \/ \$5\.60.*Official price of zhipuai \(China\)\$1\.20 \/ \$4\.80/)
    assert.equal(panel.all(n => n.attrs.has('data-official-peak')).length, 1)
    assert.match(panel.by('data-official-peak', '').textContent, /Tollarch always uses the peak price\./)
    assert.doesNotMatch(panel.textContent, /mine|raw/)
    assert.deepEqual(calls, [])
  })
  await t.test('one site is chosen for a model, and all go in one write', async t => {
    const { page, box, ticked, apply, calls, read } = await open(t)
    await box('zai').click()
    await box('zhipuai').click()
    assert.deepEqual(ticked(), ['zhipuai'])
    assert.equal(apply().textContent, 'Use for 1 model')
    await box('openai').click()
    assert.equal(apply().textContent, 'Use for 2 models')
    await apply().click()
    assert.deepEqual(calls.map(c => [c.method, c.path, c.body]), [['PUT', '/admin/api/suppliers/official-prices', { models: [
      { routes: [{ id: 'a1', revision: 4 }, { id: 'a2', revision: 5 }], official_price: { list: 'openai', model: 'gpt' } },
      { routes: [{ id: 'b', revision: 6 }], official_price: { list: 'zhipuai', model: 'glm' } },
    ] }]])
    assert.equal(read(), 1)
    assert.equal(page.by('data-official-prices', ''), undefined)
    assert.equal(page.by('data-official-saved', '').textContent, '2 models now have the official price.')
    assert.equal(document.activeElement, page.by('data-official-saved', ''))
  })
  await t.test('the panel closes without a write and gives the focus back', async t => {
    const { page, box, panel, calls } = await open(t)
    await box('openai').click()
    await panel.button('Cancel').click()
    assert.equal(document.activeElement, page.by('data-official-open', ''))
    await page.by('data-official-open', '').click()
    assert.deepEqual(page.all(n => n.type === 'checkbox' && n.checked), [])
    assert.deepEqual(calls, [])
  })
  await t.test('all models of one maker are ticked and unticked together', async t => {
    const { panel, ticked } = await open(t)
    const all = panel.by('data-official-list', 'zhipuai')
    assert.equal(all.textContent, 'zhipuai (China) (1)')
    await all.click()
    assert.deepEqual(ticked(), ['zhipuai'])
    await panel.by('data-official-list', 'zai').click()
    assert.deepEqual(ticked(), ['zai'])
    await panel.by('data-official-list', 'zai').click()
    assert.deepEqual(ticked(), [])
  })
  await t.test('a change by somebody else saves nothing and keeps the ticks', async t => {
    const { panel, box, ticked, apply, page, read } = await open(t, () => failure(409, 'bulk-conflict'))
    await box('openai').click()
    await apply().click()
    const alert = panel.by('role', 'alert')
    assert.match(alert.textContent, /Nothing was saved.*bulk-conflict/)
    assert.ok(document.activeElement === alert, `focus should move to alert, got ${document.activeElement?.tagName}`)
    assert.deepEqual(ticked(), ['openai'])
    assert.equal(read(), 0)
    await page.button('Try again').click()
    assert.equal(read(), 1)
  })
})

test('the price form of the picker says what a model costs without an own price', async t => {
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  const listed = { id: 'one', status: 'new', gateway_supported: true, catalog_rate_card: { currency: 'USD', source: 'catalog', input_microdollars_per_1m: 2e6, output_microdollars_per_1m: 8e6 } }
  const says = async (t, model, props) => {
    const page = await mount(t, CatalogPicker, { snapshot: [model], selected: [], prices: new Map(), change() {}, setPrices() {}, ...props })
    await page.by('data-testid', 'vendor-price').click()
    assert.equal(page.tags('legend')[0].textContent, 'Custom price')
    return page.by('data-price-empty', '')
  }
  for (const [name, model, props, text, note] of [
    ['a catalog price', listed, {}, /this price applies: \$2\.00 \/ \$8\.00 · Public catalog$/],
    ['a contract', listed, { billing: { cost_factor_bps: 5000 } }, /\$1\.00 \/ \$4\.00 · Public catalog · contract multiplier 0\.5 applied$/],
    ['a subscription', listed, { billing: { billing_mode: 'subscription_quota' } }, /\$0\.00 \/ \$0\.00 · Included in the plan$/],
    ['another preferred currency', listed, { billing: { preferred_currency: 'CNY' } }, /Public catalog$/, 'Where the catalog has a price in CNY, that one applies.'],
    ['a provider that is being added', listed, { draft: true }, /Public catalog$/, 'The billing settings of this provider can still change it.'],
    ['no known price', { id: 'one', status: 'new', gateway_supported: true }, {}, /has no price at this provider\. Requests from members with a spending limit skip providers without a price\.$/],
  ]) await t.test(name, async t => {
    const sentence = await says(t, model, props)
    const line = sentence.by('data-price-note', '')
    assert.equal(line?.textContent, note)
    assert.match(sentence.textContent.replace(line?.textContent ?? '', ''), text)
  })
})

const day = { from: '2026-12-24T10:00:00Z', to: '2026-12-25T10:00:00Z' }
const judged = (...providers) => ({ health_verdict: { ...day, state: 'healthy', provider_requests: 0, provider_failures: 0, failure_rate: 0,
  providers: providers.map(p => ({ connection: 'lab', name: 'Lab', state: 'working', models: 1, failing: 0, requests: 0, failures: 0, failure_rate: 0, p50_latency_ms: null, p95_latency_ms: null, ...p })) } })

test('the page of a provider and the list show the verdict of the gateway and what failed', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const { AccountList } = await load('pages/vendors/list.tsx')
  const list = await mount(t, AccountList, { directory, accounts: [], history: {} })
  const expect = async (health, shown, deployments = [route]) => {
    const props = { directory: { ...directory, ...(health && judged(health)) } }
    const page = markup(AccountDetail, { ...props, fullPage: true, account: { ...account, deployments } })
    await list.render(AccountList, { ...props, accounts: [{ ...account, deployments }], history: {} })
    const row = list.by('data-testid', 'vendor-account')
    for (const text of [page.slice(0, page.indexOf('vendor-edit')).replace(/<[^>]+>/g, ' '), row.textContent]) {
      assert.match(text, shown)
      if (health?.state !== 'working') assert.doesNotMatch(text, /Healthy|Working/)
    }
    const links = [...page.matchAll(/<a data-failures[^>]*href="([^"]*)"/g)].map(m => m[1].replaceAll('&amp;', '&'))
    // The list leaves the few failures of a working provider to its page.
    assert.deepEqual(list.all(n => n.getAttribute('data-failures') != null).map(n => n.getAttribute('href')), health?.state === 'working' ? [] : links)
    return links
  }
  await expect({ state: 'failing', failing: 1 }, /Failing/)
  await expect({ state: 'failing', failing: 1, models: 3 }, /1 of 3 models failing/)
  await expect({ state: 'untested', models: 2 }, /Not tested/)
  assert.deepEqual(await expect({ state: 'working', requests: 40 }, /Working/), [])
  assert.equal((await expect({ state: 'working', requests: 40, failures: 1, failure_rate: 0.025 }, /Working/)).length, 1)
  await expect({ state: 'cooldown', cooldown_until: '2026-12-25T11:00:00Z' }, /Cooldown · Until/)
  await expect({ state: 'credential_error' }, /Credential error/)
  await expect({ state: 'disabled', requests: 9, failures: 9, failure_rate: 1 }, /Disabled/, [{ ...route, enabled: false }])
  const period = new URLSearchParams(day)
  assert.deepEqual(await expect({ state: 'degraded', requests: 40, failures: 12, failure_rate: 0.3 }, /Failing often.*12 of 40 requests failed in the last 24 hours \(30%\)/),
    ['/traces?status=provider_failure&type=model&account=lab&' + period])
  assert.deepEqual(await expect({ state: 'warning', requests: 90, failures: 4, failure_rate: 0.04,
    worst_model: { model: 'opus', upstream_model: 'lab/opus', requests: 20, failures: 2, failure_rate: 0.1 } }, /Some failures.*opus: 2 of 20 requests failed/),
    ['/traces?status=provider_failure&type=model&account=lab&provider_model=lab%2Fopus&' + period])
  // Without a verdict it is unknown, never healthy.
  await expect(undefined, /Unknown/)
})

test('the name of a provider is a link, and selecting text in its row opens nothing', async t => {
  const { AccountList } = await load('pages/vendors/list.tsx')
  const opened = []
  const page = await mount(t, AccountList, { directory, accounts: [{ ...account, id: 'a/b' }], history: {}, open: id => opened.push(id) })
  const row = page.by('data-testid', 'vendor-account'), name = row.by('data-row-title', '')
  assert.equal(name.tagName, 'A')
  assert.equal(name.getAttribute('href'), '/vendors/a%2Fb')
  const plain = { button: 0, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false }
  const beside = await name.emit('click', { ...plain, ctrlKey: true })
  assert.ok(!beside.defaultPrevented, 'the browser opens the new tab')
  assert.deepEqual(opened, [])
  assert.ok((await name.emit('click', plain)).defaultPrevented)
  await row.emit('click')
  assert.deepEqual(opened, ['a/b', 'a/b'])
  window.getSelection = () => 'Research'
  await row.emit('click')
  assert.equal(opened.length, 2)
})

test('a model on the provider page has the status that the model page gives it', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const { validDirectory } = await load('pages/vendors/actions.ts')
  const two = [route, { ...route, id: 'second', protocol: 'openai-chat' }]
  const format = (id, status) => ({ route_id: id, protocol: id === 'saved' ? 'anthropic' : 'openai-chat', enabled: true, status })
  const row = (supplier, deployments = two, states = {}) => {
    const suppliers = supplier && [{ model: 'model', connection_id: 'lab', upstream_model: 'lab/model', test_requests: 2, ...supplier }]
    const shown = { ...directory, protocols: [{ id: 'anthropic', name: 'Messages' }, { id: 'openai-chat', name: 'Chat' }], proxy_profiles: [], groups: [],
      channel_status: { saved: { state: 'ready' }, second: { state: 'ready' }, ...states }, ...(suppliers && { suppliers }) }
    assert.ok(validDirectory(shown))
    const html = markup(AccountDetail, { account: { ...account, deployments }, directory: shown })
    return html.slice(html.indexOf('data-testid="vendor-row"'), html.indexOf('</ul>')).replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ')
  }
  const formats = (a, b = a) => [format('saved', a), format('second', b)]
  // Routing would use all of these, so its own state reads the same for each.
  assert.match(row({ status: 'failing', formats: formats('failing') }), /Messages · Chat · Failing/)
  assert.match(row({ status: 'working', formats: formats('working') }), /Messages · Chat · Working/)
  assert.match(row({ status: 'untested', formats: formats('untested') }), /Not tested/)
  // One format that differs is named; the row keeps the status of the provider.
  assert.match(row({ status: 'working', formats: formats('working', 'failing') }), /Messages · Chat Failing · Working/)
  // Without a verdict it is unknown, never working.
  assert.match(row(undefined), /Unknown/)
  assert.doesNotMatch(row(undefined), /Healthy|Working/)
  const off = two.map(r => ({ ...r, enabled: false }))
  // The account was just paused; the directory is older.
  assert.match(row({ status: 'working', formats: formats('working') }, off), /Messages · Chat · Disabled/)
  // The pause was just undone; the directory is from before.
  const resumed = row({ status: 'disabled', formats: formats('working') })
  assert.match(resumed, /Unknown/)
  assert.doesNotMatch(resumed, /Disabled/)
  await t.test('and says why requests pass over it', () => {
    const until = row({ status: 'working', formats: formats('working'), skipped: true, skipped_until: '2026-12-25T10:00:00Z' }, two, { saved: { state: 'cooldown' }, second: { state: 'cooldown' } })
    assert.match(until, /Working.*Not used for new requests until/)
    assert.match(row({ status: 'failing', problem: 'missing_credential', formats: formats('untested') }), /Failing.*The provider has no key/)
  })
  await t.test('and that its price has no exchange rate', () => {
    const notice = /There is no exchange rate for CNY\. Requests from members with a spending limit cannot use this price\. Set exchange rates/
    assert.match(row({ status: 'working', formats: formats('working'), missing_rate: 'CNY' }), notice)
    assert.doesNotMatch(row({ status: 'working', formats: formats('working') }), /exchange rate/)
  })
})

test('directory sync preserves a failed snapshot for retry and publishes the refreshed selection once', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const snapshot = { upstream: [{ id: 'old' }] }
  const next = { upstream: [{ id: 'new-model', status: 'new' }], last_synced_at: '2026-12-03T12:00:00Z' }
  const results = [{ public_model: 'alias', upstream_model: 'new-model', groups_status: 'applied',
    deployments: [{ protocol: 'anthropic', status: 'enabled' }] }]
  const replies = [failure(502, 'sync-id'), { sync_state: next, diff: { truncated: false } },
    { connection: { ...account, revision: 18 }, results }]
  const calls = network(t, () => replies.shift())
  const reports = []
  let changed = 0
  const page = await mount(t, AccountDetail, { directory, account: { ...account, sync_state: snapshot },
    complete: values => reports.push(...values), saved() {}, refresh() {}, changed: () => { changed++ } })
  await page.button('Add from directory').click()
  const sync = () => page.by('data-testid', 'vendor-sync').click()
  await sync()
  assert.equal(changed, 0)
  assert.ok(page.by('data-model-id', 'old'))
  assert.match(page.textContent, /sync-id/)
  assert.doesNotMatch(page.textContent, /private detail/)
  await sync()
  assert.equal(changed, 1)
  assert.doesNotMatch(page.textContent, /sync-id/)
  assert.equal(page.by('data-model-id', 'old'), undefined)
  const pick = page.by('data-model-id', 'new-model').tags('input')[0]
  await pick.click()
  await page.button('Test and add').click()
  assert.deepEqual(calls.map(c => [c.method, c.path]), ['sync', 'sync', 'publish'].map(op => ['POST', '/admin/api/connections/lab/' + op]))
  assert.deepEqual(calls[2].body, { models: ['new-model'], groups: 'inherit', revision: 17, probe: true })
  assert.deepEqual(reports, [])
  const outcome = page.by('data-outcome', 'new-model')
  assert.match(outcome.textContent, /Added/)
  await page.button('Done').click()
  assert.equal(page.by('data-outcome', 'new-model'), undefined)
  assert.match(page.textContent, /Tick at least one model to continue/)
})

test('the selection stays complete under filters, and unticking keeps every row in place', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  network(t, () => assert.fail('no request expected'))
  const upstream = ['qwen4-max', 'qwen4-plus', 'glm-5'].map(id => ({ id, name: id.toUpperCase(), status: 'new', gateway_supported: true }))
  upstream.push({ id: 'qwen4-realtime', status: 'new', gateway_supported: false })
  const page = await mount(t, AccountDetail, { directory, account: { ...account, deployments: [], sync_state: { upstream } }, changed() {} })
  const rows = () => page.all(n => n.attrs.has('data-model-id')).map(n => n.getAttribute('data-model-id'))
  const box = id => page.by('data-model-id', id).tags('input')[0]
  const chips = () => page.all(n => n.attrs.has('data-chip')).map(n => n.getAttribute('data-chip'))
  const before = rows()
  assert.equal(before.length, 4)
  assert.equal(box('qwen4-realtime').disabled, true)
  await box('glm-5').click()
  await box('qwen4-plus').click()
  assert.deepEqual(rows(), before)
  await page.by('aria-label', 'Find a model').input('max')
  assert.deepEqual(rows(), ['qwen4-max'])
  assert.deepEqual(chips(), ['glm-5', 'qwen4-plus'])
  assert.match(page.by('data-testid', 'vendor-selection').textContent, /GLM-5.*2 selected/)
  await page.by('aria-label', 'Model ID at the provider').input('by-hand')
  await page.button('Add').click()
  assert.deepEqual(chips(), ['glm-5', 'qwen4-plus', 'by-hand'])
  await page.by('aria-label', 'Find a model').input('')
  await page.by('data-chip', 'glm-5').click()
  assert.equal(box('glm-5').checked, false)
  await box('by-hand').click()
  assert.deepEqual(rows(), [...before, 'by-hand'])
  assert.deepEqual(chips(), ['qwen4-plus'])
  await page.by('data-testid', 'vendor-select-filtered').click()
  assert.deepEqual(chips().sort(), ['glm-5', 'qwen4-max', 'qwen4-plus'])
  await page.button('Clear all').click()
  assert.deepEqual(chips(), [])
})

test('failed models are saved disabled with their status and only they are tested again', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const row = (id, enabled) => ({ ...route, id: 'route-' + id, revision: 1, protocol: 'openai-chat', public_model: id, upstream_model: id, enabled })
  const staged = { ...account, revision: 18, deployments: [row('good', true), row('bad', false)] }
  const calls = network(t, ({ path, body }) => {
    if (path.endsWith('/publish')) return { connection: staged, results: [
      { public_model: 'good', upstream_model: 'good', groups_status: 'applied', deployments: [{ protocol: 'openai-chat', status: 'enabled' }] },
      { public_model: 'bad', upstream_model: 'bad', groups_status: 'skipped',
        deployments: [{ protocol: 'openai-chat', status: 'probe_failed', http_status: 400, request_id: 'trace-1' }] }] }
    if (path.endsWith('/probe')) return { channel_id: 'route-bad', revision: 1, request_id: 'trace-2' }
    if (path.includes('/model-access/')) return { revision: 1, groups: [], inherited_groups: [] }
    return { ...staged, ...body, revision: 19, deployments: body.deployments }
  })
  const savedAccounts = []
  const page = await mount(t, AccountDetail, { directory, changed() {}, refresh() {}, saved: value => savedAccounts.push(value),
    account: { ...account, deployments: [], sync_state: { upstream: ['good', 'bad'].map(id => ({ id, status: 'new' })) } } })
  for (const id of ['good', 'bad']) await page.by('data-model-id', id).tags('input')[0].click()
  await page.button('Test and add').click()
  assert.match(page.by('data-outcome', 'good').textContent, /Added/)
  const failed = page.by('data-outcome', 'bad')
  assert.match(failed.textContent, /Test failed.*HTTP 400.*saved but disabled/)
  assert.ok(failed.by('href', '/traces?id=trace-1'))
  await page.by('data-testid', 'vendor-retest').click()
  assert.deepEqual(calls.filter(c => c.path.endsWith('/probe')).map(c => c.path), ['/admin/api/channels/route-bad/probe'])
  const write = calls.find(c => c.method === 'PUT')
  assert.equal(write.body.revision, 18)
  assert.deepEqual(write.body.deployments.map(d => [d.id, d.enabled]), [['route-good', true], ['route-bad', true]])
  assert.match(page.by('data-outcome', 'bad').textContent, /Added/)
  assert.equal(page.by('data-testid', 'vendor-retest'), undefined)
  assert.equal(savedAccounts.at(-1).revision, 19)
  assert.ok(page.by('data-testid', 'vendor-confirm-groups'))
})

test('grant review after partial failure re-reads unfinished names and preserves concurrent changes', async t => {
  const { Results } = await load('pages/vendors/results.tsx')
  const deployments = ['old', 'a', 'b', 'b', 'failed'].map((name, i) => ({
    ...route, id: 'route-' + i, public_model: name, upstream_model: 'id' + i, enabled: name !== 'failed',
  }))
  const results = deployments.map(({ public_model, upstream_model, enabled }, i) => ({
    public_model, upstream_model, groups_status: i === 0 ? 'unchanged' : i === 1 ? 'review' : 'failed',
    deployments: [{ status: enabled ? 'enabled' : 'probe_failed', protocol: 'anthropic', request_id: 'id#' + i }],
  }))
  const initial = { groups: ['design'], inherited_groups: ['staff'], revision: 5 }
  const updated = { ...initial, groups: ['design', 'qa'], revision: 6 }
  const replies = [initial, initial, { ...updated, groups: ['design', 'ops'] }, failure(409, 'conflict-id'),
    failure(503, 'read-id'), updated, { ...updated, groups: ['design', 'qa', 'ops'], revision: 7 }]
  const calls = network(t, () => replies.shift())
  const page = await mount(t, Results, { directory, reports: [{ name: account.name, results,
    account: { ...account, deployments, default_groups: ['staff', 'ops'] } }] })
  const review = () => page.by('data-testid', 'vendor-retry-groups').click()
  const confirm = () => page.by('data-testid', 'vendor-confirm-groups').click()
  assert.ok(page.by('href', '/traces?id=id%234'))
  assert.deepEqual(calls.map(c => c.method), ['GET', 'GET'])
  assert.match(page.textContent, /staff/)
  await confirm()
  assert.match(page.textContent, /conflict-id/)
  await review()
  assert.match(page.textContent, /read-id/)
  assert.equal(page.by('data-testid', 'vendor-confirm-groups'), undefined)
  await review()
  assert.match(page.textContent, /design, qa/)
  await confirm()
  assert.equal(page.by('data-testid', 'vendor-retry-groups'), undefined)
  assert.doesNotMatch(page.textContent, /read-id|conflict-id|private detail/)
  assert.deepEqual(calls.map(c => c.path), ['a', 'b', 'a', 'b', 'b', 'b', 'b'].map(name => '/admin/api/model-access/' + name))
  assert.deepEqual(calls.filter(c => c.method === 'PUT').map(c => c.body), [
    { revision: 5, groups: ['design', 'ops'] }, { revision: 5, groups: ['design', 'ops'] },
    { revision: 6, groups: ['design', 'qa', 'ops'] },
  ])
})

test('failed vendor reads show a safe request ID and retry both sources', async t => {
  const { default: Vendors } = await load('pages/vendors.tsx')
  let failed = true
  const calls = network(t, ({ path }) => path.endsWith('channels') ? directory :
    failed ? failure(503, 'panel-503') : { connections: [] })
  const page = await mount(t, Vendors)
  assert.match(page.textContent, /panel-503/)
  assert.doesNotMatch(page.textContent, /private detail/)
  failed = false
  await page.button('Try again').click()
  assert.deepEqual(calls.map(c => c.path), [...Array(2)].flatMap(() => ['/admin/api/connections', '/admin/api/channels']))
  assert.equal(page.by('data-testid', 'vendor-add').disabled, false)
  assert.doesNotMatch(page.textContent, /panel-503/)
})

test('provider summary shows success with requests and spend, never speed, and refuses partial totals', async t => {
  const { AccountList } = await load('pages/vendors/list.tsx')
  const accounts = [
    { ...account, api_key: 'PRIVATE_MARKER' },
    { ...account, id: 'peer', name: 'Lab two', has_secret: false, credential_env: 'ENV_NAME' },
    { ...account, id: 'solo', provider: 'lab1', name: 'Solo' },
  ]
  const expiry = '2026-12-03T12:00:30Z'
  const data = { ...directory, ...judged({ state: 'degraded', connection: 'peer', name: 'Lab two' }, { state: 'cooldown', cooldown_until: expiry }, { connection: 'solo', name: 'Solo' }) }
  network(t, () => ({ pairs: [] }))
  const props = { directory: data, accounts }
  const page = await mount(t, AccountList, { ...props, history: { loading: true } })
  const summary = () => page.by('data-testid', 'vendor-summary').textContent
  assert.equal(page.all(n => n.getAttribute('data-testid') === 'vendor-summary').length, 1)
  assert.equal(page.all(n => n.getAttribute('data-testid') === 'vendor-account').length, 3)
  assert.doesNotMatch(page.textContent, /PRIVATE_MARKER|\$0\.00|0%|30Z/)
  const { minuteTime, browserZone } = await load('lib/time.ts')
  for (const value of ['ENV_NAME', 'mask-123', 'Solo', 'Lab 0', 'Lab 1', minuteTime(expiry, browserZone())])
    assert.ok(page.textContent.includes(value), value)
  // Each account says how many models it has.
  assert.doesNotMatch(summary(), /Enabled models/)
  // The accounts of a provider have the state of the one that needs a look first.
  assert.match(summary(), /Failing often · Lab two/)
  const show = upstreams => page.render(AccountList, { ...props, history: { data: { upstreams } } })
  const row = { upstream_id: 'lab', requests: 30, success_rate: 1, succeeded: 30, failed: 0, cost: { USD: 1 }, pending_cost_rows: 0, speed_samples: 4, ttft_p50_ms: 380 }
  await show([row])
  assert.doesNotMatch(summary(), /100%|380 ms|\$1\.00/)
  const peer = { ...row, upstream_id: 'peer', requests: 40, success_rate: 0.8, succeeded: 24, failed: 6, ttft_p50_ms: 920, pending_cost_rows: 3 }
  await show([row, peer])
  assert.match(summary(), /70 requests/)
  assert.match(summary(), /3 cost unknown/)
  // 54 of the 60 attempts that say something. The other ten were canceled or refused.
  assert.match(summary(), /90%/)
  assert.doesNotMatch(summary(), /\d+ ms/)
  assert.match(page.textContent, /100%30 requests/)
  assert.doesNotMatch(page.textContent, /ms|tok\/s|Attempts/)
  await show([row, { ...peer, cost: { USD: NaN }, pending_cost_rows: 0 }])
  assert.doesNotMatch(summary(), /\$|NaN/)
})

test('a list of providers shows only marks of their own, on one left edge, and names the API key', async t => {
  const { AccountList } = await load('pages/vendors/list.tsx')
  const own = { ...account, id: 'own', provider: 'own', name: 'Own', icon: 'shape:circle:blue' }
  network(t, () => ({ pairs: [] }))
  const page = await mount(t, AccountList, { accounts: [account], directory, open() {}, history: {} })
  const marks = () => page.all(n => n.getAttribute('data-testid') === 'vendor-account').map(row => row.by('data-row-main', ''))
    .map(cell => [cell.all(n => /(^| )w-4( |$)/.test(n.getAttribute('class') ?? '')).length, cell.tags('svg').length])
  // The same box on every row would name none of them.
  assert.deepEqual(marks(), [[0, 0]])
  assert.match(page.textContent, /API key mask-123/)
  // With one mark in the list each name keeps the space of a mark.
  await page.render(AccountList, { accounts: [account, own], directory, open() {}, history: {} })
  assert.deepEqual(marks().sort(), [[1, 0], [1, 1]])
})

test('the per-model table shows speed only with enough samples and is absent without data', async () => {
  const { ModelMetrics } = await load('pages/vendors/history.tsx')
  const routes = [{ ...route, id: 'a', upstream_model: 'lab/a', public_model: 'a' }, { ...route, id: 'a2', protocol: 'openai-chat', upstream_model: 'lab/a', public_model: 'a' },
    { ...route, id: 'b', upstream_model: 'lab/b', public_model: 'b' }]
  const owner = { ...account, deployments: routes }
  const stat = (succeeded, failed) => ({ requests: succeeded + failed, succeeded, failed })
  const stats = (ok, failed) => ({ route_stats: { a: stat(30, 0), a2: stat(5, 5), b: stat(ok, failed) } })
  const draw = (extra, models) => markup(ModelMetrics, { account: owner, directory: { ...directory, ...extra }, stats: models && { models } })
  // Formats of one model add up: 40 requests, 35 of them successful.
  const html = draw(stats(5, 0), [{ upstream_model: 'lab/a', speed_samples: 25, ttft_p50_ms: 310.4, output_tps_p50: 84.2, ttft_p95_ms: 900 },
    { upstream_model: 'lab/b', speed_samples: 3, ttft_p50_ms: 50, output_tps_p50: 400 }])
  assert.equal(html.match(/<tr/g).length, 3)
  for (const text of ['40', '87.5%', '310 ms', '84 tok/s', '3 of 20 samples', 'Requests', 'First token'])
    assert.ok(html.includes(text), text)
  assert.doesNotMatch(html, /900|P95|400 tok|50 ms|slow end/)
  // Requests without any measured stream: no speed columns at all.
  const plain = draw(stats(5, 0), [{ upstream_model: 'lab/a', speed_samples: 0 }])
  assert.doesNotMatch(plain, /First token|Output speed|Not enough samples|—<\/td><td[^>]*>—/)
  assert.match(plain, /87\.5%/)
  // No traffic and no measurement: the block is absent.
  assert.equal(draw({ route_stats: { a: { requests: 0 }, a2: { requests: 0 }, b: { requests: 0 } } }), '')
  // An unreadable count stays unknown, never zero.
  assert.match(draw({ route_stats: { a: stat(4, 0), b: stat(2, 0) } }), /—/)
})

test('custom staging keeps provider identity, distinct route IDs and legal client names without granting by guess', async t => {
  const models = ['plain', 'vendor/model-v1.2', 'A'.repeat(150)]
  const { page, key, submit, writes } = await editor(t, { directory: { ...directory, presets: [] } }, ({ path, body }) => {
    if (path.endsWith('/connections')) return { ...body, revision: 1, deployments: body.deployments.map(d => ({ ...d, revision: 1 })) }
    if (path.endsWith('/probe')) return failure(502, 'probe-failed')
    if (path.endsWith('/sync')) return { sync_state: { upstream: [] }, diff: { truncated: false } }
  })
  const inputs = page.tags('input')
  await inputs.find(i => i.type === 'url').input('https://relay.invalid/v1')
  await inputs.find(i => i.name === 'provider').input('custom-lab')
  await choose(page, 'API format', 'anthropic')
  await key.input('CREDENTIAL_MARKER')
  for (const name of models) {
    await page.by('aria-label', 'Model ID at the provider').input(name)
    await page.button('Add').click()
  }
  await submit()
  const { body } = writes()[0]
  assert.equal(body.provider, 'custom-lab')
  const routes = body.deployments
  assert.deepEqual(routes.map(r => r.upstream_model), models)
  assert.deepEqual(routes.slice(0, 2).map(r => r.public_model), ['plain', 'vendor:model-v1.2'])
  assert.match(routes[2].public_model, /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/)
  assert.ok(routes.every(r => !r.enabled && r.protocol === 'anthropic'))
  assert.equal(new Set(routes.map(r => r.id)).size, 3)
  assert.equal(writes().filter(c => c.path.endsWith('/probe')).length, 3)
  assert.ok(writes().every(c => c.method === 'POST'))
})

test('cloud regions come from the server, Vertex needs a project and only uses local suggestions', async t => {
  const base = 'https://us-central1-aiplatform.googleapis.com/v1/projects/{project}/locations/us-central1/endpoints/openapi'
  const globalBase = 'https://aiplatform.googleapis.com/v1/projects/{project}/locations/global/endpoints/openapi'
  const vertex = { id: 'google-vertex', name: 'Google Vertex AI', model_catalog: false,
    form: { service_account_addresses: [globalBase, base.replaceAll('us-central1', '{location}')], model_prefix: 'google/', stage_each_model: true },
    regions: [base, globalBase].map((url, i) => ({ name: i ? 'global' : 'us-central1', endpoints: { 'openai-chat': url } })),
    deployments: [{ model: 'google/gemini', base_url: base, protocol: 'openai-chat' }] }
  const { page, inputs, key, writes } = await editor(t, { directory: { ...directory, presets: [vertex] } })
  const service = JSON.stringify({ type: 'service_account', private_key: 'LOCAL_MARKER' })
  const paste = () => key.emit('paste', { clipboardData: { getData: () => service } })
  await paste()
  assert.equal(key.value, '')
  assert.match(page.textContent, /us-central1/)
  await choose(page, 'Region', globalBase)
  await inputs.find(n => n.closest('label')?.textContent === 'Project').input('demo')
  assert.ok(page.textContent.includes(globalBase.replace('{project}', 'demo')))
  await paste()
  assert.equal(key.value, service)
  assert.equal(page.by('data-testid', 'vendor-discover'), undefined)
  assert.doesNotMatch(page.textContent, /LOCAL_MARKER/)
  assert.deepEqual(writes(), [])
  const { normalizeModel } = await load('pages/vendors/account.ts')
  for (const id of ['google/gemini', 'gemini']) assert.equal(normalizeModel({ id }, vertex.form).id, 'google/gemini')
  assert.equal(normalizeModel({ id: 'openai.gpt-oss-120b-1:0' }, undefined).id, 'openai.gpt-oss-120b-1:0')
})

test('publish results group protocols under each model and retain every failed trace', async () => {
  const { Results } = await load('pages/vendors/results.tsx')
  const results = [['enabled', 'enabled'], ['reenabled'], ['probe_failed'], ['probe_failed']].map((statuses, i) => ({
    public_model: 'name-' + i, upstream_model: 'id-' + i, groups_status: 'skipped',
    deployments: statuses.map((status, n) => ({ status, protocol: directory.protocols[n].id, request_id: 'request/' + i + '#' + n })),
  }))
  const html = markup(Results, { reports: [{ name: '<img src=x>', account, results }], directory })
  assert.match(html, /&lt;img src=x&gt;/)
  assert.equal(html.match(/<li /g).length, 4)
  assert.equal(html.match(/>Enabled</g).length, 2)
  assert.equal(html.match(/>Re-enabled</g).length, 1)
  assert.equal(html.match(/>Test failed</g).length, 2)
  assert.match(html, /\/traces\?id=request%2F2%230/)
  assert.match(html, /\/traces\?id=request%2F3%230/)
})

test('brand search includes the local catalog beyond presets with bounded rendering', async t => {
  const { IconPicker } = await load('pages/vendors/artwork.tsx')
  let selected
  const page = await mount(t, IconPicker, { presets, icon: '', provider: 'openai', busy() {}, choose: value => { selected = value } })
  const search = page.tags('input').find(i => i.type === 'search')
  assert.ok(search)
  assert.equal(page.by('aria-label', 'zro'), undefined)
  assert.ok(page.tags('button').length < 50)
  await search.input('no-such-brand')
  assert.match(page.textContent, /No matches/)
  await search.input('ZRO')
  assert.doesNotMatch(page.textContent, /No matches/)
  await page.by('aria-label', 'zro').click()
  assert.equal(selected, 'brand:zro')
})

test('Escape in the icon picker returns focus before the sheet can discard the draft', async t => {
  const { IconPicker, dismissIconPicker } = await load('pages/vendors/artwork.tsx')
  const page = await mount(t, IconPicker, { presets, icon: 'brand:openai', busy() {}, choose: assert.fail })
  const picker = page.tags('details')[0]
  const search = page.tags('input').find(i => i.type === 'search')
  picker.open = true
  search.focus()
  let prevented = 0
  const escape = { target: search, preventDefault() { prevented++ } }
  dismissIconPicker(escape)
  assert.equal(prevented, 1)
  assert.equal(picker.open, false)
  assert.equal(document.activeElement, page.tags('summary')[0])
  dismissIconPicker({ ...escape, target: document.activeElement, repeat: true })
  assert.equal(prevented, 2)
  dismissIconPicker({ ...escape, target: document.activeElement })
  const other = document.createElement('details')
  other.open = true
  dismissIconPicker({ ...escape, target: other })
  assert.equal(other.open, true)
  assert.equal(prevented, 2)
})

const encryptionHint = 'Configure credential encryption before saving an API key.'
function rejection(id, details = {}, status = 400) {
  return Response.json({ error: { type: 'invalid_request', message: 'PRIVATE_ERROR', ...details } },
    { status, headers: { 'X-Tollarch-Request-Id': id } })
}

test('account save keeps the live form through two refusals and submits the edited draft only on request', async t => {
  let resolve
  const first = new Promise(done => { resolve = done })
  let attempt = 0
  const { page, inputs, key, submit, writes, reports } = await editor(t, { refresh: () => assert.fail('unexpected reload') },
    () => ++attempt === 1 ? first : rejection('second-id', { next_step: encryptionHint + ' PRIVATE_ERROR' }))
  const name = inputs.find(n => n.value === 'Lab 0')
  await name.input('Initial draft')
  await key.input('DRAFT_KEY')
  await pick(page)
  await submit()
  await submit()
  assert.equal(writes().length, 1)
  assert.equal(key.value, 'DRAFT_KEY')
  await act(async () => resolve(rejection('first-id', { next_step: encryptionHint })))
  assert.match(page.by('role', 'alert').textContent, /credential encryption.*first-id/)
  assert.equal(page.button('Try again').type, 'submit')
  assert.equal(page.by('id', 'provider-key'), key)
  assert.equal(name.value, 'Initial draft')
  assert.doesNotMatch(page.textContent, /DRAFT_KEY|PRIVATE_ERROR/)
  await name.input('Revised draft')
  await submit()
  assert.deepEqual(writes().map(w => [w.method, w.body.name]), [['POST', 'Initial draft'], ['POST', 'Revised draft']])
  assert.ok(writes().every(w => w.body.api_key === 'DRAFT_KEY'))
  assert.equal(key.value, 'DRAFT_KEY')
  assert.match(page.textContent, /second-id/)
  assert.doesNotMatch(page.textContent, /first-id|DRAFT_KEY|PRIVATE_ERROR|credential encryption/)
  assert.deepEqual(reports, [])
  await inputs.find(n => n.value === 'lab1').click()
  assert.equal(key.value, '')
})

test('account save distinguishes a model name collision from a concurrent edit without exposing the response', async t => {
  let attempt = 0
  const { page, key, submit, writes } = await editor(t, { account }, () => rejection('conflict-id', {
    type: 'conflict', message: ++attempt === 1 ? 'channel conflict: model "PRIVATE_MODEL" conflicts with a model slot'
      : 'channel conflict: connection revision changed, reload before saving',
  }, 409))
  await key.input('REPLACEMENT_KEY')
  await submit()
  assert.match(page.by('role', 'alert').textContent, /model name.*conflict-id/)
  assert.doesNotMatch(page.textContent, /PRIVATE_MODEL|REPLACEMENT_KEY/)
  await submit()
  assert.match(page.by('role', 'alert').textContent, /changed.*conflict-id/)
  assert.ok(writes().every(w => w.method === 'PUT' && w.body.revision === account.revision && w.body.rotate_key))
  assert.equal(key.value, 'REPLACEMENT_KEY')
  await act(async () => window.dispatchEvent(new Event('pagehide')))
  assert.equal(key.value, '')
})

for (const [cause, response] of [
  ['missing receipt', () => { throw new Error('PRIVATE_ERROR') }],
  ['invalid receipt', () => ({ invalid: 'PRIVATE_ERROR' })],
  ['server error', () => failure(500, 'server-id')],
]) test('account save never offers to replay after ' + cause, async t => {
  const { page, submit, key, writes, reports } = await editor(t, {}, response)
  await key.input('DRAFT_KEY')
  await pick(page)
  await submit()
  await submit()
  assert.equal(writes().length, 1)
  assert.equal(key.value, '')
  assert.equal(reports.length, 1)
  assert.equal(reports[0].account, undefined)
  assert.doesNotMatch(JSON.stringify(reports), /PRIVATE_ERROR|DRAFT_KEY/)
  const { Results } = await load('pages/vendors/results.tsx')
  const html = markup(Results, { directory, reports })
  assert.match(html, /Check the provider list/)
  assert.doesNotMatch(html, /PRIVATE_ERROR|DRAFT_KEY|Try again|Provider saved/)
})

test('account save never replays a batch with one successful create and a failed publish', async t => {
  const { page, key, submit, writes, reports } = await editor(t, {}, ({ path, body }) => {
    if (path.endsWith('/publish')) return failure(502, 'publish-id')
    if (body.api_key === 'DRAFT_TWO') return rejection('second-id', { message: encryptionHint })
    return { ...account, id: body.id, revision: 1, deployments: [] }
  })
  await key.emit('paste', { clipboardData: { getData: () => 'DRAFT_ONE\nDRAFT_TWO' } })
  await pick(page)
  await submit()
  await submit()
  assert.equal(key.value, '')
  assert.equal(writes().length, 3)
  assert.equal(reports.length, 2)
  assert.ok(reports[0].account)
  assert.equal(reports[0].error.requestId, 'publish-id')
  assert.equal(reports[1].error.requestId, 'second-id')
  assert.doesNotMatch(JSON.stringify(reports), /DRAFT_ONE|DRAFT_TWO|PRIVATE_ERROR/)
})

test('account save stops a pending batch on pagehide, including a late successful receipt', async t => {
  let resolve
  const pending = new Promise(done => { resolve = done })
  const { page, key, submit, writes, reports } = await editor(t, {}, () => pending)
  await key.emit('paste', { clipboardData: { getData: () => 'DRAFT_ONE\nDRAFT_TWO' } })
  await pick(page)
  await submit()
  await act(async () => window.dispatchEvent(new Event('pagehide')))
  assert.equal(key.value, '')
  await act(async () => resolve({ ...account, id: writes()[0].body.id, revision: 1, deployments: [] }))
  assert.equal(writes().length, 1)
  assert.deepEqual(reports, [])
})

test('account save clears a replacement key on success after an explicit rejection', async t => {
  let attempt = 0
  const { page, key, submit, writes, reports } = await editor(t, { account }, () =>
    ++attempt === 1 ? rejection('unsafe id PRIVATE_ERROR', { message: encryptionHint }) : { ...account, revision: 18 })
  await key.input('DRAFT_KEY')
  await submit()
  assert.match(page.by('role', 'alert').textContent, /credential encryption/)
  assert.doesNotMatch(page.textContent, /PRIVATE_ERROR|DRAFT_KEY/)
  await submit()
  assert.deepEqual(writes().map(r => r.body.api_key), ['DRAFT_KEY', 'DRAFT_KEY'])
  assert.equal(key.value, '')
  assert.equal(reports[0].account.revision, 18)
})

test('account save keeps the draft only within the originating editor', async t => {
  const { page, key, submit } = await editor(t, {}, () => rejection('refused', { message: encryptionHint }))
  await key.input('DRAFT_KEY')
  await pick(page)
  await submit()
  assert.equal(key.value, 'DRAFT_KEY')
  await page.render(() => null)
  assert.equal(key.value, '')
})

function delayedResponse() {
  let release
  const wait = new Promise(resolve => { release = resolve })
  return { wait, finish: value => act(async () => release(value)) }
}

for (const nextUser of ['different', 'original']) test('vendor continuation stops on recheck even when the ' + nextUser + ' admin returns', async t => {
  const { AccountEditor } = await load('pages/vendors/editor.tsx')
  const { SessionContext, useSessionReads } = await load('lib/portal.ts')
  const me = { principal: { user: 'original', admin: true }, can_administer: true }
  const first = delayedResponse(), check = delayedResponse()
  const calls = network(t, request => {
    if (request.path === '/portal/api/session') return check.wait
    if (request.path === '/admin/api/entitlements') return { groups: [], default_groups: [] }
    if (request.path === '/admin/api/model-catalog') return { available: true, models: [] }
    return request.body?.api_key === 'FIRST_MARKER' ? first.wait : rejection('unexpected')
  })
  function SignedIn() {
    return h(SessionContext.Provider, { value: useSessionReads(me) },
      h(AccountEditor, { directory, accounts: [], completed: () => assert.fail('late receipt') }))
  }
  const page = await mount(t, SignedIn)
  const key = page.by('id', 'provider-key')
  await key.emit('paste', { clipboardData: { getData: () => 'FIRST_MARKER\nSECOND_MARKER' } })
  await pick(page)
  await page.tags('form')[0].emit('submit')
  await act(async () => window.dispatchEvent(new Event('focus')))
  assert.equal(calls.filter(c => c.path === '/portal/api/session').length, 1)
  assert.equal(calls.filter(c => c.path === '/portal/api/me').length, 0)
  assert.equal(document.body.inert, true)
  if (nextUser === 'different') await first.finish(rejection('refused'))
  await check.finish({ ...me, principal: { ...me.principal, user: nextUser } })
  if (nextUser === 'original') {
    assert.equal(document.body.inert, false)
    await first.finish(rejection('refused'))
    assert.match(page.textContent, /Check the provider list/)
    assert.doesNotMatch(page.textContent, /Loading|Try again|MARKER/)
    assert.equal(page.by('data-testid', 'vendor-submit'), undefined)
    assert.equal(page.button('Done').disabled, false)
  }
  assert.equal(key.value, '')
  assert.equal(calls.filter(c => c.method === 'POST').length, 1)
})

test('vendor continuation stops on pagehide between staging a price and publishing', async t => {
  const stage = delayedResponse()
  const card = { id: 'suggestion', catalog_rate_card: { currency: 'USD', source: 'catalog',
    input_microdollars_per_1m: 1, output_microdollars_per_1m: 2 } }
  const { key, page, submit, writes, reports } = await editor(t, {}, ({ path, body }) => {
    if (path.startsWith('/admin/api/provider-models/')) return { model_cards: [card], truncated: false }
    if (path.endsWith('/connections')) return { ...account, id: body.id, deployments: [], revision: 1 }
    if (path.endsWith('/publish')) return stage.wait
    return { ...body, revision: 3 }
  })
  await key.input('DRAFT_MARKER')
  await page.by('data-testid', 'vendor-discover').click()
  const row = page.by('data-model-id', card.id)
  await row.by('data-testid', 'vendor-price').click()
  await row.all(n => n.name === 'output')[0].input('0.1')
  await row.by('data-testid', 'vendor-save-price').click()
  await pick(page)
  await submit()
  assert.equal(writes().length, 3)
  assert.equal(writes()[2].body.probe, false)
  await act(async () => window.dispatchEvent(new Event('pagehide')))
  await stage.finish({ connection: { ...account, id: writes()[1].body.id, revision: 2,
    deployments: [{ ...route, enabled: false, upstream_model: card.id }] },
    results: [{ upstream_model: card.id, deployments: [{ status: 'staged' }] }] })
  assert.equal(writes().length, 3)
  assert.deepEqual(reports, [])
  assert.match(page.textContent, /Check the provider list/)
})

test('vendor continuation drops later probe batches and activation on unmount', async t => {
  const wave = delayedResponse()
  const { page, key, submit, writes, reports } = await editor(t, { directory: { ...directory, presets: [] } },
    async ({ path, body }) => {
      if (path.endsWith('/connections')) return { ...account, id: body.id, revision: 1,
        deployments: body.deployments.map(d => ({ ...d, revision: 1 })) }
      await wave.wait
      return { channel_id: path.split('/').at(-2), revision: 1, request_id: 'probe' }
    })
  await page.tags('input').find(i => i.type === 'url').input('https://example.invalid/v1')
  await choose(page, 'API format', 'anthropic')
  await key.input('DRAFT_MARKER')
  for (const name of ['one', 'two', 'three', 'four', 'five']) {
    await page.by('aria-label', 'Model ID at the provider').input(name)
    await page.button('Add').click()
  }
  await submit()
  assert.equal(writes().length, 5)
  await page.render(() => null)
  await wave.finish()
  assert.equal(writes().length, 5)
  assert.deepEqual(reports, [])
})

test('vendor continuation drops automatic sync after visibility is restored', async t => {
  const publishing = delayedResponse()
  let saved
  const { page, submit, key, writes, reports } = await editor(t, {}, ({ path, body }) => {
    if (path.endsWith('/connections')) return saved = { ...account, id: body.id, deployments: [], revision: 1 }
    if (path.endsWith('/publish')) return publishing.wait
    return failure(502, 'unexpected-sync')
  })
  await key.input('DRAFT_MARKER')
  await pick(page)
  await submit()
  assert.equal(writes().length, 2)
  document.hidden = true
  await document.emit('visibilitychange')
  document.hidden = false
  await document.emit('visibilitychange')
  await publishing.finish({ connection: { ...saved, revision: 2 },
    results: [{ upstream_model: 'suggestion', deployments: [{ status: 'enabled' }] }] })
  assert.equal(writes().length, 2)
  assert.deepEqual(reports, [])
})

test('vendor continuation never activates a saved route after leaving its detail', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const check = delayedResponse()
  const calls = network(t, request => request.path.endsWith('/probe') ? check.wait : failure(502, 'unexpected-activation'))
  // The page reads the catalog by itself after a moment.
  const writes = () => calls.filter(c => c.method !== 'GET')
  const page = await mount(t, AccountDetail, {
    account: { ...account, deployments: [{ ...route, enabled: false }] }, directory,
    changed: () => {}, complete: () => assert.fail('late activation'),
  })
  await page.button('Test and enable').click()
  assert.equal(writes().length, 1)
  await act(async () => window.dispatchEvent(new Event('pagehide')))
  await check.finish({ channel_id: route.id, revision: route.revision, request_id: 'late-result' })
  assert.equal(writes().length, 1)
  assert.match(page.textContent, /Check the provider list/)
})

for (const retry of [false, true]) test('vendor continuation stops on window blur before a delayed ' +
  (retry ? 'retry succeeds' : 'batch refusal'), async t => {
  const { AccountEditor } = await load('pages/vendors/editor.tsx')
  const { SessionContext, useSessionReads } = await load('lib/portal.ts')
  const me = { principal: { user: 'admin', admin: true }, can_administer: true }
  const ack = delayedResponse()
  const writes = []
  const expected = retry ? 2 : 1
  network(t, request => {
    if (request.path === '/admin/api/entitlements') return { groups: [], default_groups: [] }
    if (request.path === '/auth/info') return { password: true }
    if (request.path === '/admin/api/model-catalog') return { available: true, models: [] }
    writes.push(request)
    return writes.length === expected ? ack.wait : rejection('refused')
  })
  function SignedIn() {
    return h(SessionContext.Provider, { value: useSessionReads(me) },
      h(AccountEditor, { directory, accounts: [], completed: () => {} }))
  }
  const page = await mount(t, SignedIn)
  const submit = () => page.tags('form')[0].emit('submit')
  const key = page.by('id', 'provider-key')
  await pick(page)
  if (retry) {
    await key.input('DRAFT_MARKER')
    await submit()
    assert.equal(key.value, 'DRAFT_MARKER')
  } else {
    await key.emit('paste', { clipboardData: { getData: () => 'FIRST_MARKER\nSECOND_MARKER' } })
  }
  await submit()
  assert.equal(writes.length, expected)
  // A second window can replace the session cookie before we see a focus
  // event. The original tab stays visible throughout that switch.
  await act(async () => window.dispatchEvent(new Event('blur')))
  assert.ok(!document.hidden)
  await ack.finish(retry ? { ...account, id: writes.at(-1).body.id, revision: 1, deployments: [], auto_sync: false }
    : rejection('refused'))
  assert.equal(writes.length, expected)
  assert.equal(key.value, '')
  assert.match(page.textContent, /Check the provider list/)
})

test('vendor continuation keeps confirmed receipts separate from the interrupted account', async t => {
  const second = delayedResponse()
  let first
  const { page, key, submit, writes } = await editor(t, {}, ({ body, path }) => {
    if (path.endsWith('/publish')) return { connection: { ...first, revision: 2 },
      results: [{ upstream_model: 'suggestion', deployments: [{ status: 'enabled' }] }] }
    if (body.api_key === 'DRAFT_TWO') return second.wait
    first = { ...account, id: body.id, name: body.name, revision: 1, deployments: [], auto_sync: false }
    return first
  })
  await key.emit('paste', { clipboardData: { getData: () => 'DRAFT_ONE\nDRAFT_TWO' } })
  await pick(page)
  await submit()
  assert.equal(writes().length, 3)
  await act(async () => window.dispatchEvent(new Event('pagehide')))
  await second.finish(rejection('late-refusal'))
  assert.equal(writes().length, 3)
  assert.match(page.textContent, /Lab 0 · 1Provider saved/)
  assert.match(page.textContent, /Lab 0 · 2Could not confirm/)
  assert.doesNotMatch(page.textContent, /Try again|DRAFT_|late-refusal/)
})

test('upfront encryption warning, keyless custom endpoint onboarding, and field-specific validation auto-expanding More settings', async t => {
  let saved
  const { page, submit, writes, reports } = await editor(t, { directory: { ...directory, credential_encryption: false } }, ({ path, body }) => {
    if (path.endsWith('/connections')) return saved = { ...body, revision: 1, deployments: [] }
    if (path.endsWith('/publish')) return {
      connection: { ...saved, revision: 2, deployments: [] },
      results: [{ upstream_model: 'qwen3-local', public_model: 'qwen3-local', groups_status: 'unchanged',
        deployments: [{ protocol: 'openai-chat', status: 'enabled', request_id: 'probe-ok' }] }],
    }
    if (path.endsWith('/sync')) return { sync_state: { upstream: [] }, diff: { truncated: false } }
  })
  assert.ok(page.by('data-testid', 'vendor-encryption-warning'))
  assert.ok(page.by('data-testid', 'vendor-encryption-warning').textContent.includes(sealEnvKey), `expected ${sealEnvKey} in warning`)
  assert.doesNotMatch(page.by('data-testid', 'vendor-encryption-warning').textContent, /\bTOLLARCH_SEAL_KEY\b/)
  // Preset without key reports specific missing-key message instead of 5-field guess list
  await pick(page)
  await submit()
  assert.match(page.textContent, /Enter an API key/)

  // Switch to Custom compatible API, enter colliding provider slug while More settings is closed
  await page.by('data-testid', 'vendor-custom').click()
  const advanced = page.tags('summary').find(n => n.textContent === 'More settings').parentNode
  assert.equal(advanced.getAttribute('open'), null)
  await page.tags('input').find(i => i.type === 'url').input('http://127.0.0.1:11434/v1')
  await page.by('aria-label', 'Model ID at the provider').input('qwen3-local')
  await page.button('Add').click()
  await page.tags('input').find(i => i.name === 'provider').input('lab0')
  await submit()
  assert.notEqual(advanced.getAttribute('open'), null)
  assert.match(page.textContent, /unique provider ID/)
  assert.deepEqual(writes(), [])

  // Fix slug and submit keyless custom endpoint without dummy API key
  await page.tags('input').find(i => i.name === 'provider').input('local-ollama')
  await submit()
  assert.equal(writes()[0].path, '/admin/api/connections')
  assert.equal(writes()[0].body.api_key, undefined)
  assert.equal(writes()[0].body.provider, 'local-ollama')
  assert.equal(reports.length, 1)
  assert.equal(reports[0].results[0].deployments[0].status, 'enabled')
})

test('draft audience (#527) persists empty and multi-group selections across preset switches, Smart Paste and Undo, shows near Save and test, and confirms before expanding access', async t => {
  let saved
  const { page, key, submit, writes } = await editor(t, {}, ({ path, body }) => {
    if (path.endsWith('/connections')) return saved = { ...body, revision: 1, deployments: [] }
    if (path.endsWith('/publish')) return {
      connection: { ...saved, revision: 2, deployments: [] },
      results: [{ upstream_model: body.models[0], public_model: body.models[0], groups_status: 'unchanged',
        deployments: [{ protocol: 'openai-chat', status: 'enabled', request_id: 'probe-527' }] }],
    }
    if (path.endsWith('/sync')) return { sync_state: { upstream: [] }, diff: { truncated: false } }
  })
  const checkedGroups = () => page.tags('input').filter(i => i.name === 'groups' && i.checked).map(i => i.value)
  const footerSummary = () => page.by('data-testid', 'vendor-draft-summary')?.textContent ?? ''

  // Fresh form uses organization defaults and displays audience near Save and test
  assert.deepEqual(checkedGroups(), ['research'])
  assert.match(footerSummary(), /research/i)

  // Clear to Admins only ([]) and verify manual preset switches preserve []
  await page.by('data-group-remove', 'research').click()
  assert.deepEqual(checkedGroups(), [])
  assert.match(footerSummary(), /Admins only/i)

  await page.tags('input').find(i => i.value === 'lab1').click()
  assert.deepEqual(checkedGroups(), [])
  assert.match(footerSummary(), /Admins only/i)

  await page.by('data-testid', 'vendor-custom').click()
  assert.deepEqual(checkedGroups(), [])

  // Smart Paste to lab2 preserves [], and Undo also preserves []
  const pasteLab2 = 'OPENAI_API_KEY=PASTE_KEY_527\nOPENAI_BASE_URL=https://lab2.invalid/v1\nOPENAI_MODEL=suggestion'
  await key.emit('paste', { clipboardData: { getData: () => pasteLab2 } })
  assert.equal(key.value, 'PASTE_KEY_527')
  assert.deepEqual(checkedGroups(), [])
  assert.match(footerSummary(), /Admins only/i)

  // Select multi-group ['research', 'ops'] after paste, switch preset, paste again, and Undo
  await page.by('data-group-picker-trigger', '').click()
  await page.by('data-group-option', 'research').click()
  await page.by('data-group-option', 'ops').click()
  assert.deepEqual(checkedGroups(), ['research', 'ops'])
  assert.match(footerSummary(), /research.*ops/i)

  // Manual preset switch clears incompatible credentials while preserving multi-group selection
  await page.tags('input').find(i => i.value === 'lab0').click()
  assert.equal(key.value, '')
  assert.deepEqual(checkedGroups(), ['research', 'ops'])

  await key.emit('paste', { clipboardData: { getData: () => pasteLab2 } })
  assert.deepEqual(checkedGroups(), ['research', 'ops'])
  await page.by('data-group-remove', 'ops').click()
  await page.by('data-group-remove', 'research').click()
  assert.deepEqual(checkedGroups(), [])
  // A paste never changes the groups, so its Undo does not either. It must not
  // give access back that was removed after the paste.
  await page.button('Undo').click()
  assert.deepEqual(checkedGroups(), [])
  assert.match(footerSummary(), /Admins only/i)
  await page.by('data-group-picker-trigger', '').click()
  await page.by('data-group-option', 'research').click()
  await page.by('data-group-option', 'ops').click()

  // A group added after a paste stays too, and still asks before it is saved.
  await key.emit('paste', { clipboardData: { getData: () => pasteLab2 } })
  await page.button('Undo').click()
  assert.deepEqual(checkedGroups(), ['research', 'ops'])

  // Because audience expanded from initial/narrowest set (or contains 'ops' outside default ['research']),
  // submitting requires confirmation before writing!
  await key.input('CONFIRM_KEY_527')
  await pick(page)
  await submit()
  assert.deepEqual(writes(), [])
  assert.ok(page.by('data-testid', 'vendor-confirm-panel'))
  assert.equal(page.by('data-testid', 'vendor-submit').textContent, 'Save and test')
  assert.equal(page.by('data-testid', 'vendor-submit').disabled, true)
  assert.equal(page.by('data-testid', 'vendor-confirm-submit').disabled, false)

  await submit()
  assert.equal(writes()[0].path, '/admin/api/connections')
  assert.deepEqual(writes()[0].body.default_groups, ['research', 'ops'])
})

test('narrowing audience to Admins only (#527) submits directly with empty default_groups without confirmation', async t => {
  let saved
  const { page, submit, writes } = await editor(t, {}, ({ path, body }) => {
    if (path.endsWith('/connections')) return saved = { ...body, revision: 1, deployments: [] }
    if (path.endsWith('/publish')) return {
      connection: { ...saved, revision: 2, deployments: [] },
      results: [{ upstream_model: 'finance-private', public_model: 'finance-private', groups_status: 'skipped',
        deployments: [{ protocol: 'openai-chat', status: 'enabled', request_id: 'probe-admin-only' }] }],
    }
  })
  await page.by('data-group-remove', 'research').click()
  await page.by('data-testid', 'vendor-custom').click()
  await page.tags('input').find(i => i.type === 'url').input('http://127.0.0.1:19999/v1')
  const autoBox = page.tags('input').find(i => i.name === 'auto')
  if (autoBox.checked) await autoBox.click()
  await page.by('aria-label', 'Model ID at the provider').input('finance-private')
  await page.button('Add').click()
  await submit()
  assert.equal(writes()[0].path, '/admin/api/connections')
  assert.deepEqual(writes()[0].body.default_groups, [])
})

test('Bailian Coding Plan vs public endpoints (#529) derive identical default billing across manual selection, Smart Paste and Undo, and confirm explicit override conflicts', async t => {
  const bailianPreset = {
    id: 'qwen', name: 'Alibaba Cloud Model Studio', group: 'cloud', model_catalog: true,
    regions: [
      { name: 'Bailian China', endpoints: { 'openai-chat': 'https://dashscope.aliyuncs.com/compatible-mode/v1' } },
      { name: 'Coding Plan China', default_billing_mode: 'subscription_quota', endpoints: { 'openai-chat': 'https://coding.dashscope.aliyuncs.com/v1' } },
    ],
    deployments: [{ model: 'qwen-plus', protocol: 'openai-chat', base_url: 'https://dashscope.aliyuncs.com/compatible-mode/v1' }],
  }
  const dirWithQwen = { ...directory, presets: [presets[0], bailianPreset, ...presets.slice(1)] }
  let saved
  const mountQwen = st => editor(st, { directory: dirWithQwen }, ({ path, body }) => {
    if (path.endsWith('/connections')) return saved = { ...body, revision: 1, deployments: [] }
    if (path.endsWith('/publish')) return {
      connection: { ...saved, revision: 2, deployments: [] },
      results: [{ upstream_model: 'qwen-plus', public_model: 'qwen-plus', groups_status: 'unchanged',
        deployments: [{ protocol: 'openai-chat', status: 'enabled', request_id: 'probe-529' }] }],
    }
    if (path.endsWith('/sync')) return { sync_state: { upstream: [] }, diff: { truncated: false } }
  })

  const selectedBillingLabel = page => page.by('data-testid', 'vendor-billing-policy').by('data-slot', 'select-trigger').textContent
  await t.test('a plan pasted on the API page points to its dedicated form without sending the secret', async st => {
    const { page, key, submit, writes } = await mountQwen(st)
    const codingPaste = 'OPENAI_API_KEY=local-demo-only\nOPENAI_BASE_URL=https://coding.dashscope.aliyuncs.com/v1\nOPENAI_MODEL=qwen-plus'
    await key.emit('paste', { clipboardData: { getData: () => codingPaste } })
    const link = page.by('data-testid', 'vendor-subscription-link')
    assert.equal(link.getAttribute('href'), '/vendors/new/subscription?plan=qwen%2FCoding%20Plan%20China')
    assert.match(page.by('data-testid', 'vendor-draft-summary').textContent, /subscription page/i)
    assert.equal(page.by('data-testid', 'vendor-submit').disabled, true)
    assert.equal(page.by('data-testid', 'vendor-discover'), undefined)
    await submit()
    assert.deepEqual(writes(), [])
  })

  await t.test('paste from Coding Plan to Bailian public switches to paygo and Undo restores the subscription boundary', async st => {
    const { page, key, submit, writes } = await mountQwen(st)
    await page.tags('input').find(i => i.value === 'qwen').click()
    assert.equal(page.tags('option').some(o => o.value.includes('coding.dashscope')), false)
    const codingPaste = 'OPENAI_API_KEY=local-demo-only\nOPENAI_BASE_URL=https://coding.dashscope.aliyuncs.com/v1\nOPENAI_MODEL=qwen-plus'
    await key.emit('paste', { clipboardData: { getData: () => codingPaste } })
    assert.ok(page.by('data-testid', 'vendor-subscription-link'))

    const publicPaste = 'OPENAI_API_KEY=local-demo-only\nOPENAI_BASE_URL=https://dashscope.aliyuncs.com/compatible-mode/v1\nOPENAI_MODEL=qwen-plus'
    await key.emit('paste', { clipboardData: { getData: () => publicPaste } })
    assert.match(selectedBillingLabel(page), /Pay-as-you-go/i)
    assert.match(page.by('data-testid', 'vendor-draft-summary').textContent, /Pay-as-you-go/i)

    // Undo restores the plan and blocks any metered submission.
    await page.button('Undo').click()
    assert.ok(page.by('data-testid', 'vendor-subscription-link'))
    assert.equal(page.by('data-testid', 'vendor-submit').disabled, true)

    // Re-paste Bailian public and verify paygo omits billing_mode on submission
    await key.emit('paste', { clipboardData: { getData: () => publicPaste } })
    await submit()
    assert.equal(writes()[0].body.base_url, 'https://dashscope.aliyuncs.com/compatible-mode/v1')
    assert.equal(writes()[0].body.billing_mode, undefined)
  })

  await t.test('explicit billing override persists across transitions and requires confirmation on conflict', async st => {
    const { page, key, submit, writes } = await mountQwen(st)
    await page.tags('input').find(i => i.value === 'qwen').click()
    assert.equal(page.tags('option').some(o => o.value === 'subscription_quota'), false)
    await choose(page, 'Settlement mode', 'free_pool')

    // Transition public -> Coding Plan -> public preserves explicit override and requires confirmation when mismatching public default
    const codingPaste = 'OPENAI_API_KEY=local-demo-only\nOPENAI_BASE_URL=https://coding.dashscope.aliyuncs.com/v1\nOPENAI_MODEL=qwen-plus'
    await key.emit('paste', { clipboardData: { getData: () => codingPaste } })
    assert.ok(page.by('data-testid', 'vendor-subscription-link'))
    await submit()
    assert.deepEqual(writes(), [])

    const publicPaste = 'OPENAI_API_KEY=local-demo-only\nOPENAI_BASE_URL=https://dashscope.aliyuncs.com/compatible-mode/v1\nOPENAI_MODEL=qwen-plus'
    await key.emit('paste', { clipboardData: { getData: () => publicPaste } })
    assert.match(selectedBillingLabel(page), /Free \/ trial quota/i)

    await submit()
    assert.deepEqual(writes(), [])
    assert.ok(page.by('data-testid', 'vendor-confirm-panel'))
    assert.equal(page.by('data-testid', 'vendor-submit').textContent, 'Save and test')
    assert.equal(page.by('data-testid', 'vendor-submit').disabled, true)
    assert.equal(page.by('data-testid', 'vendor-confirm-submit').disabled, false)

    await submit()
    assert.equal(writes()[0].body.base_url, 'https://dashscope.aliyuncs.com/compatible-mode/v1')
    assert.equal(writes()[0].body.billing_mode, 'free_pool')
  })
})

async function addBound(page, id, base) {
  await page.by('aria-label', 'Model ID at the provider').input(id)
  await page.by('data-testid', 'vendor-manual-base-model').input(base)
  if (base && !base.includes(' ')) await page.button('Use this ID').click()
  await page.button('Add').click()
}

async function setDraftRate(page, id, cacheRead) {
  const row = page.by('data-model-id', id)
  await row.by('data-testid', 'vendor-price').click()
  await row.all(n => n.name === 'input')[0].input('1')
  await row.all(n => n.name === 'output')[0].input('3')
  if (cacheRead !== undefined) await row.all(n => n.name === 'cacheRead')[0].input(cacheRead)
  await row.by('data-testid', 'vendor-save-price').click()
}

test('existing provider publishes the catalog binding through staging and shows its sources on reload', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const upstream_model = 'ep-team-coding', base_model = 'gpt-5.4'
  const mapped = { upstream_model, base_model }
  const draft = { ...account, sync_state: { upstream: [] } }
  for (const priced of [false, true]) await t.test(priced ? 'custom price' : 'catalog price', async st => {
    let saved = draft
    const calls = network(st, ({ method, body }) => {
      if (method === 'PUT') return saved = { ...body, revision: body.revision + 1 }
      const routes = body.models.map(m => {
        const id = typeof m === 'string' ? m : m.upstream_model
        const prior = saved.deployments.find(d => d.id === id)
        return { ...route, ...prior, id, public_model: id, upstream_model: id, base_model: m.base_model, enabled: body.probe }
      })
      saved = { ...saved, revision: body.revision + 1, deployments: [...account.deployments, ...routes] }
      return { connection: saved, results: routes.map(r => ({ public_model: r.public_model, upstream_model: r.upstream_model,
        groups_status: 'applied', deployments: [{ protocol: r.protocol, status: r.enabled ? 'enabled' : 'staged' }] })) }
    })
    const page = await mount(st, AccountDetail, { directory, account: draft, changed() {}, saved() {}, refresh() {} })
    await page.button('Add from directory').click()
    await addBound(page, upstream_model, base_model)
    const selection = page.by('data-testid', 'vendor-selection').textContent
    if (priced) await setDraftRate(page, upstream_model)
    await addBound(page, 'bare', '')
    await page.button('Test and add').click()
    assert.deepEqual(calls.at(-1).body.models, [mapped, 'bare'])
    assert.match(selection, /ep-team-coding → gpt-5\.4/)
    if (priced) {
      assert.deepEqual(calls[0].body.models, [mapped])
      const staged = calls[1].body.deployments.find(d => d.id === upstream_model)
      assert.equal(staged.base_model, base_model)
      assert.equal(staged.rate_card.output_microdollars_per_1m, 3_000_000)
    }
    assert.match(page.by('data-outcome', upstream_model).textContent, /ep-team-coding → gpt-5\.4/)
    const data = { ...directory, channel_status: { [upstream_model]: { catalog_model: { id: base_model, context: 65536 } } },
      route_stats: { [upstream_model]: { price: { source: priced ? 'rate_card' : 'catalog', input: 1, output: 3, currency: 'USD' } } } }
    const html = markup(AccountDetail, { account: saved, directory: data })
    assert.match(html, /ep-team-coding → gpt-5\.4/)
    assert.match(html, /Capabilities from gpt-5\.4/)
    assert.match(html, /65,536/)
    assert.match(html, priced ? /Custom price/ : /Capabilities from gpt-5\.4 · Public catalog/)
    if (!priced) {
      const price = data.route_stats[upstream_model].price
      for (const [from, text] of [
        [{ source: 'catalog', read_at: '2026-12-20T00:00:00Z' }, /Public catalog · December 20/],
        [{ source: 'provider' }, /From the provider/],
        [{ source: 'base_model', base_model, cost_factor_bps: 8000 }, /Priced as gpt-5\.4 · contract multiplier 0\.8 applied/],
        [{ source: 'plan' }, /Included in the plan/],
        [{ source: 'later' }, /Price source unknown/],
      ]) {
        data.route_stats[upstream_model].price = { ...price, ...from }
        assert.match(markup(AccountDetail, { account: saved, directory: data }), text)
      }
      data.route_stats[upstream_model].price.source = 'rate_card'
      data.channel_status[upstream_model] = {}
      const unknown = markup(AccountDetail, { account: saved, directory: data })
      assert.match(unknown, /No catalog match\. Check the base model ID\./)
      assert.match(unknown, /Provider account price/)
      assert.doesNotMatch(unknown, /65,536|Capabilities from/)
    }
  })
})

test('earlier models are counted once and can be found, filtered and picked without losing focus', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const upstream = ['lab-1', 'lab-2', 'lab-3', 'lab/model'].map(id => ({ id }))
  const page = await mount(t, AccountDetail, { directory, account: { ...account, sync_state: { upstream } }, changed() {} })
  await page.button('Add from directory').click()
  const earlier = (n = 2) => page.by('aria-label', 'Earlier models')?.by('aria-label', `Earlier models (${n})`)
  const row = id => page.by('data-model-id', id)
  const search = page.by('aria-label', 'Find a model')
  assert.equal(earlier().textContent, 'Earlier models2')
  assert.equal(earlier().getAttribute('aria-expanded'), 'false')
  assert.equal(row('lab-1'), undefined)
  await search.input('lab-1')
  assert.ok(row('lab-1'))
  await search.input('')
  await page.button('Hide added').click()
  assert.ok(row('lab-2'))
  await page.button('Hide added').click()
  await earlier().click()
  const box = row('lab-1').tags('input')[0]
  await box.click()
  assert.equal(row('lab-1').tags('input')[0], box)
  await earlier().click()
  assert.equal(row('lab-1').tags('input')[0].checked, true)
  assert.equal(earlier(1).textContent, 'Earlier models1')
  // Opened again, the picked model stays among the current ones. A filter there and back keeps it.
  await earlier(1).click()
  await page.button('Hide added').click()
  await page.button('Hide added').click()
  assert.equal(earlier(1).getAttribute('aria-expanded'), 'false')
  assert.equal(row('lab-1').tags('input')[0].checked, true)
})

test('sorting drops the cleared earlier pick and unticked manual entries', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const upstream = ['lab-1', 'lab-2', 'lab-3', 'lab/model'].map(id => ({ id }))
  const page = await mount(t, AccountDetail, { directory, account: { ...account, deployments: [], sync_state: { upstream } }, changed() {} })
  const earlier = (n = 2) => page.by('aria-label', 'Earlier models')?.by('aria-label', `Earlier models (${n})`)
  const row = id => page.by('data-model-id', id)
  const rows = () => page.all(n => n.attrs.has('data-model-id')).map(n => n.getAttribute('data-model-id'))
  await earlier().click()
  await row('lab-1').tags('input')[0].click()
  await earlier(2).click()
  assert.equal(earlier(1).textContent, 'Earlier models1')
  await earlier(1).click()
  await page.by('data-chip', 'lab-1').click()
  assert.ok(row('lab-1'))
  assert.equal(earlier(1).getAttribute('aria-expanded'), 'true')
  await page.by('data-option', 'newest').click()
  assert.equal(row('lab-1'), undefined)
  assert.equal(earlier(2).getAttribute('aria-expanded'), 'false')
  await page.by('aria-label', 'Model ID at the provider').input('by-hand')
  await page.button('Add').click()
  assert.equal(rows()[0], 'by-hand')
  await row('by-hand').tags('input')[0].click()
  assert.equal(rows().at(-1), 'by-hand')
  await page.by('data-option', 'price').click()
  assert.equal(row('by-hand'), undefined)
})

test('unchecked preset fallbacks stay below recommended rows and a picked one moves above them', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const qwen = { id: 'qwen', name: 'Qwen', group: 'cloud', model_catalog: true,
    deployments: [
      { model: 'suggested-model', protocol: 'openai-chat', base_url: 'https://lab.invalid/v1' },
      { model: 'fallback-model', protocol: 'openai-chat', base_url: 'https://lab.invalid/v1' },
    ] }
  network(t, ({ path }) => {
    assert.equal(path, '/admin/api/model-catalog')
    return { available: true, models: [{ provider_id: 'qwen', model: { id: 'qwen4-max', name: 'Qwen 4 Max', release_date: '2026-12-01',
      context: 1000, max_output: 200, tool_call: true, input_per_mtok: 1, output_per_mtok: 2 } }] }
  })
  const page = await mount(t, AccountDetail, {
    directory: { ...directory, presets: [qwen] },
    account: { ...account, provider: 'qwen', deployments: [] }, changed() {},
  })
  await act(() => new Promise(done => setTimeout(done, 260)))
  const rows = () => page.all(n => n.attrs.has('data-model-id')).map(n => n.getAttribute('data-model-id'))
  const headings = label => page.all(n => n.tagName === 'SECTION' && n.getAttribute('aria-label') === label).length
  assert.ok(rows().includes('qwen4-max'))
  assert.ok(rows().includes('suggested-model'))
  assert.ok(rows().includes('fallback-model'))
  assert.ok(rows().indexOf('qwen4-max') < rows().indexOf('suggested-model'))
  assert.ok(rows().indexOf('qwen4-max') < rows().indexOf('fallback-model'))
  assert.match(page.textContent, /Recommended/)
  assert.equal(headings('Not in the catalog'), 1)
  const box = () => page.by('data-model-id', 'suggested-model').tags('input')[0]
  await box().click()
  assert.equal(rows()[0], 'suggested-model')
  // Both the picked row at the top and the unchecked fallback at the end keep their heading.
  assert.equal(headings('Not in the catalog'), 2)
  assert.ok(rows().indexOf('qwen4-max') < rows().indexOf('fallback-model'))
  await box().click()
  assert.equal(headings('Not in the catalog'), 1)
  assert.ok(rows().indexOf('qwen4-max') < rows().indexOf('suggested-model'))
  await page.by('data-option', 'newest').click()
  assert.ok(rows().indexOf('qwen4-max') < rows().indexOf('suggested-model'))
})

test('manual binding searches the whole catalog and accepts an unknown ID', async t => {
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  const bindings = []
  const calls = network(t, ({ path, search }) => {
    assert.equal(path, '/admin/api/model-catalog')
    const params = new URLSearchParams(search)
    assert.equal(params.has('provider'), false)
    assert.equal(params.get('sort'), 'newest')
    return { available: params.get('q') !== 'offline', truncated: true, models: params.get('q') === 'private' ? [] : [
      { provider_id: 'lab', provider_name: 'New Lab', model: { id: 'next-model', name: 'Next Model', release_date: '2027-01', context: 400000, input_per_mtok: 12, output_per_mtok: 32 } },
      { provider_id: 'lab', model: { id: 'old-model', retired: true } },
    ] }
  })
  const props = { snapshot: [{ id: 'next-model', input_per_mtok: 12, output_per_mtok: 32 }], base: '', selected: [], prices: new Map(),
    billing: { rate_card: { input_microdollars_per_1m: 5000000, output_microdollars_per_1m: 15000000, currency: 'USD' } },
    change() {}, setPrices() {}, setBaseModels: m => bindings.push(m) }
  const page = await mount(t, CatalogPicker, props)
  const field = page.by('data-testid', 'vendor-manual-base-model')
  const form = page.by('data-testid', 'vendor-manual-details')
  const read = () => act(() => new Promise(done => setTimeout(done, 260)))
  await page.by('aria-label', 'Model ID at the provider').input('ep-test')
  await field.click()
  await read()
  assert.equal(field.getAttribute('aria-expanded'), 'true')
  assert.equal(field.getAttribute('aria-activedescendant'), null)
  await field.input('New Lab')
  await read()
  assert.equal(new URLSearchParams(calls.at(-1).search).get('q'), 'New Lab')
  assert.match(page.textContent, /Showing the first 2 matches/)
  assert.equal(field.getAttribute('aria-activedescendant'), null)
  await field.emit('keydown', { key: 'Escape' })
  assert.equal(field.getAttribute('aria-expanded'), 'false')
  await page.button('Add').click()
  assert.equal(bindings.length, 0)
  assert.match(page.textContent, /Choose a model or clear/)
  await field.emit('keydown', { key: 'ArrowDown' })
  const option = page.by('id', field.getAttribute('aria-controls')).by('role', 'option')
  assert.equal(option.getAttribute('aria-selected'), 'false')
  assert.match(page.textContent, /old-model.*Retired/)
  await field.emit('keydown', { key: 'ArrowDown' })
  await field.emit('keydown', { key: 'ArrowUp' })
  assert.equal(field.getAttribute('aria-activedescendant'), option.getAttribute('id'))
  assert.match(option.textContent, /Next Model.*From New Lab.*Released 2027-01/)
  assert.match(page.by('for', field.getAttribute('id')).getAttribute('class'), /\bblock\b/)
  await field.emit('keydown', { key: 'Enter' })
  assert.equal(field.getAttribute('aria-expanded'), 'false')
  assert.equal(field.value, 'Next Model')
  assert.match(page.textContent, /Context 400,000/)
  assert.ok(!form.by('role', 'img'), 'abilities are words here')
  // Only the gateway knows which price applies.
  assert.match(form.textContent, /Supplies abilities and limits\. After you add the model/)
  assert.doesNotMatch(form.textContent, /USD|\$|million tokens|12|15|32/)
  await page.button('Clear match').click()
  assert.equal(field.value, '')
  assert.ok(document.activeElement === field)
  await field.input('New Lab')
  await read()
  await page.by('id', field.getAttribute('aria-controls')).by('role', 'option').click()
  await page.button('Add').click()
  assert.equal(bindings[0].get('ep-test'), 'next-model')
  await page.by('aria-label', 'Model ID at the provider').input('ep-other')
  await field.input('offline')
  await read()
  assert.match(page.textContent, /Catalog unavailable/)
  await field.input('private')
  await read()
  assert.match(page.textContent, /Not in the catalog/)
  await page.button('Use this ID').click()
  assert.ok(document.activeElement === field)
  await field.emit('keydown', { key: 'Enter' })
  assert.equal(bindings[1].get('ep-other'), 'private')
  // Before the save nobody knows the price, which is not "no price".
  await page.render(CatalogPicker, { ...props, selected: ['ep-other'], baseModels: bindings[1] })
  const row = page.by('data-model-id', 'ep-other')
  assert.match(row.textContent, /Base: private/)
  assert.doesNotMatch(row.textContent, /Unpriced/)
  assert.match(row.by('data-testid', 'vendor-price').getAttribute('aria-label'), /—/)
})

test('a failed catalog search can be repeated from the button', async t => {
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  let failed = 0
  network(t, () => failed++ % 2 ? { available: true, models: [{ provider_id: 'lab', model: { id: 'next-model' } }] } : failure(502, 'catalog'))
  const page = await mount(t, CatalogPicker, { snapshot: [], base: '', selected: [], prices: new Map(), change() {}, setPrices() {}, setBaseModels() {} })
  const field = page.by('data-testid', 'vendor-manual-base-model')
  const read = () => act(() => new Promise(done => setTimeout(done, 260)))
  for (const query of ['', 'next']) {
    await field.input(query)
    await field.click()
    await read()
    const retry = page.button('Try again')
    if (query) await field.emit('keydown', { key: 'Escape' }) // the button stays
    else await field.emit('focusout', { relatedTarget: retry })
    assert.ok((await retry.emit('mousedown')).defaultPrevented, 'the field keeps the focus')
    await retry.click()
    await read()
    assert.ok(document.activeElement === field)
    assert.equal(field.getAttribute('aria-expanded'), 'true', `list after a retry for "${query}"`)
    const list = page.by('id', field.getAttribute('aria-controls'))
    assert.ok((await list.emit('mousedown')).defaultPrevented, 'dragging the scroll bar keeps the list open')
    await field.emit('focusout', { relatedTarget: null })
    assert.equal(field.getAttribute('aria-expanded'), 'false')
  }
})

test('the catalog field says one thing at a time when the refresh failed', async t => {
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  let available = true
  network(t, () => ({ available, models: [], refresh_failed: true }))
  const page = await mount(t, CatalogPicker, { snapshot: [], base: '', selected: [], prices: new Map(), change() {}, setPrices() {}, setBaseModels() {} })
  const field = page.by('data-testid', 'vendor-manual-base-model')
  const status = async query => {
    await field.input(query)
    await act(() => new Promise(done => setTimeout(done, 260)))
    return page.by('id', field.getAttribute('id') + '-status').textContent
  }
  assert.equal(await status('next'), 'Not in the catalog · Refresh failed. The last saved list is shown.')
  available = false
  assert.equal(await status('other'), 'Catalog unavailable. You can still use a model ID.')
})

test('catalog binding rejects malformed base IDs without losing input and allows re-entry without a base', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = network(t, () => ({ connection: account, results: [{ upstream_model: 'ep-test', deployments: [] }] }))
  const page = await mount(t, AccountDetail, { directory, account: { ...account, sync_state: { upstream: [] } }, saved() {}, changed() {} })
  await page.button('Add from directory').click()
  await addBound(page, 'ep-test', 'bad id')
  assert.equal(page.by('data-testid', 'vendor-manual-base-model').value, 'bad id')
  assert.match(page.by('role', 'alert').textContent, /base model/i)
  await page.by('data-testid', 'vendor-manual-base-model').input('gpt-5.4')
  assert.equal(page.by('data-testid', 'vendor-manual-base-model').value, 'gpt-5.4')
  assert.doesNotMatch(page.textContent, /Enter a unique model ID|Enter a base model ID/)
  await page.button('Use this ID').click()
  await page.button('Add').click()
  await pick(page, 'ep-test')
  await addBound(page, 'ep-test', '')
  await page.button('Test and add').click()
  assert.deepEqual(calls[0].body.models, ['ep-test'])
})

test('removing a saved binding after publishing drops the stale draft binding from the catalog and payload', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const orig = { ...route, id: 'orig', name: 'Orig', protocol: 'openai-chat', base_path: '', public_model: 'orig', upstream_model: 'orig', base_model: 'bm' }
  const relay = { ...orig, id: 'relay', name: 'Relay', public_model: 'relay', upstream_model: 'relay' }
  const snapshot = { upstream: [
    { id: 'orig', input_per_mtok: 1, output_per_mtok: 2, release_date: '2026-12-01' },
    { id: 'relay', release_date: '2026-12-01',
      suggested_rate_card: { currency: 'USD', input_microdollars_per_1m: 1_500_000, output_microdollars_per_1m: 6_000_000 } },
    { id: 'x', input_per_mtok: 3, output_per_mtok: 4, release_date: '2026-12-01' },
  ] }
  const start = { ...account, sync_state: snapshot, deployments: [orig, relay] }
  let server = start
  const calls = network(t, ({ path, body }) => {
    assert.equal(path, '/admin/api/connections/lab/publish')
    const added = body.models.map(m => {
      const id = typeof m === 'string' ? m : m.upstream_model
      return { ...route, id, name: id, revision: 1, protocol: 'openai-chat', base_path: '', public_model: id, upstream_model: id, ...(m.base_model ? { base_model: m.base_model } : {}) }
    })
    server = { ...server, revision: server.revision + 1, deployments: [...server.deployments, ...added] }
    return { connection: server, results: body.models.map(m => {
      const id = typeof m === 'string' ? m : m.upstream_model
      return { public_model: id, upstream_model: id, groups_status: 'applied', deployments: [{ protocol: 'openai-chat', status: 'enabled' }] }
    }) }
  })
  const props = account => ({ directory, account, changed() {}, saved() {}, refresh() {} })
  const page = await mount(t, AccountDetail, props(start))
  await page.button('Add from directory').click()
  await addBound(page, 'y', 'other-base')
  await page.button('Test and add').click()
  assert.deepEqual(calls.at(-1).body.models, [{ upstream_model: 'y', base_model: 'other-base' }])
  const published = server
  await page.render(AccountDetail, props(published))
  await page.button('Done').click()
  const removed = { ...published, revision: published.revision + 1,
    deployments: published.deployments.filter(d => d.id !== 'orig' && d.id !== 'relay') }
  server = removed
  await page.render(AccountDetail, props(removed))
  const row = page.by('data-model-id', 'orig')
  const relayRow = page.by('data-model-id', 'relay')
  const observed = {
    price: /1\.00 \/ 2\.00/.test(row.textContent),
    binding: /Base: bm/.test(row.textContent),
    relay: !/Base: bm/.test(relayRow.textContent) && !!relayRow.by('data-testid', 'vendor-adopt-suggested-rate'),
  }
  await row.tags('input')[0].click()
  await page.button('Test and add').click()
  observed.payload = calls.at(-1).body.models
  assert.deepEqual(observed, { price: true, binding: false, relay: true, payload: ['orig'] })
})

test('removing a saved base binding restores the catalog price after a publish', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const snapshot = { upstream: [
    { id: 'priced', input_per_mtok: 3, output_per_mtok: 4, release_date: '2026-12-01' },
  ] }
  const start = { ...account, sync_state: snapshot, deployments: [] }
  let server = start
  const calls = network(t, ({ path, body }) => {
    assert.equal(path, '/admin/api/connections/lab/publish')
    const added = body.models.map(m => {
      const id = typeof m === 'string' ? m : m.upstream_model
      return { ...route, id, name: id, revision: 1, protocol: 'openai-chat', base_path: '', public_model: id, upstream_model: id, ...(m.base_model ? { base_model: m.base_model } : {}) }
    })
    server = { ...server, revision: server.revision + 1, deployments: added }
    return { connection: server, results: body.models.map(m => {
      const id = typeof m === 'string' ? m : m.upstream_model
      return { public_model: id, upstream_model: id, groups_status: 'applied', deployments: [{ protocol: 'openai-chat', status: 'enabled' }] }
    }) }
  })
  const props = account => ({ directory, account, changed() {}, saved() {}, refresh() {} })
  const page = await mount(t, AccountDetail, props(start))
  await addBound(page, 'priced', 'bm')
  assert.match(page.by('data-model-id', 'priced').textContent, /Base: bm/)
  assert.doesNotMatch(page.by('data-model-id', 'priced').textContent, /3\.00 \/ 4\.00/)
  await page.button('Test and add').click()
  assert.deepEqual(calls.at(-1).body.models, [{ upstream_model: 'priced', base_model: 'bm' }])
  await page.render(AccountDetail, props(server))
  await page.button('Done').click()
  const unbound = { ...server, revision: server.revision + 1,
    deployments: server.deployments.map(({ base_model, ...rest }) => rest) }
  await page.render(AccountDetail, props(unbound))
  const priced = page.by('data-model-id', 'priced')
  assert.deepEqual({
    price: /3\.00 \/ 4\.00/.test(priced.textContent),
    binding: /Base: bm/.test(priced.textContent),
  }, { price: true, binding: false })
})

test('price sort keeps bound models after priced rows', async t => {
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  const snapshot = [
    { id: 'bound', release_date: '2026-01-01', input_per_mtok: 0.1, output_per_mtok: 0.2 },
    { id: 'cheap', release_date: '2026-01-01', input_per_mtok: 1, output_per_mtok: 2 },
    { id: 'expensive', release_date: '2026-01-01', input_per_mtok: 5, output_per_mtok: 10 },
  ]
  const page = await mount(t, CatalogPicker, { snapshot, base: '', selected: [], prices: new Map(), change() {}, setPrices() {},
    savedBaseModels: new Map([['bound', 'base']]) })
  await page.by('data-option', 'price').click()
  const ids = page.all(n => n.attrs.has('data-model-id')).map(n => n.getAttribute('data-model-id'))
  assert.deepEqual(ids, ['cheap', 'expensive', 'bound'])
})

test('same-origin path edits and paste undo preserve draft catalog binding and custom prices', async t => {
  const { page, key, submit, writes } = await editor(t, { directory: { ...directory, presets: [] } }, ({ path, body }) => {
    if (path.endsWith('/connections')) return { ...body, revision: 1, deployments: body.deployments.map(d => ({ ...d, revision: 1 })) }
    if (path.endsWith('/probe')) return failure(502, 'probe-failed')
    if (path.endsWith('/sync')) return { sync_state: { upstream: [] }, diff: { truncated: false } }
  })
  const address = page.tags('input').find(i => i.type === 'url')
  await address.input('https://relay.invalid/v1')
  await choose(page, 'API format', 'anthropic')
  await addBound(page, 'ep-coding', 'gpt-5.4')
  await setDraftRate(page, 'ep-coding')
  await address.input('https://relay.invalid/other/v1')
  assert.match(page.by('data-model-id', 'ep-coding').textContent, /gpt-5\.4/)
  await key.emit('paste', { clipboardData: { getData: () => 'OPENAI_API_KEY=local-demo-only\nOPENAI_BASE_URL=https://other.invalid/v1' } })
  assert.doesNotMatch(page.by('data-testid', 'vendor-selection').textContent, /gpt-5\.4/)
  await page.button('Undo').click()
  await submit()
  const { body } = writes()[0]
  assert.equal(body.base_url, 'https://relay.invalid/other/v1')
  assert.equal(body.deployments[0].base_model, 'gpt-5.4')
  assert.equal(body.deployments[0].rate_card.input_microdollars_per_1m, 1_000_000)
})

test('catalog binding survives a temporary path typo while credential and submission checks stay strict', async t => {
  const { page, key, submit, writes } = await editor(t, { directory: { ...directory, presets: [] } })
  const address = page.tags('input').find(i => i.type === 'url')
  await address.input('https://relay.invalid/v1')
  await addBound(page, 'ep-team', 'gpt-5.4')
  await setDraftRate(page, 'ep-team')
  await page.by('data-testid', 'vendor-manual-base-model').input('next-model')
  await key.input('LOCAL_MARKER')
  await address.input('https://relay.invalid/oth er/v1')
  assert.equal(key.value, '')
  assert.ok(page.by('data-testid', 'vendor-discover').disabled)
  await submit()
  assert.deepEqual(writes(), [])
  assert.match(page.textContent, /Enter a valid HTTP or HTTPS base URL/)
  await address.input('https://relay.invalid/other/v1')
  const row = () => page.by('data-model-id', 'ep-team').textContent
  assert.match(row(), /Base: gpt-5\.4/)
  assert.match(row(), /Custom/)
  assert.equal(page.by('data-testid', 'vendor-manual-base-model').value, 'next-model')
  assert.equal(key.value, '')
  await address.input('https://relay.invalid:8443/other/v1')
  assert.doesNotMatch(row(), /gpt-5\.4|Custom/)
  assert.equal(page.by('data-testid', 'vendor-manual-base-model').value, '')
})

// The catalog of the provider page asks on its own after 200 ms. On a slow machine that is
// in the middle of a test, so its request is answered apart and not counted.
function detailNetwork(t, handle) {
  const calls = []
  network(t, request => {
    if (request.path === '/admin/api/model-catalog') return { available: true, models: [] }
    calls.push(request)
    return handle(request)
  })
  return calls
}

test('#639 a price stays open while saving and a failed save can be retried inline', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  let reply
  const calls = detailNetwork(t, () => new Promise(resolve => { reply = resolve }))
  const page = await mount(t, AccountDetail, { account, directory, changed() {}, saved() {} })
  await page.by('data-testid', 'vendor-price').click()
  const form = priceForm(page)
  for (const name of ['input', 'output']) await form.all(n => n.name === name)[0].input('9')
  await form.emit('submit')
  assert.ok(priceForm(page) === form)
  assert.match(page.textContent, /Saving/)
  await act(async () => reply(failure(503, 'failed-price')))
  await settle()
  assert.match(page.textContent, /failed-price/)
  assert.equal(form.all(n => n.name === 'input')[0].value, '9')
  await form.emit('submit')
  assert.equal(calls.length, 2)
  await act(async () => reply({ ok: true }))
  await settle()
  assert.ok(!priceForm(page))
  assert.ok(document.activeElement === page.by('data-testid', 'vendor-price'))
})

test('#639 removing the last provider lists fixed names and groups', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  detailNetwork(t, () => ({ slots: [{ name: 'fast', primary_model: 'model', revision: 1 },
    { name: 'safe', primary_model: 'other', fallback_models: ['model'], revision: 2 }] }))
  const page = await mount(t, AccountDetail, { account, directory: { ...directory, channels: account.deployments,
    model_summaries: { model: { removal_groups: ['design'] } } } })
  await page.by('data-testid', 'vendor-remove').click()
  await settle()
  assert.match(page.textContent, /design/)
  assert.match(page.textContent, /fast and safe/)
})

test('#639 pause asks in a dialog and cancel writes nothing', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, () => ({}))
  const page = await mount(t, AccountDetail, { account, directory, fullPage: true })
  await page.button('Pause provider').click()
  const dialog = document.body.by('data-slot', 'dialog-content')
  assert.ok(dialog)
  await dialog.button('Cancel').click()
  assert.equal(calls.length, 0)
})

const card = (input, output, cache) => ({ currency: 'USD', input_microdollars_per_1m: input * 1e6, output_microdollars_per_1m: output * 1e6,
  ...cache && { cache_read_microdollars_per_1m: cache * 1e6 } })
const priced = (revision, rate_card) => ({ ...account, revision, deployments: account.deployments.map(r => ({ ...r, revision, rate_card })) })
const pricedDirectory = (revision, input, output) => ({ ...directory,
  channels: account.deployments.map(r => ({ ...r, revision })),
  route_stats: Object.fromEntries(account.deployments.map(r => [r.id, { requests: 0, price: { currency: 'USD', input, output, source: 'rate_card' } }])) })
const priceForm = page => page.by('data-supplier-settings', '')
const priceField = (page, name) => priceForm(page).all(n => n.name === name)[0]

test('#639 a failed read after a price conflict keeps the draft on the provider page', async t => {
  const { default: Vendors } = await load('pages/vendors.tsx')
  let connections = { connections: [priced(17, card(1, 2))] }
  const calls = detailNetwork(t, ({ method, path }) => method === 'PUT' ? failure(409, 'conflict')
    : path.endsWith('/connections') ? connections : path.endsWith('/channels') ? directory : failure(503, 'other'))
  const page = await mount(t, () => null)
  window.location.href = new URL('/vendors/lab', window.location)
  await page.render(Vendors, {})
  await page.by('data-testid', 'vendor-price').click()
  const form = priceForm(page)
  await priceField(page, 'input').input('9')
  connections = failure(503, 'connections-down')
  await form.emit('submit')
  assert.ok(priceForm(page) === form)
  assert.equal(priceField(page, 'input').value, '9')
  assert.equal(form.tags('fieldset')[0].disabled, true)
  assert.match(form.by('data-draft-review', 'unread').textContent, /could not be read/)
  const writers = [page.button('Pause provider'), page.by('data-testid', 'vendor-edit'), ...page.all(n => n.getAttribute('data-testid') === 'vendor-remove')]
  assert.ok(writers.every(n => n.disabled))
  await page.all(n => n.getAttribute('role') === 'tab')[1].click()
  assert.equal(page.textContent.match(/connections-down/g).length, 1) // on every tab, once
  assert.ok(document.activeElement === form.by('data-draft-review', 'unread'))
  connections = { connections: [priced(18, card(1, 5))] }
  await form.button('Try again').click()
  assert.ok(form.by('data-draft-review', 'newer'))
  // Without the draft a failed read empties the page, as before.
  connections = failure(503, 'connections-down')
  await page.by('aria-label', 'Refresh').click()
  await form.by('data-discard-draft', '').click()
  assert.ok(!page.by('data-testid', 'vendor-price'))
  assert.match(page.textContent, /connections-down/)
  assert.equal(calls.filter(c => c.method === 'PUT').length, 1)
})

test('#639 a provider is not removed while it is unknown whether fixed names stop working', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  let reads = 0, release
  // The directory does not list the model yet, so nothing says that another provider remains.
  detailNetwork(t, () => ++reads === 1 ? new Promise(done => { release = done }) : { slots: [{ name: 'fast-' + reads, primary_model: 'model', revision: 1 }] })
  const page = await mount(t, AccountDetail, { account, directory })
  const confirm = () => page.by('data-testid', 'vendor-remove-confirm')
  await page.by('data-testid', 'vendor-remove').click()
  assert.ok(document.activeElement === page.by('data-cancel', ''))
  await settle()
  assert.match(page.textContent, /Checking which fixed model names/)
  assert.equal(confirm().disabled, true)
  await act(async () => release(failure(503, 'slots-down')))
  await settle()
  assert.match(page.textContent, /slots-down/)
  assert.equal(confirm().disabled, true)
  await page.button('Try again').click()
  await settle()
  assert.match(page.by('data-fixed-names', '').textContent, /fast-2/)
  assert.equal(confirm().disabled, false)
  await page.by('data-cancel', '').click()
  assert.ok(document.activeElement === page.by('data-testid', 'vendor-remove'))
  await page.by('data-testid', 'vendor-remove').click()
  await settle()
  assert.match(page.by('data-fixed-names', '').textContent, /fast-3/)
})

test('#639 keeping a price draft carries only the changed amounts over the newer price', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  let current = priced(17, card(1, 2, .5))
  const calls = detailNetwork(t, () => calls.length === 1 ? failure(409, 'conflict') : { ok: true })
  let read = pricedDirectory(17, 1, 2)
  const show = () => page.render(AccountDetail, { account: current, directory: read, changed() {}, saved() {}, refresh() {} })
  const page = await mount(t, () => null)
  await show()
  await page.by('data-testid', 'vendor-price').click()
  await priceField(page, 'input').input('9')
  await priceForm(page).emit('submit')
  // The account arrives first. Its price is in the other read, so there is nothing to compare with yet.
  current = priced(18, card(3, 7, .25))
  await show()
  assert.ok(!priceForm(page).by('data-draft-review', 'newer'))
  assert.ok(priceForm(page).by('data-draft-review', 'refused'))
  read = pricedDirectory(18, 3, 7)
  await show()
  const review = priceForm(page).by('data-draft-review', 'newer')
  assert.match(review.textContent, /\$3\.00 \/ \$7\.00/)
  assert.equal(review.tags('input').length, 0)
  assert.equal(priceForm(page).tags('fieldset')[0].disabled, true)
  assert.ok(review.button('Discard my edits'))
  await review.by('data-keep-draft', '').click()
  assert.ok(document.activeElement === priceForm(page))
  assert.deepEqual(['input', 'output', 'cacheRead'].map(name => priceField(page, name).value), ['9', '7', '0.25'])
  await priceForm(page).emit('submit')
  assert.deepEqual(calls[1].body.settings.rate_card, card(9, 7, .25))
  assert.ok(document.activeElement === page.by('data-testid', 'vendor-price'))
})

test('#639 a price draft is not mixed with the price that applies after somebody removed the own one', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, () => ({ ok: true }))
  const listed = { ...directory, route_stats: Object.fromEntries(account.deployments.map(r => [r.id, { requests: 0, price: { currency: 'USD', input: 2, output: 4, source: 'catalog' } }])) }
  const page = await mount(t, () => null)
  const show = (current, own) => page.render(AccountDetail, { account: current, directory: { ...listed, suppliers: [{ model: 'model', connection_id: 'lab', upstream_model: 'lab/model', status: 'working', test_requests: 1, own_price: own, formats: account.deployments.map(r => ({ route_id: r.id, protocol: r.protocol, enabled: true, status: 'working' })) }] }, changed() {}, saved() {}, refresh() {} })
  await show(priced(17, card(10, 20, 1)), true)
  await page.by('data-testid', 'vendor-price').click()
  await priceField(page, 'input').input('14')
  await show(priced(18, undefined), false)
  await priceForm(page).by('data-keep-draft', '').click()
  assert.deepEqual(['input', 'output', 'cacheRead'].map(name => priceField(page, name).value), ['14', '20', '1'])
  await priceForm(page).emit('submit')
  assert.deepEqual(calls[0].body.settings.rate_card, card(14, 20, 1))
})

test('#639 a newer price that the form cannot change says why and discards cleanly', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  detailNetwork(t, () => ({}))
  const page = await mount(t, AccountDetail, { account: priced(17, card(1, 2)), directory })
  await page.by('data-testid', 'vendor-price').click()
  await priceField(page, 'input').input('9')
  await page.render(AccountDetail, { account: priced(18, { currency: 'USD', input_microdollars_per_1m: 1e6, context_threshold_tokens: 200000 }), directory })
  assert.match(priceForm(page).textContent, /read-only because the currency or amount cannot be saved exactly/)
  await page.by('data-discard-draft', '').click()
  assert.ok(!priceForm(page))
})

test('#639 a price that was not written keeps the editor open', async t => {
  const { PriceEditor } = await load('pages/vendors/price.tsx')
  let closed = 0, written = false
  const page = await mount(t, PriceEditor, { rate: card(1, 2), save: async () => written, close: () => { closed++ } })
  await page.by('data-price-form', '').all(n => n.name === 'input')[0].input('9')
  await page.by('data-testid', 'vendor-save-price').click()
  assert.equal(closed, 0)
  written = true
  await page.by('data-testid', 'vendor-save-price').click()
  assert.equal(closed, 1)
})

test('#639 with a key the provider page asks without the fixed names', async t => {
  const { setPortalKey } = await load('lib/portal.ts')
  setPortalKey('private-marker')
  t.after(() => setPortalKey(''))
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, () => ({}))
  const page = await mount(t, AccountDetail, { account, directory })
  await page.by('data-testid', 'vendor-remove').click()
  await settle()
  assert.equal(calls.length, 0)
  assert.match(page.textContent, /signed in with a key/)
  assert.equal(page.by('data-testid', 'vendor-remove-confirm').disabled, false)
})

test('#639 a route without a known account does not count as another provider', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, () => ({ slots: [] }))
  const stray = { ...route, id: 'stray', upstream_model: 'other/model' }
  const page = await mount(t, AccountDetail, { account, directory: { ...directory, channels: [...account.deployments, stray],
    channel_status: Object.fromEntries(account.deployments.map(r => [r.id, { connection_id: account.id }])) } })
  await page.by('data-testid', 'vendor-remove').click()
  await settle()
  assert.equal(calls.length, 1)
})

test('#639 a kept price never puts the typed amount under another currency', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, () => ({ ok: true }))
  const show = current => page.render(AccountDetail, { account: current, directory, changed() {}, saved() {}, refresh() {} })
  const page = await mount(t, () => null)
  await show(priced(17, { ...card(10, 20), currency: 'CNY' }))
  await page.by('data-testid', 'vendor-price').click()
  await priceField(page, 'input').input('14')
  await show(priced(18, card(2, 4)))
  await page.by('data-keep-draft', '').click()
  assert.deepEqual(['input', 'output'].map(name => priceField(page, name).value), ['2', '4'])
  assert.match(priceForm(page).by('data-new-currency', '').textContent, /from CNY to USD/)
  await priceField(page, 'input').input('3')
  assert.ok(!page.by('data-new-currency', ''))
  await priceForm(page).emit('submit')
  assert.deepEqual(calls[0].body.settings.rate_card, card(3, 4))
})

test('#620 dirty price draft asks before switching rows on /vendors/:id and canceling preserves focus and draft', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const two = {
    ...account,
    deployments: [
      { ...route, id: 'r1', public_model: 'alpha', upstream_model: 'up-alpha' },
      { ...route, id: 'r2', public_model: 'beta', upstream_model: 'up-beta' },
    ],
  }
  const page = await mount(t, AccountDetail, { account: two, directory, changed() {}, saved() {}, refresh() {} })
  const buttons = page.all(n => n.getAttribute('data-testid') === 'vendor-row').map(r => r.by('data-testid', 'vendor-price'))
  assert.equal(buttons.length, 2)
  await buttons[0].click()
  await priceField(page, 'input').input('12')
  await buttons[1].click()
  const confirm = page.by('data-testid', 'confirm-switch-editor')
  assert.ok(confirm)
  await page.by('data-cancel', '').click()
  assert.ok(!page.by('data-testid', 'confirm-switch-editor'))
  assert.equal(priceField(page, 'input').value, '12')
  assert.ok(document.activeElement === buttons[1])
  await buttons[1].click()
  await page.by('data-testid', 'confirm-switch-editor').click()
  assert.ok(priceForm(page))
  assert.equal(priceField(page, 'input').value, '')
})

test('#620 Add models button switches to catalog tab and multi-group picker sends selected groups to publish', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, ({ path, body }) => path.endsWith('/publish')
    ? { connection: { ...account, revision: account.revision + 1 }, results: body.models.map(m => {
      const id = typeof m === 'string' ? m : m.upstream_model
      return { upstream_model: id, public_model: id, groups_status: 'applied', groups: body.groups === 'inherit' ? account.default_groups : body.groups, deployments: [{ protocol: 'openai-chat', status: 'enabled', request_id: 'req-1' }] }
    }) }
    : { available: true, models: [] })
  const dir = { ...directory, groups: [{ name: 'research', admin: false }, { name: 'ops', admin: false }] }
  const page = await mount(t, AccountDetail, { account: { ...account, default_groups: ['research'] }, directory: dir, changed() {}, saved() {}, refresh() {} })
  await page.by('data-testid', 'vendor-add-models').click()
  await page.by('data-testid', 'vendor-manual-details').tags('summary')[0].click()
  await page.by('aria-label', 'Model ID at the provider').input('new-model')
  await page.button('Add').click()
  await page.by('data-testid', 'vendor-scope').by('data-group-picker-trigger', '').click()
  await page.by('data-group-option', 'ops').click()
  await page.button('Test and add').click()
  const pub = calls.find(c => c.path.endsWith('/publish'))
  assert.deepEqual(pub.body.groups, ['research', 'ops'])
})

const twoModels = { ...account, deployments: [
  { ...route, id: 'r1', public_model: 'alpha', upstream_model: 'up' }, { ...route, id: 'r2', public_model: 'beta', upstream_model: 'up' }] }
const detail = { directory, changed() {}, saved() {}, refresh() {} }
const vendorRows = page => page.all(n => n.getAttribute('data-testid') === 'vendor-row')

test('#620 one provider model under two public names is two rows, and a save names the routes of one', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, () => ({ ok: true }))
  const page = await mount(t, AccountDetail, { ...detail, account: twoModels })
  assert.equal(vendorRows(page).length, 2)
  await vendorRows(page)[1].by('data-testid', 'vendor-price').click()
  for (const name of ['input', 'output']) await priceField(page, name).input('9')
  await priceForm(page).emit('submit')
  assert.deepEqual(calls.map(c => c.body.routes.map(r => r.id)), [['r2']])
})

test('#620 a slow price save leaves the focus with someone who moved on, and a failure shows in the row', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  let reply
  detailNetwork(t, () => new Promise(done => { reply = done }))
  const page = await mount(t, AccountDetail, { ...detail, account: twoModels })
  const row = vendorRows(page)[1]
  await row.by('data-testid', 'vendor-price').click()
  for (const name of ['input', 'output']) await priceField(page, name).input('9')
  await priceForm(page).emit('submit')
  await act(async () => reply(failure(503, 'failed-price')))
  await settle()
  assert.match(row.textContent, /failed-price/)
  await priceForm(page).emit('submit')
  const elsewhere = page.by('data-testid', 'vendor-add-models')
  elsewhere.focus()
  await act(async () => reply({ ok: true }))
  await settle()
  assert.ok(!priceForm(page))
  assert.ok(document.activeElement === elsewhere)
})

test('#620 removing a model while a switch is asked about shows the question of the removal', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  detailNetwork(t, () => ({ slots: [] }))
  const page = await mount(t, AccountDetail, { ...detail, account: twoModels })
  const [first, second] = vendorRows(page)
  await first.by('data-testid', 'vendor-price').click()
  await priceField(page, 'input').input('12')
  await second.by('data-testid', 'vendor-price').click()
  assert.ok(page.by('data-testid', 'confirm-switch-editor'))
  await second.by('data-testid', 'vendor-remove').click()
  await settle()
  assert.ok(!page.by('data-testid', 'confirm-switch-editor'))
  assert.ok(page.by('data-testid', 'vendor-remove-confirm'))
  assert.equal(priceField(page, 'input').value, '12')
})

test('#620 a price saved after a pause names the new revision', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, ({ path }) => path === '/admin/api/suppliers' ? { ok: true }
    : { ...account, revision: 18, deployments: account.deployments.map(r => ({ ...r, revision: 4, enabled: false })) })
  const at = revision => ({ ...directory, channels: account.deployments.map(r => ({ ...r, revision })) })
  function Page() {
    const [state, set] = require('../web/node_modules/react').useState({ account, directory: at(3) })
    return h(AccountDetail, { ...detail, ...state, saved: value => set(old => ({ ...old, account: value })), refresh: () => set(old => ({ ...old, directory: at(4) })) })
  }
  const page = await mount(t, Page)
  await page.button('Pause provider').click()
  await document.body.by('data-slot', 'dialog-content').button('Confirm and save').click()
  await settle()
  await page.by('data-testid', 'vendor-price').click()
  for (const name of ['input', 'output']) await priceField(page, name).input('9')
  await priceForm(page).emit('submit')
  assert.deepEqual(calls.find(c => c.path === '/admin/api/suppliers').body.routes.map(r => r.revision), [4, 4])
})

const pausedBy = (revision, change) => ({ ...account, revision: 18, deployments: account.deployments.map(r => ({ ...r, revision, ...change })) })
async function draftDuring(t, change) {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  detailNetwork(t, () => ({ ok: true }))
  const at = a => ({ ...detail, account: a, directory: { ...directory, channels: a.deployments } })
  const page = await mount(t, AccountDetail, at(account))
  await page.by('data-testid', 'vendor-price').click()
  await priceField(page, 'input').input('9')
  await page.render(AccountDetail, at(pausedBy(4, change)))
  return page
}

test('a pause leaves an open price draft as it is', async t => {
  const page = await draftDuring(t, { enabled: false })
  assert.equal(priceField(page, 'input').value, '9')
  assert.ok(!page.by('role', 'alert'))
  assert.equal(priceForm(page).tags('fieldset')[0].disabled, false)
})

test('a pause together with another change is still reviewed', async t => {
  const page = await draftDuring(t, { enabled: false, base_model: 'other' })
  assert.ok(priceForm(page).by('data-draft-review', 'newer'))
})

test('a test that replaces the page asks before it drops a price draft', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, ({ path, body }) => path.endsWith('/probe') ? { channel_id: 'r2', revision: 4, request_id: 'req-1' } : { ...twoModels, ...body, revision: 18 })
  const off = { ...twoModels, deployments: twoModels.deployments.map(r => r.id === 'r2' ? { ...r, enabled: false } : r) }
  const done = []
  const page = await mount(t, AccountDetail, { ...detail, account: off, complete: items => done.push(items) })
  await vendorRows(page)[0].by('data-testid', 'vendor-price').click()
  await priceField(page, 'input').input('9')
  const retry = page.by('data-testid', 'vendor-retry')
  await retry.click()
  const question = () => page.by('data-testid', 'vendor-retry-confirm')
  assert.match(vendorRows(page)[1].textContent, /unsaved edits for alpha/)
  await page.by('data-cancel', '').click()
  assert.ok(!question())
  assert.ok(document.activeElement === retry)
  assert.equal(priceField(page, 'input').value, '9')
  assert.deepEqual(calls, [])
  await retry.click()
  await question().click()
  await settle()
  assert.equal(done.length, 1)
  assert.ok(calls.some(c => c.path.endsWith('/probe')))
})

test('a test that replaces the page asks before it drops the models selected to add', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, () => ({ available: true, models: [] }))
  const off = { ...twoModels, deployments: twoModels.deployments.map(r => r.id === 'r2' ? { ...r, enabled: false } : r) }
  const page = await mount(t, AccountDetail, { ...detail, account: off, complete() {} })
  await page.by('data-testid', 'vendor-add-models').click()
  await page.by('aria-label', 'Model ID at the provider').input('new-model')
  await page.button('Add').click()
  await page.by('data-testid', 'vendor-retry').click()
  assert.match(vendorRows(page)[1].textContent, /selected in the directory are not added yet\. Discard this and run the test\?/)
  assert.ok(!calls.some(c => c.path.endsWith('/probe')))
})

// The whole page with its shared reads. The provider is written on a stand-in for the gateway.
async function providerPage(t, answer, path = '/vendors/lab') {
  const { default: Vendors } = await load('pages/vendors.tsx')
  const { SessionContext, useSessionReads } = await load('lib/portal.ts')
  const me = { principal: { user: 'admin', admin: true } }
  const server = { account, down: false }
  const calls = network(t, request => {
    const { method, path } = request
    if (method === 'GET') {
      if (path === '/portal/api/me') return me
      if (path === '/admin/api/model-catalog') return { available: true, models: [] }
      if (path === '/admin/api/entitlements') return server.groupsDown ? failure(503, 'groups-down') : server.groups ?? { groups: [], default_groups: [] }
      if (server.down) return failure(503, 'reads-down')
      if (path === '/admin/api/connections') return { connections: server.deleted ? [] : [server.account] }
      if (path === '/admin/api/channels') return { ...directory, channels: server.account.deployments }
      return failure(503, 'other')
    }
    return answer(request, server)
  })
  const Page = () => {
    const reads = useSessionReads(me)
    server.reloadAccounts = () => reads.reload('/admin/api/connections')
    server.reloadGroups = () => reads.reload('/admin/api/entitlements')
    return h(SessionContext.Provider, { value: reads }, h(Vendors))
  }
  const page = await mount(t, () => null)
  window.location.href = new URL(path, window.location)
  await page.render(Page, {})
  await settle()
  return { page, server, calls }
}

test('#620 a pause can still be undone after a read that failed', async t => {
  const { page, server } = await providerPage(t, ({ body }, server) => {
    server.down = true
    return server.account = { ...server.account, revision: 18, deployments: server.account.deployments.map(r => ({ ...r, revision: 4, enabled: body.deployments.find(d => d.id === r.id).enabled })) }
  })
  await page.button('Pause provider').click()
  await document.body.by('data-slot', 'dialog-content').button('Confirm and save').click()
  await settle()
  assert.match(page.textContent, /reads-down/)
  server.down = false
  await page.button('Try again').click()
  await settle()
  await page.button('Undo').click()
  assert.ok(server.account.deployments.every(r => r.enabled))
})

test('#620 test results outlive a failed read, and a price after a second test names the new revision', async t => {
  const fresh = (revision, enabled) => ({ ...route, id: 'route-bad', public_model: 'bad', upstream_model: 'bad', revision, enabled })
  const { page, server, calls } = await providerPage(t, ({ path, body }, server) => {
    if (path === '/admin/api/suppliers') return { ok: true }
    if (path.endsWith('/probe')) return { channel_id: 'route-bad', revision: 1, request_id: 'trace-2' }
    const write = path.endsWith('/publish')
    server.account = { ...server.account, revision: server.account.revision + 1, deployments: [...account.deployments, write ? fresh(1, false) : fresh(2, true)] }
    if (!write) return server.account
    server.down = true
    return { connection: server.account, results: [{ upstream_model: 'bad', public_model: 'bad', groups_status: 'skipped', deployments: [{ id: 'route-bad', protocol: 'anthropic', status: 'probe_failed', request_id: 'trace-1' }] }] }
  })
  await page.by('data-testid', 'vendor-add-models').click()
  await page.by('aria-label', 'Model ID at the provider').input('bad')
  await page.button('Add').click()
  await page.button('Test and add').click()
  await settle()
  assert.match(page.textContent, /reads-down/)
  assert.ok(page.by('href', '/traces?id=trace-1'))
  // Another choice would drop the results, and with them the page.
  assert.ok(page.by('aria-label', 'Model ID at the provider').closest('fieldset').disabled)
  server.down = false
  await page.button('Try again').click()
  await settle()
  await page.by('data-testid', 'vendor-retest').click()
  await settle()
  const row = page.all(n => n.getAttribute('data-testid') === 'vendor-row').find(n => /^bad/.test(n.textContent.trim()))
  await row.by('data-testid', 'vendor-price').click()
  for (const name of ['input', 'output']) await priceField(page, name).input('9')
  await priceForm(page).emit('submit')
  assert.deepEqual(calls.find(c => c.path === '/admin/api/suppliers').body.routes.map(r => [r.id, r.revision]), [['route-bad', 2]])
})

test('#620 a price draft stays when the list turns a page', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  detailNetwork(t, () => ({}))
  const many = { ...account, deployments: Array.from({ length: 30 }, (_, i) => ({ ...route, id: 'r' + i, public_model: 'm' + String(i).padStart(2, '0'), upstream_model: 'u' + i })) }
  const page = await mount(t, AccountDetail, { ...detail, account: many })
  await vendorRows(page)[0].by('data-testid', 'vendor-price').click()
  await priceField(page, 'input').input('12')
  await page.by('aria-label', 'Next page').click()
  assert.equal(vendorRows(page).filter(r => !r.attrs.has('hidden')).length, 5)
  assert.equal(priceField(page, 'input').value, '12')
  await vendorRows(page).at(-1).by('data-testid', 'vendor-price').click()
  assert.match(page.textContent, /unsaved edits for m00/)
  await page.by('aria-label', 'Previous page').click()
  assert.ok(!page.by('data-testid', 'confirm-switch-editor'))
  assert.equal(priceField(page, 'input').value, '12')
})

test('#620 untouched groups follow the default of the provider, and cleared ones stay empty', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const dir = { ...directory, groups: [{ name: 'research', admin: false }, { name: 'ops', admin: false }] }
  for (const clear of [false, true]) await t.test(clear ? 'cleared' : 'untouched', async t => {
    const calls = detailNetwork(t, () => failure(503, 'no-publish'))
    const page = await mount(t, () => null)
    const show = default_groups => page.render(AccountDetail, { ...detail, directory: dir, account: { ...account, default_groups } })
    await show(['research', 'ops'])
    await page.by('data-testid', 'vendor-add-models').click()
    await page.by('aria-label', 'Model ID at the provider').input('new-model')
    await page.button('Add').click()
    if (clear) for (const name of ['research', 'ops']) await page.by('data-group-remove', name).click()
    // The name of the field says what no choice means.
    const picker = page.by('data-testid', 'vendor-scope').by('data-group-picker-trigger', '')
    assert.equal(picker.getAttribute('aria-label'), 'Available to ' + picker.textContent)
    if (clear) assert.match(picker.textContent, /Admins only/)
    await show(['research'])
    await page.button('Test and add').click()
    assert.deepEqual(calls.find(c => c.path.endsWith('/publish')).body.groups, clear ? [] : 'inherit')
  })
})

test('#620 the confirmation says what changes, closes on any edit without taking the focus, and returns it on Keep editing', async t => {
  const own = { ...account, provider: 'my-lab' }
  const { page, key, submit, writes } = await editor(t, { account: own }, () => own)
  const panel = () => page.by('data-testid', 'vendor-confirm-panel')
  await page.all(n => n.name === 'provider')[0].input('other-lab')
  await submit()
  assert.match(panel().textContent, /changes the provider ID/)
  assert.ok(document.activeElement === panel())
  key.focus()
  await key.input('K')
  assert.ok(!panel())
  assert.ok(document.activeElement === key)
  await key.input('')
  await submit()
  // A search changes nothing that is sent.
  await page.by('data-group-picker-trigger', '').click()
  await page.all(n => n.tagName === 'INPUT' && n.getAttribute('role') === 'combobox')[0].input('ops')
  assert.ok(panel(), 'the search keeps the question')
  await page.by('data-testid', 'vendor-confirm-cancel').click()
  assert.ok(!panel())
  assert.ok(document.activeElement === page.by('data-testid', 'vendor-submit'))
  assert.deepEqual(writes(), [])
})

// The first run of this browser, with what the gateway answers about its three steps (#637).
function firstRun(t, { providers = [], models = [], first = { answered: false }, mark = true, other } = {}) {
  const prefs = new Map(mark ? [['tollarch-first-request', 'active']] : [])
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  const answers = { providers, models, first, prefs }
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: key => prefs.get(key) ?? null, setItem: (key, value) => prefs.set(key, value), removeItem: key => prefs.delete(key),
  } })
  t.after(() => previous ? Object.defineProperty(globalThis, 'localStorage', previous) : delete globalThis.localStorage)
  network(t, request => {
    if (request.path === '/admin/api/channels') return { channels: [], health_verdict: {
      state: 'unknown', from: '2026-12-01T00:00:00Z', to: '2026-12-02T00:00:00Z', provider_requests: 0, provider_failures: 0,
      failure_rate: 0, providers: answers.providers.map(p => ({ requests: 0, failures: 0, failure_rate: 0, ...p })) } }
    if (request.path === '/portal/api/models') return { models: answers.models, price_blocked: answers.priceBlocked, price_block_reason: answers.reason }
    if (request.path === '/admin/api/first-request') return answers.first
    assert.ok(other, 'unexpected read ' + request.path)
    return other(request)
  })
  return answers
}

const working = { connection: 'lab', name: 'Lab', state: 'working' }
const all = { providers: [working], models: [{ availability: 'ready' }], first: { answered: true } }
const half = { providers: [working], models: [{ availability: 'ready' }] }
const marked = prefs => prefs.has('tollarch-first-request')

test('first provider reviews the successful model even if another model failed', async t => {
  const { Results } = await load('pages/vendors/results.tsx')
  firstRun(t, { ...half, other: ({ method }) => {
    assert.equal(method, 'GET')
    return { revision: 1, groups: [], inherited_groups: [] }
  } })
  const failed = { ...route, id: 'bad', public_model: 'bad', upstream_model: 'bad', enabled: false }
  const results = [route, failed].map(model => ({
    public_model: model.public_model, upstream_model: model.upstream_model,
    groups_status: model.enabled ? 'review' : 'skipped',
    deployments: [{ status: model.enabled ? 'enabled' : 'probe_failed', protocol: 'anthropic' }],
  }))
  const page = await mount(t, Results, { directory, invite: true, added: true, done() {},
    reports: [{ name: account.name, results, account: { ...account, deployments: [route, failed] } }] })
  await settle()
  assert.ok(page.by('data-testid', 'vendor-retest'))
  assert.ok(page.by('data-testid', 'vendor-confirm-groups'))
  assert.equal(page.by('data-testid', 'vendor-invite')?.getAttribute('href'), undefined)
})

for (const retry of [false, true]) test('first provider reviews access before invitation ' + (retry ? 'after a retest' : 'on success'), async t => {
  const { Results } = await load('pages/vendors/results.tsx')
  const writes = []
  const enabled = { ...route, public_model: 'one', upstream_model: 'one', enabled: true }
  const provider = { ...account, deployments: [{ ...enabled, enabled: !retry }], default_groups: ['staff'] }
  firstRun(t, { ...half, other: ({ path, method, body }) => {
    if (path.endsWith('/probe')) return { channel_id: enabled.id, revision: enabled.revision, request_id: 'retry' }
    if (path === '/admin/api/connections/lab') return { ...provider, revision: 18, deployments: [enabled] }
    assert.equal(path, '/admin/api/model-access/one')
    if (method === 'PUT') writes.push(body)
    return { groups: writes.length ? ['staff'] : [], inherited_groups: [], revision: writes.length + 1 }
  } })
  const results = [{ public_model: 'one', upstream_model: 'one', groups_status: retry ? 'skipped' : 'review',
    deployments: [{ status: retry ? 'probe_failed' : 'enabled', protocol: 'anthropic' }] }]
  const page = await mount(t, Results, { directory, invite: true, added: true, done() {},
    reports: [{ name: account.name, results, account: provider }] })
  await settle()
  if (retry) {
    await page.by('data-testid', 'vendor-retest').click()
    await settle()
  }
  assert.deepEqual(writes, [])
  const review = page.by('data-testid', 'vendor-access-review')
  assert.ok(review && document.activeElement === review, 'focus the review before client setup')
  assert.match(page.textContent, /Add · staff/)
  assert.equal(page.by('data-testid', 'vendor-invite')?.getAttribute('href'), undefined)
  assert.ok(page.button('Client setup'))
  await page.by('data-testid', 'vendor-confirm-groups').click()
  await settle()
  assert.deepEqual(writes, [{ revision: 1, groups: ['staff'] }])
  const invite = page.by('data-testid', 'vendor-invite')
  assert.equal(invite.getAttribute('href'), '/people?panel=invite')
  assert.ok(document.activeElement === invite, 'focus the invitation only after access is settled')
  assert.match(page.textContent, /Access granted staff/)
  assert.ok(page.button('Client setup'))
})

test('after a new provider in the first run, the main button names and opens the next open step', async t => {
  const { Results } = await load('pages/vendors/results.tsx')
  firstRun(t, { providers: [working] })
  const calls = []
  const page = await mount(t, () => null)
  const { history } = window, event = globalThis.PopStateEvent
  t.after(() => { globalThis.PopStateEvent = event })
  window.history = { pushState: (_state, _title, href) => calls.push(href) }
  globalThis.PopStateEvent = Event
  try {
    await page.render(Results, { directory, reports: [], added: true, done: () => calls.push('done') })
    await settle()
    const next = page.button('Next: Make a model available to you')
    assert.ok(document.activeElement === next)
    await next.click()
    assert.deepEqual(calls, ['done', '/models'])
  } finally {
    window.history = history
  }
})

test('outside the first run, and after a later change, the button stays Done', async t => {
  const { Results } = await load('pages/vendors/results.tsx')
  const { prefs } = firstRun(t, { providers: [working] })
  const page = await mount(t, Results, { directory, reports: [], done() {} })
  await settle()
  assert.ok(page.button('Done'))
  prefs.clear()
  await page.render(Results, { directory, reports: [], added: true, done() {} })
  await settle()
  assert.ok(page.button('Done'))
})

test('the guide focuses the next step and names every state', async t => {
  const { StartupGuide } = await load('pages/setup/guide.tsx')
  firstRun(t, { providers: [working], first: { answered: false, latest: { request_id: 'r1', outcome: 'unanswered', canceled: false } } })
  const page = await mount(t, StartupGuide)
  await settle()
  const link = href => page.tags('a').find(a => a.getAttribute('href') === href)
  assert.ok(document.activeElement === link('/models'))
  assert.equal(link('/models').getAttribute('aria-current'), 'step')
  assert.match(page.textContent, /Done.*To do.*You cannot call any model yet\..*Failed.*The latest client request did not succeed\./)
  assert.match(page.textContent, /1 of 3 complete.*\(optional\)/)
  assert.ok(link('/traces?id=r1'))
})

test('the mark of the first run is written only when the answers show an open step', async t => {
  const { StartupGuide } = await load('pages/setup/guide.tsx')
  const answers = firstRun(t, { ...half, mark: false })
  const { prefs } = answers
  let answer
  answers.first = new Promise(resolve => { answer = resolve })
  const page = await mount(t, StartupGuide)
  await settle()
  assert.equal(marked(prefs), false, 'not while loading')
  answer({ answered: false })
  await settle()
  assert.equal(marked(prefs), true)
})

test('the mark is not written when a read failed', async t => {
  const { StartupGuide } = await load('pages/setup/guide.tsx')
  const answers = firstRun(t, { ...half, mark: false })
  answers.first = failure(503, 'read-id')
  const page = await mount(t, StartupGuide)
  await settle()
  assert.equal(page.textContent, '', 'no known open guide on a failed initial read')
  assert.equal(marked(answers.prefs), false)
})

test('a finished guide removes the mark at once and is gone after a reload', async t => {
  const { StartupGuide } = await load('pages/setup/guide.tsx')
  const { prefs } = firstRun(t, all)
  const kept = []
  const page = await mount(t, StartupGuide, { onFinish: keep => kept.push(keep) })
  await settle()
  assert.match(page.textContent, /3 of 3 complete/)
  assert.equal(marked(prefs), false)
  assert.deepEqual(kept, [true])
  await page.render(() => null)
  await page.render(StartupGuide, { onFinish: keep => kept.push(keep) })
  await settle()
  assert.equal(page.textContent, '')
  assert.deepEqual(kept, [true, false])
})

test('coming back to the window reads the third step again while it is open', async t => {
  const { StartupGuide } = await load('pages/setup/guide.tsx')
  const answers = firstRun(t, half)
  const page = await mount(t, StartupGuide)
  await settle()
  assert.match(page.textContent, /2 of 3 complete/)
  // A later health read may still show the provider as untested.
  answers.providers = [{ ...working, state: 'untested' }]
  answers.first = { answered: true, guide_open: false }
  await act(async () => { window.dispatchEvent(new Event('focus')) })
  await settle()
  assert.match(page.textContent, /3 of 3 complete/)
  const reads = globalThis.fetch.mock.callCount()
  await act(async () => { window.dispatchEvent(new Event('focus')) })
  assert.equal(globalThis.fetch.mock.callCount(), reads, 'a finished guide reads no more')
  await page.button('Hide guide').click()
  assert.equal(page.textContent, '')
})

test('the overview keeps a finished guide for this visit, over another period and back', async t => {
  const { default: Overview } = await load('pages/overview.tsx')
  const day = new Date().toISOString().slice(0, 10)
  const month = '?from=' + day.slice(0, 8) + '01&to=' + day, past = '?from=2026-01-01&to=2026-01-31'
  const overview = { from: day, to: day, calls: 1, cost: {}, pending_cost_rows: 0, errors: 0, error_rate: 0, active_people: 1,
    daily: [], by_group: [], by_capability: [], by_person: [], pending_requests: 0, held_tools: 0,
    service_accounts_needing_owner: [], budget: { near_budget: [] } }
  const reads = {
    '/admin/api/overview': overview, '/admin/api/stats/flows': { alerts: [], accounts: [], failovers: [], flows: [], probes: 0 },
    '/admin/api/overview/status': { channels: [], channel_status: {}, accounts: [], people: [], groups: [], pending_requests: 0, drifted_count: 0 },
  }
  const answers = firstRun(t, { ...all, other: request => reads[request.path] ?? assert.fail('unexpected read ' + request.path) })
  const page = await mount(t, () => null)
  const { prefs } = answers
  const observer = globalThis.ResizeObserver
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} }
  t.after(() => { globalThis.ResizeObserver = observer })
  window.location.href = 'https://portal.invalid/overview' + month
  const { history } = window
  window.history = { replaceState() {}, pushState() {} }
  const show = async search => {
    window.location.search = search
    await act(async () => { window.dispatchEvent(new Event('popstate')) })
    await settle()
    await settle()
  }
  try {
    await page.render(Overview, { hash: '' })
    await settle()
    await settle()
    assert.match(page.textContent, /3 of 3 complete/)
    assert.equal(marked(prefs), false)
    // One button reads the figures of the period. The live strip stands on System health.
    const seen = part => globalThis.fetch.mock.calls.filter(call => String(call.arguments[0]).includes(part)).length
    const before = ['/admin/api/overview?', 'window=1h'].map(seen)
    assert.equal(page.all(n => n.getAttribute('data-refresh') !== null).length, 1)
    await page.all(n => n.getAttribute('data-refresh') !== null)[0].click()
    await settle()
    assert.deepEqual(['/admin/api/overview?', 'window=1h'].map(seen), [before[0] + 1, 0])
    await show(past)
    assert.doesNotMatch(page.textContent, /3 of 3 complete/)
    await show(month)
    assert.match(page.textContent, /3 of 3 complete/)
    await page.render(() => null)
    // The new administrator has no browser mark. The period already has a call.
    answers.first = { answered: false, guide_open: true, preference: 'two' }
    await page.render(Overview, { hash: '' })
    await settle()
    await settle()
    assert.match(page.textContent, /2 of 3 complete/)
    await page.button('Hide guide').click()
    assert.equal(document.activeElement?.getAttribute('id'), 'overview-status')
    await page.button('Show first request guide').click()
    await settle()
    assert.match(page.textContent, /2 of 3 complete/)
    await page.button('Hide guide').click()
    answers.first = { guide_open: false, answered: true }
    await page.button('Show first request guide').click()
    await settle()
    assert.equal(document.activeElement?.getAttribute('id'), 'overview-status')
    assert.doesNotMatch(page.textContent, /Show first request guide|Make your first request/)
    await page.render(() => null)
  } finally {
    window.history = history
  }
})

test('a fresh administrator sees the configuration and price, can hide the guide, and leaves it open for others', async t => {
  const { StartupGuide } = await load('pages/setup/guide.tsx')
  const answers = firstRun(t, { providers: [{ ...working, state: 'untested', from_config: true }],
    first: { answered: false, guide_open: true, preference: 'one' }, mark: false })
  answers.priceBlocked = true
  const page = await mount(t, StartupGuide)
  await settle()
  assert.match(page.textContent, /Set up · Not tested.*Lab is set up in the configuration file.*Your spending limit requires a price/)
  assert.ok(page.tags('a').some(a => a.getAttribute('href') === '/models?show=unpriced' && a.getAttribute('aria-current') === 'step'))
  await page.button('Hide guide').click()
  const revisit = async () => {
    await page.render(() => null)
    await page.render(StartupGuide)
    await settle()
  }
  assert.equal(page.textContent, '')
  await revisit()
  assert.equal(page.textContent, '')
  answers.first = { ...answers.first, preference: 'two' }
  await revisit()
  assert.match(page.textContent, /Make your first request/)
  answers.first = { ...answers.first, answered: true, guide_open: false }
  await revisit()
  assert.equal(page.textContent, '', 'an old answer wins over stale browser progress and providers without recent traffic')
})

test('Overview never calls a configuration-only gateway empty or its untested provider healthy', async t => {
  const { StatusLine } = await load('pages/overview/cards.tsx')
  const provider = { ...working, state: 'untested', from_config: true }
  const props = (state, providers) => ({ accounts: [], flows: { alerts: [], health_verdict: {
    state, providers, provider_requests: 0, provider_failures: 0, failure_rate: 0 } } })
  const page = await mount(t, StatusLine, props('insufficient_samples', [provider]))
  assert.match(page.textContent, /No results from any provider in the last 30 days/)
  assert.doesNotMatch(page.textContent, /Too few requests|Some providers/)
  assert.equal(page.tags('a')[0].getAttribute('href'), '/status')
  await page.render(StatusLine, props('insufficient_samples', [working, provider]))
  assert.match(page.textContent, /Too few requests.*Some providers/)
  await page.render(StatusLine, props('healthy', [working, provider]))
  assert.match(page.textContent, /Tested providers are healthy.*Some providers have not been tested/)
  await page.render(StatusLine, { ...props('healthy', [working, provider]), accounts: [{ deployments: [] }],
    overview: { failure_level: 'degraded', error_rate: 0.3, from: '2026-10-01', to: '2026-10-31' } })
  assert.match(page.textContent, /30% of the requests in this period failed.*Some providers have not been tested/)
  assert.ok(page.tags('a').some(a => a.getAttribute('href').startsWith('/traces?status=failure')))
})

test('an old browser mark cannot send an administrator back to a closed guide after adding a provider', async t => {
  const { Results } = await load('pages/vendors/results.tsx')
  firstRun(t, { first: { answered: true, guide_open: false, preference: 'one' } })
  const page = await mount(t, Results, { directory, reports: [], added: true, done() {} })
  await settle()
  assert.ok(page.button('Done'))
})

test('a closed guide reads no provider or model details and an open one coalesces focus events', async t => {
  const { StartupGuide } = await load('pages/setup/guide.tsx')
  const answers = firstRun(t, { ...half, first: { guide_open: false, answered: false }, mark: false })
  const page = await mount(t, StartupGuide)
  await settle()
  assert.equal(globalThis.fetch.mock.callCount(), 1)
  assert.equal(page.textContent, '')
  await page.render(() => null)
  answers.first = { guide_open: true, answered: false }
  await page.render(StartupGuide)
  await settle()
  const focus = async () => {
    await act(async () => { window.dispatchEvent(new Event('focus')) })
    await settle()
  }
  await focus()
  const reads = globalThis.fetch.mock.callCount()
  await focus()
  assert.equal(globalThis.fetch.mock.callCount(), reads)
})

for (const [reason, href, words] of [['exchange_rate', '/settings', /needs an exchange rate/],
  ['config_price', '/status', /model price in the configuration file/]]) {
  test('the guide explains ' + reason + ' and opens its recovery page', async t => {
    const { StartupGuide } = await load('pages/setup/guide.tsx')
    const answers = firstRun(t, { providers: [{ ...working, state: 'untested' }] })
    answers.priceBlocked = true
    answers.reason = reason
    const page = await mount(t, StartupGuide)
    await settle()
    assert.match(page.textContent, words)
    assert.match(page.textContent, /Set up · Not tested.*Send a request to test it.*To do/)
    assert.doesNotMatch(page.textContent, /Failed|Cannot be checked/)
    assert.ok(page.tags('a').some(a => a.getAttribute('href') === href && a.getAttribute('aria-current') === 'step'))
  })
}

test('a configured provider has a neutral check before it has a result', async t => {
  const { StartupGuide } = await load('pages/setup/guide.tsx')
  firstRun(t, { providers: [{ ...working, state: 'untested' }] })
  const page = await mount(t, StartupGuide)
  await settle()
  assert.match(page.textContent, /1 of 3 complete/)
  const mark = page.tags('p').find(p => p.textContent === 'Set up · Not tested')
  assert.match(mark.getAttribute('class'), /text-muted-foreground/)
  assert.match(mark.tags('svg')[0].getAttribute('class'), /lucide-circle-check/)
})

test('reopening a hidden guide offers a retry after a failed read', async t => {
  const { StartupGuide } = await load('pages/setup/guide.tsx')
  const first = { guide_open: true, preference: 'one', answered: false }
  const answers = firstRun(t, { ...half, first, mark: false })
  answers.prefs.set('tollarch-first-request-hidden-one', 'yes')
  const page = await mount(t, StartupGuide, { onFinish() {} })
  await settle()
  answers.first = failure(503, 'read')
  await page.button('Show first request guide').click()
  await settle()
  assert.ok(page.by('role', 'alert'))
  answers.first = first
  await page.button('Try again').click()
  await settle()
  assert.match(page.textContent, /2 of 3 complete/)
})

test('a hidden guide checks once before offering to reopen', async t => {
  const { StartupGuide } = await load('pages/setup/guide.tsx')
  const { SessionContext, useSessionReads } = await load('lib/portal.ts')
  const me = { principal: { user: 'one' }, guide_preference: 'one' }
  const answers = firstRun(t, { ...half, first: { guide_open: true, preference: 'one', answered: false }, mark: false, other: r => r.path === '/portal/api/session' ? me : assert.fail(r.path) })
  answers.prefs.set('tollarch-first-request-hidden-one', 'yes')
  const page = await mount(t, () => h(SessionContext.Provider, { value: useSessionReads(me) }, h(StartupGuide, { onFinish() {} })))
  await settle()
  await act(async () => { window.dispatchEvent(new Event('focus')) })
  const reads = globalThis.fetch.mock.calls.map(c => new URL(c.arguments[0])).filter(u => u.pathname !== '/portal/api/session')
  assert.deepEqual(reads.map(u => u.pathname + u.search), ['/admin/api/first-request?guide=1'])
  assert.match(page.button('Show first request guide').getAttribute('class'), /(^|\s)self-start(\s|$)/)
  await page.button('Show first request guide').click()
  await settle()
  assert.match(page.textContent, /2 of 3 complete/)
})

for (const [state, first] of [['closed', { guide_open: false, answered: true }], ['unavailable', failure(503, 'read')]]) {
  test('a hidden guide offers no button when ' + state, async t => {
    const { StartupGuide } = await load('pages/setup/guide.tsx')
    const { SessionContext, useSessionReads } = await load('lib/portal.ts')
    const me = { principal: { user: 'one' }, guide_preference: 'one' }
    const answers = firstRun(t, { first, mark: false })
    answers.prefs.set('tollarch-first-request-hidden-one', 'yes')
    const page = await mount(t, () => h(SessionContext.Provider, { value: useSessionReads(me) }, h(StartupGuide, { onFinish() {} })))
    await settle()
    assert.equal(page.textContent, '')
    assert.equal(globalThis.fetch.mock.callCount(), 1)
  })
}

test('a second focus queues just one guide refresh and leaving cancels it', async t => {
  const { StartupGuide } = await load('pages/setup/guide.tsx')
  const answers = firstRun(t, half)
  const page = await mount(t, StartupGuide)
  await settle()
  t.mock.timers.enable({ apis: ['Date'], now: 100000 })
  const timers = new Map()
  let id = 0
  window.setTimeout = (fn, delay) => { timers.set(++id, { fn, delay }); return id }
  window.clearTimeout = key => timers.delete(key)
  const focus = async () => {
    await act(async () => { window.dispatchEvent(new Event('focus')) })
    await settle()
  }
  await focus()
  t.mock.timers.tick(5000)
  await focus()
  await focus()
  assert.equal(timers.size, 1)
  const [timer] = timers.values()
  assert.equal(timer.delay, 25000)
  timers.clear()
  t.mock.timers.tick(25000)
  answers.first = { guide_open: false, answered: true }
  await act(async () => timer.fn())
  await settle()
  assert.match(page.textContent, /3 of 3 complete/)
  await page.render(() => null)
  answers.first = { guide_open: true, answered: false }
  await page.render(StartupGuide)
  await settle()
  await focus()
  await focus()
  assert.equal(timers.size, 1)
  await page.render(() => null)
  assert.equal(timers.size, 0)
})

for (const groups of [false, true]) test('#676 a failed read of ' + (groups ? 'groups' : 'providers') + ' keeps the new provider', async t => {
  const { page, server, calls } = await providerPage(t, assert.fail, '/vendors/new')
  const name = page.tags('input').find(i => i.value === 'Lab 1')
  const base = page.tags('input').find(i => i.type === 'url')
  const key = page.by('id', 'provider-key')
  await name.input('My lab')
  await base.input('https://lab1.invalid/v2')
  await key.input('SECRET_MARKER')
  await pick(page)
  if (groups) {
    server.groupsDown = true
    await act(async () => server.reloadGroups())
  } else {
    server.down = true
    await page.by('aria-label', 'Refresh').click()
  }
  await settle()
  assert.match(page.textContent, groups ? /groups-down/ : /reads-down/)
  assert.equal(page.by('data-chip', 'suggestion').disabled, true)
  assert.ok(page.by('data-testid', 'vendor-submit')?.disabled)
  await page.tags('form')[0].emit('submit')
  const check = () => {
    assert.ok(key.isConnected && name.isConnected && base.isConnected)
    assert.deepEqual([name.value, base.value, key.value], ['My lab', 'https://lab1.invalid/v2', 'SECRET_MARKER'])
    assert.ok(page.by('data-model-id', 'suggestion').tags('input')[0].checked)
    assert.doesNotMatch(page.textContent + window.location.href + JSON.stringify(calls), /SECRET_MARKER/)
    assert.ok(calls.every(c => c.method === 'GET'))
  }
  check()
  server.down = server.groupsDown = false
  await page.button('Try again').click()
  await settle()
  check()
  assert.equal(page.by('data-testid', 'vendor-submit').disabled, false)
})

test('#676 selected models survive refresh failure and retry', async t => {
  const { page, server } = await providerPage(t, assert.fail)
  await page.by('data-testid', 'vendor-add-models').click()
  await pick(page)
  server.down = true
  await page.by('aria-label', 'Refresh').click()
  await settle()
  assert.match(page.textContent, /reads-down/)
  assert.ok(page.button('Test and add')?.disabled)
  assert.ok(page.by('data-model-id', 'suggestion').tags('input')[0].checked)
  server.down = false
  await page.button('Try again').click()
  await settle()
  assert.ok(page.by('data-model-id', 'suggestion').tags('input')[0].checked)
  assert.equal(page.button('Test and add').disabled, false)
})

test('#676 retry keeps the provider edit revision and the key on conflict', async t => {
  const { page, server, calls } = await providerPage(t, () => failure(409, 'save-conflict'), '/vendors/lab?edit=1')
  const key = page.by('id', 'provider-key')
  const name = page.tags('input').find(i => i.value === account.name)
  await name.input('My edit')
  await key.input('DRAFT_MARKER')
  server.down = true
  await act(async () => server.reloadAccounts())
  assert.match(page.textContent, /reads-down/)
  server.down = false
  server.account = { ...account, revision: 18, name: 'Other tab' }
  await page.by('data-sheet', '').button('Try again').click()
  await key.closest('form').emit('submit')
  const write = calls.find(c => c.method === 'PUT')
  assert.equal(write.body.revision, 17)
  assert.equal(write.body.name, 'My edit')
  assert.match(page.textContent, /save-conflict/)
  assert.ok(key.isConnected && name.isConnected)
  assert.equal(key.value, 'DRAFT_MARKER')
  assert.equal(name.value, 'My edit')
  assert.match(page.by('data-latest', '').textContent, /Other tab/)
  await page.by('data-keep-draft', '').click()
  assert.equal(key.value, 'DRAFT_MARKER')
  await key.closest('form').emit('submit')
  const second = calls.filter(c => c.method === 'PUT')[1]
  assert.equal(second.body.revision, 18)
  assert.equal(second.body.name, 'My edit')
  assert.equal(second.body.api_key, 'DRAFT_MARKER')
})

test('#676 a locked provider ignores smart paste', async t => {
  const { page, server } = await providerPage(t, assert.fail, '/vendors/new')
  const key = page.by('id', 'provider-key')
  const base = page.tags('input').find(i => i.type === 'url')
  await key.input('ORIGINAL')
  server.down = true
  await page.by('aria-label', 'Refresh').click()
  await key.emit('paste', { clipboardData: { getData: () => 'OPENAI_API_KEY=OTHER\nOPENAI_BASE_URL=https://lab2.invalid/v1' } })
  assert.equal(key.value, 'ORIGINAL')
  assert.equal(base.value, 'https://lab1.invalid/v1')
})

test('#676 refreshed group defaults apply only until edited', async t => {
  const { page, server } = await providerPage(t, assert.fail, '/vendors/new')
  const change = async defaults => {
    server.groups = { groups: [{ name: 'ops' }, { name: 'research' }], default_groups: defaults }
    await act(async () => server.reloadGroups())
  }
  await change(['ops'])
  const checked = () => page.tags('input').filter(i => i.name === 'groups' && i.checked).map(i => i.value)
  assert.deepEqual(checked(), ['ops'])
  await page.by('data-group-remove', 'ops').click()
  await change(['research'])
  assert.deepEqual(checked(), [])
})

test('#676 adding models locks groups on failure and keeps the reviewed revision', async t => {
  const { page, server, calls } = await providerPage(t, () => failure(409, 'publish-conflict'))
  await page.by('data-testid', 'vendor-add-models').click()
  await pick(page)
  server.down = true
  await page.by('aria-label', 'Refresh').click()
  const trigger = () => page.by('data-testid', 'vendor-scope').by('data-group-picker-trigger', '')
  assert.ok(trigger().disabled)
  server.down = false
  server.account = { ...account, revision: 18, default_groups: ['research'] }
  await page.button('Try again').click()
  await page.button('Test and add').click()
  assert.equal(calls.find(c => c.path.endsWith('/publish')).body.revision, 17)
  assert.match(page.textContent, /publish-conflict/)
  assert.ok(page.by('data-model-id', 'suggestion').tags('input')[0].checked)
  await page.by('data-keep-draft', '').click()
  await page.button('Test and add').click()
  assert.equal(calls.filter(c => c.path.endsWith('/publish'))[1].body.revision, 18)
})

// Exercise the handler as well as the disabled control that normally protects it.
const invokeLocked = button => act(async () => {
  const props = Object.keys(button).find(k => k.startsWith('__reactProps'))
  await button[props].onClick()
})

test('#676 locked fields cannot discover or publish models', async t => {
  const { page, server, calls } = await providerPage(t, assert.fail, '/vendors/new')
  await page.by('id', 'provider-key').input('MARKER')
  server.groupsDown = true
  await act(async () => server.reloadGroups())
  assert.ok(page.by('id', 'provider-key').closest('fieldset').disabled)
  await invokeLocked(page.by('data-testid', 'vendor-discover'))
  assert.ok(calls.every(c => c.method === 'GET'))
})

test('#676 locked selection cannot publish even from the handler', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const { DraftContext } = await load('lib/drafts.ts')
  const calls = detailNetwork(t, () => failure(409, 'unexpected'))
  function Detail({ error }) {
    return h(DraftContext.Provider, { value: { hold: () => () => {}, error, retry() {} } }, h(AccountDetail, { ...detail, account }))
  }
  const page = await mount(t, Detail)
  await page.by('data-testid', 'vendor-add-models').click()
  await pick(page)
  await page.render(Detail, { error: new Error() })
  await invokeLocked(page.button('Test and add'))
  assert.ok(!calls.some(c => c.path.endsWith('/publish')))
})

test('#676 a price saved on this page moves the model selection forward', async t => {
  const { page, calls } = await providerPage(t, ({ path }, server) => {
    if (path === '/admin/api/suppliers') {
      server.account = { ...account, revision: 18 }
      return { ok: true }
    }
    return failure(409, 'publish')
  })
  await page.by('data-testid', 'vendor-add-models').click()
  await pick(page)
  await page.by('data-tab', 'saved').click()
  await page.by('data-testid', 'vendor-price').click()
  for (const name of ['input', 'output']) await priceField(page, name).input('9')
  await priceForm(page).emit('submit')
  await settle()
  await page.by('data-testid', 'vendor-add-models').click()
  await page.button('Test and add').click()
  assert.equal(calls.find(c => c.path.endsWith('/publish')).body.revision, 18)
})

for (const edit of [true, false]) test('#676 a conflict reads the latest provider for ' + (edit ? 'edits' : 'selected models'), async t => {
  const { page } = await providerPage(t, (_, server) => {
    server.account = { ...account, revision: 18, name: 'Other office' }
    return failure(409, 'conflict')
  }, edit ? '/vendors/lab?edit=1' : '/vendors/lab')
  if (edit) {
    const key = page.by('id', 'provider-key')
    await key.input('DRAFT_MARKER')
    await key.closest('form').emit('submit')
  } else {
    await page.by('data-testid', 'vendor-add-models').click()
    await pick(page)
    await page.button('Test and add').click()
  }
  await settle()
  assert.doesNotMatch(page.textContent, /Refresh and check the latest values/)
  assert.match(page.by('data-latest', '').textContent, /Other office/)
})

test('#676 keep merges provider prices and public settings field by field', async t => {
  const { AccountEditor } = await load('pages/vendors/editor.tsx')
  const calls = network(t, r => r.method === 'GET' ? { groups: [], default_groups: [] } : failure(409, 'conflict'))
  const original = { ...account, rate_card: card(3, 15), cost_factor_bps: 15000 }
  const props = { accounts: [original], account: original, groupNames: new Map([['product', 'Product team']]),
    directory: { ...directory, proxy_profiles: ['system', 'direct', 'proxy-secret'], proxy_labels: { 'proxy-secret': 'West office' } } }
  const page = await mount(t, AccountEditor, props)
  const field = name => page.tags('input').find(i => i.name === name)
  const submit = () => page.tags('form')[0].emit('submit')
  await field('output_microdollars_per_1m').input('20')
  await field('weight').input('8')
  await field('auto').click()
  await field('cost_factor').input('1.8')
  await field('preferred_currency').input('CNY')
  await submit()
  const latest = { ...original, revision: 18, rate_card: card(7, 15), name: 'Other office', proxy: 'proxy-secret',
    default_groups: ['product'], base_url: 'https://lab0.invalid/v2' }
  await page.render(AccountEditor, { ...props, account: latest })
  const changes = page.by('data-latest', '').textContent
  assert.match(changes, /7 USD/)
  assert.match(changes, /Product team/)
  assert.match(changes, /West office/)
  assert.doesNotMatch(changes, /proxy-secret/)
  await page.by('data-keep-draft', '').click()
  await submit()
  const body = calls.filter(r => r.method === 'PUT')[1].body
  assert.deepEqual(body.rate_card, card(7, 20))
  assert.equal(body.name, latest.name)
  assert.equal(body.weight, 8)
  assert.equal(body.auto_sync, false)
  assert.equal(body.cost_factor_bps, 18000)
  assert.equal(body.preferred_currency, 'CNY')
  assert.equal(body.proxy, latest.proxy)
  assert.equal(body.base_url, latest.base_url)
})

test('#676 a replacement key stays at the reviewed destination', async t => {
  const { page, calls } = await providerPage(t, (_, server) => {
    server.account = { ...account, revision: 18, base_url: 'https://other.invalid/v1', proxy: 'system' }
    return failure(409, 'conflict')
  }, '/vendors/lab?edit=1')
  const key = page.by('id', 'provider-key')
  await key.input('DUMMY')
  const submit = () => key.closest('form').emit('submit')
  await submit()
  await page.by('data-keep-draft', '').click()
  await submit()
  assert.match(page.by('data-testid', 'vendor-confirm-panel').textContent, /replace the latest provider settings/)
  await submit()
  const body = calls.filter(r => r.method === 'PUT')[1].body
  assert.equal(body.base_url, account.base_url)
  assert.equal(body.proxy, account.proxy)
  assert.equal(body.api_key, 'DUMMY')
})

for (const submit of [false, true]) test('#676 a deleted provider leaves a readable draft, submit=' + submit, async t => {
  const { page, server } = await providerPage(t, () => failure(404, 'missing'), '/vendors/lab?edit=1')
  const key = page.by('id', 'provider-key')
  await key.input('DUMMY')
  server.deleted = true
  if (submit) await key.closest('form').emit('submit')
  else await act(async () => server.reloadAccounts())
  assert.match(page.textContent, /provider was removed/)
  assert.ok(key.isConnected && key.value === 'DUMMY')
  assert.ok(page.by('data-testid', 'vendor-submit').disabled)
})

test('#676 a slot name collision allows another selection', async t => {
  const { page } = await providerPage(t, () => rejection('slot', { message: 'channel conflict: model "suggestion" conflicts with a model slot' }, 409))
  await page.by('data-testid', 'vendor-add-models').click()
  await pick(page)
  await page.button('Test and add').click()
  assert.match(page.textContent, /model name is taken/)
  assert.doesNotMatch(page.textContent, /Someone saved/)
  await page.by('data-chip', 'suggestion').click()
  assert.doesNotMatch(page.textContent, /model name is taken/)
})

for (const action of ['remove', 'official', 'edit', 'price']) for (const changed of [false, true])
test('#676 selected models after ' + action + ', external change=' + changed, async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, r => r.method === 'GET' ? { slots: [] } : r.path.endsWith('/publish') ? failure(409, 'publish') : { ok: true })
  const props = { ...detail, account, directory: { ...directory, suppliers: action !== 'official' ? [] : [{
    model: 'model', connection_id: 'lab', upstream_model: 'lab/model', status: 'untested', test_requests: 1, unpriced: true,
    formats: account.deployments.map(d => ({ route_id: d.id, status: 'untested', enabled: true, protocol: d.protocol })),
    official_offers: [{ model: 'model', list: { id: 'demo', name: 'Demo' }, price: { currency: 'USD', input: 1, output: 2 } }],
  }] } }
  const page = await mount(t, AccountDetail, props)
  await page.by('data-testid', 'vendor-add-models').click()
  await pick(page)
  const base = changed ? { ...account, revision: 18, default_groups: ['product'] } : account
  if (changed) await page.render(AccountDetail, { ...props, account: base })
  await page.by('data-tab', 'saved').click()
  if (action === 'remove') {
    await page.by('data-testid', 'vendor-remove').click()
    await settle()
    await page.by('data-testid', 'vendor-remove-confirm').click()
  } else if (action === 'official') {
    await page.by('data-official-open', '').click()
    await page.by('data-official-prices', '').all(n => n.type === 'checkbox')[0].click()
    await page.by('data-official-apply', '').click()
  } else if (action === 'price') {
    await page.by('data-testid', 'vendor-price').click()
    for (const name of ['input', 'output']) await priceField(page, name).input('9')
    await priceForm(page).emit('submit')
  }
  await settle()
  const saved = { ...base, revision: base.revision + 1 }
  await page.render(AccountDetail, { ...props, account: saved, edited: action === 'edit' ? saved : undefined })
  await page.by('data-testid', 'vendor-add-models').click()
  await page.button('Test and add').click()
  assert.equal(calls.find(c => c.path.endsWith('/publish')).body.revision, changed ? 17 : 18)
  if (changed) assert.match(page.by('data-latest', '').textContent, /Product/)
})

test('#676 another administrator added the model with a draft price', async t => {
  const { page } = await providerPage(t, (_, server) => {
    server.account = { ...account, revision: 18, deployments: [{ ...route, upstream_model: 'suggestion' }] }
    return failure(409, 'conflict')
  })
  await page.by('data-testid', 'vendor-add-models').click()
  await pick(page)
  const row = page.by('data-model-id', 'suggestion')
  await row.by('data-testid', 'vendor-price').click()
  for (const name of ['input', 'output']) await row.all(n => n.name === name)[0].input('8')
  await row.by('data-testid', 'vendor-save-price').click()
  await page.button('Test and add').click()
  await page.by('data-keep-draft', '').click()
  await page.button('Test and add').click()
  assert.match(page.textContent, /already on this provider/)
  await page.by('data-chip', 'suggestion').click()
  assert.doesNotMatch(page.textContent, /already on this provider/)
})

test('#676 saving in the side panel advances the model selection', async t => {
  globalThis.PopStateEvent = class extends Event {}
  t.after(() => { delete globalThis.PopStateEvent })
  const { page, calls } = await providerPage(t, (r, server) => {
    if (r.method === 'PUT') return server.account = { ...account, name: 'East', revision: 18 }
    return failure(409, 'publish')
  })
  require('./portal-react.cjs').panelHistory(window, '/vendors/lab')
  await page.by('data-testid', 'vendor-add-models').click()
  await pick(page)
  await page.by('data-testid', 'vendor-edit').click()
  await page.tags('input').find(i => i.value === account.name).input('East')
  await page.by('id', 'provider-key').closest('form').emit('submit')
  await page.button('Done').click()
  await settle()
  await page.button('Test and add').click()
  assert.equal(calls.find(r => r.path.endsWith('/publish')).body.revision, 18)
})

test('#676 keep retains a custom provider ID, icon and adopts the latest environment setting', async t => {
  const { AccountEditor } = await load('pages/vendors/editor.tsx')
  const calls = network(t, r => r.method === 'GET' ? { groups: [], default_groups: [] } : failure(409, 'conflict'))
  const original = { ...account, provider: 'custom', has_secret: false }
  const props = { accounts: [original], account: original, directory }
  const page = await mount(t, AccountEditor, props)
  const submit = () => page.tags('form')[0].emit('submit')
  await page.tags('input').find(i => i.name === 'provider').input('my-provider')
  await page.by('data-account-icon', 'true').tags('button').find(b => b.getAttribute('aria-pressed') === 'false').click()
  await submit()
  await submit()
  await page.render(AccountEditor, { ...props, account: { ...original, credential_env: 'TOLLARCH_CHANNEL_KEY_LAB', revision: 18 } })
  await page.by('data-keep-draft', '').click()
  await submit()
  await submit()
  const body = calls.filter(r => r.method === 'PUT')[1].body
  assert.equal(body.provider, 'my-provider')
  assert.ok(body.icon)
  assert.equal(body.icon, calls.find(r => r.method === 'PUT').body.icon)
  assert.equal(body.credential_env, 'TOLLARCH_CHANNEL_KEY_LAB')
})

test('#676 keep adopts an untouched provider preset and billing mode', async t => {
  const { page, calls } = await providerPage(t, (_, server) => {
    server.account = { ...account, revision: 18, provider: 'lab1', billing_mode: 'subscription_quota' }
    return failure(409, 'conflict')
  }, '/vendors/lab?edit=1')
  const submit = () => page.by('id', 'provider-key').closest('form').emit('submit')
  await page.tags('input').find(i => i.value === account.name).input('Mine')
  await submit()
  await page.by('data-keep-draft', '').click()
  await submit()
  const body = calls.filter(c => c.method === 'PUT')[1].body
  assert.equal(body.name, 'Mine')
  assert.equal(body.provider, 'lab1')
  assert.equal(body.billing_mode, 'subscription_quota')
})

for (const [from, to, rate] of [['USD', 'CNY'], ['CNY', 'USD'], ['USD', 'CNY', 0.14]]) {
  test('#676 currency change ' + from + ' to ' + to + ', rate=' + rate, async t => {
    const { setDisplayCurrency } = await load('lib/currency.ts')
    setDisplayCurrency({ display: 'USD', rates: rate ? { CNY: rate } : {} })
    t.after(() => setDisplayCurrency(undefined))
    const { AccountEditor } = await load('pages/vendors/editor.tsx')
    const calls = network(t, r => r.method === 'GET' ? { groups: [], default_groups: [] } : failure(409, 'conflict'))
    const original = { ...account, rate_card: { ...card(3, 15), currency: from } }
    const props = { accounts: [original], account: original, directory }
    const page = await mount(t, AccountEditor, props)
    const field = name => page.tags('input').find(i => i.name === name + '_microdollars_per_1m')
    const submit = () => page.tags('form')[0].emit('submit')
    await field('output').input('20')
    await submit()
    await page.render(AccountEditor, { ...props, account: { ...original, revision: 18, rate_card: { ...card(20, 100), currency: to } } })
    await page.by('data-keep-draft', '').click()
    assert.equal(field('input').value, rate ? '2.8' : '20')
    assert.equal(field('output').value, rate ? '20' : '100')
    if (!rate) assert.match(page.textContent, /Enter your prices again/)
    await submit()
    assert.deepEqual(calls.filter(c => c.method === 'PUT')[1].body.rate_card, rate ? card(2.8, 20) : undefined)
  })
}

test('#676 two route saves before the next read advance the selection twice', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx')
  const calls = detailNetwork(t, r => r.method === 'GET' ? { slots: [] } : r.path.endsWith('/publish') ? failure(409, 'publish') : { ok: true })
  const page = await mount(t, AccountDetail, { ...detail, account })
  await page.by('data-testid', 'vendor-add-models').click()
  await pick(page)
  await page.by('data-tab', 'saved').click()
  await page.by('data-testid', 'vendor-price').click()
  for (const name of ['input', 'output']) await priceField(page, name).input('9')
  await priceForm(page).emit('submit')
  await settle()
  await page.by('data-testid', 'vendor-remove').click()
  await settle()
  await page.by('data-testid', 'vendor-remove-confirm').click()
  await settle()
  assert.equal(calls.filter(r => r.method !== 'GET').length, 2)
  await page.render(AccountDetail, { ...detail, account: { ...account, revision: 19 } })
  await page.by('data-testid', 'vendor-add-models').click()
  await page.button('Test and add').click()
  assert.equal(calls.find(c => c.path.endsWith('/publish')).body.revision, 19)
})

test('select current excludes earlier models even when expanded', async t => {
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  let picked
  const page = await mount(t, CatalogPicker, { snapshot: [{ id: 'lab-1' }, { id: 'lab-2' }], base: '',
    selected: [], prices: new Map(), change(ids) { picked = ids }, setPrices() {} })
  await page.by('aria-label', 'Earlier models (1)').click()
  await page.button('Select all current (1)').click()
  assert.deepEqual(picked, ['lab-2'])
})

test('select current leaves out an earlier model that was picked and cleared', async t => {
  const { CatalogPicker } = await load('pages/vendors/catalog.tsx')
  let picked
  const props = { snapshot: ['lab-1', 'lab-2', 'lab-3'].map(id => ({ id })), base: '', prices: new Map(), change(ids) { picked = ids }, setPrices() {} }
  const page = await mount(t, CatalogPicker, { ...props, selected: ['lab-2'] })
  await page.by('aria-label', 'Earlier models (1)').click()
  await page.render(CatalogPicker, { ...props, selected: [] })
  assert.ok(page.by('data-model-id', 'lab-2'), 'the row stays in place')
  await page.button('Select all current (1)').click()
  assert.deepEqual(picked, ['lab-3'])
})
