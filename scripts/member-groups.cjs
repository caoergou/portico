// The group list and the panel that changes which models a group may use.
const assert = require('node:assert/strict');
const test = require('node:test');
const { act, h, load, markup, mount, openable } = require('./member-fixture.cjs');

const failure = (status, id) => Response.json({ message: 'private detail' }, { status, headers: { 'X-Tollarch-Request-Id': id } });
const summary = (id, change = {}) => ({ public_model: id, status: 'ready', providers: ['p'], member_groups: [], inherited_groups: [], all_members: false,
  supplier_status: 'working', model_type: 'chat', price: { currency: 'USD', source: 'x', input: 2, output: 8 }, context: 400000, ...change });
const directory = models => ({ channels: [], channel_status: {}, route_stats: {}, model_clients: {}, protocols: [], groups: [],
  stats_30d: { available: false }, model_summaries: Object.fromEntries(models.map(m => [m.public_model, m])) });
const many = (n, change) => Array.from({ length: n }, (_, i) => summary(['gpt-', 'claude-', 'qwen-', 'glm-', 'kimi-'][i % 5] + i, change));
const staff = { name: 'staff', admin: false, members: ['a', 'b'], allow: [], limits: [] };
const nobody = { affected: 0, refused: 0, newly_refused: 0, unlimited: 0, unknown: 0, members: [] };
/** A change is previewed once typing has paused. */
const previewed = () => act(() => new Promise(done => setTimeout(done, 350)));
const text = n => n.textContent.replace(/\s+/g, ' ').trim();
const LIST = '/admin/api/channels?model_metrics=1', ACCESS = '/admin/api/entitlements';
// What the gateway says about a group that has nothing but these models.
const access = (models, change = {}) => ({ all_models: false, providers: [], patterns: [], models, configured: [], other: [], revision: 'r1', ...change });
const managed = (models, group, list) => models.filter(m => m[list].includes(group)).map(m => 'managed/' + m.public_model);
const entitled = (groups, models, configured = []) => ({ grants: [], configured_models: configured, groups: groups.map(g => ({ member_limits: [],
  access: access(managed(models, g.name, 'member_groups'), { configured: managed(models, g.name, 'inherited_groups'), revision: revision(models, g.name) }), ...g })) });
// Changes when the grants of this group do, and never because of another group.
const revision = (models, group) => 'r:' + models.filter(m => m.member_groups.includes(group) && !m.inherited_groups.includes(group)).map(m => m.public_model).join();

async function list(t, { groups = [staff], models = [], pools = [], configured, lang = 'en', hash = '#people?groups', api = () => undefined } = {}) {
  const { default: People } = await load('pages/people.tsx');
  const answers = {
    '/admin/api/people': { people: [], limits_timezone: 'Asia/Shanghai' }, '/portal/api/me': { principal: { user: 'root', admin: true } }, '/auth/info': {},
    [ACCESS]: entitled(groups, models, configured), '/admin/api/budget-pools': { pools }, [LIST]: directory(models),
    '/admin/api/limits/everyone': { revision: 1, limits: [] },
    '/admin/api/limits/groups/staff/preview': nobody,
    '/admin/api/budget-pools/staff/preview': { group_id: 'staff', name: 'Staff', shared_pool_enabled: true, shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 0, blocks: false },
    '/admin/api/budget-pools/staff/use': { limits: [] },
    '/admin/api/limits/everyone/preview': { ...nobody, without_limit: 0, service_accounts_without_limit: [] },
  };
  const ui = await mount(t, h(People, { hash }), { prefs: { 'tollarch-lang': lang },
    api: (path, options) => api(path, options) ?? (answers[path] ?? answers[path.replace(/(\/preview)\?.*/, '$1')] ? Response.json(answers[path] ?? answers[path.replace(/\?.*/, '')]) : failure(503, 'offline')) });
  ui.row = name => ui.el.by('data-group', name);
  ui.cells = name => ui.row(name).tags('td').map(text);
  return ui;
}

// A gateway that saves the models of a group in one write, all or nothing.
function policies(models, groups = [staff], configured) {
  const state = new Map(models.map(m => [m.public_model, { groups: [...m.member_groups], inherited_groups: m.inherited_groups }]));
  const writes = [];
  const now = () => models.map(m => ({ ...m, inherited_groups: state.get(m.public_model).inherited_groups,
    member_groups: [...new Set([...state.get(m.public_model).groups, ...state.get(m.public_model).inherited_groups])] }));
  const answer = path => path === LIST ? directory(now()) : path === ACCESS ? entitled(groups, now(), configured) : undefined;
  const gateway = { writes, state };
  gateway.api = (path, { method, body }) => {
    if (gateway.hold?.has(path)) return new Promise(done => gateway.hold.get(path).push(() => done(Response.json(answer(path)))));
    if (answer(path)) return Response.json(answer(path));
    const group = /^\/admin\/api\/groups\/([^/]+)\/models$/.exec(path)?.[1];
    if (!group || method !== 'PUT') return undefined;
    const { add, remove, revision: read } = JSON.parse(body);
    if (read !== revision(now(), group)) return failure(409, 'req-changed');
    for (const id of [...add, ...remove]) if (state.get(id.replace('managed/', '')).inherited_groups.includes(group)) {
      return Response.json({ error: { type: 'configured_model' } }, { status: 400, headers: { 'X-Tollarch-Request-Id': 'req-locked' } });
    }
    writes.push([group, add, remove]);
    for (const id of add) state.get(id.replace('managed/', '')).groups.push(group);
    for (const id of remove) { const policy = state.get(id.replace('managed/', '')); policy.groups = policy.groups.filter(g => g !== group); }
    return Response.json({ revision: revision(now(), group) });
  };
  return gateway;
}

async function panel(t, models, { lang = 'en', groups, configured, api = () => undefined } = {}) {
  const gateway = policies(models, groups, configured);
  const ui = await list(t, { models, api: (...call) => api(...call) ?? gateway.api(...call), lang, groups });
  await ui.el.by('data-testid', 'group-models-staff').click();
  const sheet = () => ui.el.by('data-sheet', '');
  const rows = () => sheet().all(n => n.attrs.has('data-model-id'));
  return Object.assign(ui, { gateway, sheet, rows, ids: () => rows().map(n => n.getAttribute('data-model-id')),
    row: id => sheet().by('data-model-id', id), box: id => sheet().by('data-model-id', id).tags('input')[0],
    family: key => sheet().by('data-family', key), count: key => sheet().by('data-family', key).closest('section').tags('button')[0].textContent,
    filter: by => sheet().by('data-filter', by), bar: () => text(sheet().by('data-testid', 'group-model-bar').children[0]),
    search: value => sheet().by('type', 'search').input(value) });
}

test('a group shows the number of its models by family, in the same space for 1, 18 and 200', async t => {
  const models = many(200).map((m, i) => ({ ...m, member_groups: ['big', ...(i < 18 ? ['mid'] : []), ...(i < 1 ? ['one'] : [])], inherited_groups: i < 3 ? ['mid'] : [] }));
  const groups = ['big', 'mid', 'one', 'none'].map(name => ({ ...staff, name }));
  const ui = await list(t, { groups, models });
  const cell = name => ui.row(name).tags('td')[2];
  const name = n => ui.el.by('data-testid', 'group-models-' + n);
  assert.equal(name('big').textContent, '200 models');
  assert.equal(name('mid').textContent, '18 models');
  assert.equal(name('one').textContent, '1 model');
  assert.equal(name('none').textContent, 'No models');
  assert.equal(name('mid').getAttribute('aria-label'), 'Mid: 18 models. Model access');
  assert.equal(name('mid').tagName, 'BUTTON');
  // One line of at most three families and the rest, which never wraps.
  const families = n => cell(n).all(x => /\btruncate\b/.test(x.getAttribute('class') ?? '')).map(text);
  assert.deepEqual(families('big'), ['Claude 40 · GPT 40 · Qwen 40 · Other 80']);
  assert.deepEqual(families('one'), ['GPT 1']);
  assert.deepEqual(families('none'), []);
  const [line] = families('mid');
  assert.equal(line.match(/\d+/g).reduce((sum, n) => sum + Number(n), 0), 18);
  for (const n of ['big', 'mid', 'one']) assert.equal(cell(n).children.length, cell('big').children.length);
  assert.ok(!models.some(m => ui.row('big').textContent.includes(m.public_model)));
});

test('the refresh button of Members reads what the open tab shows once, and keeps the list and a typed limit', async t => {
  const settle = () => act(() => new Promise(done => setTimeout(done, 20)));
  const shared = ['/admin/api/people', ACCESS, '/admin/api/budget-pools'];
  for (const [hash, also] of [['#people', []], ['#people?groups', [LIST, '/admin/api/limits/everyone', '/admin/api/limits/everyone/preview']], ['#people?services', ['/admin/api/service-accounts']]]) await t.test(hash, async t => {
    const waiting = [];
    let hold = false;
    const ui = await list(t, { hash, models: many(2), api: path => {
      if (hold) return new Promise(done => waiting.push(done)).then(() => failure(503, 'req-later'));
      return path === '/admin/api/service-accounts' ? Response.json({ service_accounts: [] }) : undefined;
    } });
    await settle();
    const typed = hash.endsWith('groups') && ui.el.tags('input').find(n => n.getAttribute('inputMode') === 'decimal' || n.getAttribute('inputmode') === 'decimal');
    if (typed) await typed.input('12');
    const shown = text(ui.el), before = ui.calls.length;
    hold = true;
    await ui.click('Refresh');
    assert.deepEqual(ui.calls.slice(before).map(c => new URL(c.url)).map(u => u.pathname + u.search).filter(p => !p.includes('?limits=')).sort(), [...shared, ...also].sort());
    assert.equal(text(ui.el), shown, 'nothing disappears while it is read again');
    if (typed) assert.equal(typed.value, '12');
    waiting.forEach(done => done());
    await settle();
    // A failed read is said, never an old list that looks new.
    assert.match(text(ui.el), /Request ID req-later/);
    if (hash === '#people') assert.equal(text(ui.el).match(/Request ID/g).length, 2, 'the groups and the people');
  });
});

test('the default limit says when it could not be read again, and keeps what is typed', async t => {
  let failed = false;
  const ui = await list(t, { hash: '#people?groups', models: many(2), api: path => failed && path === '/admin/api/limits/everyone' ? failure(503, 'req-limit') : undefined });
  await act(() => new Promise(done => setTimeout(done, 20)));
  const editor = ui.el.by('data-testid', 'everyone-limit');
  const typed = editor.tags('input')[0];
  await typed.input('12');
  assert.doesNotMatch(text(editor), /Request ID/);
  failed = true;
  await ui.click('Refresh');
  await act(() => new Promise(done => setTimeout(done, 20)));
  assert.equal(text(editor).match(/Request ID req-limit/g)?.length, 1);
  assert.equal(typed.value, '12');
});

test('a row says what the gateway answered, and never reads the grants', async t => {
  const kinds = [['tool', 'All APIs', '全部接口'], ['mcp', 'All MCP servers', '全部 MCP 服务'], ['skill', 'All skills', '全部技能'], ['sandbox', 'All sandboxes', '全部沙箱']];
  const attack = '<img src=x onerror=1>', managed = { id: 'managed' }, mock = { id: 'mock', name: 'Mock' };
  const group = (name, models, change) => ({ ...staff, name, allow: ['model:*'], access: access(models, change) });
  const both = ['managed/gpt-a', 'managed/gpt-b'];
  const groups = [
    group('every', [...both, 'mock/echo'], { all_models: true, providers: [managed, mock] }), group('hosted', both, { providers: [managed] }),
    group('scoped', ['mock/echo'], { providers: [mock] }), group('configured', ['mock/echo']), group('mixed', ['managed/gpt-a', 'mock/echo']),
    group('empty', []), group('waiting', [], { providers: [managed] }),
    group('other', [], { other: [...kinds.flatMap(([k]) => [k + ':*', k + ':vendor/*']), attack] }),
    { ...group('root', [...both, 'mock/echo'], { all_models: true, providers: [managed, mock], other: ['*'] }), admin: true },
    { ...staff, name: 'unread', access: undefined },
  ];
  const models = [summary('gpt-a', { family: 'gpt' }), summary('gpt-b', { family: 'gpt' })];
  const configured = [{ public_model: 'mock/echo', price: null }];
  for (const [lang, all, count, one, none, unread, hosted, scoped, includes, everything, other] of [
    ['en', 'All models', '2 models', '1 model', 'No models', 'Models could not be read', 'All models of connected providers', 'All models from Mock', 'Includes: ', 'Everything', 'Other permissions: '],
    ['zh-CN', '全部模型', '2 个模型', '1 个模型', '未开放模型', '模型读取失败', '已接入供应商的全部模型', 'Mock 的全部模型', '包括：', '全部能力', '其他权限：']]) await t.test(lang, async t => {
    const ui = await list(t, { groups, models, configured, lang });
    const button = name => ui.el.by('data-testid', 'group-models-' + name)?.textContent;
    const line = name => text(ui.row(name).tags('td')[2]);
    assert.deepEqual(['every', 'hosted', 'scoped', 'configured', 'mixed', 'empty', 'waiting', 'other', 'unread'].map(button),
      [all, count, one, one, count, none, hosted, none, unread]);
    assert.ok(line('hosted').endsWith(includes + hosted));
    assert.ok(line('scoped').endsWith(includes + scoped));
    assert.ok(!line('every').includes(includes + hosted) && !line('configured').includes(includes) && !line('waiting').includes(includes));
    // The families add up to the models, those of the configuration file included.
    assert.match(line('mixed'), /GPT\s1 · \S+\s1$/);
    // An administrator group has nothing to change here, so its summary is no button.
    assert.equal(button('root'), undefined);
    assert.ok(line('root').startsWith(all) && line('root').endsWith(other + everything));
    const zh = lang !== 'en', names = kinds.flatMap(([, en, cn]) => zh ? [cn, 'vendor 的' + cn] : [en, en + ' from vendor']);
    assert.ok(line('other').endsWith(other + [...names, attack].join(' · ')));
    assert.equal(ui.row('other').tags('img').length, 0);
  });
});

test('a list that could not be read is unknown, never empty', async t => {
  const ui = await list(t, { groups: [{ ...staff, access: undefined, member_limits: undefined }], api: path =>
    path === LIST || path === '/admin/api/budget-pools' ? failure(503, 'req-down') : undefined });
  const [, , models, each, whole] = ui.cells('staff');
  assert.match(models, /Models could not be read/);
  assert.match(each, /Limit could not be read/);
  assert.match(whole, /Limit could not be read/);
  assert.doesNotMatch(models + each + whole, /No models|Not set/);
  assert.match(ui.el.textContent, /req-down/);
});

test('the limit per member and the shared group limit are separate columns', async t => {
  const usd = (layer, period, amount) => ({ layer, period, currency: 'USD', amount });
  const pool = (id, spent) => ({ group_id: id, name: '', shared_pool_enabled: true, shared_pool_currency: 'USD', shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0,
    shared_pool_monthly_micros: 200e6, spent_monthly_micros: spent, held_monthly_micros: 20e6,
    monthly_state: { 139e6: 'ok', 140e6: 'near', 180e6: 'reached' }[spent] });
  const week = usd('everyone', 'weekly', 10e6);
  // The page repeats what the gateway decided for each period, whatever the group's own limits say.
  const groups = [{ ...staff, name: 'bare', member_limits: [usd('everyone', 'monthly', 30e6), week] },
    { ...staff, name: 'own', limits: [], member_limits: [usd('group', 'monthly', 50e6), week], joined_by: ['people'], source: 'config' },
    { ...staff, name: 'paused', member_limits: [usd('group', 'monthly', 0), usd('group', 'weekly', 0), usd('everyone', 'daily', 5e6)] }, { ...staff, name: 'full' }];
  const ui = await list(t, { groups, pools: [pool('own', 140e6), pool('full', 180e6), pool('bare', 139e6)] });
  assert.deepEqual(ui.row('own').closest('table').tags('th').map(text), ['Group', 'Members', 'Models', 'Limit per member (UTC+8)', 'Shared group limit (UTC+8)', 'Set limits']);
  assert.ok(ui.el.tags('p').some(n => /@4xl:hidden/.test(n.getAttribute('class')) && n.textContent === 'Spending limits (UTC+8)'));
  const own = ui.cells('own');
  assert.match(own[0], /^Own.*Joined at sign-in: people · In the configuration file$/);
  assert.match(own[3], /\$50\.00Monthly.*Weekly default for everyone: \$10\.00$/);
  assert.doesNotMatch(own[3], /Monthly default/);
  assert.match(own[4], /\$160\.00 \/ \$200\.00Monthly · 80% Near limit$/);
  assert.match(ui.cells('full')[4], /100% Limit reached$/);
  assert.match(ui.cells('bare')[4], /79%$/);
  assert.match(ui.cells('bare')[3], /^Limit per memberMonthly default for everyone: \$30\.00Weekly default for everyone: \$10\.00$/);
  assert.equal(ui.cells('paused')[3], 'Limit per memberSpending paused');
  assert.match(ui.cells('paused')[4], /Not set$/);
  // Only a member without any limit has none.
  assert.match(ui.cells('full')[3], /Not set$/);
  // A group at its limit comes first, then one near it.
  assert.deepEqual(ui.el.all(n => n.attrs.has('data-group')).map(n => n.getAttribute('data-group')), ['full', 'own', 'bare', 'paused']);
});

test('a stacked row leaves out a limit that is not set, and keeps one that could not be read', async t => {
  const ui = await list(t, { groups: [staff, { ...staff, name: 'unread', member_limits: undefined }] });
  const hidden = (name, id) => /@max-4xl:hidden/.test(ui.row(name).by('data-testid', `group-${id}-${name}`).getAttribute('class'));
  assert.deepEqual([hidden('staff', 'each'), hidden('staff', 'pool'), hidden('unread', 'each')], [true, true, false]);
});

test('the shared limit says who used it up, people and service accounts, the highest amount first', async t => {
  const pool = { group_id: 'staff', name: 'Staff', shared_pool_enabled: true, shared_pool_currency: 'USD', shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 14e6 };
  const people = [{ user: 'a', name: 'Ann', source: 'sign-in', groups: ['staff'], calls: 1, spent: {}, pending_cost_rows: 0 }];
  const row = (user, spent, held = 0, unpriced_requests = 0) => ({ user, spent, held, unpriced_requests });
  const month = { layer: 'group_pool', label: 'Staff', group: 'staff', period: 'monthly', currency: 'USD', limit: 14e6, spent: 13.7e6, held: 0.23e6, remaining: 0.07e6, used_percent: 99, state: 'near', unpriced_requests: 1 };
  const callers = [row('a', 7.5e6, 0.2e6), row('svc-1', 3.6e6), row('b', null, null), row('c', 1e6), row('d', 0.9e6), row('e', 0.8e6), row('f', 0, 0, 1)];
  let answer = () => failure(503, 'use-offline');
  const ui = await list(t, { pools: [pool], hash: '#people?groups&budget=staff&mode=pool', api: path =>
    path === '/admin/api/people' ? Response.json({ people, service_accounts: [{ id: 'svc-1', name: 'Weekly report' }], limits_timezone: 'UTC' })
      : path === '/admin/api/budget-pools/staff/use' ? answer() : undefined });
  const use = () => ui.el.by('data-testid', 'shared-use');
  assert.match(text(use()), /Who used it.*use-offline/, 'a failed read is no empty list');
  answer = () => Response.json({ limits: [{ ...month, callers }] });
  await use().button('Try again').click();
  assert.match(text(use()), /This month · \$13\.93 \/ \$14\.00\s*99% Near limit/);
  assert.deepEqual(use().tags('li').map(text), ['Ann$7.70', 'Weekly report · Service account$3.60', 'bUsage unknown', 'c$1.00', 'd$0.90']);
  assert.deepEqual(use().tags('a').map(a => a.getAttribute('href')), ['/people/a', '/people?services=svc-1']);
  await use().button('Show all 7').click();
  assert.equal(text(use().tags('li')[6]), 'f$0.00, incomplete');
  assert.ok(ui.el.by('data-testid', 'shared-pool-editor'), 'the limit can be changed below');
});

test('the shared limit reconciles separately rounded shares without moving a cent between callers', async t => {
  const { setDisplayCurrency } = await load('lib/currency.ts');
  const pool = { group_id: 'staff', name: 'Staff', shared_pool_enabled: true, shared_pool_currency: 'USD', shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 10e6 };
  const row = (spent, held = 0) => ({ spent, held, unpriced_requests: 0 });
  async function show(t, rows, { currency, lang, source = 'USD', ...change } = {}) {
    if (currency) {
      setDisplayCurrency(currency);
      t.after(() => setDisplayCurrency(undefined));
    }
    const callers = rows.map((r, i) => ({ ...r, user: 'user-' + i }));
    const spent = rows.reduce((sum, r) => sum + r.spent, 0);
    const held = rows.reduce((sum, r) => sum + r.held, 0);
    const month = { layer: 'group_pool', label: 'Staff', group: 'staff', period: 'monthly', currency: source, limit: 10e6,
      spent, held, used_percent: Math.floor((spent + held) / 1e5), state: 'ok', unpriced_requests: 0, callers, ...change };
    const ui = await list(t, { pools: [pool], lang, hash: '#people?groups&budget=staff&mode=pool', api: path =>
      path === '/admin/api/budget-pools/staff/use' ? Response.json({ limits: [month] }) : undefined });
    return ui.el.by('data-testid', 'shared-use-monthly');
  }
  await t.test('the total includes holds and rounds only once', async t => {
    const use = await show(t, [row(1004000), row(1000000, 4000)]);
    assert.match(text(use), /\$2\.01 \/ \$10\.00/);
    assert.deepEqual(use.tags('li').map(text), ['user-0$1.00', 'user-1$1.00']);
    assert.match(text(use), /\$0\.01 less than the total.*rounded separately/);
  });
  await t.test('a half cent rounds up on each row, also without a conversion rate', async t => {
    const use = await show(t, [row(1005000), row(1005000)], { currency: { display: 'CNY', rates: {} } });
    assert.match(text(use), /\$2\.01 \/ \$10\.00/);
    assert.deepEqual(use.tags('li').map(text), ['user-0$1.01', 'user-1$1.01']);
    assert.match(text(use), /\$0\.01 more than the total.*rounded separately/);
  });
  await t.test('use the display rate once for each figure and label the difference in that currency', async t => {
    const use = await show(t, [row(125500), row(125500)], { lang: 'zh-CN', currency: { display: 'CNY', rates: { CNY: 0.125 } } });
    assert.match(text(use), /2\.01 \/ 80\.00 CNY/);
    assert.match(text(use), /四舍五入.*少 0\.01 CNY/);
  });
  await t.test('the displayed sum can also differ after conversion at half a cent', async t => {
    const use = await show(t, [row(4200), row(2100)], { currency: { display: 'CNY', rates: { CNY: 0.14 } } });
    assert.match(text(use), /0\.05 \/ 71\.43 CNY/);
    assert.deepEqual(use.tags('li').map(text), ['user-00.03 CNY', 'user-10.01 CNY']);
    assert.match(text(use), /0\.01 CNY less than the total.*converted and rounded separately/);
    assert.doesNotMatch(text(use), /because each amount is rounded/);
  });
  await t.test('a tiny amount and two rows rounded up can coexist', async t => {
    const use = await show(t, [row(1005000), row(1000000, 5000), row(1)]);
    assert.match(text(use), /\$2\.01 \/ \$10\.00/);
    assert.deepEqual(use.tags('li').map(text), ['user-0$1.01', 'user-1$1.01', 'user-2< $0.01']);
    assert.match(text(use), /total includes amounts below \$0\.01.*[Rr]ounding.*rows/);
    assert.doesNotMatch(text(use), /more than the total|less than the total/);
  });
  await t.test('converted shares can include a row below one cent', async t => {
    const use = await show(t, [row(2100), row(2100), row(2100), row(2100), row(1)],
      { currency: { display: 'CNY', rates: { CNY: 0.14 } } });
    assert.match(text(use), /0\.06 \/ 71\.43 CNY/);
    assert.equal(use.tags('li').length, 5);
    assert.match(text(use.tags('li')[4]), /< 0\.01 CNY/);
    assert.match(text(use), /total includes amounts below 0\.01 CNY.*converted and rounded separately/);
    assert.doesNotMatch(text(use), /more than the total|less than the total/);
  });
  for (const [name, rates] of [
    ['the converted total overflows', { JPY: 1e308, CNY: 1e308 }],
    ['a positive share converts to zero', { JPY: 1e-320, CNY: 1e-315 }],
  ]) await t.test(name, async t => {
    const use = await show(t, [row(2000000), row(1)], { source: 'JPY', currency: { display: 'CNY', rates } });
    assert.equal(use.tags('li').length, 2);
    assert.match(text(use), /< 0\.01 CNY/);
    assert.doesNotMatch(text(use), /rounded separately|total includes amounts below/);
  });
  await t.test('wait for all seven rows', async t => {
    const use = await show(t, Array.from({ length: 7 }, () => row(1004000)));
    assert.equal(use.tags('li').length, 5);
    assert.doesNotMatch(text(use), /rounded separately/);
    await use.button('Show all 7').click();
    assert.equal(use.tags('li').length, 7);
    assert.match(text(use), /\$0\.03 less than the total.*rounded separately/);
  });
  await t.test('a less-than sign is not a rounded zero', async t => {
    const use = await show(t, [row(1004000), row(5000)]);
    assert.match(text(use), /< \$0\.01/);
    assert.match(text(use), /total includes amounts below \$0\.01/);
    assert.doesNotMatch(text(use), /rounded separately/);
  });
  for (const [name, rows, change] of [
    ['exact', [row(1e6), row(2e6)], {}],
    ['raw values disagree', [row(1004000), row(1004000)], { spent: 2009000 }],
    ['unknown', [row(1004000), row(null, null)], { spent: null, held: null, state: 'unknown', used_percent: null }],
    ['unpriced', [row(1004000), { ...row(1004000), unpriced_requests: 1 }], { unpriced_requests: 1 }],
  ]) await t.test(name, async t => {
    const use = await show(t, rows, change);
    assert.equal(use.tags('li').length, 2);
    assert.doesNotMatch(text(use), /rounded separately|total includes amounts below/);
    if (name === 'unknown') assert.match(text(use), /Usage unknown/);
    if (name === 'unpriced') assert.match(text(use), /incomplete/);
  });
});

test('the limits panel says which amount each member has and which the group shares', async t => {
  const pool = { group_id: 'staff', name: 'Staff', shared_pool_enabled: true, shared_pool_currency: 'USD', shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 200e6 };
  const puts = [];
  const ui = await list(t, { pools: [pool], api: (path, { method, body }) => {
    if (method === 'PUT') { puts.push([path, JSON.parse(body)]); return Response.json({ revision: 2, paused: false, limits: JSON.parse(body).limits }); }
    return path === '/admin/api/limits/groups/staff' ? Response.json({ revision: 1, paused: false, limits: [{ period: 'daily', currency: 'USD', amount: 360e6 }] }) : undefined;
  } });
  await ui.el.by('data-testid', 'group-budget-staff').click();
  const sheet = () => ui.el.by('data-sheet', '');
  assert.match(text(sheet()), /Limit per memberEvery member has this amount.*Shared group limitAll members and service accounts together.*Both limits apply/);
  assert.match(text(sheet()), /Each member of this group can spend this much/);
  const field = name => sheet().tags('input').find(n => n.name === name);
  const typed = async (tab, name, value) => { await ui.el.by('data-testid', 'budget-mode-' + tab).click(); await field(name).input(value); };
  await typed('pool', 'pool-daily', '7');
  await typed('limits', 'weeklyUSD', '9');
  await ui.el.by('data-testid', 'budget-mode-pool').click();
  assert.equal(field('pool-daily').value, '7');
  await ui.el.by('data-testid', 'budget-mode-limits').click();
  assert.equal(field('weeklyUSD').value, '9');
  await field('weeklyUSD').input('');
  assert.match(text(field('dailyUSD').closest('label')), /Current · \$360\.00$/);
  await field('monthlyUSD').input('40');
  assert.equal(sheet().button('Save limits').disabled, true, 'the effect is not known yet');
  await previewed();
  assert.equal(sheet().button('Save limits').type, 'submit', 'Enter in a field saves');
  await field('monthlyUSD').closest('form').emit('submit');
  assert.deepEqual(puts, [['/admin/api/limits/groups/staff', { revision: 1, limits: [{ period: 'daily', currency: 'USD', amount: 360e6 }, { period: 'monthly', currency: 'USD', amount: 40e6 }] }]]);
  await ui.el.by('data-testid', 'budget-mode-pool').click();
  assert.match(text(sheet()), /members and service accounts of this group together can spend this much/);
  assert.equal(field('pool-monthly').value, '200');
  const enabled = sheet().tags('input').find(n => n.type === 'checkbox');
  assert.equal(text(enabled.closest('label')), 'Turn on shared group limit');
  assert.equal(enabled.checked, true);
  await enabled.click();
  assert.equal(enabled.checked, false);
  assert.equal(puts.length, 1, 'the draft waits for Save');
  // The short placeholder fits, and what an empty period means stands once below the fields.
  assert.equal(field('pool-weekly').getAttribute('placeholder'), 'Not set');
  assert.equal(text(sheet()).match(/Leave a period blank to remove that period's shared limit when you save/g).length, 1);
});

test('a lower limit per member asks only when it blocks somebody, and a draft survives a save by someone else', async t => {
  const path = '/admin/api/limits/groups/staff', puts = [];
  let doc = { revision: 1, paused: false, limits: [{ period: 'monthly', currency: 'USD', amount: 90e6 }] }, asked, offline = false;
  const ui = await list(t, { api: (url, { method, body }) => {
    if (url.startsWith(path + '/preview')) {
      asked = JSON.parse(new URLSearchParams(url.split('?')[1]).get('limits'));
      return Response.json(asked.some(l => l.period === 'monthly' && l.amount < 50e6) ? { ...nobody, affected: 2, refused: 2, newly_refused: 1, members: [
        { user: 'a', name: 'Ann', refused: true, period: 'monthly', currency: 'USD', used: 60e6 }, { user: 'b', name: 'Bo', refused: true, period: 'monthly', currency: 'USD', used: 95e6 }] } : { ...nobody, affected: 2, members: [] });
    }
    if (url !== path) return undefined;
    if (method !== 'PUT') return offline ? failure(503, 'limits-offline') : Response.json(doc);
    const sent = JSON.parse(body);
    puts.push(sent);
    if (sent.revision !== doc.revision) return failure(409, 'stale');
    doc = { ...doc, revision: doc.revision + 1, limits: sent.limits };
    return Response.json(doc);
  } });
  ui.win.dispatchEvent ??= () => true;
  openable(t);
  await ui.el.by('data-testid', 'group-budget-staff').click();
  const sheet = () => ui.el.by('data-sheet', '');
  const field = name => sheet().tags('input').find(n => n.name === name);
  const submit = () => field('monthlyUSD').closest('form').emit('submit');
  const dialog = () => document.body.by('data-testid', 'limit-confirm-dialog') ?? ui.el.by('data-testid', 'limit-confirm-dialog');

  await field('monthlyUSD').input('70');
  await previewed();
  assert.deepEqual(asked, [{ period: 'monthly', currency: 'USD', amount: 70e6 }]);
  assert.match(text(ui.el.by('data-testid', 'group-limits-preview')), /Affects 2 members or service accounts/);

  // Someone else saves a daily limit first.
  doc = { revision: 5, paused: false, limits: [{ period: 'daily', currency: 'USD', amount: 8e6 }, { period: 'monthly', currency: 'USD', amount: 80e6 }] };
  await submit();
  assert.deepEqual(puts.map(p => p.revision), [1]);
  assert.match(text(ui.el.by('data-testid', 'group-limits-conflict')), /Your edits are kept/);
  assert.equal(sheet().button('Save limits').disabled, true);
  offline = true;
  await sheet().button('Load current limits').click();
  assert.equal(field('monthlyUSD').value, '70', 'a failed read keeps the draft');
  assert.match(text(ui.el.by('data-testid', 'group-limits-conflict')), /limits-offline/);
  offline = false;
  await sheet().button('Load current limits').click();
  assert.equal(ui.el.by('data-testid', 'group-limits-conflict'), undefined);
  assert.equal(field('monthlyUSD').value, '70');
  assert.equal(field('dailyUSD').value, '8');
  assert.match(text(field('monthlyUSD').closest('label')), /Current · \$80\.00$/);
  await previewed();
  await submit();
  assert.deepEqual(puts.at(-1), { revision: 5, limits: [{ period: 'daily', currency: 'USD', amount: 8e6 }, { period: 'monthly', currency: 'USD', amount: 70e6 }] });
  assert.equal(field('monthlyUSD').value, '70');
  assert.equal(sheet().button('Save limits').disabled, true, 'nothing is left to save');

  await field('monthlyUSD').input('40');
  await previewed();
  await submit();
  assert.equal(puts.length, 2, 'the question comes first');
  assert.match(text(dialog()), /will refuse 1 member or service account immediately.*Ann · \$60\.00 used this month/);
  await dialog().by('data-testid', 'limit-confirm-submit').click();
  assert.deepEqual(puts.at(-1), { revision: 6, limits: [{ period: 'daily', currency: 'USD', amount: 8e6 }, { period: 'monthly', currency: 'USD', amount: 40e6 }] });
});

test('a shared limit shows what the gateway says about it and asks only when it blocks something new', async t => {
  const path = '/admin/api/budget-pools/staff';
  const pool = { group_id: 'staff', name: 'Staff', shared_pool_enabled: true, shared_pool_currency: 'USD', shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 200e6 };
  const puts = [];
  let answer;
  const ui = await list(t, { pools: [pool], api: (url, { method, body }) => {
    if (url.startsWith(path + '/preview')) return answer(JSON.parse(new URLSearchParams(url.split('?')[1]).get('pool')));
    if (method === 'PUT') { puts.push(JSON.parse(body)); return Response.json({ ...pool, ...JSON.parse(body) }); }
    return url === '/admin/api/limits/groups/staff' ? Response.json({ revision: 1, paused: false, limits: [] }) : undefined;
  } });
  openable(t);
  const opener = ui.el.by('data-testid', 'group-budget-staff');
  await ui.el.by('data-testid', 'group-budget-staff').click();
  await ui.el.by('data-testid', 'budget-mode-pool').click();
  const field = name => ui.el.tags('input').find(n => n.name === name);
  const save = () => ui.el.by('data-testid', 'shared-pool-save');
  const submit = () => field('pool-daily').closest('form').emit('submit');
  const shown = () => text(ui.el.by('data-testid', 'shared-pool-preview'));
  const dialog = () => document.body.by('data-testid', 'limit-confirm-dialog') ?? ui.el.by('data-testid', 'limit-confirm-dialog');

  // The day had no limit, so only the gateway knows what it has used.
  answer = asked => Response.json({ ...pool, ...asked, spent_daily_micros: 25e6, held_daily_micros: 5e6, daily_state: 'reached', spent_monthly_micros: 100e6, held_monthly_micros: 0, monthly_state: 'ok', blocks: true });
  await field('pool-daily').input('20');
  assert.equal(save().disabled, true, 'nothing is saved before the answer');
  await previewed();
  assert.match(shown(), /Monthly: \$100\.00 used, limit \$200\.00Daily: \$30\.00 used, limit \$20\.00 \(refuses new requests\)$/);
  assert.equal(save().type, 'submit', 'Enter in a field saves');
  await submit();
  assert.equal(puts.length, 0);
  assert.match(text(dialog()), /Daily: \$30\.00 used, limit \$20\.00/);
  assert.doesNotMatch(text(dialog()), /Monthly/);
  await dialog().button('Cancel').click();

  // Used up before and after: nothing new is refused.
  answer = asked => Response.json({ ...pool, ...asked, spent_daily_micros: 25e6, held_daily_micros: 5e6, daily_state: 'reached', monthly_state: 'unknown', blocks: false });
  await field('pool-daily').input('25');
  await previewed();
  assert.match(shown(), /Monthly: usage unknown, limit \$200\.00.*cannot be determined/);
  await submit();
  assert.deepEqual(puts.map(p => p.shared_pool_daily_micros), [25e6]);
  assert.equal(ui.el.by('data-testid', 'group-budget-staff'), opener, 'the list stays while the limits are read again');
});

test('the link to the default for everyone opens its editor, whose draft survives a save by someone else', async t => {
  const path = '/admin/api/limits/everyone', puts = [];
  let doc = { revision: 1, limits: [{ period: 'monthly', currency: 'USD', amount: 50e6 }] }, first;
  const free = { user: 'a', name: 'Ann', source: 'local_account', groups: ['staff'], calls: 1, spent: {}, pending_cost_rows: 0, limit_state: 'none', limits: [] };
  const ui = await list(t, { hash: '#people', api: (url, { method, body }) => {
    if (url === '/admin/api/people') return Response.json({ people: [free], everyone_limit_set: true, limits_timezone: 'UTC' });
    if (url !== path) return undefined;
    if (method !== 'PUT') return first === undefined ? new Promise(done => { first = () => done(Response.json(doc)); }) : Response.json(doc);
    puts.push(JSON.parse(body));
    if (puts.at(-1).revision !== doc.revision) return failure(409, 'stale');
    doc = { revision: doc.revision + 1, limits: puts.at(-1).limits };
    return Response.json(doc);
  } });
  ui.win.dispatchEvent ??= () => true;
  const warning = () => text(ui.el.by('data-testid', 'people-everyone-default'));
  assert.doesNotMatch(warning(), /Default for everyone/, 'nothing is said before it is read');
  await act(async () => { first(); });
  assert.match(warning(), /Default for everyone: Monthly \$50\.00/);

  document.activeElement = document.body;
  await ui.el.by('data-testid', 'people-everyone-default').tags('button')[0].click();
  const field = () => ui.el.tags('input').find(n => n.name === 'everyone-monthly');
  assert.equal(document.activeElement, field());
  const save = () => ui.el.by('data-testid', 'everyone-save');
  assert.equal(save().type, 'submit', 'Enter in the field saves');
  await field().input('70');
  await previewed();
  doc = { revision: 3, limits: [{ period: 'monthly', currency: 'USD', amount: 60e6 }] };
  await field().closest('form').emit('submit');
  assert.match(text(ui.el.by('data-testid', 'everyone-conflict')), /Your edits are kept/);
  await ui.el.button('Load current limits').click();
  assert.equal(field().value, '70');
  await previewed();
  await field().closest('form').emit('submit');
  assert.deepEqual(puts.map(p => p.revision), [1, 3]);
  assert.equal(field().value, '70');
  assert.match(text(ui.el.by('data-testid', 'everyone-limit')), /Saved/);
});

test('a group deep link waits for the shared limit and keeps personal limits usable after a read failure', async t => {
  const path = '/admin/api/budget-pools', writes = [];
  let finish;
  const ui = await list(t, { hash: '#people?groups&budget=staff', api: (url, { method, body }) => {
    if (method === 'PUT') {
      writes.push([url, JSON.parse(body)]);
      return failure(503, 'limit-offline');
    }
    if (url === path) return new Promise(done => { finish = done; });
    if (url === '/admin/api/limits/groups/staff') return Response.json({ revision: 1, paused: false, limits: [] });
  } });
  const sheet = () => ui.el.by('data-sheet', '');
  const field = name => sheet().tags('input').find(n => n.name === name);
  const enabled = () => sheet().tags('input').find(n => n.type === 'checkbox');
  const dialog = () => document.body.by('data-testid', 'limit-confirm-dialog') ?? ui.el.by('data-testid', 'limit-confirm-dialog');
  openable(t);
  const unread = () => {
    assert.ok(!enabled());
    assert.ok(!field('pool-monthly'));
    assert.doesNotMatch(text(sheet()), /Save shared group limit/);
  };
  unread();
  await act(async () => { finish(failure(503, 'pool-offline')); });
  unread();
  assert.match(text(sheet()), /pool-offline/);
  await ui.el.by('data-testid', 'budget-mode-limits').click();
  await field('weeklyUSD').input('9');
  await ui.el.by('data-testid', 'budget-mode-pool').click();
  await sheet().button('Try again').click();
  unread();
  assert.deepEqual(writes, []);
  const saved = { group_id: 'staff', name: 'Staff', shared_pool_enabled: true, shared_pool_currency: 'USD',
    shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 200e6 };
  await act(async () => { finish(Response.json({ pools: [saved] })); });
  assert.equal(enabled().checked, true);
  assert.equal(field('pool-monthly').value, '200');
  assert.ok(sheet().button('Save shared group limit').disabled);
  await field('pool-daily').input('7');
  await enabled().click();
  await field('pool-daily').closest('form').emit('submit');
  assert.equal(writes.length, 0, 'turning off the limit asks first');
  assert.match(text(dialog()), /Turn off shared group limit\?/);
  assert.match(text(dialog()), /Saving turns off the shared group limit/);
  await dialog().by('data-testid', 'limit-confirm-submit').click();
  assert.equal(writes.length, 1);
  assert.equal(writes[0][0], path + '/staff');
  assert.equal(writes[0][1].shared_pool_monthly_micros, 200e6);
  assert.equal(writes[0][1].shared_pool_enabled, false);
  assert.match(text(dialog()), /limit-offline/, 'the error stays in the question');
  await dialog().button('Cancel').click();
  assert.equal(enabled().checked, false);
  assert.equal(field('pool-daily').value, '7');
  await ui.el.by('data-testid', 'budget-mode-limits').click();
  assert.equal(field('weeklyUSD').value, '9');
  assert.equal(writes.length, 1, 'a draft keeps its values after a failed save');
});

// A group with a shared limit, on a stand-in for the gateway. The reads of the pools can be held back or fail.
async function poolPanel(t, { read } = {}) {
  const path = '/admin/api/budget-pools', puts = [];
  const server = { pool: { group_id: 'staff', name: 'Staff', shared_pool_enabled: true, shared_pool_currency: 'USD', revision: 5,
    shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 200e6 } };
  const ui = await list(t, { api: (url, { method, body }) => {
    if (url === path) return read?.(server) ?? Response.json({ pools: [server.pool] });
    if (url === '/admin/api/limits/groups/staff') return Response.json({ revision: 1, paused: false, limits: [] });
    if (method !== 'PUT') return undefined;
    const asked = JSON.parse(body);
    puts.push(asked);
    if (asked.revision !== server.pool.revision) return failure(409, 'stale');
    server.pool = { ...server.pool, ...asked, revision: asked.revision + 1 };
    return Response.json(server.pool);
  } });
  openable(t);
  await ui.el.by('data-testid', 'group-budget-staff').click();
  await ui.el.by('data-testid', 'budget-mode-pool').click();
  const field = name => ui.el.tags('input').find(n => n.name === name);
  return { ui, server, puts, field, submit: () => field('pool-daily').closest('form').emit('submit') };
}

test('clearing a shared limit says what saving will do and asks first', async t => {
  const { ui, puts, field, submit } = await poolPanel(t);
  const sheet = () => ui.el.by('data-sheet', '');
  const dialog = () => document.body.by('data-testid', 'limit-confirm-dialog') ?? ui.el.by('data-testid', 'limit-confirm-dialog');
  const removal = () => text(sheet().by('data-testid', 'shared-pool-removal'));

  await sheet().button('Clear').click();
  assert.equal(field('pool-monthly').value, '');
  assert.match(removal(), /Saving removes the shared group limit.*no longer share a cap/);
  await previewed();
  await submit();
  assert.equal(puts.length, 0, 'the question comes first');
  assert.match(text(dialog()), /Remove shared group limit\?/);
  await dialog().button('Cancel').click();
  assert.ok(!dialog());
  assert.equal(puts.length, 0);

  await field('pool-monthly').input('200');
  assert.equal(sheet().button('Save shared group limit').disabled, true);
  assert.equal(text(sheet().by('data-testid', 'shared-pool-save-reason')), 'No unsaved changes');
  await field('pool-monthly').input('');
  assert.match(removal(), /Saving removes the shared group limit/);
  await previewed();
  await submit();
  assert.match(text(dialog()), /Remove shared group limit\?/);
  await dialog().by('data-testid', 'limit-confirm-submit').click();
  assert.equal(puts.length, 1);
  assert.deepEqual([puts[0].shared_pool_enabled, puts[0].shared_pool_monthly_micros], [true, 0]);
});

test('turning off a shared limit names the effect and asks before saving', async t => {
  const { ui, puts, submit } = await poolPanel(t);
  const sheet = () => ui.el.by('data-sheet', '');
  const enabled = () => sheet().tags('input').find(n => n.type === 'checkbox');
  const dialog = () => document.body.by('data-testid', 'limit-confirm-dialog') ?? ui.el.by('data-testid', 'limit-confirm-dialog');

  await enabled().click();
  assert.equal(enabled().checked, false);
  assert.match(text(sheet().by('data-testid', 'shared-pool-removal')), /Saving turns off the shared group limit/);
  await submit();
  assert.equal(puts.length, 0, 'the question comes first');
  assert.match(text(dialog()), /Turn off shared group limit\?/);
  assert.match(text(dialog()), /Saving turns off the shared group limit/);
  await dialog().by('data-testid', 'limit-confirm-submit').click();
  assert.deepEqual(puts.map(p => [p.shared_pool_enabled, p.shared_pool_monthly_micros, p.revision]), [[false, 200e6, 5]]);
});

test('a shared limit is not saved over the change of someone else, and the draft stays', async t => {
  const { ui, server, puts, field, submit } = await poolPanel(t);
  await field('pool-daily').input('20');
  await previewed();
  server.pool = { ...server.pool, revision: 9, shared_pool_monthly_micros: 90e6 };
  await submit();
  const conflict = () => ui.el.by('data-testid', 'shared-pool-conflict');
  assert.match(text(conflict()), /Someone else changed these limits/);
  assert.equal(ui.el.by('data-testid', 'shared-pool-save').disabled, true);
  await submit();
  assert.deepEqual(puts.map(p => p.revision), [5], 'the old version is not sent twice');
  await conflict().button('Load current limits').click();
  assert.ok(!conflict());
  assert.equal(field('pool-daily').value, '20');
  assert.equal(field('pool-monthly').value, '90');
  await previewed();
  await submit();
  assert.deepEqual(puts.map(p => [p.revision, p.shared_pool_daily_micros, p.shared_pool_monthly_micros]).at(-1), [9, 20e6, 90e6]);
  assert.match(text(ui.el.by('data-testid', 'shared-pool-editor')), /Saved/);
});

test('after a save the focus goes back into the form of the shared limit once it is read again', async t => {
  let finish;
  const { ui, server, field, submit } = await poolPanel(t, { read: ({ pool }) => pool.revision > 5 ? new Promise(done => { finish = done; }) : undefined });
  await field('pool-daily').input('20');
  await previewed();
  field('pool-daily').focus();
  // The panel takes the focus itself when its focused field goes away.
  const panel = ui.el.by('data-sheet', '');
  panel.setAttribute('role', 'dialog');
  await submit();
  assert.ok(!field('pool-daily'), 'the saved values are read');
  panel.focus();
  await act(async () => { finish(Response.json({ pools: [server.pool] })); });
  const inForm = () => document.activeElement.closest('form') === ui.el.by('data-testid', 'shared-pool-editor');
  assert.ok(inForm());

  // The same after the limits of someone else are loaded.
  await field('pool-daily').input('30');
  await previewed();
  server.pool = { ...server.pool, revision: 9 };
  await submit();
  await ui.el.by('data-testid', 'shared-pool-conflict').button('Load current limits').click();
  panel.focus();
  await act(async () => { finish(Response.json({ pools: [server.pool] })); });
  assert.ok(inForm());
  assert.equal(field('pool-daily').value, '30');
});

test('a repeated read of the shared limits keeps the drafts on the page', async t => {
  let down = false, hold = false, finish;
  const { ui, server, puts, field, submit } = await poolPanel(t, { read: () => down ? failure(503, 'pool-offline') : hold ? new Promise(done => { finish = done; }) : undefined });
  const everyone = () => ui.el.by('data-testid', 'everyone-limit').tags('input').find(n => n.type !== 'checkbox');
  await everyone().input('70');
  await field('pool-daily').input('20');
  await previewed();
  down = true;
  await submit();
  assert.equal(server.pool.revision, 6);
  assert.match(text(ui.el), /pool-offline/);
  down = false; hold = true;
  await ui.el.button('Try again').click();
  assert.ok(finish, 'it is read again');
  assert.equal(everyone().value, '70');
  assert.match(text(ui.el.by('data-testid', 'group-pool-staff')), /cannot|could not|unknown/i, 'an unread limit is not shown as none');
  await act(async () => { finish(Response.json({ pools: [server.pool] })); });
  assert.doesNotMatch(text(ui.el), /pool-offline/);
  assert.equal(everyone().value, '70');

  // The draft of a refused save cannot be seen while the current limits cannot be read, and closing still asks.
  hold = false;
  const enabled = () => field('pool-daily').closest('form').tags('input').find(n => n.type === 'checkbox');
  const dialog = () => document.body.by('data-testid', 'limit-confirm-dialog') ?? ui.el.by('data-testid', 'limit-confirm-dialog');
  await enabled().click();
  assert.equal(enabled().checked, false);
  server.pool = { ...server.pool, revision: 9 };
  await submit();
  assert.equal(puts.length, 1, 'the question comes first');
  assert.match(text(dialog()), /Turn off shared group limit\?/);
  await dialog().by('data-testid', 'limit-confirm-submit').click();
  assert.deepEqual(puts.map(p => p.revision), [5, 6]);
  down = true;
  await ui.el.by('data-testid', 'shared-pool-conflict').button('Load current limits').click();
  assert.ok(!field('pool-daily'));
  await ui.el.by('data-sheet', '').by('aria-label', 'Close details').click();
  assert.ok(document.body.by('data-testid', 'limit-discard-dialog') ?? ui.el.by('data-testid', 'limit-discard-dialog'));
});

test('a successful empty list lets the group start a shared limit', async t => {
  const ui = await list(t, { hash: '#people?groups&budget=staff', pools: [] });
  const sheet = ui.el.by('data-sheet', '');
  const enabled = () => sheet.tags('input').find(n => n.type === 'checkbox');
  assert.equal(enabled().checked, false);
  assert.ok(sheet.button('Save shared group limit').disabled);
  await sheet.tags('input').find(n => n.name === 'pool-monthly').input('50');
  assert.equal(enabled().checked, true);
  await previewed();
  assert.ok(!sheet.button('Save shared group limit').disabled);
});

test('a saved shared limit that arrives after the panel opens is not an edit', async t => {
  const { SharedPoolLimits } = await load('pages/people/actions.tsx');
  const dirty = [], onDirtyChange = value => { dirty.push(value); };
  const editor = pool => h(SharedPoolLimits, { group: staff, displayName: 'Staff', pool, updated() {}, onDirtyChange });
  const ui = await mount(t, editor(), { api: () => failure(503, 'offline') });
  const saved = { group_id: 'staff', name: 'Staff', shared_pool_enabled: true, shared_pool_currency: 'USD',
    shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 200e6 };
  const enabled = () => ui.el.tags('input').find(n => n.type === 'checkbox');
  await ui.render(editor(saved));
  assert.ok(ui.el.button('Save shared group limit').disabled);
  assert.equal(enabled().checked, true);
  await enabled().click();
  await ui.render(editor({ ...saved }));
  assert.equal(enabled().checked, false, 'a reload keeps an explicit draft');
  assert.ok(!ui.el.button('Save shared group limit').disabled);
  assert.equal(dirty.at(-1), true);
  await ui.render(null);
  assert.equal(dirty.at(-1), false, 'a discarded draft does not make the next panel ask');
});

const catalog = () => [
  summary('gpt-6', { display_name: 'GPT-6 Sol', family: 'gpt', member_groups: ['design', 'staff'] }),
  summary('gpt-6-mini', { display_name: 'GPT-6 Mini', family: 'gpt', price: { currency: 'USD', source: 'x', input: 0, output: null } }),
  summary('gpt-embed', { family: 'gpt', model_type: 'embedding', price: null }),
  summary('claude-9', { display_name: 'Claude 9', family: 'claude', context: undefined, supplier_status: 'failing', member_groups: ['staff'], inherited_groups: ['staff'] }),
  summary('claude-8', { display_name: 'Claude 8', family: 'claude', retired: true, all_members: true, member_groups: ['staff'] }),
  summary('claude-7', { display_name: 'claude-7', family: 'claude', supplier_status: 'untested' }),
];

test('a model row has its mark, name, ID, price and context, and says what is missing', async t => {
  const ui = await panel(t, catalog(), { groups: [staff, { ...staff, name: 'design' }] });
  assert.equal(ui.row('gpt-6').tags('img')[0].getAttribute('src'), '/provider-icons/openai.svg');
  assert.match(text(ui.row('gpt-6')), /^GPT-6 Solgpt-6 · Context 400KAlso allowed for: Design2\.00 \/ 8\.00 USD \/ million tokensView$/);
  assert.match(text(ui.row('gpt-6-mini')), /0\.00 \/ — USD/);
  // No name: the ID is the title, once. Not a chat model: its type stands in place of the context.
  assert.equal(text(ui.row('gpt-embed')), 'gpt-embedEmbeddingUnpricedView');
  assert.equal(text(ui.row('claude-7')).match(/claude-7/g).length, 1);
  assert.match(text(ui.row('claude-9')), /Failing.*Configured in config file.*Context unknown/);
  assert.match(text(ui.row('claude-8')), /Retired/);
  assert.doesNotMatch(ui.sheet().textContent, /All members|Not tested|Working/);
  // The link is beside the label, so only the rest of the row ticks the box.
  for (const row of ui.rows()) {
    const link = row.tags('a')[0];
    assert.equal(link.closest('label'), null);
    assert.equal(link.getAttribute('href'), '/models?model=' + row.getAttribute('data-model-id'));
    assert.equal(row.tags('label')[0].tags('input').length, 1);
  }
  assert.match(text(ui.row('gpt-6').tags('label')[0]), /2\.00 \/ 8\.00/);
});

test('counts, filters and family boxes follow the ticks, and no tick moves a row', async t => {
  const ui = await panel(t, catalog());
  const before = ui.ids();
  assert.equal(ui.el.by('data-testid', 'group-models-staff').textContent, '3 models');
  assert.equal(text(ui.filter('allowed')), 'Allowed 3');
  assert.equal(text(ui.filter('blocked')), 'Not allowed 3');
  assert.match(ui.count('claude'), /2 \/ 3$/);
  assert.equal(ui.family('claude').indeterminate, true);
  assert.equal(ui.box('claude-9').disabled, true);
  assert.equal(ui.box('claude-9').checked, true);
  assert.equal(ui.bar(), 'No unsaved changes');

  await ui.box('gpt-6').click();
  await ui.box('gpt-6-mini').click();
  assert.deepEqual(ui.ids(), before);
  assert.equal(ui.bar(), '1 added, 1 removed');
  assert.equal(text(ui.filter('allowed')), 'Allowed 3');
  assert.match(ui.count('gpt'), /1 \/ 3$/);

  // The filter holds what was allowed when it was chosen.
  await ui.filter('allowed').click();
  const allowed = ui.ids();
  assert.deepEqual([...allowed].sort(), ['claude-8', 'claude-9', 'gpt-6-mini']);
  await ui.box('gpt-6-mini').click();
  assert.deepEqual(ui.ids(), allowed);
  assert.equal(text(ui.filter('allowed')), 'Allowed 2');
  await ui.filter('all').click();

  // Search by name, ID or family keeps the ticks. The family box takes the listed models only.
  await ui.search('sol');
  assert.deepEqual(ui.ids(), ['gpt-6']);
  // The header counts the whole family, not the rows left by a search or a filter.
  assert.match(ui.count('gpt'), /0 \/ 3$/);
  await ui.search('claude-7');
  assert.deepEqual(ui.ids(), ['claude-7']);
  assert.match(ui.count('claude'), /2 \/ 3$/);
  await ui.search('GPT');
  assert.equal(ui.ids().length, 3);
  await ui.search('mini');
  await ui.family('gpt').click();
  await ui.search('');
  assert.deepEqual(['gpt-6', 'gpt-6-mini', 'gpt-embed'].map(id => ui.box(id).checked), [false, true, false]);

  // A locked model stays, whichever way the family goes.
  await ui.family('claude').click();
  assert.equal(ui.family('claude').checked, true);
  await ui.family('claude').click();
  assert.deepEqual(['claude-9', 'claude-8', 'claude-7'].map(id => ui.box(id).checked), [true, false, false]);
  assert.equal(ui.family('claude').indeterminate, true);
  await ui.sheet().by('data-option', 'embedding').click();
  assert.deepEqual(ui.ids(), ['gpt-embed']);
  await ui.sheet().button('Discard').click();
  assert.equal(ui.bar(), 'No unsaved changes');
  assert.deepEqual(ui.gateway.writes, []);
});

const settle = () => act(async () => {});
const save = async ui => { await ui.sheet().button('Save').click(); await settle(); };

test('all ticks are saved in one write, which says who else keeps the model', async t => {
  const models = catalog();
  models[2].member_groups = ['design'];
  const ui = await panel(t, models);
  for (const id of ['gpt-6', 'gpt-6-mini', 'gpt-embed']) await ui.box(id).click();
  await save(ui);
  assert.deepEqual(ui.gateway.writes, [['staff', ['managed/gpt-6-mini', 'managed/gpt-embed'], ['managed/gpt-6']]]);
  assert.equal(ui.calls.filter(c => c.method !== 'GET').length, 1);
  assert.deepEqual(ui.gateway.state.get('gpt-6').groups, ['design']);
  assert.equal(ui.bar(), '3 saved');
  assert.deepEqual(['gpt-6', 'gpt-6-mini', 'gpt-embed'].map(id => ui.box(id).checked), [false, true, true]);
  assert.equal(ui.sheet().button('Save').disabled, true);
  assert.equal(ui.el.by('data-testid', 'group-models-staff').textContent, '4 models');
});

test('a change of this group by someone else is shown and never overwritten', async t => {
  const ui = await panel(t, catalog());
  await ui.box('gpt-6').click();
  await ui.box('gpt-embed').click();
  // Another administrator allows one of the same models and one more.
  for (const id of ['gpt-embed', 'claude-7']) ui.gateway.state.get(id).groups.push('staff');
  await save(ui);
  assert.deepEqual(ui.gateway.writes, []);
  assert.match(ui.bar(), /^Not saved\. The models changed while this list was open\. The list shows them now, with your changes on top\.Request ID req-changed1 removed$/);
  assert.deepEqual(['gpt-6', 'gpt-embed', 'claude-7'].map(id => ui.box(id).checked), [false, true, true]);
  await save(ui);
  assert.deepEqual(ui.gateway.writes, [['staff', [], ['managed/gpt-6']]]);
  assert.equal(ui.bar(), '1 saved');
});

test('after a conflict, nothing is saved before the list was read again', async t => {
  let down = false;
  const ui = await panel(t, catalog(), { api: path => down && path === ACCESS ? failure(503, 'req-read') : undefined });
  await ui.box('gpt-6').click();
  ui.gateway.state.get('claude-7').groups.push('staff');
  ui.gateway.hold = new Map([[ACCESS, []]]);
  await save(ui);
  const button = () => ui.sheet().button('Save');
  assert.match(ui.bar(), /^Not saved\. The models changed while this list was open\. The list is being read again\./);
  assert.equal(button().disabled, true);
  const { hold } = ui.gateway;
  ui.gateway.hold = undefined;
  await act(async () => { for (const done of hold.get(ACCESS)) done(); });
  await settle();
  assert.match(ui.bar(), /The list shows them now, with your changes on top/);
  assert.equal(button().disabled, false);
  // Another change, and now the list cannot be read.
  ui.gateway.state.get('gpt-embed').groups.push('staff');
  down = true;
  await save(ui);
  assert.match(ui.bar(), /the list could not be read again\. It may be out of date/);
  assert.doesNotMatch(ui.bar(), /shows them now/);
  assert.equal(button().disabled, true);
  assert.equal(ui.box('gpt-6').checked, false, 'the ticks stay');
  assert.match(text(ui.sheet()), /req-read/);
  down = false;
  await ui.sheet().button('Try again').click();
  await settle();
  assert.equal(button().disabled, false);
  await save(ui);
  assert.deepEqual(ui.gateway.writes, [['staff', [], ['managed/gpt-6']]]);
});

test('a change of another group is no conflict', async t => {
  const ui = await panel(t, catalog());
  await ui.box('gpt-6').click();
  ui.gateway.state.get('gpt-6').groups.push('research');
  await save(ui);
  assert.deepEqual(ui.gateway.state.get('gpt-6').groups, ['design', 'research']);
});

test('an ended session stops the save after one request, and nothing is lost', async t => {
  const models = many(200);
  let ended = false;
  const ui = await panel(t, models, { api: path => ended && /model-access|groups\//.test(path) ? failure(401, 'req-ended') : undefined });
  for (const key of ['gpt', 'claude']) await ui.family(key).click();
  ended = true;
  const before = ui.calls.length;
  await save(ui);
  assert.equal(ui.calls.slice(before).filter(c => /model-access|groups\//.test(c.url)).length, 1);
  assert.match(ui.bar(), /^Not saved\. Your session expired\. Sign in again\.Request ID req-ended80 added$/);
});

test('what was saved counts until the next read, which can hold a later change by someone else', async t => {
  const ui = await panel(t, catalog());
  await ui.box('claude-7').click();
  const { gateway } = ui, policy = gateway.state.get('claude-7');
  gateway.hold = new Map([[LIST, []], [ACCESS, []]]);
  await save(ui);
  assert.equal(ui.box('claude-7').checked, true);
  // Another administrator takes the model away again before the list is read.
  policy.groups = [];
  const { hold } = gateway;
  gateway.hold = undefined;
  await act(async () => { for (const reads of hold.values()) for (const done of reads) done(); });
  await settle();
  assert.equal(ui.box('claude-7').checked, false);
  assert.equal(ui.el.by('data-testid', 'group-models-staff').textContent, '3 models');
  assert.equal(text(ui.filter('allowed')), 'Allowed 3');
  assert.equal(ui.sheet().button('Save').disabled, true);
});

test('the row and the panel change together, when both the access and the directory were read', async t => {
  const ui = await panel(t, catalog());
  await ui.box('gpt-embed').click();
  ui.gateway.hold = new Map([[LIST, []]]);
  await save(ui);
  const count = () => Number(/(\d+) models/.exec(text(ui.el.by('data-group', 'staff')))[1]);
  const families = () => [...text(ui.el.by('data-group', 'staff')).matchAll(/(?:Claude|GPT)\s(\d+)/g)].reduce((n, m) => n + Number(m[1]), 0);
  assert.deepEqual([count(), families()], [3, 3]);
  const { hold } = ui.gateway;
  ui.gateway.hold = undefined;
  await act(async () => { for (const done of hold.get(LIST)) done(); });
  await settle();
  assert.deepEqual([count(), families()], [4, 4]);
});

test('a model that is allowed but missing in the directory stays in the row and the panel', async t => {
  const groups = [{ ...staff, access: access(['managed/gpt-6', 'managed/newcomer']) }];
  const ui = await panel(t, catalog(), { groups });
  assert.match(text(ui.el.by('data-group', 'staff')), /2 modelsGPT\s1 · Other\s1/);
  assert.equal(text(ui.filter('allowed')), 'Allowed 2');
  assert.equal(ui.box('newcomer').checked, true);
  // Its price is not known, which is not the same as a model without a price.
  assert.match(text(ui.row('newcomer')), /—Unknown/);
  assert.doesNotMatch(text(ui.row('newcomer')), /Unpriced/);
  assert.match(text(ui.row('gpt-embed')), /Unpriced/);
});

test('coming from the members, the groups wait for the directory before they say anything about a model', async t => {
  const gateway = policies(catalog());
  gateway.hold = new Map([[LIST, []]]);
  const ui = await list(t, { hash: '#people', models: catalog(), api: (...call) => gateway.api(...call) });
  await settle();
  await ui.el.by('data-tab', 'groups').click();
  await settle();
  assert.equal(gateway.hold.get(LIST).length, 1, 'the directory is being read');
  assert.ok(!ui.row('staff'), 'no group is shown before the directory was read');
  const { hold } = gateway;
  gateway.hold = undefined;
  await act(async () => { for (const done of hold.get(LIST)) done(); });
  await settle();
  await ui.el.by('data-testid', 'group-models-staff').click();
  const row = ui.el.by('data-sheet', '').by('data-model-id', 'gpt-6');
  assert.match(text(row), /2\.00 \/ 8\.00/);
});

test('a pattern that allows later models is named in the row and in the panel', async t => {
  const allowed = { patterns: ['managed/gpt-*'] };
  const groups = [{ ...staff, access: access([], allowed) }, { ...staff, name: 'some', access: access(['managed/gpt-6'], allowed) }];
  const ui = await panel(t, catalog(), { groups });
  const line = 'Models that match gpt-*, later ones too', row = name => text(ui.el.by('data-group', name));
  assert.equal(ui.el.by('data-testid', 'group-models-staff').textContent, line);
  assert.match(row('some'), /1 model/);
  for (const shown of [row('some'), text(ui.sheet())]) assert.ok(shown.includes('Includes: ' + line));
  assert.doesNotMatch(row('staff'), /No models/);
});

test('a model that the configuration file decided in the meantime says so', async t => {
  const ui = await panel(t, catalog());
  await ui.box('claude-7').click();
  ui.gateway.state.get('claude-7').inherited_groups = ['staff'];
  await save(ui);
  assert.deepEqual(ui.gateway.writes, []);
  assert.match(ui.bar(), /^Not saved\. The configuration file decides a model you changed\.Request ID req-locked/);
  assert.match(text(ui.row('claude-7')), /Configured in config file/);
  assert.equal(ui.box('claude-7').checked, true);
});

test('the box of a model is named by its row', async t => {
  const ui = await panel(t, catalog());
  assert.equal(ui.box('claude-9').getAttribute('aria-label'), null);
  assert.match(text(ui.box('claude-9').closest('label')), /Claude 9.*Configured in config file.*2\.00 \/ 8\.00/);
});

test('a type the gateway does not send is unknown, and a filter of its own', async t => {
  const models = [...catalog(), summary('text-embedding-9', { model_type: undefined, context: undefined })];
  const ui = await panel(t, models);
  assert.match(text(ui.row('text-embedding-9')), /Type unknown/);
  assert.doesNotMatch(text(ui.row('text-embedding-9')), /Embedding|Context/);
  await ui.sheet().by('data-option', 'embedding').click();
  assert.deepEqual(ui.ids(), ['gpt-embed']);
  await ui.sheet().by('data-option', 'unknown').click();
  assert.deepEqual(ui.ids(), ['text-embedding-9']);
});

test('models of the configuration file are ticked, locked and counted like in the row', async t => {
  const configured = [{ public_model: 'mock/echo', family: 'gpt', price: null }, { public_model: 'mock/other', price: null }];
  const groups = [{ ...staff, access: access(['managed/gpt-6', 'managed/claude-9', 'managed/claude-8', 'mock/echo'], { configured: ['managed/claude-9', 'mock/echo'] }) }];
  const ui = await panel(t, catalog(), { groups, configured });
  assert.equal(ui.el.by('data-testid', 'group-models-staff').textContent, '4 models');
  assert.equal(text(ui.filter('allowed')), 'Allowed 4');
  assert.deepEqual([ui.box('mock/echo').checked, ui.box('mock/echo').disabled], [true, true]);
  assert.match(text(ui.row('mock/echo')), /Configured in config file/);
  assert.equal(ui.row('mock/echo').tags('a').length, 0);
  assert.ok(!ui.ids().includes('mock/other'));
  assert.match(ui.count('gpt'), /2 \/ 4$/);
  assert.match(text(ui.el.by('data-group', 'staff')), /4 modelsClaude\s2 · GPT\s2/);
});

test('leaving with unsaved ticks asks first, by the close button and by a link', async t => {
  const ui = await panel(t, catalog());
  const close = () => ui.sheet().by('aria-label', 'Close details').click();
  const dialog = () => ui.el.by('data-dialog', '');
  await ui.box('gpt-6').click();
  await close();
  assert.match(text(dialog()), /Discard unsaved changes\?1 removed\. These changes are not saved\./);
  await dialog().button('Keep editing').click();
  assert.ok(!dialog(), 'the question is still open');
  assert.equal(ui.box('gpt-6').checked, false);
  const link = await ui.row('gpt-6').tags('a')[0].click();
  assert.equal(link.defaultPrevented, true);
  await dialog().button('Keep editing').click();
  await close();
  await dialog().button('Discard').click();
  assert.equal(ui.sheet(), undefined);
  // Without a change the panel closes at once, and a link is followed.
  await ui.el.by('data-testid', 'group-models-staff').click();
  assert.equal(ui.box('gpt-6').checked, true);
  assert.equal((await ui.row('gpt-6').tags('a')[0].click()).defaultPrevented, undefined);
  // The question goes away with the answer, before the next page is there.
  await ui.box('gpt-6').click();
  await ui.row('gpt-6').tags('a')[0].click();
  window.history = { pushState() {} };
  globalThis.PopStateEvent ??= class extends Event {};
  await dialog().button('Discard').click();
  assert.ok(!dialog(), 'the question is still open');
  await close();
  assert.equal(ui.sheet(), undefined);
});

test('the read-only list names every model once by family, without a box', async () => {
  const { ModelNames, FamilyCount } = await load('pages/models/model-list.tsx');
  const all = catalog(), models = all.slice(0, 4);
  const html = markup(ModelNames, { models, all }, 'zh-CN');
  assert.deepEqual([...html.matchAll(/data-model-id="([^"]+)"/g)].map(m => m[1]).sort(), models.map(m => m.public_model).sort());
  assert.doesNotMatch(html, /type="checkbox"|<label/);
  assert.match(html, /Claude.*GPT/);
  assert.match(markup(FamilyCount, { models, all }), />GPT\s3 · Claude\s1</);
});

test('search access names the edit even when there is no provider', async t => {
  const groups = [{ ...staff, access: access([], { web_search: false, search_configured: false, search_available: false }) }];
  const ui = await panel(t, [], { groups });
  assert.match(text(ui.sheet()), /No search provider is available/);
  // Without a model there is nothing to filter.
  assert.match(text(ui.sheet()), /No models yet/);
  assert.doesNotMatch(text(ui.sheet()), /No matching models|Clear filter|Not allowed/);
  await ui.sheet().by('aria-label', 'Web search').click();
  assert.equal(ui.bar(), 'Allow web search');
});

test('search access waits for Save in a checkbox and is named beside the models', async t => {
  const groups = [{ ...staff, access: access(['managed/gpt-6'], { web_search: false, search_configured: false, search_available: true }) }];
  const ui = await panel(t, catalog(), { groups });
  const box = ui.sheet().by('aria-label', 'Web search');
  assert.equal(box.type, 'checkbox');
  await box.click();
  await ui.box('gpt-6').click();
  assert.equal(ui.bar(), '1 removed · Allow web search');
  await box.click();
  assert.equal(ui.bar(), '1 removed');
});
