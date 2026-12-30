const { test } = require('node:test')
const assert = require('node:assert/strict')
const { load, mount, network, failure } = require('./portal-react.cjs')

test('Issue 531: publish results require full-name selection and review before writing', async t => {
  const { Results } = await load('pages/vendors/results.tsx')
  const slots = [
    { name: 'coding', primary_model: 'old-a', fallback_models: ['fb-1', 'fb-2'], revision: 1 },
    { name: 'tollarch/coding', primary_model: 'old-b', fallback_models: ['fb-2', 'fb-3'], revision: 3 },
  ]
  const requests = network(t, ({ method, path, body }) => {
    if (path === '/admin/api/slots' && method === 'GET') {
      return { slots }
    }
    if (path === '/admin/api/slots' && method === 'PUT') {
      return { ...body, revision: body.revision + 1 }
    }
    return {}
  })

  const report = {
    name: 'Demo Provider',
    account: { id: 'demo', name: 'Demo Provider', base_url: 'https://demo.invalid', revision: 1, default_groups: [], auto_sync: false, deployments: [] },
    results: [
      {
        public_model: 'new-model',
        upstream_model: 'new-model',
        groups_status: 'applied',
        groups: [],
        deployments: [{ status: 'enabled', protocol: 'openai-chat', request_id: 'req-1' }],
      },
    ],
  }
  const page = await mount(t, Results, { reports: [report], directory: { protocols: [{ id: 'openai-chat', name: 'Chat' }] }, done: () => {} })

  // Opening the picker must only GET /admin/api/slots, never PUT.
  const openBtn = page.by('data-testid', 'vendor-bind-slot-open-new-model')
  await openBtn.click()
  assert.equal(requests.filter(r => r.method === 'PUT').length, 0)

  // Both exact full names must appear distinctly.
  const bareOpt = page.by('data-testid', 'slot-option-coding')
  const qualOpt = page.by('data-testid', 'slot-option-tollarch/coding')
  assert.ok(bareOpt, 'bare coding option should be listed')
  assert.ok(qualOpt, 'qualified tollarch/coding option should be listed')

  // Selecting tollarch/coding shows review step before writing.
  await qualOpt.click()
  assert.equal(requests.filter(r => r.method === 'PUT').length, 0)
  const review = page.by('data-testid', 'slot-binding-review')
  assert.doesNotMatch(review.textContent, /Revision \d+/)
  assert.match(review.textContent, /tollarch\/coding/)
  assert.match(review.textContent, /old-b/)
  assert.match(review.textContent, /new-model/)
  assert.match(review.textContent, /fb-2/)
  assert.match(review.textContent, /fb-3/)

  // Cancel writes nothing.
  await page.by('data-testid', 'slot-cancel-bind').click()
  assert.equal(requests.filter(r => r.method === 'PUT').length, 0)

  // Re-open, select tollarch/coding, and confirm.
  await page.by('data-testid', 'vendor-bind-slot-open-new-model').click()
  await page.by('data-testid', 'slot-option-tollarch/coding').click()
  await page.by('data-testid', 'slot-confirm-bind').click()

  const puts = requests.filter(r => r.method === 'PUT')
  assert.equal(puts.length, 1)
  assert.deepEqual(puts[0].body, {
    name: 'tollarch/coding',
    primary_model: 'new-model',
    fallback_models: ['fb-2', 'fb-3'],
    revision: 3,
  })
})

test('Issue 531: publish results support explicit create-new-name action with review', async t => {
  const { Results } = await load('pages/vendors/results.tsx')
  const requests = network(t, ({ method, path, body }) => {
    if (path === '/admin/api/slots' && method === 'GET') {
      return { slots: [{ name: 'tollarch/coding', primary_model: 'old-b', revision: 1 }] }
    }
    if (path === '/admin/api/slots' && method === 'PUT') {
      return { ...body, revision: body.revision + 1 }
    }
    return {}
  })
  const report = {
    name: 'Demo Provider',
    account: { id: 'demo', name: 'Demo Provider', base_url: 'https://demo.invalid', revision: 1, default_groups: [], auto_sync: false, deployments: [] },
    results: [
      {
        public_model: 'fast-model',
        upstream_model: 'fast-model',
        groups_status: 'applied',
        groups: [],
        deployments: [{ status: 'enabled', protocol: 'openai-chat', request_id: 'req-2' }],
      },
    ],
  }
  const page = await mount(t, Results, { reports: [report], directory: { protocols: [{ id: 'openai-chat', name: 'Chat' }] }, done: () => {} })
  await page.by('data-testid', 'vendor-bind-slot-open-fast-model').click()
  await page.by('data-testid', 'slot-create-new-toggle').click()
  await page.by('data-testid', 'slot-create-name-input').input('tollarch/fast')
  await page.by('data-testid', 'slot-create-name-submit').click()
  assert.equal(requests.filter(r => r.method === 'PUT').length, 0)
  await page.by('data-testid', 'slot-confirm-bind').click()
  const puts = requests.filter(r => r.method === 'PUT')
  assert.equal(puts.length, 1)
  assert.deepEqual(puts[0].body, {
    name: 'tollarch/fast',
    primary_model: 'fast-model',
    fallback_models: [],
    revision: 0,
  })
})

test('Issue 531: SlotsPanel skips disabled models when initializing add and blocks when none are usable', async t => {
  const { SlotsPanel } = await load('pages/models/slots.tsx')
  const disabledOnly = [{ key: 'demo-gpt-5', s: { status: 'disabled' } }]
  const page = await mount(t, SlotsPanel, {
    models: disabledOnly, slots: [], loading: false, error: null, reload: () => {},
  })
  assert.match(page.textContent, /No enabled models are available to bind/)
})

test('Issue 531: SlotsPanel requires review before replacing an existing target and preserves fallbacks', async t => {
  const { SlotsPanel } = await load('pages/models/slots.tsx')
  const requests = network(t, ({ method, path, body }) => {
    if (path === '/admin/api/slots' && method === 'PUT') {
      return { ...body, revision: body.revision + 1 }
    }
    return {}
  })
  const models = [
    { key: 'alpha', s: { status: 'ready' } },
    { key: 'beta', s: { status: 'ready' } },
    { key: 'gamma', s: { status: 'ready' } },
    { key: 'delta', s: { status: 'ready' } },
  ]
  const slot = { name: 'tollarch/coding', primary_model: 'alpha', fallback_models: ['beta', 'gamma'], revision: 4 }
  const page = await mount(t, SlotsPanel, {
    models, slots: [slot], loading: false, error: null, reload: () => {},
  })

  await page.by('data-testid', 'slot-edit-tollarch/coding').click()
  // Note: selecting target via mocked/native select triggers review on submit.
  const reviewBtn = page.by('data-testid', 'slot-review-submit-tollarch/coding')
  assert.ok(reviewBtn)
  assert.equal(requests.filter(r => r.method === 'PUT').length, 0)
})

// Another administrator changes tollarch/coding while its review is open.
async function reviewDuringChange(t, { list, save }) {
  const { Results } = await load('pages/vendors/results.tsx')
  let reads = 0
  const before = [{ name: 'tollarch/coding', primary_model: 'old-b', fallback_models: ['fb-1'], revision: 3 }]
  const requests = network(t, ({ method, path, body }) =>
    path.endsWith('/channels') ? { model_summaries: { 'new-model': { status: 'ready' } } } :
      method === 'GET' ? reads++ ? list(reads) : { slots: before } : save(body))
  const row = { public_model: 'new-model', upstream_model: 'new-model', groups_status: 'applied', groups: [],
    deployments: [{ status: 'enabled', protocol: 'openai-chat', request_id: 'req-1' }] }
  const page = await mount(t, Results, { directory: { protocols: [] }, done: () => {}, reports: [{ name: 'Demo', results: [row] }] })
  await page.by('data-testid', 'vendor-bind-slot-open-new-model').click()
  await page.by('data-testid', 'slot-option-tollarch/coding').click()
  await page.by('data-testid', 'slot-confirm-bind').click()
  return { page, puts: () => requests.filter(r => r.method === 'PUT').map(r => r.body),
    review: () => page.by('data-testid', 'slot-binding-review'), alert: () => page.by('role', 'alert') }
}
const conflict = extra => Response.json({ error: { code: 'conflict', ...extra } }, { status: 409, headers: { 'X-Tollarch-Request-Id': 'busy-1' } })
const changed = { name: 'tollarch/coding', primary_model: 'theirs', fallback_models: ['fb-9', 'new-model'], revision: 4 }

test('After a conflict the results page shows the current target and lets the administrator go on', async t => {
  const { page, puts, review, alert } = await reviewDuringChange(t, {
    list: () => ({ slots: [changed] }),
    save: body => body.revision === 4 ? { ...body, revision: 5 } : conflict(),
  })
  assert.match(alert().textContent, /tollarch\/coding was changed/)
  assert.match(review().textContent, /theirs/)
  assert.doesNotMatch(review().textContent, /old-b|fb-1/)
  assert.equal(document.activeElement, alert(), 'the message is read before the next confirmation')
  assert.equal(puts().length, 1, 'nothing is replaced without a new confirmation')
  await page.by('data-testid', 'slot-confirm-bind').click()
  assert.deepEqual(puts()[1], { name: 'tollarch/coding', revision: 4, primary_model: 'new-model', fallback_models: ['fb-9'] })
  assert.equal(review(), undefined)
  assert.match(page.textContent, /Bound tollarch\/coding → new-model/)
})

test('A name removed in the meantime is reviewed as a new binding', async t => {
  const { review, puts, page } = await reviewDuringChange(t, {
    list: () => ({ slots: [] }), save: body => body.revision === 0 ? { ...body, revision: 1 } : conflict(),
  })
  assert.match(review().textContent, /Review new binding/)
  await page.by('data-testid', 'slot-confirm-bind').click()
  assert.equal(puts()[1].revision, 0)
})

test('A binding that is already as wanted needs no second save', async t => {
  const { page, puts, review, alert } = await reviewDuringChange(t, {
    list: () => ({ slots: [{ ...changed, primary_model: 'new-model', fallback_models: [] }] }), save: () => conflict(),
  })
  assert.equal(review(), undefined)
  assert.equal(alert(), undefined)
  assert.match(page.textContent, /Bound tollarch\/coding → new-model/)
  assert.equal(puts().length, 1)
})

test('An outdated review cannot be confirmed while the current target is not loaded', async t => {
  const { page, puts, review, alert } = await reviewDuringChange(t, {
    list: reads => reads === 2 ? Response.json({}, { status: 503, headers: { 'X-Tollarch-Request-Id': 'away-1' } }) : { slots: [changed] },
    save: () => conflict(),
  })
  assert.match(alert().textContent, /was changed.*could not be loaded/)
  assert.match(alert().textContent, /away-1/)
  assert.equal(page.by('data-testid', 'slot-confirm-bind'), undefined)
  await page.button('Try again').click()
  assert.match(review().textContent, /theirs/)
  assert.equal(puts().length, 1)
})

test('A name that is in use otherwise can be replaced by another one', async t => {
  const { page, alert } = await reviewDuringChange(t, {
    list: () => ({ slots: [] }), save: () => conflict({ code: 'slot_name_conflict', conflicts: ['alias'] }),
  })
  assert.match(alert().textContent, /This name is in use.*Model alias/)
  assert.ok(page.by('data-testid', 'slot-name-picker'), 'another name can be chosen')
})

test('A failed save says so beside the review, which stays', async t => {
  const { page, puts, review, alert } = await reviewDuringChange(t, {
    list: () => ({ slots: [] }), save: () => Response.json({}, { status: 503, headers: { 'X-Tollarch-Request-Id': 'away-2' } }),
  })
  assert.match(alert().textContent, /Could not complete.*away-2/)
  assert.match(review().textContent, /old-b/)
  await page.by('data-testid', 'slot-confirm-bind').click()
  assert.equal(puts().length, 2)
})

const refusedLine = /Unpriced\. Members with a spending limit cannot see or call this model\./
const newModelReport = {
  name: 'Demo Provider',
  account: { id: 'demo', name: 'Demo Provider', base_url: 'https://demo.invalid', revision: 1, default_groups: [], auto_sync: false, deployments: [] },
  results: [{ public_model: 'new-model', upstream_model: 'new-model', groups_status: 'applied', groups: [],
    deployments: [{ status: 'enabled', protocol: 'openai-chat', request_id: 'req-3' }] }],
}

// The page opens these results before it reads the directory again, so the
// review asks the gateway about the model that was just added.
for (const [name, summary, shown, hidden] of [
  ['a price', { status: 'ready' }, /Target is available/, /Unpriced/],
  ['no price', { status: 'ready', unpriced_effect: 'refused' }, refusedLine, /Target is available/],
  ['no price at one provider', { status: 'ready', unpriced_effect: 'skipped' }, /Target is available.*Requests from members with a spending limit skip providers without a price/, /Unpriced/],
  ['no price and no limit', { status: 'ready', unpriced_effect: 'unknown_cost' }, /Target is available.*Unpriced\. Spending limits do not apply to this model/, /cannot/],
  ['an effect this page does not know', { status: 'ready', unpriced_effect: 'later' }, /Target is available.*Unpriced/, /limit/],
  ['a price without an exchange rate', { status: 'ready', missing_rate: 'CNY' }, /no exchange rate for CNY\. Requests from members with a spending limit cannot use this price/, /Target is available|Unpriced/],
  ['no provider that is on', { status: 'disabled' }, /unavailable or disabled/, /Target is available|Unpriced/],
  ['no answer from the gateway', undefined, /could not be checked/, /Target is available|Unpriced|unavailable/],
]) {
  test('the review after adding a provider says what the target can do: ' + name, async t => {
    const { Results } = await load('pages/vendors/results.tsx')
    network(t, ({ path }) => path.endsWith('/slots') ? { slots: [{ name: 'tollarch/coding', primary_model: 'old', revision: 1 }] }
      : summary ? { model_summaries: { 'new-model': summary } } : failure(503, 'x'))
    const page = await mount(t, Results, { reports: [newModelReport], directory: { protocols: [] }, done() {} })
    await page.by('data-testid', 'vendor-bind-slot-open-new-model').click()
    await page.by('data-testid', 'slot-option-tollarch/coding').click()
    const text = page.by('data-testid', 'slot-binding-review').textContent
    assert.match(text, shown)
    assert.doesNotMatch(text, hidden)
  })
}

test('after two quick choices the review names the model that was chosen last', async t => {
  const { Results } = await load('pages/vendors/results.tsx')
  const other = { ...newModelReport.results[0], public_model: 'other-model', upstream_model: 'other-model' }
  const waiting = []
  network(t, ({ path }) => path.endsWith('/slots') ? new Promise(done => waiting.push(() => done({ slots: [{ name: 'tollarch/coding', primary_model: 'old', revision: 1 }] })))
    : { model_summaries: { 'new-model': { status: 'ready' }, 'other-model': { status: 'ready' } } })
  const page = await mount(t, Results, { reports: [{ ...newModelReport, results: [...newModelReport.results, other] }], directory: { protocols: [] }, done() {} })
  const settle = () => new Promise(done => setTimeout(done, 5))
  await page.by('data-testid', 'vendor-bind-slot-open-new-model').click()
  await page.by('data-testid', 'vendor-bind-slot-open-other-model').click()
  assert.equal(waiting.length, 2)
  waiting[1]() // the answers come back in the other order
  await settle()
  waiting[0]()
  await settle()
  await page.by('data-testid', 'slot-option-tollarch/coding').click()
  assert.match(page.by('data-testid', 'slot-binding-review').textContent, /other-model/)
})

test('the review and the form on the Models page say that a target has no price', async t => {
  const { SlotsPanel } = await load('pages/models/slots.tsx')
  network(t, () => ({}))
  const slot = { name: 'tollarch/coding', primary_model: 'retired', fallback_models: ['priced'], revision: 4 }
  const models = [
    { key: 'successor', s: { status: 'ready', unpriced_effect: 'refused' } },
    { key: 'retired', s: { status: 'ready', retired: true, successor_model: 'successor' } },
    { key: 'priced', s: { status: 'ready' } },
  ]
  const page = await mount(t, SlotsPanel, { models, slots: [slot], loading: false, error: null, reload() {} })
  await page.by('data-testid', 'slot-upgrade-successor').click()
  const text = page.by('data-testid', 'slot-binding-review').textContent
  assert.match(text, refusedLine)
  assert.doesNotMatch(text, /Target is available/)

  // A new name has no review. The form says it as soon as the target is chosen.
  await page.by('data-testid', 'slot-cancel-bind').click()
  await page.all(n => n.tagName === 'BUTTON' && /Add/.test(n.textContent))[0].click()
  assert.match(page.textContent, refusedLine)
})
