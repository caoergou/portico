// The browsers and computers of a member: on the page of the member and on the own account.
const assert = require('node:assert/strict');
const test = require('node:test');
const { act, h, load, mount } = require('./member-fixture.cjs');

// The suite can take minutes to reach these fixtures. Render at the same instant.
const now = Date.parse('2026-12-24T12:00:00Z');
const ago = minutes => new Date(now - minutes * 60_000).toISOString();
const chrome = { id: 'a1', browser: 'Chrome', system: 'Windows', address: '203.0.113.7', address_location: { country: 'US', operator: 'Example Net' },
  method: 'single_sign_on', signed_in_at: ago(30), last_active_at: ago(3) };
const phone = { id: 'b2', browser: 'Safari', system: 'iPhone', address: '10.0.0.8', address_location: { internal: true }, method: 'password', signed_in_at: ago(50), last_active_at: ago(20) };
const laptop = { key_id: 'k/1', name: 'laptop', system: 'Linux', address: '198.51.100.4', signed_in_at: ago(4 * 1440), last_used_at: ago(10) };
const none = { kept_days: 30, browsers: [], ended: [], computers: [], browsers_truncated: false, ended_truncated: false };
const full = { ...none, last_sign_in: { at: chrome.signed_in_at, method: 'single_sign_on' }, last_request_at: ago(2), browsers: [chrome, phone], computers: [laptop] };

const adminBase = '/admin/api/people/team%2Fbob', ownBase = '/portal/api';
const part = (ui, id) => ui.el.by('data-testid', id);
const buttons = ui => ui.el.tags('button').map(n => n.getAttribute('aria-label') || n.textContent).filter(s => !/ ago$/.test(s));

// The gateway keeps one answer; `replies` add to it or replace it.
async function section(t, props, answer, replies = {}) {
  t.mock.timers.enable({ apis: ['Date'], now });
  const store = { answer };
  const base = props.user === undefined ? ownBase : adminBase;
  const { SignIns, useSignIns } = await load('pages/people/sign-ins.tsx');
  const Section = () => h(SignIns, { ...props, read: useSignIns(props.user) });
  const ui = await mount(t, h(Section), { api: (path, { method }) => {
    const reply = replies[method + ' ' + path];
    if (reply) return reply(store);
    if (path === base + '/sign-ins') return Response.json(store.answer);
    return Response.json({}, { status: 500 });
  } });
  await act(async () => {});
  return { ...ui, store, posts: () => ui.calls.filter(c => c.method !== 'GET').map(c => c.method + ' ' + new URL(c.url).pathname),
    reads: () => ui.calls.filter(c => c.method === 'GET').map(c => new URL(c.url).pathname) };
}
const gone = store => { store.answer = { ...full, computers: [] }; };
const bob = { user: 'team/bob', name: 'Bob', everywhere: 'all' };

test('browsers and computers are separate, and a sign-in is not a request', async t => {
  const ui = await section(t, bob, full);
  assert.match(part(ui, 'last-sign-in').textContent, /^Last sign-in30 minutes ago · Single sign-on$/);
  assert.match(part(ui, 'last-request').textContent, /^Last personal request2 minutes ago$/);
  assert.match(part(ui, 'browsers').textContent, /Chrome on Windows.*Last active 3 minutes ago · Signed in 30 minutes ago · Single sign-on.*203\.0\.113\.7.*United States · Example Net.*Safari on iPhone.*Password.*10\.0\.0\.8/);
  assert.match(part(ui, 'computers').textContent, /laptop · Linux.*Last used 10 minutes ago · Signed in \d days ago.*198\.51\.100\.4/);
  assert.deepEqual(buttons(ui), ['Sign out everywhere', 'Sign out Chrome on Windows', 'Sign out Safari on iPhone', 'Revoke laptop']);
  assert.deepEqual(ui.reads(), [adminBase + '/sign-ins']);
});

test('one browser is signed out after a question that says what goes on working', async t => {
  const ui = await section(t, bob, full, { ['POST ' + adminBase + '/sign-ins/a1/end']: store => {
    store.answer = { ...full, browsers: [phone], ended: [chrome] };
    return Response.json({ ended: true, id: 'a1' });
  } });
  await ui.click('Sign out Chrome on Windows');
  assert.match(ui.el.textContent, /Sign out Chrome on Windows\? This browser has to sign in again.*API keys and signed-in computers keep working/);
  assert.deepEqual(ui.posts(), []);
  await ui.click('Sign out Chrome on Windows');
  await act(async () => {});
  assert.deepEqual(ui.posts(), ['POST ' + adminBase + '/sign-ins/a1/end']);
  assert.doesNotMatch(part(ui, 'browsers').textContent, /Chrome/);
  assert.match(part(ui, 'ended-sign-ins').textContent, /Chrome on Windows/);
  assert.match(ui.find('p', n => n.getAttribute('role') === 'status').textContent, /Chrome on Windows is signed out/);
});

test('an answer about another session is not a success', async t => {
  const ui = await section(t, bob, full, { ['POST ' + adminBase + '/sign-ins/a1/end']: () => Response.json({ ended: true, id: 'b2' }) });
  await ui.click('Sign out Chrome on Windows');
  await ui.click('Sign out Chrome on Windows');
  assert.ok(ui.find('div', n => n.getAttribute('role') === 'alert'));
  assert.match(part(ui, 'browsers').textContent, /Chrome on Windows/);
});

test('revoking a computer names what stops, and uses the way that exists for keys', async t => {
  await t.test('by an administrator', async t => {
    const admin = await section(t, bob, full, { ['POST ' + adminBase + '/keys/k%2F1/revoke']: s => { gone(s); return Response.json({ revoked: true, id: 'k/1' }); } });
    await admin.click('Revoke laptop');
    assert.match(admin.el.textContent, /Revoke the key of laptop\? tollarch and the clients set up on this computer lose access at once\. Browsers and other computers keep working/);
    await admin.click('Revoke laptop');
    await act(async () => {});
    assert.match(part(admin, 'computers').textContent, /No computer is signed in/);
  });
  await t.test('by the member', async t => {
    const own = await section(t, { everywhere: 'others' }, full, { ['DELETE ' + ownBase + '/keys/k%2F1']: s => { gone(s); return new Response(null, { status: 204 }); } });
    await own.click('Revoke laptop');
    await own.click('Revoke laptop');
    await act(async () => {});
    assert.deepEqual(own.posts(), ['DELETE ' + ownBase + '/keys/k%2F1']);
    assert.match(part(own, 'computers').textContent, /No computer is signed in/);
  });
});

test('sign out everywhere asks first, and on the own account spares this browser', async t => {
  await t.test('by an administrator', async t => {
    const admin = await section(t, bob, full, { ['POST ' + adminBase + '/sign-out']: s => { s.answer = { ...full, browsers: [] }; return Response.json({ user: 'team/bob', signed_out: true }); } });
    await admin.click('Sign out everywhere');
    assert.match(admin.el.textContent, /Sign Bob out of every browser and cancel unused connect codes\? API keys and signed-in computers keep working/);
    assert.deepEqual(admin.posts(), []);
    await admin.click('Sign out everywhere');
    await act(async () => {});
    assert.deepEqual(admin.posts(), ['POST ' + adminBase + '/sign-out']);
    assert.match(part(admin, 'browsers').textContent, /No open sign-in is recorded/);
  });
  await t.test('by the member', async t => {
    const own = await section(t, { everywhere: 'others' }, { ...full, browsers: [{ ...chrome, current: true }, phone] },
      { ['POST ' + ownBase + '/session/sign-out-others']: s => { s.answer = { ...full, browsers: [{ ...chrome, current: true }] }; return Response.json({ signed_out_others: true }); } });
    assert.match(part(own, 'browsers').textContent, /Chrome on Windows.*This device/);
    assert.deepEqual(buttons(own), ['Sign out everywhere else', 'Sign out Safari on iPhone', 'Revoke laptop']);
    assert.match(part(own, 'last-request').textContent, /^Last request2 minutes ago$/);
    await own.click('Sign out everywhere else');
    assert.match(own.el.textContent, /every browser except this one/);
    await own.click('Sign out everywhere else');
    await act(async () => {});
    assert.deepEqual(own.posts(), ['POST ' + ownBase + '/session/sign-out-others']);
    assert.doesNotMatch(part(own, 'browsers').textContent, /iPhone/);
  });
});

test('a device that was not recognized is unknown, and a name is only text', async t => {
  const { browser: _b, system: _s, address: _a, address_location: _l, ...bare } = chrome;
  const { system: _y, address: _d, last_used_at: _u, ...old } = laptop;
  const ui = await section(t, bob, { ...full, browsers: [bare, { ...bare, id: 'c3', system: 'Linux' }], computers: [{ ...old, name: '<img src=x onerror=1>' }] });
  assert.match(part(ui, 'browsers').textContent, /^BrowsersUnknown device.*Linux/);
  assert.match(part(ui, 'computers').textContent, /<img src=x onerror=1>.*Not used yet/);
  assert.equal(ui.el.tags('img').length, 0);
});

test('nothing recorded reads as nothing recorded', async t => {
  await t.test('on a new installation', async t => {
    const fresh = await section(t, bob, none);
    assert.match(part(fresh, 'last-sign-in').textContent, /None in the last 30 days/);
    assert.match(part(fresh, 'last-request').textContent, /^Last personal requestNever used$/);
    assert.match(part(fresh, 'browsers').textContent, /No open sign-in is recorded/);
    assert.match(part(fresh, 'computers').textContent, /No computer is signed in/);
    assert.equal(fresh.el.all(n => n.getAttribute('data-testid') === 'ended-sign-ins').length, 0);
  });
  // The sentence names the button that is there.
  for (const [everywhere, ends] of [['all', / Signing out everywhere ends them too\.$/], ['others', / Signing out everywhere else ends them too\.$/], [undefined, /can be missing\.$/]])
    await t.test('after an upgrade, with the button for ' + everywhere, async t => {
      const upgraded = await section(t, everywhere === 'others' ? { everywhere } : { ...bob, everywhere }, { ...none, recorded_since: '2026-12-20T08:00:00Z' });
      assert.match(part(upgraded, 'last-sign-in').textContent, /Not recorded before 2026-12-20/);
      assert.match(part(upgraded, 'browsers').textContent, /Sign-ins before 2026-12-20.* can be missing\./);
      assert.match(part(upgraded, 'browsers').textContent, ends);
    });
});

test('a failed or malformed read is an error, and signing out everywhere still works', async t => {
  const answers = [() => Response.json({}, { status: 503, headers: { 'X-Tollarch-Request-Id': 'req-down' } }),
    ...[{}, { ...full, computers: undefined }, { ...full, browsers: [{ ...chrome, method: 'magic' }] }, { ...full, browsers: [{ ...chrome, last_active_at: 'soon' }] },
      { ...full, ended: [{ ...chrome, id: '..' }] }, { ...full, last_sign_in: { at: 'x', method: 'password' } }, { ...full, ended_truncated: undefined }, { ...full, last_request_at: 'x' }].map(body => () => Response.json(body))];
  for (const [i, reply] of answers.entries()) await t.test('answer ' + i, async t => {
    const ui = await section(t, bob, full, { ['GET ' + adminBase + '/sign-ins']: reply });
    assert.ok(ui.find('div', n => n.getAttribute('role') === 'alert'));
    assert.doesNotMatch(ui.el.textContent, /None in|No open|No computer|Not recorded|Never used/);
    assert.deepEqual(buttons(ui), ['Sign out everywhere', 'Try again']);
  });
});

test('ended sign-ins stand apart, a few at a time and without an action', async t => {
  const ended = Array.from({ length: 7 }, (_, i) => ({ ...phone, id: 'e' + i, address: '203.0.113.' + (20 + i) }));
  const ui = await section(t, bob, { ...full, browsers: [], computers: [], ended });
  const listed = () => part(ui, 'ended-sign-ins').textContent.match(/203\.0\.113\.\d+/g);
  assert.equal(listed().length, 5);
  assert.match(part(ui, 'ended-sign-ins').textContent, /kept for 30 days/);
  await ui.click('Next page');
  assert.deepEqual(listed(), ['203.0.113.25', '203.0.113.26']);
  assert.equal(buttons(ui).some(name => /iPhone/.test(name)), false);
});

test('a long list has pages, and one that was cut says so', async t => {
  const browsers = Array.from({ length: 12 }, (_, i) => ({ ...phone, id: 'e' + i, address: '203.0.113.' + (20 + i) }));
  await t.test('of ended sign-ins', async t => {
    const ui = await section(t, bob, { ...full, browsers, ended: [phone], ended_truncated: true });
    const listed = () => part(ui, 'browsers').textContent.match(/203\.0\.113\.\d+/g);
    assert.equal(listed().length, 10);
    assert.doesNotMatch(part(ui, 'browsers').textContent, /Only the latest/);
    assert.match(part(ui, 'ended-sign-ins').textContent, /Only the latest 1 are listed\..*kept for 30 days\./);
    await ui.click('Next page');
    assert.deepEqual(listed(), ['203.0.113.30', '203.0.113.31']);
  });
  await t.test('of open sign-ins', async t => {
    const cut = await section(t, bob, { ...full, browsers, browsers_truncated: true });
    assert.match(part(cut, 'browsers').textContent, /Only the latest 12 are listed\./);
  });
});

test('the own account shows who is signed in and reads nothing of an administrator', async t => {
  t.mock.timers.enable({ apis: ['Date'], now });
  const { default: Account } = await load('pages/account.tsx');
  const me = { principal: { user: 'bob', name: 'Bob', email: 'bob@example.test', admin: false }, can_administer: false };
  const api = path => path === '/portal/api/me' ? Response.json(me) : path === '/portal/api/sign-ins' ? Response.json({ ...full, browsers: [{ ...chrome, current: true }] }) : Response.json({}, { status: 403 });
  const ui = await mount(t, h(Account, { hash: '', title: 'Account' }), { api });
  await act(async () => {});
  assert.match(ui.el.textContent, /Bob.*bob@example\.test · Member.*Sign-ins and devices.*This device/);
  assert.deepEqual([...new Set(ui.calls.map(c => new URL(c.url).pathname))].sort(), ['/portal/api/me', '/portal/api/sign-ins']);
});

test('a pasted key does not show the sign-ins of its owner', async t => {
  const { default: Account } = await load('pages/account.tsx');
  const { setPortalKey } = await load('lib/portal.ts');
  const ui = await mount(t, null, { api: () => Response.json({ principal: { user: 'bob', name: 'Bob' } }) });
  setPortalKey('tla_example');
  await ui.render(h(Account, { hash: '', title: 'Account' }));
  await act(async () => {});
  assert.match(ui.el.textContent, /Sign in with your account to see your sign-ins/);
  assert.equal(ui.calls.some(c => /sign-ins/.test(c.url)), false);
});
