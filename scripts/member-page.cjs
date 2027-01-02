// The list of members, the page of one member and the panel that changes a limit.
const assert = require('node:assert/strict');
const test = require('node:test');
const { act, h, load, mount, openable } = require('./member-fixture.cjs');
const { panelHistory } = require('./portal-react.cjs');

const usd = amount => amount * 1e6;
const none = { status: 'none', limits: [] };
const set = (amount, extra) => ({ status: 'set', limits: [{ currency: 'USD', amount: usd(amount), ...extra }] });
const used = (layer, limit, spent, extra) => ({ layer, period: 'monthly', currency: 'USD', limit: usd(limit), spent: usd(spent), held: 0,
  remaining: Math.max(0, usd(limit - spent)), unpriced_requests: 0, used_percent: Math.floor(spent / limit * 100),
  state: spent >= limit ? 'reached' : spent / limit >= .8 ? 'near' : 'ok', ...extra });
const eng = { group: 'eng_team', label: 'eng_team' };
const shared = used('group_pool', 300, 180, eng);

// What the gateway answers for these personal limits, for a member who spent $43 and whose group gives $50.
function policy(limits, extra = {}) {
  const own = limits.find(l => l.period === 'monthly');
  const week = limits.find(l => l.period === 'weekly' && !l.unlimited);
  const row = own?.unlimited ? null : own ? used('person', own.amount / 1e6, 43) : used('group', 50, 43, eng);
  const refused = row?.state === 'reached';
  return { user: 'bob', revision: 4, timezone: 'UTC', paused: false, limits, groups: [{ id: 'eng_team', name: 'eng_team' }], groups_unknown: false,
    periods: [
      { period: 'monthly', personal: own?.unlimited ? { status: 'unlimited', limits: [] } : own ? set(own.amount / 1e6) : none, group: set(50, { group: 'eng_team', group_name: 'eng_team' }), everyone: set(30),
        source: own ? 'person' : 'group', in_effect: row ? [row] : [] },
      { period: 'weekly', personal: week ? set(week.amount / 1e6) : none, group: none, everyone: none, source: week ? 'person' : 'none', in_effect: week ? [used('person', week.amount / 1e6, 20, { period: 'weekly' })] : [] },
      { period: 'daily', personal: none, group: none, everyone: none, source: 'none', in_effect: [] },
    ], shared: [shared], state: 'near', next_request_refused: refused, missing_exchange_rates: [], ...extra };
}

const bob = { user: 'bob', name: 'Bob', email: 'bob@example.test', source: 'sign-in', groups: ['eng_team'], group_sources: { eng_team: ['sign_in'] },
  calls: 2, spent: { USD: 43 }, pending_cost_rows: 0, limits: [used('group', 50, 43, eng), shared], limit_state: 'near' };
const eve = { ...bob, user: 'team/eve', name: 'Eve', email: 'eve@example.test', groups: ['eng_team', 'design'], limits: [], limit_state: 'none' };
const access = models => ({ all_models: false, providers: [], patterns: [], models, configured: [], other: [], revision: 'r1' });
const groups = [{ name: 'eng_team', admin: false, members: ['bob', 'team/eve'], allow: [], access: access(['managed/gpt-6']), member_limits: [{ layer: 'group', period: 'monthly', currency: 'USD', amount: usd(50) }] },
  { name: 'design', admin: false, members: ['team/eve'], allow: [], access: access([]), member_limits: [] }];
const catalog = { channels: [], channel_status: {}, model_summaries: { 'gpt-6': { public_model: 'gpt-6', status: 'ready', providers: [], mixed_upstreams: false, ready_route_count: 1, route_count: 1,
  groups: [], member_groups: [], all_members: false, price: null, capabilities_known: false, requests_30d: 0, success_rate_30d: null, failovers_30d: 0, cost_30d: {}, pending_cost_rows_30d: 0 } },
  model_clients: {}, route_stats: {}, protocols: [], groups: [], stats_30d: { available: false, requests: null, success_rate: null, failovers: null, cost: {}, pending_cost_rows: null } };

// A gateway that keeps the limits of one member. `change` replaces an answer.
function gateway(change = {}) {
  const store = { limits: [], revision: 4, paused: false, extra: {} };
  const answers = { '/admin/api/people': { people: [bob, eve], everyone_limit_set: true, limits_timezone: 'UTC' }, '/portal/api/me': { principal: { user: 'operator', admin: true } },
    '/auth/info': { password: true }, '/admin/api/entitlements': { groups, grants: [] }, '/admin/api/budget-pools': { pools: [] },
    '/admin/api/channels': catalog, '/admin/api/people/bob/keys': { keys: [] }, '/admin/api/people/bob/sign-ins': { kept_days: 30, browsers: [], ended: [], computers: [], browsers_truncated: false, ended_truncated: false },
    '/admin/api/people/bob/models': { disabled: false, groups_unknown: false, models: [{ id: 'managed/gpt-6', groups: ['eng_team'], grant: false, administrator: false }] }, '/admin/api/limits/members/bob/holds': { holds: [] },
    '/admin/api/billing-groups/bob': { primary_billing_group_id: 'eng_team', revision: 'rev-1' } };
  const api = (path, init = {}) => {
    const { method, body, signal } = init;
    const { pathname, searchParams } = new URL(path, 'https://portal.invalid');
    const answer = change[method + ' ' + pathname] ?? change[pathname];
    if (answer) return answer(store, { searchParams, body: body && JSON.parse(body), signal });
    if (method === 'PUT') {
      const { revision, ...next } = JSON.parse(body);
      if (revision !== store.revision) return Response.json({}, { status: 409 });
      Object.assign(store, next, { revision: revision + 1 });
      return Response.json({ revision: store.revision, limits: store.limits, paused: store.paused });
    }
    if (/\/members\/[^/]+\/policy$/.test(pathname)) {
      const asked = searchParams.get('limits');
      return Response.json(policy(asked ? JSON.parse(asked) : store.limits ?? [], { revision: store.revision, paused: store.paused, ...!asked && store.limits === null && { limits: null }, ...store.extra }));
    }
    return answers[pathname] ? Response.json(answers[pathname]) : Response.json({}, { status: 500 });
  };
  return { store, api };
}

// An address bar: history changes the location, as the browser does.
async function open(t, path, api, prefs) {
  const { default: People } = await load('pages/people.tsx');
  const ui = await mount(t, null, { api, prefs });
  const go = to => { ui.win.location = new URL(to, 'https://portal.invalid'); };
  globalThis.PopStateEvent ??= class extends Event {};
  ui.win.history = { pushState: (_s, _t, to) => { ui.win.pushed = [...ui.win.pushed ?? [], to]; go(to); }, replaceState: (_s, _t, to) => go(to) };
  globalThis.CSS ??= { escape: s => s };
  go(path);
  const show = () => ui.render(h(People, { key: path, hash: '' }));
  await show();
  const settle = () => act(async () => { await new Promise(r => setTimeout(r, 330)); });
  const visit = to => act(async () => { if (to.includes("?services=")) openable(t); go(to); ui.win.dispatchEvent(new PopStateEvent('popstate')); });
  return { ...ui, settle, visit, text: () => ui.el.textContent, puts: () => ui.calls.filter(c => c.method === 'PUT').map(c => [new URL(c.url).pathname.split('/members/bob')[1], JSON.parse(c.body)]) };
}
const pick = (ui, value) => ui.find('input', n => n.value === value).click();
const field = (ui, name) => ui.find('input', n => n.name === name);
const change = ui => ui.click('Change limit');
const result = ui => ui.el.by('data-testid', 'limit-result').textContent;

test('the list names the group, links to the page and changes a limit without leaving', async t => {
  const { api } = gateway();
  const ui = await open(t, '/people', api);
  const table = ui.find('table').textContent;
  assert.match(table, /Member.*Group.*Spent this month.*Closest limit.*Bob.*Eng Team.*\$43\.00.*\$43\.00 \/ \$50\.00.*This month · Limit per member · Eng Team/);
  assert.match(table, /Eve.*Eng Team \+1 Design/);
  assert.equal(ui.find('a', n => n.getAttribute('data-member') === 'team/eve').getAttribute('href'), '/people/team%2Feve');
  assert.equal(ui.el.all(n => n.getAttribute('aria-expanded') !== null && n.getAttribute('data-member') !== null).length, 0);
  await ui.find('button', n => n.getAttribute('aria-label') === 'Change the limit of Bob').click();
  assert.match(ui.text(), /Change the limit of Bob.*\$43\.00 used this month.*Use the group's limit per memberMonthly \$50\.00, from Eng Team.*Set an amount.*No limit.*Nothing changed yet/);
  assert.equal(ui.win.location.pathname, '/people');
});

for (const month_start of ['2026-11-01T00:00:00Z', undefined]) test(`the list and the page of a member say when the month started: ${month_start ?? 'on its first day'}`, async t => {
  const { api } = gateway({ '/admin/api/people': () => Response.json({ people: [bob, eve], limits_timezone: 'Asia/Shanghai', month_start }) });
  const ui = await open(t, '/people', api);
  const said = () => ui.el.all(n => n.getAttribute('data-testid') === 'month-start').map(n => n.textContent);
  for (const path of ['/people', '/people/bob']) {
    await ui.visit(path);
    assert.equal(said().length, month_start ? 1 : 0);
    if (month_start) assert.match(said()[0], /this month counts from 2026-1[01]-\d\d \d\d:\d\d UTC/);
  }
});

test('the list shows a long address whole on hover and focus', async t => {
  const email = 'a.rather.long.first.name.and.surname@department.example.test';
  const { api } = gateway({ '/admin/api/people': () => Response.json({ people: [{ ...bob, email }, eve] }) });
  const ui = await open(t, '/people', api);
  const below = ui.find('p', n => n.textContent === email);
  assert.equal(below.getAttribute('title'), email);
  assert.match(below.getAttribute('class'), /group-focus-within\/person:whitespace-normal/);
});

test('one group for everybody needs no column', async t => {
  const { api } = gateway({ '/admin/api/people': () => Response.json({ people: [bob, { ...eve, groups: ['eng_team'] }] }) });
  const ui = await open(t, '/people', api);
  assert.deepEqual(ui.find('thead').tags('th').map(n => n.textContent.replace(/ \(.*/, '')), ['Member', 'Spent this month', 'Closest limit', 'Last request', 'Change limit']);
});

test('the filters live in the address and return with Back', async t => {
  const { api } = gateway();
  const ui = await open(t, '/people', api);
  await ui.find('input').input('eve');
  await ui.settle();
  assert.equal(ui.win.location.search, '?q=eve');
  const members = () => ui.el.tags('a').map(n => n.getAttribute('data-member')).filter(Boolean);
  assert.deepEqual(members(), ['team/eve']);
  await ui.visit('/people/bob');
  assert.equal(ui.find('h1').textContent, 'Bob');
  await ui.visit('/people?q=eve');
  assert.deepEqual(members(), ['team/eve']);
  assert.equal(ui.find('input').value, 'eve');
  // Back lands on the member that was opened, at the same place.
  ui.el.by('data-testid', 'people-page').scrollTop = 640;
  await ui.find('a', n => n.getAttribute('data-member') === 'team/eve').click();
  await ui.visit('/people/team%2Feve');
  assert.equal(ui.find('a', n => n.textContent === 'Members').getAttribute('href'), '/people?q=eve');
  await ui.visit('/people?q=eve');
  assert.equal(document.activeElement.getAttribute('data-member'), 'team/eve');
  assert.equal(ui.el.by('data-testid', 'people-page').scrollTop, 640);
  // A group is found by the name on screen, too.
  await ui.visit('/people?q=eng+team&group=design&show=unlimited');
  assert.deepEqual(members(), ['team/eve']);
  // The address without filters shows everyone again.
  await ui.visit('/people');
  assert.equal(members().length, 2);
});

test('a link to a group that is gone can be left, also when no group is left', async t => {
  const lone = { ...bob, groups: [], group_sources: {} };
  const { api } = gateway({ '/admin/api/people': () => Response.json({ people: [lone], everyone_limit_set: true, limits_timezone: 'UTC' }),
    '/admin/api/entitlements': () => Response.json({ groups: [], grants: [] }) });
  const ui = await open(t, '/people?group=deleted-team', api);
  const members = () => ui.el.tags('a').map(n => n.getAttribute('data-member')).filter(Boolean);
  assert.deepEqual(members(), []);
  await ui.find('button', n => n.getAttribute('data-remove') === 'group').click();
  await ui.settle();
  assert.deepEqual(members(), ['bob']);
});

test('the page answers what limits a member, from where, and what the group gives', async t => {
  const { api } = gateway();
  const ui = await open(t, '/people/bob', api);
  assert.match(ui.text(), /Bob.*bob@example\.test.*Spending limit \(UTC\).*Change limit.*\$43\.00 \/ \$50\.00.*86% Near limit · \$7\.00 left.*This month · Limit per member · Eng Team/);
  const cells = ui.find('table').tags('tr').slice(1).map(row => row.tags('td').map(n => n.textContent));
  assert.match(cells[0].join('|'), /^Monthly\|Personal limitNone\|Limit per member of the group\$50\.00 Eng Team\|Default limit for everyone\$30\.00, not used\|In effect \$50\.00\$43\.00 used · 86% · Near limit$/);
  assert.match(cells[1].join('|'), /Weekly.*None.*Not set.*Not set.*No limit/);
  assert.match(ui.text(), /first one that is set applies.*never added up/);
  assert.match(ui.el.by('data-testid', 'shared-limits').textContent, /Also limited byShared group limit · Eng Team · all 2 members and any service accounts together\$?.*Monthly \$180\.00 \/ \$300\.00View group/);
  assert.match(ui.el.by('data-testid', 'member-groups').textContent, /GroupEng Team From the directoryGives: 1 model · \$50\.00 per member per month/);
  assert.match(ui.el.by('data-testid', 'member-models').textContent, /^1 model.*GPT\u00a01Source: Eng Team$/);
  assert.match(ui.el.by('data-testid', 'member-grants').textContent, /None/);
  assert.equal(ui.find('a', n => n.textContent === 'View requests').getAttribute('href'), '/traces?user=bob&range=all');
  assert.doesNotMatch(ui.text(), /eng_team/);
});

test('the member page names a group added in Tollarch', async t => {
  const { api } = gateway({ '/admin/api/people': () => Response.json({ people: [{ ...bob, group_sources: { eng_team: ['manual'] } }] }) });
  const ui = await open(t, '/people/bob', api);
  assert.match(ui.el.by('data-testid', 'member-groups').textContent, /Eng Team Added in Tollarch/);
});

test('limits of several groups that cannot be compared all apply, and the page says so', async t => {
  const euro = { currency: 'EUR', limit: usd(20), spent: null, held: null, remaining: null, used_percent: null, state: 'unknown', group: 'design', label: 'design' };
  const month = { period: 'monthly', personal: none, group: { status: 'set', limits: [{ currency: 'EUR', amount: usd(20), group: 'design', group_name: 'design' }, ...set(50, { group: 'eng_team', group_name: 'eng_team' }).limits] },
    everyone: set(30), source: 'group', in_effect: [used('group', 20, 0, euro), used('group', 50, 43, eng)], not_compared: true };
  const { store, api } = gateway();
  const rest = policy([]).periods.slice(1);
  store.extra = { groups: [{ id: 'eng_team', name: 'eng_team' }, { id: 'design', name: 'design' }], periods: [month, ...rest], next_request_refused: null, missing_exchange_rates: ['EUR'] };
  const ui = await open(t, '/people/bob', api);
  assert.match(ui.find('table').textContent, /In effect 20\.00 EUR and \$50\.00/);
  assert.match(ui.text(), /Of several groups, the highest limit per member counts\. Different currencies are compared at the exchange rate\./);
  assert.match(ui.text(), /no exchange rate for EUR.*needed to tell which group has the highest limit.*the highest amount of each currency applies\. Set exchange rates/);
  await change(ui);
  assert.match(ui.find('form').textContent, /Monthly 20\.00 EUR and \$50\.00, from Design · Eng Team/);
});

test('the daily row includes usage even when the top meter shows today', async t => {
  const daily = used('person', 5, 4.5, { period: 'daily' });
  const cached = used('person', 5, 4.375, { period: 'daily' });
  const { store, api } = gateway({ '/admin/api/people': () => Response.json({ people: [{ ...bob, limits: [cached, ...bob.limits] }] }) });
  store.limits = [{ period: 'daily', currency: 'USD', amount: usd(5) }];
  store.extra = { periods: policy([]).periods.map(p => p.period === 'daily'
    ? { ...p, personal: set(5), source: 'person', in_effect: [daily] } : p) };
  const ui = await open(t, '/people/bob', api);
  assert.match(ui.text(), /\$4\.50 \/ \$5\.00.*90% Near limit/);
  const day = ui.find('table').tags('tr').at(-1);
  assert.match(day.textContent, /Daily.*In effect \$5\.00\$4\.50 used · 90% · Near limit/);
});

test('every limit says how many requests are missing, not only the closest one', async t => {
  const missing = (n, starts_at) => ({ unpriced_requests: n, used_is_lower_bound: true, starts_at, resets_at: '2027-01-01T00:00:00Z' });
  const weekly = used('person', 100, 20, { period: 'weekly', ...missing(3, '2026-12-21T00:00:00Z') });
  const { store, api } = gateway();
  store.limits = [{ period: 'weekly', currency: 'USD', amount: usd(100) }];
  store.extra = { shared: [{ ...shared, ...missing(5, '2026-12-01T00:00:00Z') }] };
  const answer = policy(store.limits).periods.map(p => p.period === 'weekly' ? { ...p, in_effect: [weekly] } : p);
  store.extra.periods = answer;
  const ui = await open(t, '/people/bob', api);
  const week = ui.find('table').tags('tr').slice(1)[1];
  assert.match(week.textContent, /\$20\.00 used · At least 20%Finished requests with unknown cost: 3$/);
  const link = new URL(week.tags('a')[0].getAttribute('href'), 'https://portal.invalid');
  assert.equal(link.pathname, '/traces');
  assert.deepEqual(Object.fromEntries(link.searchParams), { user: 'bob', cost: 'uncounted', from: '2026-12-21T00:00:00Z', to: '2027-01-01T00:00:00Z' });
  // The list cannot select a group, so its number is plain text.
  const pool = ui.el.by('data-testid', 'shared-limits');
  assert.match(pool.textContent, /Monthly \$180\.00 \/ \$300\.00 · Finished requests with unknown cost: 5/);
  assert.deepEqual(pool.tags('a').map(n => n.textContent), ['View group']);
});

test('the page says where each key was last used from', async t => {
  const keys = [{ id: 'k1', name: 'laptop', prefix: 'tla_a', last_client: 'claude-code', last_used_ip: '203.0.113.7', last_used_ip_location: { country: 'US', operator: 'Example Net' } },
    { id: 'k2', name: 'office', prefix: 'tla_b', last_used_ip: '10.0.0.8', last_used_ip_location: { internal: true } }];
  const ui = await open(t, '/people/bob', gateway({ '/admin/api/people/bob/keys': () => Response.json({ keys }) }).api);
  assert.match(ui.text(), /laptop.*Claude Code · 203\.0\.113\.7United States · Example Net \(approximate\).*office.*10\.0\.0\.8Internal address/);
});

test('a link to a service account opens its tab and marks it, also from the page of a member', async t => {
  const account = (id, name) => ({ id, name, owner: 'bob', disabled: false, revision: 1, groups: [], keys: [] });
  const { api } = gateway({ '/admin/api/service-accounts': () => Response.json({ service_accounts: [account('svc_1', 'Report job'), account('svc_2', 'Nightly')] }) });
  const ui = await open(t, '/people/bob', api);
  await ui.visit('/people?services=svc_2');
  assert.deepEqual(ui.el.tags('article').filter(n => n.getAttribute('aria-current')).map(n => n.getAttribute('data-service-account')), ['svc_2']);
});

test('a limit in one period only names the right source for every period', async t => {
  const { api, store } = gateway();
  store.limits = [{ period: 'weekly', currency: 'USD', amount: usd(25) }];
  const ui = await open(t, '/people/bob', api);
  const rows = ui.find('table').tags('tr').slice(1).map(n => n.textContent);
  assert.match(rows[0], /Personal limitNone.*\$50\.00 Eng Team.*In effect \$50\.00\$43\.00 used · 86% · Near limit$/);
  assert.match(rows[1], /Personal limit\$25\.00.*In effect \$25\.00\$20\.00 used · 80% · Near limit/);
  assert.match(rows[2], /No limit$/);
});

test('states that cannot be told never read as zero, empty or no limit', async t => {
  const unread = l => ({ ...l, spent: null, held: null, remaining: null, used_percent: null, state: 'unknown' });
  const { api, store } = gateway({ '/admin/api/people': () => Response.json({ people: [{ ...bob, groups: [], groups_unknown: true, limits: [], limit_state: 'unknown' }] }) });
  const asked = policy([]);
  store.extra = { groups: [], groups_unknown: true, shared: null, next_request_refused: null, missing_exchange_rates: ['EUR'],
    periods: asked.periods.map(p => ({ ...p, group: { status: 'unknown', limits: [] }, source: 'unknown', in_effect: [] })) };
  let ui = await open(t, '/people/bob', api);
  assert.match(ui.text(), /Limit could not be read/);
  assert.match(ui.find('table').textContent, /Could not be read.*\$30\.00.*Not known/);
  assert.doesNotMatch(ui.find('table').textContent, /not used|No limit/);
  assert.match(ui.text(), /shared group limits could not be read/);
  assert.match(ui.text(), /no exchange rate for EUR.*Set exchange rates/);
  const rates = () => ui.el.tags('a').filter(a => a.textContent === 'Set exchange rates').map(a => a.getAttribute('href'));
  assert.deepEqual([...new Set(rates())], ['/settings']);
  await ui.visit('/people/bob?from=%2Finbox');
  assert.deepEqual([...new Set(rates())], ['/settings?from=%2Finbox'], 'the way back to the inbox stays');
  assert.match(ui.el.by('data-testid', 'member-groups').textContent, /Groups could not be read/);
  store.extra = { periods: asked.periods.map(p => ({ ...p, in_effect: p.in_effect.map(unread) })), shared: [unread(shared)] };
  await ui.visit('/people');
  await ui.visit('/people/bob');
  assert.match(ui.find('table').textContent, /\$50\.00Usage unknown/);
  assert.match(ui.el.by('data-testid', 'shared-limits').textContent, /Limit \$300\.00 · Usage unknown/);
});

test('a failed read of the limits is an error, and an unknown member has an answer', async t => {
  const { api } = gateway({ '/admin/api/limits/members/bob/policy': () => Response.json({}, { status: 503, headers: { 'X-Tollarch-Request-Id': 'req-policy' } }) });
  const ui = await open(t, '/people/bob', api);
  assert.match(ui.el.by('data-testid', 'member-limits').textContent, /req-policy/);
  assert.equal(ui.el.tags('table').length, 0);
  await ui.visit('/people/team%2Fnobody');
  assert.match(ui.text(), /no member with this address/);
  assert.equal(ui.el.tags('a')[0].getAttribute('href').split('?')[0], '/people');
});

test('the panel shows the result of the gateway before it saves', async t => {
  const { api, store } = gateway();
  const ui = await open(t, '/people/bob', api);
  await change(ui);
  const save = () => ui.find('button', n => n.getAttribute('type') === 'submit');
  assert.equal(save().disabled, true);
  await pick(ui, 'amount');
  await field(ui, 'limit-monthly').input('60');
  assert.match(result(ui), /Checking the result/);
  assert.equal(save().disabled, true, 'nothing is saved before its result is known');
  await ui.settle();
  assert.match(result(ui), /After savingMonthly \$60\.00, was \$50\.00\$17\.00 leftThe shared group limit of Eng Team also applies: Monthly \$120\.00 left\.$/);
  assert.deepEqual(ui.puts(), []);
  // Below what was spent.
  await field(ui, 'limit-monthly').input('40');
  await ui.settle();
  assert.match(result(ui), /Monthly \$40\.00, was \$50\.00\$0\.00 left.*next request will be refused/);
  for (const [text, says] of [['0', /amount above 0/], ['x', /amount above 0/], ['', /Enter an amount, or choose/]]) {
    await field(ui, 'limit-monthly').input(text);
    await ui.settle();
    assert.match(ui.el.by('id', 'limit-problem').textContent, says);
    assert.equal(field(ui, 'limit-monthly').getAttribute('aria-invalid'), 'true');
    assert.equal(save().disabled, true);
  }
  await pick(ui, 'none');
  await ui.settle();
  assert.match(result(ui), /Monthly No limit, was \$50\.00/);
  await pick(ui, 'amount');
  await field(ui, 'limit-monthly').input('60');
  await ui.settle();
  await ui.find('form').emit('submit');
  assert.deepEqual(ui.puts(), [['', { revision: 4, limits: [{ period: 'monthly', currency: 'USD', amount: usd(60) }] }]]);
  assert.equal(ui.el.tags('form').length, 0);
  assert.match(ui.find('table').textContent, /Personal limit\$60\.00.*\$50\.00, not used/);
  assert.equal(store.revision, 5);
});

for (const [spent, says] of [
  [299, /^99% of the shared limit of Eng Team is used, \$1\.00 is left\. It applies as well\. See who used it or change it$/],
  // Only a limit that is used up makes the personal one useless.
  [300, /^The shared limit of Eng Team is used up\. A higher personal limit does not help until it is raised or resets\. See who used it or change it$/],
]) test(`the panel of a member says what a shared limit of 300 leaves after ${spent}`, async t => {
  const { api, store } = gateway();
  store.extra = { shared: [used('group_pool', 300, spent, eng)] };
  const ui = await open(t, '/people/bob', api);
  await change(ui);
  const note = ui.el.by('data-testid', 'limit-shared-close');
  assert.match(note.textContent, says);
  assert.equal(note.tags('a')[0].getAttribute('href'), '/people?groups&budget=eng_team&mode=pool');
});

test('going back to the default says which one that is, and clears every personal limit', async t => {
  const { api, store } = gateway();
  store.limits = [{ period: 'monthly', currency: 'USD', amount: usd(80) }, { period: 'weekly', currency: 'EUR', amount: usd(9) }];
  const ui = await open(t, '/people/bob', api);
  await change(ui);
  assert.equal(field(ui, 'limit-monthly').value, '80');
  assert.match(ui.text(), /Also kept: Weekly 9\.00 EUR/);
  await pick(ui, 'default');
  await ui.settle();
  assert.match(result(ui), /Monthly \$50\.00, was \$80\.00From Eng Team · \$7\.00 left/);
  await ui.find('form').emit('submit');
  assert.deepEqual(ui.puts(), [['', { revision: 4, limits: [] }]]);
});

test('an amount replaces a limit without an exchange rate, and a refusal for one says so', async t => {
  const rate = ({ limits }) => limits.some(l => l.currency === 'EUR') && Response.json({ error: { type: 'invalid_request', param: 'currency' } }, { status: 400, headers: { 'X-Tollarch-Request-Id': 'req-rate' } });
  const path = '/admin/api/limits/members/bob', eur = (period, amount) => ({ period, currency: 'EUR', amount: usd(amount) });
  const { api: answer, store } = gateway();
  const api = (url, options = {}) => {
    const asked = new URL(url, 'https://portal.invalid').searchParams.get('limits');
    return (asked && rate({ limits: JSON.parse(asked) })) || (options.method === 'PUT' && url === path && rate(JSON.parse(options.body))) || answer(url, options);
  };
  store.limits = [eur('monthly', 9), eur('weekly', 3)];
  const ui = await open(t, '/people/bob', api);
  await change(ui);
  await field(ui, 'limit-monthly').input('60');
  await ui.settle();
  assert.match(ui.find('form').textContent, /Replaced, because it has no exchange rate: Monthly 9\.00 EUR/);
  assert.match(ui.find('form').textContent, /Also kept: Weekly 3\.00 EUR/);
  assert.match(result(ui), /has no exchange rate, so this cannot be saved.*req-rate/);
  await field(ui, 'limit-weekly').input('20');
  await ui.settle();
  assert.doesNotMatch(ui.find('form').textContent, /Also kept/);
  await ui.find('form').emit('submit');
  assert.deepEqual(ui.puts().at(-1)[1].limits.map(l => [l.period, l.currency, l.amount]).sort(), [['monthly', 'USD', usd(60)], ['weekly', 'USD', usd(20)]]);
});

test('ending the only period without a limit chooses the default', async t => {
  const { api, store } = gateway();
  store.limits = [{ period: 'monthly', currency: '', amount: 0, unlimited: true }];
  const ui = await open(t, '/people/bob', api);
  await change(ui);
  await ui.click('Monthly: remove “no limit” and use the default');
  await ui.settle();
  assert.equal(ui.find('input', n => n.value === 'default').checked, true);
  await ui.find('form').emit('submit');
  assert.deepEqual(ui.puts(), [['', { revision: 4, limits: [] }]]);
});

test('a default that could not be read can be read again', async t => {
  let down = true;
  const { api: answer } = gateway();
  const api = (url, options) => down && url.includes('limits=%5B%5D') ? Response.json({}, { status: 503, headers: { 'X-Tollarch-Request-Id': 'req-default' } }) : answer(url, options);
  const ui = await open(t, '/people/bob', api);
  await change(ui);
  assert.match(ui.find('form').textContent, /Could not be read.*req-default/);
  down = false;
  await ui.click('Try again');
  assert.match(ui.find('form').textContent, /Monthly \$50\.00, from Eng Team/);
});

test('the page repeats who is an administrator, and spells a group by its ID', async t => {
  const boss = { ...bob, admin: true, limits: [used('group', 50, 43, { group: 'eng_team', label: 'Former name' })] };
  const ui = await open(t, '/people/bob', gateway({ '/admin/api/people': () => Response.json({ people: [boss] }) }).api);
  assert.match(ui.text(), /bob@example\.test · Administrator/);
  assert.match(ui.text(), /This month · Limit per member · Eng Team/);
  assert.doesNotMatch(ui.text(), /Former name/);
  await ui.click('View models');
  assert.match(ui.text(), /Input \/ output priceUSD \/ million tokens/);
});

test('a change by someone else is reported and nothing is overwritten', async t => {
  const { api, store } = gateway();
  const ui = await open(t, '/people/bob', api);
  await change(ui);
  await pick(ui, 'amount');
  await field(ui, 'limit-monthly').input('60');
  await ui.settle();
  Object.assign(store, { revision: 7, limits: [{ period: 'monthly', currency: 'USD', amount: usd(90) }, { period: 'weekly', currency: 'USD', amount: usd(30) }] });
  await ui.find('form').emit('submit');
  assert.match(ui.el.by('data-testid', 'limit-conflict').textContent, /Someone else changed.*Nothing was saved/);
  assert.equal(store.limits.length, 2);
  assert.equal(ui.find('button', n => n.getAttribute('type') === 'submit').disabled, true);
  await ui.click('Load the current limits');
  await ui.settle();
  assert.equal(field(ui, 'limit-monthly').value, '60');
  assert.match(result(ui), /Your edits are still here.*Monthly \$60\.00, was \$90\.00.*Weekly \$30\.00, as before/);
  await ui.find('form').emit('submit');
  assert.deepEqual(ui.puts().at(-1), ['', { revision: 7, limits: [{ period: 'weekly', currency: 'USD', amount: usd(30) }, { period: 'monthly', currency: 'USD', amount: usd(60) }] }]);
});

test('a change that arrives while the panel is open is seen before saving', async t => {
  const { api, store } = gateway();
  const ui = await open(t, '/people/bob', api);
  await change(ui);
  store.revision = 5;
  await pick(ui, 'none');
  await ui.settle();
  assert.match(ui.el.by('data-testid', 'limit-conflict').textContent, /Someone else changed/);
  await ui.find('form').emit('submit');
  assert.deepEqual(ui.puts(), []);
});

test('pausing asks once in the menu, stands at the top with the limits that return, and resumes there', async t => {
  const { api, store } = gateway();
  store.limits = [{ period: 'monthly', currency: 'USD', amount: usd(80) }];
  const ui = await open(t, '/people/bob', api);
  await ui.find('button', n => n.getAttribute('data-act') === 'pause').click();
  assert.match(ui.text(), /The limits are kept/);
  assert.deepEqual(ui.puts(), []);
  await ui.click('Pause spending');
  assert.deepEqual(ui.puts(), [['/pause', { revision: 4, paused: true }]]);
  assert.match(ui.el.by('data-testid', 'member-paused').textContent, /Spending is paused.*After spending resumes: Monthly \$80\.00Resume spending/);
  assert.match(ui.find('table').textContent, /After resuming/);
  await ui.el.by('data-testid', 'member-paused').button('Resume spending').click();
  assert.deepEqual(ui.puts().at(-1), ['/pause', { revision: 5, paused: false }]);
  assert.equal(ui.el.by('data-testid', 'member-paused'), undefined);
  assert.deepEqual(store.limits, [{ period: 'monthly', currency: 'USD', amount: usd(80) }]);
});

test('a pause of an older version is reviewed before it can be resumed', async t => {
  const { api, store } = gateway();
  Object.assign(store, { paused: true, limits: null, extra: { periods: policy([]).periods.map(p => ({ ...p, personal: { status: 'unknown', limits: [] }, source: 'unknown', in_effect: [] })) } });
  const ui = await open(t, '/people/bob', api);
  const banner = () => ui.el.by('data-testid', 'member-paused');
  assert.match(banner().textContent, /without keeping the limits.*Check limits/);
  assert.doesNotMatch(ui.text(), /Resume spending/);
  await ui.click('Check limits');
  assert.equal(ui.el.tags('input').filter(n => n.checked).length, 0, 'nothing is chosen in advance');
  store.extra = {};
  await pick(ui, 'default');
  await ui.settle();
  await ui.find('form').emit('submit');
  assert.deepEqual(ui.puts(), [['', { revision: 4, limits: [] }]]);
  assert.match(banner().textContent, /Resume spending/);
});

const acts = ui => ui.el.tags('button').map(n => n.getAttribute('data-act')).filter(Boolean);

test('the menu offers what fits the member and asks before it acts', async t => {
  const posts = [];
  const { api } = gateway({ 'POST /admin/api/people/bob/offboard': () => { posts.push('offboard'); return Response.json({ user: 'bob', keys_deleted: 1 }); },
    'POST /admin/api/people/bob/password-reset': () => Response.json({ url: 'https://portal.invalid/invite/reset#once', expires_at: '2030-01-01T00:00:00Z' }) });
  const ui = await open(t, '/people/bob', api);
  assert.deepEqual(acts(ui), ['pause', 'reset', 'offboard']);
  await ui.find('button', n => n.getAttribute('data-act') === 'offboard').click();
  assert.match(ui.text(), /Disable Bob, revoke their keys/);
  assert.deepEqual(posts, []);
  await ui.click('Disable member');
  assert.deepEqual(posts, ['offboard']);
  assert.match(ui.text(), /Saved/);
  await ui.find('button', n => n.getAttribute('data-act') === 'reset').click();
  await ui.click('Reset password');
  assert.equal(ui.find('code').textContent, 'https://portal.invalid/invite/reset#once');
  await ui.click('Close');
  assert.equal(ui.el.tags('code').length, 0);
  assert.match(ui.text(), /Close without copying\?.*password reset link/);
  await ui.click('Cancel');
  assert.equal(ui.find('code').textContent, 'https://portal.invalid/invite/reset#once');
  assert.equal(ui.calls.filter(r => r.url.endsWith('/password-reset')).length, 1);
  await ui.click('Close');
  await ui.click('Close anyway');
  assert.doesNotMatch(ui.text(), /Close without copying|#once/);
  await ui.find('button', n => n.getAttribute('data-act') === 'reset').click();
  assert.equal(ui.el.tags('code').length, 0);
  await ui.click('Reset password');
  const write = navigator.clipboard.writeText;
  navigator.clipboard.writeText = async () => { throw new Error('denied'); };
  await ui.click('Copy link');
  await ui.click('Close');
  assert.match(ui.text(), /Close without copying/);
  await ui.click('Cancel');
  navigator.clipboard.writeText = write;
  await ui.el.by('data-copy-link', 'true').click();
  assert.deepEqual(ui.copies, ['https://portal.invalid/invite/reset#once']);
  await ui.click('Close');
  assert.doesNotMatch(ui.text(), /Close without copying|#once/);
  await ui.find('button', n => n.getAttribute('data-act') === 'reset').click();
  await ui.click('Reset password');
  await ui.click('Close');
  await act(async () => { ui.win.dispatchEvent(new Event('pagehide')); });
  assert.doesNotMatch(ui.text(), /Close without copying|#once/);
  assert.doesNotMatch(JSON.stringify(ui.writes), /#once/);
});

test('leaving a member protects both the unsaved billing choice and an uncopied reset link', async t => {
  const { api } = gateway({
    'POST /admin/api/people/bob/password-reset': () => Response.json({ url: 'https://portal.invalid/invite/reset#once', expires_at: '2030-01-01T00:00:00Z' }),
  });
  const ui = await open(t, '/people/bob', api);
  const select = ui.el.by('data-testid', 'billing-group-select-bob');
  select.value = 'design';
  await select.emit('change');
  await ui.find('button', n => n.getAttribute('data-act') === 'reset').click();
  await ui.click('Reset password');
  const go = t.mock.fn();
  const leave = to => act(async () => {
    const event = new CustomEvent('tollarch:before-navigate', { cancelable: true, detail: { to, go } });
    assert.equal(ui.win.dispatchEvent(event), false);
  });
  ui.win.confirm = t.mock.fn(() => true);
  await leave('/people/bob?panel=groups');
  assert.equal(ui.win.confirm.mock.callCount(), 0);
  await ui.click('Cancel');
  await leave('/people');
  assert.equal(go.mock.callCount(), 0);
  assert.match(ui.text(), /Close without copying/);
  await ui.click('Cancel');
  assert.equal(ui.find('code').textContent, 'https://portal.invalid/invite/reset#once');
  assert.ok(ui.el.by('data-testid', 'billing-group-save-bob'));
  await leave('/people');
  await ui.click('Close anyway');
  assert.equal(go.mock.callCount(), 1);
  assert.equal(ui.win.confirm.mock.callCount(), 2);
});

test('the menu keeps administrators from locking themselves out', async t => {
  const { api } = gateway({ '/portal/api/me': () => Response.json({ principal: { user: 'bob', admin: true } }) });
  assert.deepEqual(acts(await open(t, '/people/bob', api)), ['pause', 'reset']);
});

test('a disabled member can be restored from the top of the page', async t => {
  const { api } = gateway({ '/admin/api/people': () => Response.json({ people: [{ ...bob, disabled: '2026-12-01T00:00:00Z' }] }) });
  const off = await open(t, '/people/bob', api);
  assert.deepEqual(acts(off), ['pause', 'restore']);
  assert.match(off.el.by('data-testid', 'member-disabled').textContent, /cannot sign in.*Restore member/);
});

test('the page starts with who this is, and offers the sign-out that fits', async t => {
  const me = (body, init) => ({ '/portal/api/me': () => Response.json(body, init) });
  for (const [person, who, outs, change] of [
    [{ joined: 'single_sign_on', added_at: '2026-12-01T00:00:00Z' }, /^bob@example\.test · Active · Joined by single sign-on · Added /, ['Sign out everywhere']],
    [{ joined: 'local_account' }, /Active · Local account$/, ['Sign out everywhere']],
    [{ joined: 'config', admin: true }, /Administrator · Active · From the configuration file$/, ['Sign out everywhere']],
    // Every sign-in of a disabled member has ended.
    [{ disabled: '2026-12-01T00:00:00Z' }, /Disabled/, []],
    // An administrator keeps the browser in use. Without the session the page does not guess whose it is.
    [{}, /Active$/, ['Sign out everywhere else'], me({ principal: { user: 'bob', admin: true } })],
    [{}, /Active$/, [], me({}, { status: 503 })],
  ]) await t.test(JSON.stringify([person, outs]), async t => {
    const ui = await open(t, '/people/bob', gateway({ '/admin/api/people': () => Response.json({ people: [{ ...bob, ...person }] }), ...change }).api);
    assert.match(ui.el.by('data-testid', 'member-identity').textContent, who);
    assert.deepEqual(ui.el.tags('button').map(n => n.textContent).filter(s => s.startsWith('Sign out')), outs);
  });
});

test('what ends a sign-in or a key anywhere on the page shows in both lists', async t => {
  const key = { id: 'k1', name: 'laptop-tollarch', prefix: 'tla_a' }, seen = '2026-12-20T08:00:00Z';
  const store = { keys: [key], disabled: undefined };
  const revoke = () => { store.keys = []; return Response.json({ revoked: true, id: 'k1' }); };
  const change = { '/admin/api/people/bob/keys': () => Response.json({ keys: store.keys }),
    '/admin/api/people': () => Response.json({ people: [{ ...bob, disabled: store.disabled }] }),
    '/admin/api/people/bob/sign-ins': () => Response.json({ kept_days: 30, ended: [], browsers_truncated: false, ended_truncated: false,
      browsers: store.disabled ? [] : [{ id: 'a1', browser: 'Chrome', system: 'Windows', method: 'password', signed_in_at: seen, last_active_at: seen }],
      computers: store.keys.map(k => ({ key_id: k.id, name: 'laptop', signed_in_at: seen })) }),
    'POST /admin/api/people/bob/keys/k1/revoke': revoke,
    'POST /admin/api/people/bob/offboard': () => { store.disabled = seen; store.keys = []; return Response.json({ user: 'bob', keys_deleted: 1 }); } };
  const both = ui => ['member-keys', 'computers'].map(id => /laptop/.test(ui.el.by('data-testid', id).textContent));
  const again = () => Object.assign(store, { keys: [key], disabled: undefined });
  await t.test('revoked among the keys', async t => {
    const ui = await open(t, '/people/bob', gateway(change).api);
    assert.deepEqual(both(ui), [true, true]);
    await ui.click('Revoke'); await ui.click('Revoke'); await ui.settle();
    assert.deepEqual(both(ui), [false, false]);
  });
  await t.test('revoked among the computers', async t => {
    again();
    const ui = await open(t, '/people/bob', gateway(change).api);
    await ui.click('Revoke laptop'); await ui.click('Revoke laptop'); await ui.settle();
    assert.deepEqual(both(ui), [false, false]);
  });
  await t.test('disabled from the menu', async t => {
    again();
    const ui = await open(t, '/people/bob', gateway(change).api);
    assert.match(ui.text(), /Chrome on Windows/);
    await ui.find('button', n => n.getAttribute('data-act') === 'offboard').click();
    await ui.click('Disable member'); await ui.settle();
    assert.doesNotMatch(ui.text(), /Chrome on Windows/);
    assert.deepEqual(both(ui), [false, false]);
  });
});

test('a member without a group reads what really limits them', async t => {
  const alone = { ...bob, groups: [], group_sources: {}, limits: [], limit_state: 'none' };
  const month = (source, in_effect, extra) => policy([]).periods.map((p, i) => ({ ...p, group: none, source: i ? 'none' : source, in_effect: i ? [] : in_effect, ...!i && extra }));
  for (const [says, periods] of [
    [/Limits that apply: Monthly \$30\.00 \(Default limit for everyone\)/, month('everyone', [used('everyone', 30, 1)])],
    [/Limits that apply: Monthly \$80\.00 \(Personal limit\)/, month('person', [used('person', 80, 1)], { personal: set(80) })],
    [/No limit, chosen for this member/, month('person', [], { personal: { status: 'unlimited', limits: [] } })],
    [/No limit applies: there is no personal limit and no default for everyone/, month('none', [], { everyone: none })],
    [/The limits are not known/, month('unknown', [])],
  ]) await t.test(String(says), async t => {
    const { api, store } = gateway({ '/admin/api/people': () => Response.json({ people: [alone] }) });
    store.extra = { groups: [], shared: [], periods };
    const ui = await open(t, '/people/bob', api);
    assert.match(ui.el.by('data-testid', 'member-groups').textContent, /Not in a group/);
    assert.match(ui.el.by('data-testid', 'member-groups').textContent, says);
  });
});

test('one period without a limit is named in the panel and cleared alone', async t => {
  const { api, store } = gateway();
  store.limits = [{ period: 'monthly', currency: '', amount: 0, unlimited: true }, { period: 'weekly', currency: 'USD', amount: usd(25) }];
  const ui = await open(t, '/people/bob', api);
  await change(ui);
  const form = () => ui.find('form').textContent;
  assert.match(form(), /MonthlyNo limitUse the default.*Weekly/);
  assert.equal(ui.el.tags('input').some(n => n.name === 'limit-monthly'), false, 'no empty field that would mean the default');
  await ui.click('Monthly: remove “no limit” and use the default');
  assert.equal(field(ui, 'limit-monthly').value, '');
  await ui.settle();
  assert.match(result(ui), /Monthly \$50\.00, was No limitFrom Eng Team.*Weekly \$25\.00, as before/);
  await ui.find('form').emit('submit');
  assert.deepEqual(ui.puts(), [['', { revision: 4, limits: [{ period: 'weekly', currency: 'USD', amount: usd(25) }] }]]);
});

test('a failed read says why models or menu actions are missing', async t => {
  const down = id => () => Response.json({}, { status: 503, headers: { 'X-Tollarch-Request-Id': id } });
  for (const [path, place, says] of [['/portal/api/me', 'member-page', /menu can lack actions.*req-down/], ['/auth/info', 'member-page', /menu can lack actions.*req-down/],
    ['/admin/api/channels', 'member-models', /^1 model.*names of the models could not be read.*req-down/], ['/admin/api/people/bob/models', 'member-page', /req-down/]]) await t.test(path, async t => {
    const { api } = gateway({ [path]: down('req-down') });
    const ui = await open(t, '/people/bob', api);
    assert.match(ui.el.by('data-testid', place).textContent, says);
    // What a group gives does not depend on them.
    assert.match(ui.el.by('data-testid', 'member-groups').textContent, /Gives: 1 model/);
  });
  await t.test('a provider without a model yet still gives its later models', async t => {
    const { api } = gateway({ '/admin/api/entitlements': () => Response.json({ groups: [{ ...groups[0], access: { ...access([]), providers: [{ id: 'managed' }] } }, groups[1]], grants: [] }) });
    const ui = await open(t, '/people/bob', api);
    assert.doesNotMatch(ui.el.by('data-testid', 'member-groups').textContent, /No models|no models/);
    assert.match(ui.el.by('data-testid', 'member-groups').textContent, /Gives: .*connected providers|Gives: .*hosted|Gives: All/i);
  });
  const { api } = gateway({ '/admin/api/entitlements': () => Response.json({ groups: groups.map(({ access: _a, member_limits: _l, ...g }) => g), grants: [] }) });
  const ui = await open(t, '/people/bob', api);
  assert.match(ui.el.by('data-testid', 'member-groups').textContent, /Gives: Models could not be read · Limit could not be read/);
});

test('a held amount is released from the page, which then reads the limits again', async t => {
  const hold = { request_id: 'req-held', amount: usd(2.6), currency: 'USD', held_until: '2030-01-02T00:00:00Z', started_at: '2030-01-01T00:00:00Z', state: 'unconfirmed', model: 'gpt-6' };
  let holds = [hold], released = 0;
  const { api } = gateway({
    'GET /admin/api/limits/members/bob/holds': () => Response.json({ holds }),
    'DELETE /admin/api/limits/members/bob/holds/req-held': () => { holds = []; released++; return Response.json({ released: hold }); },
  });
  const ui = await open(t, '/people/bob', api);
  assert.match(ui.el.by('data-testid', 'holds-unconfirmed').textContent, /1 request with unconfirmed cost.*gpt-6.*\$2\.60/);
  await ui.click('Release');
  assert.equal(released, 0, 'it asks first');
  const reads = () => ui.calls.filter(c => c.url.endsWith('/members/bob/policy')).length;
  const before = reads();
  await ui.click('Release');
  assert.equal(released, 1);
  assert.equal(ui.el.by('data-testid', 'holds-unconfirmed'), undefined);
  assert.equal(reads(), before + 1);
});

test('member billing group auto-re-reads on 409, retries failed saves, guards leaving, returns focus, and links history without target', async t => {
  let current = { primary_billing_group_id: 'eng_team', revision: 'rev-1' };
  let mode = 'conflict-reread-fail';
  let failGetOnce = false;
  const savedBodies = [];
  const { api } = gateway({
    '/admin/api/billing-groups/bob': () => {
      if (failGetOnce) {
        failGetOnce = false;
        return Response.json({ error: { message: 'db busy' } }, { status: 503 });
      }
      return Response.json(current);
    },
    'PUT /admin/api/billing-groups/bob': (_store, { body }) => {
      savedBodies.push(body);
      if (mode === 'conflict-reread-fail') {
        mode = 'save-error-once';
        current = { primary_billing_group_id: '', revision: 'rev-2' };
        failGetOnce = true;
        return Response.json({ error: { type: 'conflict', message: 'stale' } }, { status: 409 });
      }
      if (mode === 'save-error-once') {
        mode = 'ok';
        return Response.json({ error: { message: 'temporary failure' } }, { status: 503 });
      }
      if (body.revision !== current.revision) return Response.json({}, { status: 409 });
      current = { primary_billing_group_id: body.primary_billing_group_id, revision: 'rev-3' };
      return Response.json(current);
    },
  });
  const selectedOf = el => el.tags('option').find(o => o.selected)?.value ?? el.value;
  const ui = await open(t, '/people/bob', api);
  const row = ui.el.by('data-testid', 'member-billing-group');
  assert.match(row.textContent, /Billing group.*This caller's spending is recorded under this group\. It changes no model access and no limit, and applies to later requests only\./);
  const select = ui.el.by('data-testid', 'billing-group-select-bob');
  assert.equal(selectedOf(select), 'eng_team');

  // Unsaved draft triggers the page leave guard when navigating off /people/bob.
  let confirms = 0;
  ui.win.confirm = () => { confirms++; return false; };
  select.value = 'design';
  await select.emit('change');
  assert.equal(selectedOf(ui.el.by('data-testid', 'billing-group-select-bob')), 'design');
  const nav = new CustomEvent('tollarch:before-navigate', {
    cancelable: true,
    detail: { to: '/people', go: () => {} },
  });
  await act(async () => { ui.win.dispatchEvent(nav); });
  assert.equal(confirms, 1);
  assert.equal(nav.defaultPrevented, true);

  // 409 where the immediate re-read fails disables Save and offers Read current value.
  await ui.el.by('data-testid', 'billing-group-save-bob').click();
  assert.match(ui.el.by('data-testid', 'billing-group-conflict-bob').textContent, /could not be read/i);
  assert.equal(ui.el.by('data-testid', 'billing-group-save-bob').disabled, true);
  assert.equal(selectedOf(ui.el.by('data-testid', 'billing-group-select-bob')), 'design');

  // Clicking Read current value fetches rev-2, shows Saved now & Your choice, keeps draft, and re-enables Save.
  await ui.el.by('data-testid', 'billing-group-reread-bob').click();
  assert.match(ui.el.by('data-testid', 'billing-group-conflict-bob').textContent, /Saved now: Unallocated\. Your choice: Design\./);
  assert.equal(ui.el.by('data-testid', 'billing-group-save-bob').disabled, false);

  // Save hits 503; clicking Try again retries PUT with rev-2 and succeeds, focusing the select.
  await ui.el.by('data-testid', 'billing-group-save-bob').click();
  assert.ok(ui.el.by('role', 'alert'));
  await ui.click('Try again');
  assert.deepEqual(savedBodies, [
    { primary_billing_group_id: 'design', revision: 'rev-1' },
    { primary_billing_group_id: 'design', revision: 'rev-2' },
    { primary_billing_group_id: 'design', revision: 'rev-2' },
  ]);
  assert.equal(!!ui.el.by('data-testid', 'billing-group-conflict-bob'), false);
  assert.equal(ui.doc.activeElement?.getAttribute('data-testid'), 'billing-group-select-bob');
  const savedBadge = ui.el.by('data-testid', 'billing-group-saved-bob');
  assert.match(savedBadge.textContent, /Saved.*View in Change history/);
  const historyLink = savedBadge.tags('a')[0];
  assert.equal(historyLink.getAttribute('href'), '/changes?q=bob');

  // Changing and clicking Reset moves focus back to the select.
  const selAfter = ui.el.by('data-testid', 'billing-group-select-bob');
  selAfter.value = '';
  await selAfter.emit('change');
  ui.doc.activeElement = null;
  await ui.el.by('data-testid', 'billing-group-reset-bob').click();
  assert.equal(ui.doc.activeElement?.getAttribute('data-testid'), 'billing-group-select-bob');
});

test('a refused billing group save shows the present value until the choice is saved again', async t => {
  let current = { primary_billing_group_id: 'eng_team', revision: 'rev-1' };
  const saved = [];
  const { api } = gateway({
    '/admin/api/billing-groups/bob': () => Response.json(current),
    'PUT /admin/api/billing-groups/bob': (_store, { body }) => {
      saved.push(body);
      if (body.revision !== current.revision) return Response.json({}, { status: 409 });
      current = { primary_billing_group_id: body.primary_billing_group_id, revision: 'rev-9' };
      return Response.json(current);
    },
  });
  const ui = await open(t, '/people/bob', api);
  const part = name => ui.el.by('data-testid', `billing-group-${name}-bob`);
  const choose = async value => { part('select').value = value; await part('select').emit('change'); };
  await choose('design');

  // Only the account was changed: the page must not say that the group was.
  current = { primary_billing_group_id: 'eng_team', revision: 'rev-2' };
  await part('save').click();
  assert.match(part('conflict').textContent, /account was changed since you opened it\. Its billing group is still Eng Team\. Your choice: Design\./);
  assert.doesNotMatch(part('conflict').textContent, /someone|somebody|another person/i);

  // Now the group was changed. Its present value stands there at once, also while the choice changes.
  current = { primary_billing_group_id: '', revision: 'rev-3' };
  await part('save').click();
  assert.match(part('conflict').textContent, /billing group was changed since you opened it\. Saved now: Unallocated\. Your choice: Design\./);
  assert.equal(part('save').disabled, false);
  assert.equal(ui.doc.activeElement?.getAttribute('data-testid'), 'billing-group-select-bob');
  await choose('eng_team');
  assert.match(part('conflict').textContent, /Saved now: Unallocated\. Your choice: Eng Team\./);
  await part('save').click();
  assert.deepEqual(saved.map(b => b.revision), ['rev-1', 'rev-2', 'rev-3']);
  assert.equal(!!part('conflict'), false);

  // Reset takes the message away without a write.
  await choose('design');
  current = { primary_billing_group_id: '', revision: 'rev-10' };
  await part('save').click();
  await part('reset').click();
  assert.equal(!!part('conflict'), false);
  assert.equal(!!part('save'), false);
  assert.equal(saved.length, 4);
});

test('a failed read of the groups keeps an unsaved billing group and the question before leaving', async t => {
  const { SessionContext, useSessionReads } = await load('lib/portal.ts');
  const { default: People } = await load('pages/people.tsx');
  const me = { principal: { user: 'operator', admin: true } };
  let down = false;
  const { api } = gateway({
    '/admin/api/entitlements': () => down ? Response.json({}, { status: 503 }) : Response.json({ groups, grants: [] }),
    '/admin/api/limits/members/bob/holds': () => Response.json({ holds: [{ request_id: 'r1', amount: usd(2), currency: 'USD', held_until: '2026-12-10T10:00:00Z', started_at: '2026-12-10T09:00:00Z', model: 'gpt-6', state: 'unconfirmed' }] }),
    'DELETE /admin/api/limits/members/bob/holds/r1': () => Response.json({ released: { request_id: 'r1' } }),
  });
  const ui = await open(t, '/people/bob', api);
  // The shell shares its reads, so a write reads the groups again below the page that is open.
  await ui.render(null);
  await ui.render(h(() => h(SessionContext.Provider, { value: useSessionReads(me) }, h(People, { hash: '' }))));
  const part = name => ui.el.by('data-testid', `billing-group-${name}-bob`);
  part('select').value = 'design';
  await part('select').emit('change');
  down = true;
  await ui.click('Release');
  await ui.click('Release');
  assert.equal(ui.el.by('data-testid', 'member-groups'), undefined, 'the groups could not be read');
  assert.ok(ui.el.by('role', 'alert'));
  assert.ok(part('save'), 'the choice is still there');
  assert.match(part('select').textContent, /Design/);
  let confirms = 0;
  ui.win.confirm = () => { confirms++; return false; };
  const leave = new CustomEvent('tollarch:before-navigate', { cancelable: true, detail: { to: '/people', go: () => {} } });
  await act(async () => { ui.win.dispatchEvent(leave); });
  assert.deepEqual([confirms, leave.defaultPrevented], [1, true]);

  down = false;
  await ui.click('Try again');
  assert.ok(ui.el.by('data-testid', 'member-groups'));
  assert.ok(part('save'));
});

async function openWithHistory(t, path, api) {
  const { default: People } = await load('pages/people.tsx');
  const ui = await mount(t, null, { api });
  const proto = ui.doc.body.constructor.prototype;
  const contains = proto.contains;
  openable(t);
  t.after(() => { proto.contains = contains; });
  globalThis.PopStateEvent ??= class extends Event {};
  globalThis.CSS ??= { escape: s => s };
  panelHistory(ui.win, path);
  await ui.render(h(People, { key: path, hash: '' }));
  const settle = () => act(async () => { await new Promise(r => setTimeout(r, 330)); });
  const back = () => act(async () => { ui.win.history.back(); });
  return { ...ui, settle, back, text: () => ui.el.textContent };
}

test('the member list limit panel lives in the address across Back and unsaved edits', async t => {
  const { api } = gateway();
  const ui = await openWithHistory(t, '/people?q=bob', api);
  await ui.find('button', n => n.getAttribute('aria-label') === 'Change the limit of Bob').click();
  assert.equal(ui.win.location.pathname + ui.win.location.search, '/people?q=bob&limit=bob');
  assert.match(ui.text(), /Change the limit of Bob/);

  // Back with no edits closes the panel back to the filtered list.
  await ui.back();
  assert.equal(ui.win.location.pathname + ui.win.location.search, '/people?q=bob');
  assert.doesNotMatch(ui.text(), /Change the limit of Bob/);

  // Back with unsaved edits asks first; Keep editing keeps the draft, Discard closes.
  await ui.find('button', n => n.getAttribute('aria-label') === 'Change the limit of Bob').click();
  await pick(ui, 'amount');
  await field(ui, 'limit-monthly').input('77');
  await ui.settle();
  await ui.back();
  assert.equal(ui.win.location.pathname + ui.win.location.search, '/people?q=bob&limit=bob');
  assert.match(ui.doc.body.textContent, /Discard unsaved changes\?/);
  await ui.doc.body.button('Keep editing').click();
  assert.equal(field(ui, 'limit-monthly').value, '77');
  assert.equal(ui.win.location.pathname + ui.win.location.search, '/people?q=bob&limit=bob');
  await ui.back();
  await ui.doc.body.button('Discard').click();
  assert.equal(ui.win.location.pathname + ui.win.location.search, '/people?q=bob');
  assert.doesNotMatch(ui.text(), /Change the limit of Bob/);
});

test('reloading at a member list limit panel address reopens the panel with filters intact', async t => {
  const { api } = gateway();
  const reloaded = await openWithHistory(t, '/people?q=bob&limit=bob', api);
  assert.match(reloaded.text(), /Change the limit of Bob/);
  assert.equal(reloaded.find('input', n => n.getAttribute('aria-label') === 'Name, email or group').value, 'bob');
});

test('the member page limit panel opens from its address and closes on Back', async t => {
  const { api } = gateway();
  const limit = await openWithHistory(t, '/people/bob?panel=limit', api);
  assert.match(limit.text(), /Change the limit of Bob/);
  await limit.back();
  assert.equal(limit.win.location.pathname + limit.win.location.search, '/people/bob');
  assert.doesNotMatch(limit.text(), /Change the limit of Bob/);
});

test('the member page groups panel opens from its address and closes on Back', async t => {
  const { api } = gateway();
  const groupsUi = await openWithHistory(t, '/people/bob?panel=groups', api);
  assert.match(groupsUi.text(), /Groups of Bob/);
  await groupsUi.back();
  assert.equal(groupsUi.win.location.pathname + groupsUi.win.location.search, '/people/bob');
  assert.doesNotMatch(groupsUi.text(), /Groups of Bob/);
});


test('a limit draft survives Cancel and a link to another page until discard', async t => {
  const { api } = gateway();
  const ui = await openWithHistory(t, '/people/bob?panel=limit', api);
  await pick(ui, 'amount');
  await field(ui, 'limit-monthly').input('77');
  await ui.settle();
  await ui.click('Cancel');
  assert.match(ui.doc.body.textContent, /Discard unsaved changes/);
  await ui.doc.body.button('Keep editing').click();
  const go = t.mock.fn();
  await act(async () => {
    const event = new CustomEvent('tollarch:before-navigate', { cancelable: true, detail: { to: '/inbox', go } });
    assert.equal(ui.win.dispatchEvent(event), false);
  });
  assert.equal(go.mock.callCount(), 0);
  assert.equal(field(ui, 'limit-monthly').value, '77');
  await ui.doc.body.button('Discard').click();
  assert.equal(go.mock.callCount(), 1);
  assert.deepEqual(ui.calls.filter(c => c.method === 'PUT'), []);
});

test('the invitation panel shows group access and saves a per-member limit before closing', async t => {
  const puts = [];
  const { api } = gateway({
    '/admin/api/entitlements': () => Response.json({ groups: [groups[0]], grants: [] }),
    'GET /admin/api/limits/groups/eng_team': () => Response.json({ revision: 1, paused: false, limits: [] }),
    '/admin/api/limits/groups/eng_team/preview': () => Response.json({ affected: 0, refused: 0, newly_refused: 0, unlimited: 0, unknown: 0, members: [] }),
    'PUT /admin/api/limits/groups/eng_team': (store, { body }) => {
      puts.push(body);
      return Response.json({ revision: body.revision + 1, paused: false, limits: body.limits });
    },
  });
  const ui = await openWithHistory(t, '/people?panel=invite', api);
  assert.match(ui.doc.body.textContent, /Models.*1 model/);
  assert.match(ui.doc.body.textContent, /Limit per member.*\$50\.00.*Monthly/);
  await ui.doc.body.button('Set limit for each member').click();
  await act(async () => { await new Promise(done => setTimeout(done, 20)); });
  const monthly = ui.doc.body.by('data-testid', 'invite-group-limits').all(n => n.name === 'monthlyUSD')[0];
  await monthly.input('20');
  await ui.settle();
  await act(async () => { await new Promise(done => setTimeout(done, 20)); });
  await ui.back();
  assert.match(ui.doc.body.textContent, /Discard unsaved changes\?/);
  await ui.doc.body.button('Keep editing').click();
  assert.equal(monthly.value, '20');
  const save = ui.doc.body.by('data-testid', 'invite-group-limits').all(n => n.tagName === 'BUTTON').find(n => n.textContent === 'Save limits');
  assert.equal(save.disabled, false);
  await save.closest('form').emit('submit');
  await act(async () => { await new Promise(done => setTimeout(done, 20)); });
  assert.deepEqual(puts, [{ revision: 1, limits: [{ period: 'monthly', currency: 'USD', amount: 20e6 }] }]);
});

test('the member list never opens two tasks from a mixed address', async t => {
  const { api } = gateway();
  const ui = await openWithHistory(t, '/people?limit=bob&panel=invite', api);
  assert.equal(ui.doc.body.tags('input').filter(n => n.name === 'email').length, 1);
  assert.doesNotMatch(ui.text(), /Change the limit of Bob/);
});

test('Manage opens one addressable service, then Back returns to the service list', async t => {
  const account = { id: 'svc_1', name: 'Report', owner: 'bob', disabled: false, revision: 1, groups: [], keys: [] };
  const { api } = gateway({ '/admin/api/service-accounts': () => Response.json({ service_accounts: [account] }) });
  const ui = await openWithHistory(t, '/people?services', api);
  const manage = ui.el.by('data-testid', 'sa-manage-svc_1');
  await manage.click();
  assert.equal(ui.win.location.search, '?services=svc_1');
  assert.equal(manage.getAttribute('aria-haspopup'), 'dialog');
  assert.equal(manage.getAttribute('aria-expanded'), 'true');
  assert.ok(ui.doc.body.by('data-testid', 'sa-keys-svc_1'));
  await ui.back();
  assert.equal(ui.win.location.search, '?services');
  assert.equal(manage.getAttribute('aria-expanded'), 'false');
  assert.equal(ui.win.history.length, 1);
});

test('BillingGroupField aborts an in-flight save on unmount and ignores late answers (#789)', async t => {
  const { BillingGroupField } = await load('components/billing-group-field.tsx');
  let putSignal;
  let resolvePut;
  let getCalls = 0;
  let savedCalls = 0;
  const api = (path, init = {}) => {
    if (init.method === 'PUT') {
      putSignal = init.signal;
      return new Promise(resolve => { resolvePut = resolve; });
    }
    getCalls++;
    return Response.json({ primary_billing_group_id: 'eng_team', revision: 'rev-1' });
  };
  const ui = await mount(t, h(BillingGroupField, {
    callerId: 'bob',
    groups,
    groupName: id => id,
    onSaved: () => { savedCalls++; },
  }), { api });
  const select = ui.el.by('data-testid', 'billing-group-select-bob');
  select.value = 'design';
  await select.emit('change');
  await ui.el.by('data-testid', 'billing-group-save-bob').click();
  assert.ok(putSignal instanceof AbortSignal, 'PUT must carry an AbortSignal');
  assert.equal(putSignal.aborted, false);
  const readsBeforeUnmount = getCalls;

  await ui.render(null);
  assert.equal(putSignal.aborted, true, 'unmount must abort the in-flight PUT');

  await act(async () => {
    resolvePut(Response.json({ error: { type: 'conflict' } }, { status: 409 }));
  });
  assert.equal(savedCalls, 0);
  assert.equal(getCalls, readsBeforeUnmount, 'late 409 after unmount must not read again');
});

test('BillingGroupField finishes rereading after an A-B-A revision bounce and Reset clears a remembered refusal (#789)', async t => {
  const { BillingGroupField } = await load('components/billing-group-field.tsx');
  const pendingGets = [];
  let initialDone = false;
  let current = { primary_billing_group_id: 'eng_team', revision: 'rev-1' };
  const api = (_path, init = {}) => {
    if (init.method === 'PUT') {
      return Response.json({ error: { type: 'conflict' } }, { status: 409 });
    }
    if (!initialDone) {
      initialDone = true;
      return Response.json(current);
    }
    return new Promise((resolve, reject) => {
      pendingGets.push({ signal: init.signal, resolve });
      init.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
    });
  };
  const renderField = rev => h(BillingGroupField, {
    callerId: 'bob',
    groups,
    groupName: id => id === 'eng_team' ? 'Eng Team' : id === 'design' ? 'Design' : id,
    accountRevision: rev,
  });
  const ui = await mount(t, renderField('A'), { api });
  const part = name => ui.el.by('data-testid', `billing-group-${name}-bob`);
  part('select').value = 'design';
  await part('select').emit('change');

  // 1. Trigger 409 -> readAgain starts (pendingGets[0]).
  await act(async () => { part('save').click(); });
  assert.equal(pendingGets.length, 1);

  // 2. Account revision moves A -> B -> A while reads are in flight.
  await ui.render(renderField('B'));
  assert.equal(pendingGets[0].signal.aborted, true);
  assert.equal(pendingGets.length, 2);

  await ui.render(renderField('A'));
  assert.equal(pendingGets[1].signal.aborted, true);
  assert.equal(pendingGets.length, 3, 'A -> B -> A bounce must start a fresh read for the new A state');

  // Suppose that read fails -> unread notice appears; clicking Reset clears the refusal and re-reads cleanly.
  current = { primary_billing_group_id: 'eng_team', revision: 'rev-3' };
  await act(async () => {
    pendingGets[2].resolve(Response.json({}, { status: 503 }));
  });
  assert.ok(part('conflict'));

  await act(async () => { part('reset').click(); });
  assert.equal(pendingGets.length, 4);
  await act(async () => {
    pendingGets[3].resolve(Response.json(current));
  });
  assert.equal(!!part('conflict'), false);

  // Picking a new draft and observing a later account revision C must NOT show a stale "account was changed" conflict.
  part('select').value = 'design';
  await part('select').emit('change');
  await ui.render(renderField('C'));
  assert.equal(pendingGets.length, 5);
  await act(async () => {
    pendingGets[4].resolve(Response.json({ primary_billing_group_id: 'eng_team', revision: 'rev-4' }));
  });
  assert.equal(!!part('conflict'), false, 'Reset must have cleared the remembered refusal');
});

test('a failed reload of the people list keeps an unsaved billing group and the question before leaving (#789)', async t => {
  const { SessionContext, useSessionReads } = await load('lib/portal.ts');
  const { default: People } = await load('pages/people.tsx');
  const me = { principal: { user: 'operator', admin: true } };
  let peopleDown = false;
  const { api } = gateway({
    '/admin/api/people': () => peopleDown
      ? Response.json({}, { status: 503 })
      : Response.json({ people: [bob, eve], everyone_limit_set: true, limits_timezone: 'UTC' }),
    '/admin/api/limits/members/bob/holds': () => Response.json({ holds: [{ request_id: 'r1', amount: usd(2), currency: 'USD', held_until: '2026-12-10T10:00:00Z', started_at: '2026-12-10T09:00:00Z', model: 'gpt-6', state: 'unconfirmed' }] }),
    'DELETE /admin/api/limits/members/bob/holds/r1': () => Response.json({ released: { request_id: 'r1' } }),
  });
  const ui = await open(t, '/people/bob', api);
  await ui.render(null);
  await ui.render(h(() => h(SessionContext.Provider, { value: useSessionReads(me) }, h(People, { hash: '' }))));
  const part = name => ui.el.by('data-testid', `billing-group-${name}-bob`);
  part('select').value = 'design';
  await part('select').emit('change');

  peopleDown = true;
  await ui.click('Release');
  await ui.click('Release');
  assert.ok(ui.el.by('role', 'alert'), 'failed reload of people shows an error notice');
  assert.ok(part('save'), 'the unsaved billing group choice stays mounted');
  assert.equal(part('select').tags('option').find(o => o.selected)?.value ?? part('select').value, 'design');

  let confirms = 0;
  ui.win.confirm = () => { confirms++; return false; };
  const leave = new CustomEvent('tollarch:before-navigate', { cancelable: true, detail: { to: '/people', go: () => {} } });
  await act(async () => { ui.win.dispatchEvent(leave); });
  assert.deepEqual([confirms, leave.defaultPrevented], [1, true]);

  peopleDown = false;
  await ui.click('Try again');
  assert.equal(!!ui.el.by('role', 'alert'), false);
  assert.ok(part('save'));
});
