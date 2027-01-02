const assert = require('node:assert/strict');
const { getEventListeners } = require('node:events');
const test = require('node:test');
const { act, choose, h, load, mount, options } = require('./member-fixture.cjs');
const { panelHistory } = require('./portal-react.cjs');

const me = { public_url: 'https://gateway.test', principal: { user: 'member' }, capabilities: [] };
const key = 'transient-marker-<private>';
const issued = { key, meta: { id: 'issued', name: 'Browser', prefix: 'new-device' } };
const json = (value, status = 200, id = 'req-test') => Response.json(value, { status, headers: { 'X-Tollarch-Request-Id': id } });

async function signedIn(t, child, api) {
  const { SessionContext, useSessionReads } = await load('lib/portal.ts');
  function SignedIn() {
    return h(SessionContext.Provider, { value: useSessionReads(me) }, child);
  }
  return mount(t, h(SignedIn), { api: (path, options) => path === '/portal/api/me' ? json(me) : api(path, options) });
}

// Radix mounts the real confirmation sheet under document.body. Supply the
// extra DOM methods only for this fixture, including the focus scope walker.
// With targets, the events of a panel name it, so that it can take the focus.
function keySheetHost(t, { doc, win, el }, targets = false) {
  const Host = el.constructor;
  class SheetHost extends Host {
    get childNodes() { return this.children; }
    get offsetParent() { return { then() {} }; } // its place on the screen, which never comes here
    get lastElementChild() { return this.lastChild; }
    remove() { this.parentNode?.removeChild(this); }
    insertAdjacentElement(position, child) {
      this.insertBefore(child, position === 'afterbegin' ? this.firstChild : null);
      return child;
    }
    contains(node) {
      for (; node; node = node.parentNode) if (node === this) return true;
      return false;
    }
    hasAttribute(name) { return this.attrs.has(name); }
    dispatchEvent(event) {
      Object.defineProperty(event, 'currentTarget', { value: this, configurable: true });
      if (targets && !event.target) Object.defineProperty(event, 'target', { value: this, configurable: true });
      try {
        for (const capture of [true, false]) {
          for (const listener of this.listeners.get(event.type + capture) ?? []) listener.call(this, event);
        }
      } finally {
        delete event.currentTarget;
      }
      return !event.defaultPrevented;
    }
    querySelectorAll(selector) {
      if (selector === 'button') return this.tags('button');
      if (selector.includes('aria-live') || selector.includes('script')) return this.all(n => n.attrs.has('aria-live') || n.tagName === 'SCRIPT');
      return super.querySelectorAll(selector);
    }
    querySelector(selector) {
      if (/^\[data-[\w-]+="[^"]*"\]$/.test(selector)) return super.querySelector(selector);
      return selector.startsWith('#') ? this.by('id', selector.slice(1)) : this.querySelectorAll(selector)[0] ?? null;
    }
  }
  for (const node of [doc, doc.documentElement, doc.body, el]) Object.setPrototypeOf(node, SheetHost.prototype);
  const globals = {
    NodeFilter: { SHOW_ELEMENT: 1, FILTER_ACCEPT: 1, FILTER_SKIP: 3 },
    getComputedStyle: () => ({ animationName: 'none', display: 'block', visibility: 'visible', getPropertyValue: () => '' }),
    cancelAnimationFrame: clearImmediate, HTMLInputElement: class {},
  };
  const previous = Object.getOwnPropertyDescriptors(globalThis);
  Object.assign(globalThis, globals);
  t.after(() => {
    for (const name of Object.keys(globals)) {
      if (previous[name]) Object.defineProperty(globalThis, name, previous[name]);
      else delete globalThis[name];
    }
  });
  Object.assign(win, { HTMLElement: Host, getComputedStyle, innerWidth: 1000, requestAnimationFrame, cancelAnimationFrame });
  Object.assign(doc, {
    createElement: tag => new SheetHost(tag), createElementNS: (_, tag) => new SheetHost(tag),
    activeElement: doc.body, head: new SheetHost('head'),
    getElementById: id => doc.body.by('id', id) ?? null,
    createTreeWalker(container, _mask, filter) {
      const nodes = container.all(n => n !== container && n.nodeType === 1 && filter.acceptNode(n) === 1);
      return { nextNode() { return this.currentNode = nodes.shift() ?? null; } };
    },
  });
  doc.documentElement.clientWidth = win.innerWidth;
  doc.documentElement.appendChild(doc.head);
  doc.documentElement.appendChild(doc.body);
}

// The page opens a dialog from "Create key"; its "Create" button sends the
// request, and the new key is shown once inside that dialog under document.body.
async function createKey(ui) {
  await ui.click('Create key');
  await ui.doc.body.by('data-slot', 'dialog-content').button('Create').click();
}

async function serviceKeysPage(t) {
  const { default: Keys } = await load('pages/keys.tsx');
  const { SessionContext, useSessionReads } = await load('lib/portal.ts');
  const service = { id: 'sales', name: 'Sales report', disabled: false, revision: 1, keys: [] };
  const server = { profile: () => json(me), accounts: { service_accounts: [service], requests: [] } };
  const ui = await mount(t, null, { api(path, { method, signal }) {
    if (path === '/portal/api/me') return server.profile();
    if (path === '/portal/api/keys') return method === 'POST' ? json(issued, 201) : json({ keys: [issued.meta] });
    if (path === '/portal/api/service-accounts' && method === 'GET') return json(server.accounts);
    if (path === '/portal/api/service-accounts' && method === 'POST') {
      server.signal = signal;
      return server.receipt;
    }
    if (path === '/portal/api/service-accounts/sales/keys' && method === 'POST') return json({ ...issued, revision: 2 }, 201);
    return json({}, 404, 'unexpected');
  } });
  keySheetHost(t, ui);
  const rejected = t.mock.fn();
  function SignedIn({ owner }) {
    return h(SessionContext.Provider, { value: useSessionReads(owner, rejected) }, h(Keys, { hash: '#keys' }));
  }
  const signIn = owner => ui.render(h(SignedIn, { owner }));
  const get = id => ui.el.by('data-testid', id);
  const open = async () => {
    const details = get('managed-services');
    details.open = true;
    await details.emit('toggle');
  };
  await signIn(me);
  await open();
  const fail = async () => {
    server.profile = () => json({}, 503, 'profile-down');
    await ui.click('Refresh');
    assert.match(ui.el.textContent, /profile-down/);
  };
  const retry = async () => {
    server.profile = () => json(me);
    await ui.click('Try again');
  };
  return { ui, server, get, signIn, open, rejected, fail, retry };
}

function checkServiceLeave(ui, guarded) {
  assert.equal(getEventListeners(ui.win, 'beforeunload').length, guarded ? 1 : 0);
  assert.equal(ui.win.dispatchEvent(new Event('beforeunload', { cancelable: true })), !guarded);
}

test('service request draft survives an unavailable profile without authorizing a write', async t => {
  const { ui, get, fail, retry } = await serviceKeysPage(t);
  await get('service-request-name').input('Reconcile sales');
  checkServiceLeave(ui, true);
  await fail();
  checkServiceLeave(ui, true);
  assert.ok(!get('service-request-submit') || get('service-request-submit').disabled);
  assert.ok(!get('service-key-issue') || get('service-key-issue').disabled);
  assert.equal(ui.calls.filter(c => c.method !== 'GET').length, 0);
  await retry();
  checkServiceLeave(ui, true);
  assert.equal(get('service-request-name')?.value, 'Reconcile sales');
  assert.equal(get('service-request-submit').disabled, false);
  assert.ok(!JSON.stringify(ui.writes).includes('Reconcile sales'));
});

test('service request receipt survives a failed profile refresh while the request is pending', async t => {
  const { ui, server, get, fail, retry } = await serviceKeysPage(t);
  const post = Promise.withResolvers();
  server.receipt = post.promise;
  await get('service-request-name').input('Reconcile sales');
  await get('service-request-form').emit('submit');
  await fail();
  checkServiceLeave(ui, true);
  assert.equal(server.signal.aborted, false);
  await act(async () => post.resolve(json({ id: 'proposal', name: 'Reconcile sales', status: 'pending', revision: 1 }, 201)));
  checkServiceLeave(ui, false);
  await retry();
  checkServiceLeave(ui, false);
  assert.match(ui.el.textContent, /Request submitted/);
  assert.equal(get('service-request-name').value, '');
  assert.equal(ui.calls.filter(c => c.method === 'POST').length, 1);
});

for (const personal of [false, true]) test('profile failure clears an issued ' + (personal ? 'personal' : 'service') + ' key until and after retry', async t => {
  const { ui, get, fail, retry } = await serviceKeysPage(t);
  if (personal) await createKey(ui);
  else {
    await get('service-key-issue').click();
    await ui.doc.body.by('data-testid', 'service-key-name').input('Scheduler');
    await ui.doc.body.by('data-testid', 'service-key-confirm').closest('form').emit('submit');
  }
  assert.ok(ui.doc.body.textContent.includes(key));
  await fail();
  assert.ok(!ui.doc.body.textContent.includes(key));
  assert.ok(!ui.el.tags('button').some(n => n.textContent === 'Create key' && !n.disabled));
  await retry();
  assert.ok(!ui.doc.body.textContent.includes(key));
});

test('a rejected profile and the next sign-in cannot recover an old service request draft', async t => {
  const { ui, server, get, signIn, open, rejected } = await serviceKeysPage(t);
  await get('service-request-name').input('Reconcile sales');
  server.profile = () => json({}, 401);
  await ui.click('Refresh');
  assert.equal(rejected.mock.calls[0].arguments[0].status, 401);
  assert.equal(get('managed-services'), undefined);
  await signIn({ ...me, principal: { user: 'next' } });
  await open();
  assert.equal(get('service-request-name').value, '');
});

for (const scenario of ['old', 'issued', 'failed', 'sign-in', 'POST first', 'DELETE first']) {
  test('key rotation revocation: ' + scenario, async t => {
    const { SessionContext, useSessionReads, setPortalKey, hasPortalKey } = await load('lib/portal.ts');
    const old = { id: 'previous', name: issued.meta.name, prefix: 'old-device' };
    const login = scenario === 'sign-in';
    const user = login ? { ...me, principal: { ...me.principal, key_id: old.id } } : me;
    const target = scenario === 'issued' ? issued.meta : old;
    const failed = scenario === 'failed';
    const post = Promise.withResolvers(), del = Promise.withResolvers();
    let rows = [old], signal;
    const ui = await mount(t, null, { api(path, options) {
      if (path === '/auth/info') return json({ session_keys: false });
      if (options.method === 'GET' && path === '/portal/api/keys') return json({ keys: rows });
      if (options.method === 'POST') {
        signal = options.signal;
        return post.promise;
      }
      if (options.method === 'DELETE') return del.promise;
      return new Response(null, { status: 404 });
    } });
    keySheetHost(t, ui);
    const { default: Keys } = await load('pages/keys.tsx');
    ui.win.location.reload = t.mock.fn();
    if (login) setPortalKey('fixture');
    const SignedIn = () => h(SessionContext.Provider, { value: useSessionReads(user) }, h(Keys, { hash: '#keys' }));
    await ui.render(h(SignedIn));
    const finishCreation = () => act(async () => {
      rows.push(issued.meta);
      post.resolve(json(issued, 201));
    });
    const visible = () => ui.doc.body.tags('code').some(n => n.textContent === key);
    await createKey(ui);
    if (scenario !== 'POST first' && scenario !== 'DELETE first') {
      await finishCreation();
      assert.ok(visible());
    }
    const opener = ui.el.tags('button').find(n => n.getAttribute('aria-label')?.includes(target.prefix));
    await opener.click();
    const sheet = ui.doc.body.by('data-slot', 'sheet-content');
    assert.ok(sheet.textContent.includes(target.prefix));
    await sheet.button('Revoke').click();
    if (scenario === 'POST first') await finishCreation();
    await act(async () => {
      if (!failed) rows = rows.filter(row => row.id !== target.id);
      del.resolve(new Response(null, { status: failed ? 503 : 204 }));
    });
    if (scenario === 'DELETE first') await finishCreation();
    if (failed) await sheet.button('Cancel').click();
    assert.deepEqual(ui.calls.filter(c => (c.method ?? 'GET') !== 'GET').map(c => [c.method, new URL(c.url).pathname]),
      [['POST', '/portal/api/keys'], ['DELETE', '/portal/api/keys/' + target.id]]);
    assert.equal(ui.win.location.reload.mock.callCount(), Number(login));
    assert.equal(hasPortalKey(), false);
    assert.equal(ui.copies.length, 0);
    assert.ok(!JSON.stringify([ui.calls, ui.writes, ui.win.location.href, ui.doc.body.all(() => true).map(n => [...n.attrs])]).includes(key));
    assert.equal(signal.aborted, false);
    assert.equal(visible(), !login && target !== issued.meta);
    if (!login) {
      assert.equal(ui.el.textContent.includes('Key revoked.'), !failed);
      for (const row of [old, issued.meta]) assert.equal(ui.el.textContent.includes(row.prefix), rows.includes(row));
    }
  });
}

for (const late of [true, false]) {
  test(`key rotation revokes a listed key ${late ? 'before' : 'after'} its creation receipt arrives`, async t => {
    const old = { id: 'old', name: 'Browser', prefix: 'old-device' };
    const post = Promise.withResolvers(), del = Promise.withResolvers();
    let rows = [old];
    const ui = await mount(t, null, { api(path, { method }) {
      if (path === '/portal/api/me') return json(me);
      if (method === 'GET') return json({ keys: rows });
      if (method === 'POST') return post.promise;
      if (path.endsWith('/old')) {
        // The new row is committed, but the POST response is still in transit.
        rows = [issued.meta];
        return new Response(null, { status: 204 });
      }
      if (path.endsWith('/issued')) return del.promise;
      return new Response(null, { status: 404 });
    } });
    keySheetHost(t, ui);
    const { default: Keys } = await load('pages/keys.tsx');
    await ui.render(h(Keys, { hash: '#keys' }));
    await createKey(ui);
    for (const row of [old, issued.meta]) {
      await ui.el.tags('button').find(n => n.getAttribute('aria-label')?.includes(row.prefix)).click();
      await ui.doc.body.by('data-slot', 'sheet-content').button('Revoke').click();
    }
    const finish = () => act(async () => post.resolve(json(issued, 201)));
    if (!late) await finish();
    rows = [];
    await act(async () => del.resolve(new Response(null, { status: 204 })));
    if (late) await finish();
    assert.equal(ui.calls.filter(c => c.method === 'DELETE').length, 2);
    assert.ok(!ui.doc.body.textContent.includes(key));
  });
}

test('key rotation rejects an unusable issuance ID without revealing the value', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const ui = await signedIn(t, h(Keys, { hash: '#keys' }), (_, { method }) =>
    method === 'POST' ? json({ key, meta: { id: '..' } }, 201) : json({ keys: [] }));
  keySheetHost(t, ui);
  await createKey(ui);
  assert.ok(!ui.doc.body.textContent.includes(key));
  assert.ok(ui.doc.body.by('data-slot', 'dialog-content').by('role', 'alert').textContent.includes('req-test'));
});

for (const change of ['route', 'identity']) {
  for (const late of [false, true]) test(`key rotation drops a ${late ? 'late' : 'visible'} key on ${change} change`, async t => {
    const { default: Keys } = await load('pages/keys.tsx');
    const { SessionContext, useSessionReads } = await load('lib/portal.ts');
    const post = Promise.withResolvers();
    let signal;
    const ui = await mount(t, null, { api(path, options) {
      if (path === '/portal/api/session') return json({ ...me, principal: { user: 'other' } });
      if (options.method === 'GET') return json({ keys: [] });
      signal = options.signal;
      return post.promise;
    } });
    keySheetHost(t, ui);
    const reject = t.mock.fn();
    const SignedIn = ({ hash }) => h(SessionContext.Provider, { value: useSessionReads(me, reject) }, h(Keys, { hash }));
    await ui.render(h(SignedIn, { hash: '#keys' }));
    await createKey(ui);
    const finish = () => act(async () => post.resolve(json(issued, 201)));
    if (!late) await finish();
    assert.equal(ui.doc.body.textContent.includes(key), !late);
    if (change === 'route') {
      await ui.render(h(SignedIn, { hash: '#keys?tab=tools' }));
      await ui.render(h(SignedIn, { hash: '#keys' }));
    } else {
      await act(async () => ui.win.dispatchEvent(new Event('focus')));
      assert.equal(reject.mock.calls[0].arguments[0].status, 403);
    }
    if (late) {
      assert.ok(signal.aborted);
      await finish();
    }
    assert.ok(!ui.doc.body.textContent.includes(key));
    assert.ok(!JSON.stringify([ui.calls, ui.writes, ui.copies]).includes(key));
  });
}

for (const delayed of [false, true]) test(`shared session preserves key creation with a ${delayed ? 'delayed' : 'ready'} response body`, async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  let write, body;
  const ui = await signedIn(t, h(Keys, { hash: '#keys' }), (path, options) => {
    assert.equal(path, '/portal/api/keys');
    if (options.method === 'GET') return json({ keys: [] });
    write = options;
    if (!delayed) return json(issued, 201);
    return new Response(new ReadableStream({ start(controller) { body = controller; } }), { status: 201 });
  });
  keySheetHost(t, ui);
  await createKey(ui);
  assert.equal(write.signal.aborted, false);
  if (delayed) await act(async () => {
    body.enqueue(Buffer.from(JSON.stringify(issued)));
    body.close();
  });
  assert.ok(ui.doc.body.tags('code').some(n => n.textContent === key));
  assert.deepEqual(ui.calls.map(c => c.method + ' ' + new URL(c.url).pathname),
    ['GET /portal/api/keys', 'POST /portal/api/keys', 'GET /portal/api/keys']);
  assert.ok(!JSON.stringify([ui.calls, ui.writes]).includes(key));
  await ui.doc.body.button('Copy key').click();
  assert.deepEqual(ui.copies, [key]);
  await ui.doc.body.button('I saved it, close').click();
  assert.ok(!ui.doc.body.textContent.includes(key));
});

test('stacked personal key rows visibly label last use, monthly usage and limits', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const ui = await signedIn(t, h(Keys, { hash: '#keys' }), () => json({ keys: [issued.meta] }));
  const facts = ui.el.by('data-testid', 'personal-key').tags('dl')[0];
  const labels = facts.tags('dt').filter(n => !/\b(sr-only|hidden|invisible)\b/.test(n.getAttribute('class')));
  assert.deepEqual(labels.map(n => n.textContent), ['Last used', 'This month (UTC)', 'Limits']);
  assert.deepEqual(facts.tags('dd').map(n => n.textContent), ['Never used', 'Not available', 'No limit']);
});

test('a link can open the key list with a search that can be cleared', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const keys = ['laptop-tollarch', 'ci'].map((name, i) => ({ id: 'k' + i, name, prefix: 'tla_' + i }));
  const ui = await mount(t, h(Keys, { hash: '#keys?q=-tollarch' }), { api: path => json(path === '/portal/api/me' ? me : { keys }) });
  assert.match(ui.el.textContent, /laptop-tollarch/);
  assert.equal(ui.el.all(n => n.getAttribute('data-testid') === 'personal-key').length, 1);
  assert.equal(ui.el.tags('input').find(n => n.getAttribute('aria-label') === 'Search keys').value, '-tollarch');
  await ui.render(h(Keys, { hash: '#keys', key: 'plain' }));
  assert.equal(ui.el.all(n => n.getAttribute('data-testid') === 'personal-key').length, 2);
});

for (const replace of [false, true]) test(`pending key ${replace ? 'replacement' : 'creation'} guards navigation until a delayed receipt arrives`, async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const post = Promise.withResolvers();
  const ui = await signedIn(t, h(Keys, { hash: '#keys' }), (_, { method }) =>
    method === 'POST' ? post.promise : json({ keys: [issued.meta] }));
  keySheetHost(t, ui);
  if (replace) {
    await ui.click('Replace');
    await ui.doc.body.button('Replace key').click();
  } else await createKey(ui);
  const original = ui.win.location.href;
  ui.win.location.pathname = '/other';
  ui.win.history = { pushState: t.mock.fn() };
  ui.win.confirm = t.mock.fn(() => false);
  const dispatch = name => ui.win.dispatchEvent(new Event(name, { cancelable: true }));
  assert.equal(dispatch('tollarch:before-popstate'), false);
  assert.match(ui.win.confirm.mock.calls[0].arguments[0], /lose the new key/);
  assert.deepEqual(ui.win.history.pushState.mock.calls[0].arguments, [null, '', original]);
  assert.equal(dispatch('beforeunload'), false);
  for (const modifier of ['ctrlKey', 'metaKey']) {
    const shortcut = Object.assign(new Event('keydown', { cancelable: true }), { key: 'k', [modifier]: true });
    assert.equal(ui.win.dispatchEvent(shortcut), false);
  }
  ui.win.location.href = original;
  await act(async () => post.resolve(json(issued, 201)));
  assert.ok(ui.doc.body.textContent.includes(key));
  assert.equal(dispatch('beforeunload'), false);
  await ui.doc.body.button('Copy key').click();
  assert.equal(dispatch('beforeunload'), true);
  assert.equal(dispatch('tollarch:before-popstate'), true);
});

test('new keys make copying primary, require an explicit discard and select the text on clipboard failure', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const ui = await signedIn(t, h(Keys, { hash: '#keys' }), (_, { method }) =>
    method === 'POST' ? json(issued, 201) : json({ keys: [issued.meta] }));
  keySheetHost(t, ui);
  const dialog = () => ui.doc.body.by('data-slot', 'dialog-content');
  await createKey(ui);
  assert.equal(dialog().button('Copy key').getAttribute('data-variant'), 'default');
  assert.equal(dialog().tags('a').length, 0);
  assert.equal(ui.win.dispatchEvent(new Event('beforeunload', { cancelable: true })), false);
  const original = ui.win.location.href;
  ui.win.location.pathname = '/other';
  ui.win.history = { pushState: t.mock.fn() };
  ui.win.confirm = () => false;
  const back = () => ui.win.dispatchEvent(new Event('tollarch:before-popstate', { cancelable: true }));
  assert.equal(back(), false);
  assert.deepEqual(ui.win.history.pushState.mock.calls[0].arguments, [null, '', original]);
  ui.win.confirm = () => true;
  assert.equal(back(), true);
  assert.equal(ui.win.history.pushState.mock.callCount(), 1);
  ui.win.location.href = original;
  await dialog().button('Close').click();
  assert.match(dialog().textContent, /You have not copied this key/);
  await dialog().button('Cancel').click();
  const selected = [];
  ui.win.getSelection = () => ({ selectAllChildren: node => selected.push(node.textContent) });
  t.mock.method(navigator.clipboard, 'writeText', async () => { throw new Error('denied'); });
  for (const button of ['Copy key', 'Copy and set up a client']) {
    await dialog().button(button).click();
    assert.ok(dialog().textContent.includes(key));
    assert.match(dialog().textContent, /selected.*manually/);
  }
  assert.deepEqual(selected, [key, key]);
  await dialog().button('Close').click();
  await dialog().button('Close anyway').click();
  assert.ok(!ui.doc.body.textContent.includes(key));
  await createKey(ui);
  navigator.clipboard.writeText.mock.restore();
  ui.win.history = { pushState: t.mock.fn() };
  await dialog().button('Copy and set up a client').click();
  assert.deepEqual(ui.copies, [key]);
  assert.deepEqual(ui.win.history.pushState.mock.calls[0].arguments, [null, '', '/connect/tools?path=manual']);
  assert.ok(!ui.doc.body.textContent.includes(key));
  assert.ok(!JSON.stringify([ui.calls, ui.writes, ui.win.location.href, ui.win.history.pushState.mock.calls[0].arguments]).includes(key));
});

test('replace keeps the receipt on refresh failure and never sends editable limits or the secret', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const row = { ...issued.meta, prefix: 'old-device', allowed_models: ['one'], sub_budget_micros: 1000 };
  let written = false;
  const ui = await signedIn(t, h(Keys, { hash: '#keys' }), (path, { method, body }) => {
    if (method === 'GET') return written ? json({}, 503) : json({ keys: [row] });
    assert.equal(path, '/portal/api/keys/issued/replace');
    assert.deepEqual(JSON.parse(body), { prefix: row.prefix, grace_hours: 0 });
    written = true;
    return json(issued, 201);
  });
  keySheetHost(t, ui);
  assert.doesNotMatch(ui.el.textContent, /\.\s*·/);
  await ui.click('Replace');
  const dialog = () => ui.doc.body.by('data-slot', 'dialog-content');
  assert.match(dialog().textContent, /Browser/);
  await dialog().button('Replace key').click();
  assert.ok(written);
  assert.ok(dialog().textContent.includes(key));
  await dialog().button('Copy key').click();
  assert.deepEqual(ui.copies, [key]);
  assert.equal(dialog().button('I saved it, close').getAttribute('data-variant'), 'default');
  assert.ok(dialog().button('Copied'));
  await dialog().button('I saved it, close').click();
  assert.ok(!ui.doc.body.textContent.includes(key));
});

test('new keys are only revealed once, never persisted or forwarded on reload', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const { portalJSON } = await load('lib/portal.ts');
  const ui = await mount(t, h(Keys, { hash: '#keys' }), {
    api: (path, { method }) => {
      if (path === '/portal/api/me') return json(me);
      assert.equal(path, '/portal/api/keys');
      return method === 'POST' ? json(issued, 201) : json({ keys: [] });
    },
  });
  keySheetHost(t, ui);
  await createKey(ui);
  assert.ok(ui.doc.body.tags('code').some(n => n.textContent === key));
  await portalJSON('/portal/api/me');
  assert.deepEqual(ui.calls.map(x => x.method), ['GET', 'GET', 'POST', 'GET', 'GET']);
  assert.ok(!JSON.stringify([ui.calls, ui.writes, ui.win.location.href, ui.doc.body.all(() => true).map(n => [...n.attrs])]).includes(key));
  await ui.doc.body.button('Copy key').click();
  assert.deepEqual(ui.copies, [key]);
  await ui.doc.body.button('I saved it, close').click();
  assert.ok(!ui.doc.body.textContent.includes(key));
  await createKey(ui);
  assert.ok(ui.doc.body.textContent.includes(key));
  await act(async () => { ui.win.dispatchEvent(new Event('pagehide')); });
  assert.ok(!ui.doc.body.textContent.includes(key));
});

test('a late key cannot reappear after pagehide, and key-only sessions fail closed', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const { setPortalKey } = await load('lib/portal.ts');
  const delayed = Promise.withResolvers();
  let write;
  const ui = await mount(t, h(Keys, { hash: '#keys' }), {
    api: (path, options) => {
      if (path === '/portal/api/me') return json(me);
      if (path === '/auth/info') return json({ session_keys: true });
      if (options.method === 'GET') return json({ keys: [] });
      write = options;
      return delayed.promise;
    },
  });
  keySheetHost(t, ui);
  await createKey(ui);
  assert.ok(write.signal && !write.signal.aborted);
  await act(async () => {
    ui.win.dispatchEvent(new Event('pagehide'));
    delayed.resolve(json(issued, 201));
  });
  assert.ok(write.signal.aborted);
  assert.ok(!ui.doc.body.textContent.includes(key));
  setPortalKey('fixture');
  await ui.render(h(Keys, { hash: '#keys', key: 'new' }));
  assert.match(ui.el.textContent, /Sign in with your account/);
  assert.doesNotMatch(ui.el.textContent, /Create key|fixture/);
  assert.equal(ui.calls.filter(c => c.url.endsWith('/keys')).length, 2);
});

const waiting = {
  status: 'pending', name: 'erin-dev', system: 'Ubuntu 24.04', expires_in: 600,
  started_at: new Date().toISOString(), expires_at: new Date(Date.now() + 600000).toISOString(),
  address: '10.0.3.18', address_location: { internal: true }, address_same: true,
};
async function cliLogin(t, api, code = 'K7QF-29XM') {
  const { default: CliLogin } = await load('pages/cli-login.tsx');
  const { ThemeProvider } = await load('lib/theme.tsx');
  const user = { principal: { user: 'erin', name: 'Erin', email: 'erin@example.com' } };
  return mount(t, h(ThemeProvider, null, h(CliLogin, { me: user, code })), { api });
}
const decisions = '/portal/api/cli-login/';
// Everything else that the page sends only reads.
const actions = ui => ui.calls.filter(c => c.method !== 'GET' || c.url.includes(decisions)).map(c => c.method + ' ' + new URL(c.url).pathname.replace(decisions, ''));

function retryLinks(ui) {
  assert.equal(ui.find('a', n => n.textContent === 'Enter another code').getAttribute('href'), '/cli/login');
  assert.equal(ui.find('a', n => n.textContent === 'Back to console').getAttribute('href'), '/connect');
}

test('typed and pasted codes use the same confirmation as a link, without making a decision', async t => {
  for (const value of ['k7qf29xm', '  k7qf-29Xm  ', 'K7QF-29XM']) await t.test(value, async t => {
    const ui = await cliLogin(t, () => json(waiting), '');
    const field = ui.find('input');
    assert.equal(field.getAttribute('placeholder'), 'XXXX-XXXX');
    const submit = () => ui.emit(ui.find('form'), 'submit');
    await field.input('K7QF-29XM-extra');
    await submit();
    assert.match(ui.el.textContent, /8 letters or numbers/);
    await field.input(value);
    assert.deepEqual(actions(ui), []);
    await submit();
    assert.deepEqual(actions(ui), ['POST lookup']);
    assert.deepEqual(JSON.parse(ui.calls[0].body), { code: 'K7QF-29XM' });
    assert.equal(ui.calls[0].credentials, 'same-origin');
    assert.match(ui.el.textContent, /K7QF-29XM.*erin-dev.*10\.0\.3\.18.*Started.*Expires.*Allow.*Deny/s);
  });
});

test('a sign-in link shows who, where and when, and sends nothing until a button is pressed', async t => {
  let decided = Promise.withResolvers();
  const ui = await cliLogin(t, path => path.endsWith('/lookup') ? json(waiting) : path.endsWith('/allow') ? decided.promise : json({ computers: [] }));
  assert.match(ui.el.textContent, /As erin@example\.com.*K7QF-29XM.*erin-dev.*Ubuntu 24\.04.*Started.*Expires.*Deny this if you were not just installing, setting up or signing in to tollarch in a terminal/s);
  assert.deepEqual(actions(ui), ['POST lookup']);
  await ui.click('Allow');
  // A second press while the first is on its way sends nothing.
  assert.ok(ui.find('button', n => n.textContent === 'Deny').disabled);
  await act(async () => decided.resolve(new Response(null, { status: 204 })));
  assert.deepEqual(actions(ui), ['POST lookup', 'POST allow']);
  assert.deepEqual(JSON.parse(ui.calls[1].body), { code: 'K7QF-29XM' });
  assert.equal(ui.calls[1].credentials, 'same-origin');
  assert.match(ui.el.textContent, /Sign-in allowed.*Return to the terminal.*send a message/s);
  assert.equal(ui.find('a', n => n.textContent === 'Choose another client or model').getAttribute('href'), '/connect/tools?check=1');
  assert.equal(ui.el.tags('button').some(n => n.textContent === 'Allow'), false);
});

test('a sign-in says where it came from, how that compares and when it is not known', async t => {
  for (const [name, facts, shown] of [['internal', {}, /10\.0\.3\.18Same IP address as this browser.*LocationInternal address/],
    ['elsewhere', { address: '203.0.113.7', address_location: {}, address_same: false }, /203\.0\.113\.7Not the IP address of this browser.*LocationNo location data/],
    ['located', { address: '203.0.113.7', address_location: { country: 'US', area: 'San Jose, California', operator: 'Example Net' } }, /LocationUnited States · San Jose, California · Example Net \(approximate\)Estimated from the IP address/],
    ['unknown', { address: undefined, address_location: undefined, address_same: undefined }, /IP address.*Could not be determined/]]) {
    await t.test(name, async t => {
      const ui = await cliLogin(t, () => json({ ...waiting, ...facts }));
      assert.match(ui.doc.body.textContent, shown);
    });
  }
});

test('a closed code never discloses the decision to a later lookup', async t => {
  await t.test('deny', async t => {
    const ui = await cliLogin(t, path => path.endsWith('/lookup') ? json(waiting) : new Response(null, { status: 204 }));
    await ui.click('Deny');
    assert.deepEqual(actions(ui), ['POST lookup', 'POST deny']);
    assert.match(ui.el.textContent, /Sign-in denied.*did not get a key/s);
    retryLinks(ui);
  });
  await t.test('an open confirmation expires without sending a decision', async t => {
    const lookup = Promise.withResolvers();
    const ui = await cliLogin(t, () => lookup.promise);
    let expire;
    ui.win.setTimeout = (fn, ms) => { if (ms === waiting.expires_in * 1000) expire = fn; };
    await act(async () => lookup.resolve(json(waiting)));
    assert.ok(ui.find('button', n => n.textContent === 'Allow'));
    await act(async () => expire());
    assert.deepEqual(actions(ui), ['POST lookup']);
    assert.match(ui.el.textContent, /not valid.*tollarch login again/s);
    retryLinks(ui);
  });
  for (const status of [404, 409]) await t.test('answered elsewhere ' + status, async t => {
    const answers = [json(waiting), json({ error: 'private detail' }, status, 'req-closed')];
    const ui = await cliLogin(t, () => answers.shift());
    await ui.click('Allow');
    assert.deepEqual(actions(ui), ['POST lookup', 'POST allow']);
    assert.match(ui.el.textContent, /not valid.*tollarch login again.*req-closed/s);
    assert.doesNotMatch(ui.el.textContent, /private detail/);
    retryLinks(ui);
  });
  for (const [action, reply] of [
    ['Allow', new Response('<html>Sign in</html>', { status: 200 })],
    ['Deny', json({ status: 'approved' })],
  ]) await t.test(action + ' ignores an unexpected success response', async t => {
    const ui = await cliLogin(t, path => path.endsWith('/lookup') ? json(waiting) : reply);
    await ui.click(action);
    assert.match(ui.el.textContent, /Could not save your choice/);
    assert.doesNotMatch(ui.el.textContent, /Sign-in allowed|Sign-in denied/);
    assert.equal(ui.find('button', n => n.textContent === action).disabled, false);
  });
  await t.test('a failed write keeps the choice and shows the request ID', async t => {
    const answers = [json(waiting), json({ error: 'private detail' }, 500, 'req-store')];
    const ui = await cliLogin(t, () => answers.shift());
    await ui.click('Allow');
    assert.match(ui.el.textContent, /Could not save your choice.*req-store/s);
    assert.doesNotMatch(ui.el.textContent, /private detail|Sign-in allowed/);
    assert.equal(ui.find('button', n => n.textContent === 'Allow').disabled, false);
  });
  for (const [reply, text] of [
    [json({ error: 'x' }, 404), /not valid.*tollarch login again.*Enter another code.*Back to console/s],
    [json({ error: 'x' }, 429, 'req-limit'), /Too many attempts.*req-limit/s], [json({ status: 'pending', name: 1 }), /req-test|request/i],
  ]) {
    await t.test(String(text), async t => {
      const ui = await cliLogin(t, () => reply);
      assert.match(ui.el.textContent, text);
      assert.equal(ui.el.tags('button').some(n => n.textContent === 'Allow'), false);
    });
  }
  for (const status of ['approved', 'denied', 'cancelled', 'used', 'expired']) {
    await t.test('previous gateway replies ' + status, async t => {
      const ui = await cliLogin(t, () => json({ status }));
      assert.match(ui.el.textContent, /not valid.*tollarch login again/s);
      retryLinks(ui);
      assert.equal(ui.el.tags('button').some(n => n.textContent === 'Allow'), false);
    });
  }
  await t.test('a malformed code is never sent', async t => {
    const ui = await cliLogin(t, () => assert.fail('no request expected'), '<img src=x>');
    assert.match(ui.el.textContent, /not valid/);
    assert.equal(ui.calls.length, 0);
  });
});

test('a personal key cannot confirm a command-line sign-in', async t => {
  const { setPortalKey } = await load('lib/portal.ts');
  setPortalKey('fixture');
  const ui = await cliLogin(t, () => assert.fail('no request expected'));
  assert.match(ui.el.textContent, /Sign in with your account to continue/);
  assert.equal(ui.calls.length, 0);
});

test('verification ignores old, denied and different-client calls and stops polling on success', async t => {
  const { Verification } = await load('pages/tools/installer.tsx');
  const row = { request_id: 'old', client: 'claude-code', capability: 'model:native', requested_model: 'selected', status: 'ok', time: new Date().toISOString() };
  const recent = [{ ...row, time: '2020-01-01T00:00:00Z' }];
  const onSuccess = t.mock.fn();
  const ui = await mount(t, null, { api: () => json({ recent }) });
  const timers = new Map();
  ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
  ui.win.clearTimeout = ms => timers.delete(ms);
  const tick = () => act(async () => {
    const poll = timers.get(4000);
    timers.delete(4000);
    await poll();
  });
  await ui.render(h(Verification, { client: 'claude', model: 'selected', models: [{ id: 'selected' }], active: true, onSuccess }));
  assert.match(ui.el.textContent, /Checking for up to 10 minutes/);
  recent.unshift({ ...row, request_id: 'different', client: 'codex' }, { ...row, request_id: 'no', status: 'denied' },
    { ...row, request_id: 'wrong-model', requested_model: 'other' }, { ...row, request_id: 'unknown', client: undefined },
    { ...row, request_id: 'stale', time: '2020-01-01T00:00:00Z' }, { ...row, request_id: 'missing', time: undefined },
    { ...row, request_id: 'script', client: 'curl' }, { ...row, request_id: 'generic', client: 'anthropic-sdk' });
  await tick();
  assert.equal(onSuccess.mock.callCount(), 0);
  ui.doc.hidden = true;
  await tick();
  ui.doc.hidden = false;
  recent.unshift({ ...row, request_id: 'fresh', requested_model: 'selected' });
  await tick();
  assert.match(ui.el.textContent, /Verified Claude Code with selected\./);
  assert.equal(ui.find('a', n => n.getAttribute('href').includes('?record=')).getAttribute('href'), '/usage?record=fresh');
  assert.equal(onSuccess.mock.callCount(), 1);
  assert.equal(timers.size, 0);
  assert.deepEqual(ui.calls.map(c => c.url), Array(3).fill('https://portal.invalid/portal/api/usage?n=20'));
});

test('trial reports only the final reply or a safe failure with its request ID', async t => {
  const { Trial } = await load('pages/connect/actions.tsx');
  const { setPortalKey } = await load('lib/portal.ts');
  const onRun = t.mock.fn();
  const model = { id: 'team/example', availability: 'ready', client_protocols: ['openai-responses'] };
  const replies = [
    json({ ok: true, reply: 'Final text', reasoning: 'not public', latency_ms: 0 }),
    json({ error: { type: 'quota_exceeded', message: 'not public' } }, 402, 'refused'),
    json({ error: { type: 'budget_exhausted', reason: 'paused', message: 'not public' } }, 402, 'stopped'),
    new Response('not public', { status: 502, headers: { 'X-Tollarch-Request-Id': 'invalid-json' } }),
  ];
  const ui = await mount(t, h(Trial, { model, onRun }), { api: () => replies.shift() });
  const submit = () => ui.emit(ui.find('form'), 'submit');
  await submit();
  assert.match(ui.el.textContent, /Final text.*0 ms.*req-test/);
  assert.doesNotMatch(ui.el.textContent, /not public/);
  setPortalKey('fixture-token');
  await submit();
  assert.match(ui.el.textContent, /limit.*refused/i);
  assert.doesNotMatch(ui.el.textContent, /not public/);
  await submit();
  assert.match(ui.el.textContent, /Spending is paused.*stopped/);
  await submit();
  assert.match(ui.el.textContent, /invalid-json/);
  assert.doesNotMatch(ui.el.textContent, /not public/);
  assert.equal(onRun.mock.callCount(), 4);
  assert.deepEqual(ui.calls.map(c => c.headers.authorization), [undefined, 'Bearer fixture-token', 'Bearer fixture-token', 'Bearer fixture-token']);
  for (const c of ui.calls) {
    assert.equal(c.method, 'POST');
    assert.equal(c.url, 'https://portal.invalid/portal/api/try');
    assert.equal(c.headers['content-type'], 'application/json');
    const body = JSON.parse(c.body);
    assert.deepEqual(body, { model: model.id, protocol: 'openai-responses', prompt: body.prompt });
    assert.ok(body.prompt.trim());
  }
});

test('directory delays setup until a validated retry and copies only granted endpoints', async t => {
  const { default: Reference } = await load('pages/reference.tsx');
  const delayed = Promise.withResolvers();
  const model = { id: 'public/test', availability: 'ready', client_protocols: ['anthropic', 'openai-responses', 'future'] };
  const responses = [delayed.promise, json({ models: [model, { ...model, availability: 'disabled', client_protocols: ['gemini'] }] })];
  const ui = await mount(t, h(Reference), {
    api: path => path === '/portal/api/me' ? json({ ...me, capabilities: [{ name: 'suppressed' }] }) : responses.shift(),
  });
  assert.equal(ui.find('div', n => n.getAttribute('data-state') === 'loading').getAttribute('aria-busy'), 'true');
  assert.doesNotMatch(ui.el.textContent, /suppressed|POST/);
  await act(async () => { delayed.resolve(json({ error: 'private detail' }, 503, 'model-dir-503')); });
  assert.match(ui.el.textContent, /model-dir-503/);
  assert.doesNotMatch(ui.el.textContent, /private detail|suppressed|POST/);
  await ui.click('Try again');
  assert.equal(ui.calls.filter(c => c.url.endsWith('/portal/api/models')).length, 2);
  assert.equal(ui.find('section').getAttribute('data-state'), 'ready');
  assert.deepEqual(options(ui, 'API format').map(n => n.textContent), ['Anthropic Messages', 'OpenAI Responses']);
  await ui.click('Copy Anthropic Messages Endpoint');
  assert.equal(ui.el.tags('pre').length, 1);
  assert.match(ui.el.textContent, /x-api-key: \$TOLLARCH_API_KEY/);
  await choose(ui, 'API format', 'openai-responses');
  await ui.click('Copy OpenAI Responses Endpoint');
  assert.deepEqual(ui.copies, ['https://gateway.test/v1/messages', 'https://gateway.test/v1/responses']);
  assert.equal(ui.el.tags('pre').length, 1);
  assert.match(ui.el.textContent, /Authorization: Bearer \$TOLLARCH_API_KEY/);
  assert.doesNotMatch(ui.el.textContent, /future|Gemini|chat\/completions/);
});

test('one highlighted example follows the chosen model, format and language and copies as plain text', async t => {
  const { default: Reference } = await load('pages/reference.tsx');
  const { example } = await load('pages/reference/examples.ts');
  const models = [
    { id: 'team/first', availability: 'ready', client_protocols: ['openai-chat', 'anthropic'] },
    { id: "team/it's <b>", availability: 'ready', client_protocols: ['anthropic', 'gemini'] },
  ];
  const ui = await mount(t, h(Reference), { api: path => json(path === '/portal/api/me' ? me : { models }) });
  const pick = (label, value) => choose(ui, label, value);
  const expected = (model, protocol, format) => example('https://gateway.test', protocol, model, format, 'Say hello in one sentence.');
  await pick('API format', 'anthropic');
  await pick('Model', models[1].id);
  // The chosen format stays when the new model offers it.
  assert.equal(ui.el.by('aria-label', 'API format').textContent, 'anthropic');
  for (const protocol of models[1].client_protocols) {
    await pick('API format', protocol);
    for (const [label, format] of [['cURL', 'curl'], ['Python', 'python'], ['PowerShell', 'powershell']]) {
      await ui.click(label);
      const source = expected(models[1].id, protocol, format);
      const [code] = ui.find('pre').tags('code');
      assert.ok(code.tags('span').length > 3);
      assert.equal(code.textContent, source);
      await ui.click('Copy ' + label);
      assert.equal(ui.copies.at(-1), source);
      assert.ok(!source.includes('team/first'));
    }
  }
  // Gemini is not offered by the first model, so its own first format returns.
  await pick('Model', 'team/first');
  assert.equal(ui.find('pre').tags('code')[0].textContent, expected('team/first', 'openai-chat', 'powershell'));

  // A denied clipboard falls back to selecting exactly the code on screen.
  const { copyText } = await load('pages/reference/blocks.tsx');
  t.mock.method(navigator.clipboard, 'writeText', async () => { throw new Error('denied'); });
  const [code] = ui.find('pre').tags('code');
  const selected = [];
  ui.doc.createRange = () => ({ selectNodeContents: node => selected.push(node.textContent) });
  ui.win.getSelection = () => null;
  ui.doc.execCommand = command => command === 'copy';
  assert.equal(await copyText(code.textContent, code), true);
  assert.deepEqual(selected, [code.textContent]);
  assert.equal(await copyText('something else', code), false);
});

test('welcome uses the member verdict, keeps failures silent and shows only the next action', async t => {
  const { default: Connect } = await load('pages/connect.tsx');
  const page = user => h(Connect, { key: user, hash: '#connect' });
  let user = 'failed', verdict = false, keys = [];
  const ui = await mount(t, page(user), { api: path => {
    if (path === '/portal/api/usage/daily') return user === 'failed' ? json({}, 503) :
      json({ daily: [], by_capability: [], has_external_request: verdict });
    if (path === '/portal/api/keys') return user === 'missing-keys' ? json({}, 503) : json({ keys });
    if (path === '/portal/api/me') return json({ ...me, principal: { user } });
    return json({ limits: [], models: [], sessions: [] });
  } });
  ui.doc.getElementById = () => null;
  const checklist = () => ui.el.by('data-welcome-state', 'first');
  const hidden = () => {
    assert.ok(ui.el.by('data-testid', 'member-limits'));
    assert.doesNotMatch(ui.el.textContent, /Get started|confirm a previous tool request/);
  };
  const next = (label, href, steps) => {
    assert.deepEqual(checklist().tags('li').map(n => n.tags('p')[0].textContent), steps);
    const primary = ui.el.all(n => n.getAttribute('data-variant') === 'default');
    assert.deepEqual(primary.map(n => n.textContent), [label]);
    assert.equal(primary[0].getAttribute('href'), href);
  };
  hidden();
  for (const [id, value] of [['old', undefined], ['invalid', 'false'], ['successful', true], ['missing-keys', false]]) {
    verdict = value;
    await ui.render(page(user = id));
    hidden();
  }
  assert.equal(ui.prefs['tollarch-member-welcome:successful'], 'verified');
  assert.equal(ui.calls.some(c => c.url.includes('/usage?n=')), false);
  await ui.render(page(user = 'first'));
  // Setting up a tool creates the key, so nobody has to start with one.
  next('Set up', '/connect/tools', ['Connect a tool', 'Send your first request']);
  await ui.click('Skip setup');
  assert.equal(ui.prefs['tollarch-member-welcome:first'], 'usage');
  hidden();
  keys = [
    { id: 'expired', name: 'Expired', prefix: 'old', expires_at: '2020-01-01T00:00:00Z' },
    { id: 'active', name: 'Laptop', prefix: 'masked', created: new Date().toISOString() },
  ];
  await ui.render(page(user = 'second'));
  next('Set up', '/connect/tools', ['Create a key', 'Connect a tool', 'Send your first request']);
  assert.match(checklist().textContent, /Laptop.*created today/i);
  assert.doesNotMatch(checklist().textContent, /Expired|masked/);
  await ui.render(page(user = 'first'));
  hidden();
});

test('Models & limits names a pause and who can end it', async t => {
  const { default: Connect } = await load('pages/connect.tsx');
  const month = { layer: 'person', period: 'monthly', currency: 'USD', limit: 5000000, spent: 5000000, held: 0, remaining: 0, resets_at: '2027-01-01T00:00:00Z' };
  let limits = [{ ...month, limit: 0 }];
  const page = key => h(Connect, { key, hash: '#connect' });
  const ui = await mount(t, page('paused'), { api: path => {
    if (path === '/portal/api/me') return json({ ...me, principal: { user: 'member' } });
    return json({ limits, models: [], sessions: [], keys: [], daily: [], by_capability: [] });
  } });
  const banner = () => ui.el.by('data-testid', 'connect-alert-banner').textContent;
  assert.match(banner(), /Spending paused.*The first limit below says why and what to do next/);
  assert.doesNotMatch(banner(), /reset|period|used up/i);
  assert.match(ui.el.by('data-period', 'monthly').textContent, /Spending paused.*Ask an administrator to resume spending/);
  limits = [month];
  await ui.render(page('used-up'));
  assert.match(banner(), /A spending limit is refusing new requests.*The first limit below/);
  assert.doesNotMatch(banner(), /paused/i);
});

test('welcome counts the key in use without fetching other personal keys', async t => {
  const { setPortalKey } = await load('lib/portal.ts');
  setPortalKey('fixture');
  const { default: Connect } = await load('pages/connect.tsx');
  const ui = await mount(t, h(Connect, { hash: '#connect' }), { api: path => {
    if (path === '/portal/api/usage/daily') return json({ daily: [], by_capability: [], has_external_request: false });
    if (path === '/portal/api/me') return json({ ...me, principal: { user: 'member', key_name: 'Work laptop' } });
    return json({ models: [] });
  } });
  assert.match(ui.el.by('data-welcome-state', 'first').textContent, /Work laptop.*Set up/);
  assert.equal(ui.calls.some(c => c.url.includes('/portal/api/keys')), false);
});

test('setup verification only names public models and keeps hidden providers out of success text', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const recent = [];
  const replies = {
    '/connect/bin/manifest.json': { available: false, targets: [] },
    '/portal/api/me': me, '/portal/api/keys': { keys: [{ id: 'active', name: 'Laptop' }] },
    '/portal/api/usage?n=50': { recent }, '/portal/api/usage?n=20&key=active': { recent },
    '/portal/api/models': { show_providers: false, models: [
      { id: 'echo', availability: 'ready', client_protocols: ['openai-responses'] },
    ] },
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=codex' }), { api: path => json(replies[path]) });
  const timers = new Map();
  ui.win.setTimeout = (fn, delay) => { timers.set(delay, fn); return delay; };
  ui.win.clearTimeout = delay => timers.delete(delay);
  await ui.click('Start checking');
  const finish = async model => {
    recent.unshift({ time: new Date().toISOString(), request_id: model, client: 'codex', key_id: 'active', status: 'ok', capability: 'model:hidden-fixture/' + model });
    const poll = timers.get(4000);
    timers.delete(4000);
    await act(poll);
    assert.doesNotMatch(ui.el.textContent, /hidden-fixture|unlisted/);
  };
  await finish('echo');
  assert.match(ui.el.textContent, /Verified Codex with echo\./);
  await ui.click('Try again');
  await finish('unlisted');
  assert.match(ui.el.textContent, /Gateway received.*Codex.*Checking for up to 10 minutes/);
  assert.doesNotMatch(ui.el.textContent, /Verified/);
});

test('request details step with the same button, and copy a message without the key name', async t => {
  const { Requests } = await load('pages/usage/requests.tsx');
  const { record, publicNames } = await load('pages/usage/data.ts');
  const rows = ['first', 'second', 'third'].map(id => record({ request_id: id, capability: 'model:' + id, status: 'error', reason: 'outcome_unknown',
    time: '2026-12-10T12:00:00Z', key: 'private-laptop', latency_ms: 5 }, publicNames()));
  const ui = await mount(t, null);
  keySheetHost(t, ui);
  await ui.render(h(Requests, { rows }));
  await ui.el.by('data-request-id', 'first').tags('button')[0].click();
  const sheet = ui.doc.body.by('data-slot', 'sheet-content');
  const labelled = label => sheet.tags('button').find(n => n.getAttribute('aria-label') === label);
  const next = labelled('Next request');
  assert.ok(labelled('Previous request').attrs.has('disabled') || labelled('Previous request').disabled);
  await next.click();
  // The button stays in place, so a keyboard user can press it again.
  assert.equal(labelled('Next request'), next);
  await next.click();
  await sheet.button('Ask an administrator').click();
  assert.match(ui.copies.at(-1), /^Please check this request: third, 2026-12-1\d \d\d:\d0:00 UTC\S*\. Result: Failed · Result unknown\.\nhttps:\/\/portal\.invalid\/traces\?id=third$/);
  assert.doesNotMatch(ui.copies.at(-1), /private-laptop/);
  assert.match(sheet.textContent, /Copied\. Paste it/);
});

test('the most expensive request returns the focus to the button that opened it', async t => {
  const { Requests } = await load('pages/usage/requests.tsx');
  const { record, publicNames } = await load('pages/usage/data.ts');
  const { usePanelAddress } = await load('components/side-panel.tsx');
  const { useRef } = require('node:module').createRequire(require.resolve('../web/package.json'))('react');
  const rows = ['first', 'dear'].map(id => record({ request_id: id, capability: 'model:' + id, status: 'ok', time: '2026-12-10T12:00:00Z', latency_ms: 5 }, publicNames()));
  function List() {
    const from = useRef(null), panel = usePanelAddress('record');
    return [h('button', { key: 'jump', ref: from, 'data-testid': 'jump', onClick: () => panel.select('dear', 'summary') }, 'jump'),
      h(Requests, { key: 'list', rows, panel, mostExpensive: rows[1], expensive: from })];
  }
  const ui = await mount(t, null);
  keySheetHost(t, ui);
  panelHistory(ui.win, '/usage');
  await ui.render(h(List));
  const sheet = () => ui.doc.body.by('data-slot', 'sheet-content');
  const close = async () => {
    await sheet().tags('button').find(n => n.getAttribute('aria-label') === 'Close').click();
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 5)); });
  };
  const row = () => ui.el.by('data-request-id', 'first').tags('button')[0];
  await row().click();
  await close();
  assert.ok(ui.doc.activeElement === row());
  await ui.el.by('data-testid', 'jump').click();
  assert.match(sheet().textContent, /dear/);
  await close();
  assert.ok(ui.doc.activeElement === ui.el.by('data-testid', 'jump'), 'the focus is lost');
});

test('a key that expires on a chosen day names the zone and the moment', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: Date.parse('2026-12-23T02:21:10Z') });
  const ui = await mount(t, null, { api: (_path, options) => options.method === 'POST' ? json(issued, 201) : json({ keys: [] }) });
  keySheetHost(t, ui);
  const { TimeZoneProvider } = await load('lib/time-zone.tsx');
  const { default: Keys } = await load('pages/keys.tsx');
  const { SessionContext, useSessionReads } = await load('lib/portal.ts');
  const SignedIn = () => h(SessionContext.Provider, { value: useSessionReads(me) },
    h(TimeZoneProvider, { local: 'Asia/Shanghai' }, h(Keys, { hash: '#keys' })));
  await ui.render(h(SignedIn));
  await ui.click('Create key');
  const dialog = () => ui.doc.body.by('data-slot', 'dialog-content');
  const details = dialog().tags('details')[0];
  details.open = true;
  await details.emit('toggle');
  const preset = dialog().by('aria-label', 'Expiration');
  preset.value = 'custom';
  await preset.emit('change');
  assert.match(dialog().textContent, /at the end of the chosen day in UTC\+8\./);
  await dialog().by('aria-label', 'Expiration date').input('2026-12-31');
  assert.match(dialog().textContent, /at the end of this day: 2026-12-31 23:59:59 UTC\+8/);
  await dialog().button('Create').click();
  const post = ui.calls.find(c => c.method === 'POST');
  assert.equal(JSON.parse(post.body).expires_at, '2026-12-31T15:59:59.000Z');
});

test('a fixed name served by a backup verifies only its own client and original model', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const row = { time: new Date().toISOString(), request_id: 'fixed/one&two', client: 'codex', key_id: 'active', status: 'ok',
    capability: 'model:tollarch/fast', requested_model: 'tollarch/fast', is_slot: true, tries: 2 };
  const recent = [{ ...row, client: 'curl', request_id: 'script' }, row];
  const models = ['backup', 'tollarch/fast'].map(id => ({ id, availability: 'ready', client_protocols: ['openai-responses', 'anthropic'] }));
  const replies = {
    '/portal/api/me': me, '/portal/api/keys': { keys: [{ id: 'active', name: 'Laptop' }] }, '/portal/api/models': { models },
    '/portal/api/usage?n=50': { recent }, '/portal/api/usage?n=20&key=active': { recent },
    '/connect/bin/manifest.json': { available: false, targets: [] },
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=codex&model=tollarch%2Ffast' }), { api: path => json(replies[path]) });
  await ui.click('Start checking');
  assert.match(ui.el.textContent, /Verified Codex with tollarch\/fast\./);
  assert.equal(ui.find('time').getAttribute('datetime') ?? ui.find('time').getAttribute('dateTime'), row.time);
  const links = () => ui.el.tags('a').filter(n => n.getAttribute('href').includes('?record='));
  assert.deepEqual(links().map(n => n.getAttribute('href')), ['/usage?record=fixed%2Fone%26two&key=active']);
  await choose(ui, 'Default model', 'backup');
  assert.equal(links().length, 0);
  await ui.click('Start checking');
  assert.match(ui.el.textContent, /Gateway received.*curl.*tollarch\/fast.*Checking for up to 10 minutes/);
  assert.doesNotMatch(ui.el.textContent, /Verified|hidden-fixture/);
  await choose(ui, 'Default model', 'tollarch/fast');
  await ui.click('Start checking');
  assert.equal(links().length, 1);
  await ui.el.by('data-client-pick', 'claude').click();
  assert.equal(links().length, 0);
  assert.doesNotMatch(ui.el.textContent, /Verified|Connected/);
});

test('clients without a distinct gateway identity use My usage instead of starting a watcher', async t => {
  const { Verification } = await load('pages/tools/installer.tsx');
  const { names } = await load('pages/reference/clients.tsx');
  const ui = await mount(t, null, { api: () => json({ recent: [] }) });
  const onSuccess = t.mock.fn();
  const props = { model: 'tollarch/fast', models: [{ id: 'tollarch/fast' }], onSuccess };
  for (const client of ['gemini-cli', 'opencode', 'pi', 'dsh']) {
    for (const active of [false, true]) {
      await ui.render(h(Verification, { ...props, client, active }));
      assert.ok(ui.el.textContent.includes('cannot automatically verify ' + names[client]));
      assert.match(ui.el.textContent, /tollarch\/fast.*My usage/);
      assert.doesNotMatch(ui.el.textContent, /Start checking|Checking for|Try again|Verified/);
      assert.equal(ui.find('a').getAttribute('href'), '/usage?model=tollarch%2Ffast');
    }
  }
  assert.equal(ui.calls.length, 0);
  assert.equal(onSuccess.mock.callCount(), 0);
  for (const client of ['claude', 'codex', 'cursor']) {
    await ui.render(h(Verification, { ...props, client, active: false }));
    assert.match(ui.el.textContent, /Start checking/);
  }
});

test('My usage links one record, steps in place and restores the filtered list on Back', async t => {
  const { default: Usage } = await load('pages/usage.tsx');
  const recent = ['a+b&c', 'second'].map(request_id => ({ request_id, status: 'ok', capability: 'model:m', time: '2026-12-20T12:00:00Z' }));
  const ui = await mount(t, null, { api: path => path.startsWith('/portal/api/usage?') ? json({ recent, matched: 52 }) : json({ models: [], keys: [], limits: [], sessions: [], total: 0 }) });
  keySheetHost(t, ui);
  const path = '/usage?id=search&sort=cost&dir=asc&page=2';
  panelHistory(ui.win, path);
  await ui.render(h(Usage, { hash: '#usage' }));
  const first = ui.el.by('data-request-id', 'a+b&c');
  await first.by('data-open', '').click();
  assert.equal(ui.win.location.searchParams.get('record'), 'a+b&c');
  assert.equal(first.getAttribute('data-state'), 'selected');
  const sent = new URL(ui.calls.find(c => c.url.includes('/portal/api/usage?')).url).searchParams;
  assert.equal(sent.get('q'), 'search');
  assert.equal(sent.get('offset'), '50');
  assert.equal(sent.get('sort'), 'cost');
  assert.equal(sent.get('dir'), 'asc');
  const sheet = ui.doc.body.by('data-slot', 'sheet-content');
  assert.match(sheet.getAttribute('class'), /max-w-3xl/);
  await sheet.by('aria-label', 'Next request').click();
  assert.equal(ui.win.location.searchParams.get('record'), 'second');
  assert.equal(ui.win.history.length, 2);
  await act(async () => ui.win.history.back());
  assert.equal(ui.win.location.pathname + ui.win.location.search, path);
  assert.equal(ui.doc.body.by('data-slot', 'sheet-content'), undefined);
});

test('My usage keeps its filters under an open record, and forgets them when the page is opened again', async t => {
  const { default: Usage } = await load('pages/usage.tsx');
  const { useEffect, useReducer } = require('node:module').createRequire(require.resolve('../web/package.json'))('react');
  const recent = ['a', 'b'].map(request_id => ({ request_id, status: 'error', capability: 'model:m', time: '2026-12-20T12:00:00Z' }));
  const ui = await mount(t, null, { api: path => path.startsWith('/portal/api/usage?') ? json({ recent, matched: 2 }) : json({ models: [], keys: [], limits: [], sessions: [], total: 0 }) });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/usage');
  // Like the shell, draw the page again when the address changes.
  function Shell() {
    const [, again] = useReducer(n => n + 1, 0);
    useEffect(() => {
      ui.win.addEventListener('popstate', again);
      return () => ui.win.removeEventListener('popstate', again);
    }, []);
    return h(Usage, { hash: '#usage' });
  }
  await ui.render(h(Shell));
  const asked = () => new URL(ui.calls.filter(c => c.url.includes('/portal/api/usage?')).at(-1).url).searchParams.get('failed');
  const settle = () => act(async () => { await new Promise(r => setTimeout(r, 5)); });
  const flag = () => ui.find('button', n => n.getAttribute('data-filter') === 'failed');
  const choose = async () => {
    assert.equal(flag().getAttribute('aria-pressed'), 'false');
    assert.equal(flag().getAttribute('aria-haspopup'), null, 'the result filter is a flag, not a menu');
    await flag().click();
    await settle();
    assert.equal(flag().getAttribute('aria-pressed'), 'true');
    assert.equal(ui.win.location.search, '?failed=1');
    assert.equal(asked(), '1');
  };
  // The link in the sidebar leads to the page without filters.
  await choose();
  await act(async () => { ui.win.history.pushState(null, '', '/usage'); ui.win.dispatchEvent(new Event('popstate')); });
  await settle();
  assert.equal(asked(), null);
  await choose();
  await ui.el.by('data-request-id', 'a').by('data-open', '').click();
  await settle();
  assert.equal(ui.win.location.search, '?failed=1&record=a');
  assert.equal(asked(), '1');
  await act(async () => ui.win.history.back());
  await settle();
  assert.equal(ui.win.location.search, '?failed=1');
  assert.equal(asked(), '1');
});

test('My usage resolves a direct link by exact ID without displaying a mismatched row', async t => {
  const { default: Usage } = await load('pages/usage.tsx');
  const ui = await mount(t, null, { api: path => {
    if (path === '/portal/api/usage?request_id=a%2Bb%26c') return json({ recent: [
      { request_id: 'prefix-a+b&c', capability: 'model:wrong', status: 'ok', time: '2026-12-20T12:00:00Z' },
    ] });
    return json({ recent: [], models: [], keys: [], limits: [], sessions: [], total: 0 });
  } });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/usage?record=a%2Bb%26c&user=another&limit=500');
  await ui.render(h(Usage, { hash: '#usage' }));
  const sheet = ui.doc.body.by('data-slot', 'sheet-content');
  assert.ok(sheet);
  assert.ok(sheet.by('data-state', 'error'));
  assert.doesNotMatch(sheet.textContent, /prefix|wrong/);
  assert.ok(ui.calls.some(c => c.url.endsWith('/portal/api/usage?request_id=a%2Bb%26c')));
  assert.ok(ui.calls.every(c => !/another|limit=500|admin\/api/.test(c.url)));
});

test('a task panel asks before losing edits on close, Back and reload', async t => {
  const { SidePanel, usePanelAddress } = await load('components/side-panel.tsx');
  const ui = await mount(t, null);
  keySheetHost(t, ui);
  panelHistory(ui.win, '/usage?task=edit');
  function Task() {
    const panel = usePanelAddress('task', { discard: 'Discard edits?' });
    return h(SidePanel, { panel, kind: 'task', title: 'Task', description: 'Editor' }, 'Draft');
  }
  ui.win.confirm = t.mock.fn(() => false);
  await ui.render(h(Task));
  const sheet = () => ui.doc.body.by('data-slot', 'sheet-content');
  assert.match(sheet().getAttribute('class'), /max-w-lg/);
  await sheet().by('aria-label', 'Close').click();
  assert.match(sheet().textContent, /Draft/);
  await act(async () => ui.win.history.back());
  assert.equal(ui.win.confirm.mock.calls.length, 2);
  assert.equal(ui.win.location.search, '?task=edit');
  assert.equal(ui.win.dispatchEvent(new Event('beforeunload', { cancelable: true })), false);
  ui.win.confirm = () => true;
  await act(async () => ui.win.history.back());
  assert.equal(sheet(), undefined);
  assert.equal(ui.win.location.search, '');
});

for (const origin of ['row', 'summary']) {
  test('My usage keeps focus when stepping to either end from the ' + origin, async t => {
    const { default: Usage } = await load('pages/usage.tsx');
    const recent = ['a', 'b', 'c'].map(request_id => ({ request_id, status: 'ok', capability: 'model:m', time: '2026-12-20T12:00:00Z' }));
    const ui = await mount(t, null, { api: path => path.startsWith('/portal/api/usage?')
      ? json({ recent, matched: 3, most_expensive: recent[1] }) : json({ models: [], keys: [], limits: [], sessions: [], total: 0 }) });
    keySheetHost(t, ui);
    panelHistory(ui.win, '/usage');
    await ui.render(h(Usage, { hash: '#usage' }));
    const row = ui.el.by('data-request-id', 'b').by('data-open', '');
    const trigger = origin === 'row' ? row : ui.el.by('data-testid', 'most-expensive-jump');
    const back = async () => {
      await act(async () => ui.win.history.back());
      await new Promise(resolve => setTimeout(resolve, 5)); // Radix restores focus after unmount.
    };
    trigger.focus();
    await trigger.click();
    await back();
    assert.equal(ui.doc.activeElement === trigger, true, 'restore the unstepped opener');
    await trigger.click();
    const sheet = ui.doc.body.by('data-slot', 'sheet-content');
    const prev = sheet.by('aria-label', 'Previous request');
    const next = sheet.by('aria-label', 'Next request');
    prev.focus();
    await prev.click();
    assert.equal(ui.doc.activeElement === next, true, 'keep focus on the enabled arrow at the start');
    await next.click();
    await next.click();
    assert.equal(ui.doc.activeElement === prev, true, 'keep focus on the enabled arrow at the end');
    await prev.click();
    await back();
    assert.equal(ui.doc.activeElement === row, true, 'return to the last row after stepping');
  });
}

test('the change history and the model list open as their address says', async t => {
  const { default: Changes } = await load('pages/changes.tsx');
  const { Models } = await load('pages/connect/models.tsx');
  const ui = await mount(t, null, { api: () => json({ rows: [], matched: 60 }) });
  panelHistory(ui.win, '/changes?q=opus&action=pool.save&period=7d&page=2');
  await ui.render(h(Changes));
  const asked = new URL(ui.calls.find(c => c.url.includes('/admin/api/audit')).url).searchParams;
  assert.equal(asked.get('q'), 'opus');
  assert.equal(asked.get('label'), 'pool.save');
  assert.equal(asked.get('offset'), '50');
  assert.ok(asked.get('from'));
  assert.equal(ui.find('input').value, 'opus');
  panelHistory(ui.win, '/connect?q=opus');
  const models = ['claude-opus', 'gpt-mini'].map(id => ({ id, availability: 'available' }));
  await ui.render(h(Models, { directory: { models } }));
  assert.equal(ui.find('input').value, 'opus');
  assert.match(ui.el.textContent, /claude-opus/);
  assert.doesNotMatch(ui.el.textContent, /gpt-mini/);
});

test('a second Close while the browser goes back does not leave the page', async t => {
  const { SidePanel, usePanelAddress } = await load('components/side-panel.tsx');
  const ui = await mount(t, null);
  keySheetHost(t, ui);
  panelHistory(ui.win, '/usage?record=a');
  const Record = () => h(SidePanel, { panel: usePanelAddress('record'), kind: 'record', title: 'Record', description: 'a' }, 'Body');
  await ui.render(h(Record));
  // A browser needs some milliseconds before the address changes.
  const { back } = ui.win.history;
  const late = t.mock.fn();
  ui.win.history.back = late;
  const close = ui.doc.body.by('data-slot', 'sheet-content').by('aria-label', 'Close');
  await close.click();
  await close.click();
  assert.equal(late.mock.calls.length, 1);
  await act(async () => back());
  assert.equal(ui.win.location.pathname + ui.win.location.search, '/usage');
  assert.equal(ui.doc.body.by('data-slot', 'sheet-content'), undefined);
});

test('the request list returns to its place, and another list starts at its top', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const counts = { calls: 1, failed: 0, unknown: 0 };
  const audit = { rows: [{ request_id: 'a', user: 'member', capability: 'model:m', status: 'ok', time: '2026-12-20T12:00:00Z', attempts: [] }], matched: 1,
    hidden_tests: 0, unknown_origin: 0, choices: { models: ['m'], accounts: [] }, summary: { ...counts, buckets: [{ time: '2026-12-20T12:00:00Z', end: '2026-12-20T12:01:00Z', ...counts }] } };
  const ui = await mount(t, null, { api: path => json(path.startsWith('/admin/api/audit') ? audit : { people: [], connections: [] }) });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/traces?user=member');
  // The shell renders the page again when the address changes.
  const show = () => ui.render(h(Traces, { hash: '#traces' + ui.win.location.search }));
  await show();
  const page = ui.el.by('data-testid', 'traces-page');
  const go = async change => { await act(async () => change()); await show(); await act(async () => { await new Promise(r => setTimeout(r, 250)); }); };
  const open = async () => {
    page.scrollTop = 640;
    await go(() => { ui.win.history.pushState({ traceScroll: 640 }, '', '/traces?user=member&id=a'); ui.win.dispatchEvent(new Event('popstate')); });
    page.scrollTop = 0;
  };
  await open();
  await go(() => ui.win.history.back());
  assert.equal(page.scrollTop, 640);
  await open();
  await go(() => { ui.win.history.pushState(null, '', '/traces?user=member&origin=test'); ui.win.dispatchEvent(new Event('popstate')); });
  assert.match(ui.calls.at(-1).url, /origin=test/);
  assert.equal(page.scrollTop, 0);
});

// Three pages open one record of their list in the shared panel.
const change = (id, more) => ({ id, actor: 'u-1', actor_name: 'Robin', action: 'proxy.update', label: 'proxy.update', target_kind: 'proxy', target_name: 'Exit ' + id,
  created_at: '2026-12-20T12:00:00Z', changes: [{ field: 'name', from: 'old ' + id, to: 'Exit ' + id }], ...more });
const failure = (request_id, more) => ({ request_id, time: '2026-12-20T12:00:00Z', kind: 'failure', status: 'error', model: 'model-' + request_id, cost: {}, pending: false, unbilled: false, attempts: [], ...more });
const later = ms => act(async () => { await new Promise(resolve => setTimeout(resolve, ms)); });
const openPanel = ui => ui.doc.body.by('data-slot', 'sheet-content');
const goBack = async ui => { await act(async () => ui.win.history.back()); await later(5); };

test('closing the panel of a model returns to the row that was read last', async t => {
  const { Models } = await load('pages/connect/models.tsx');
  const ui = await mount(t, null);
  keySheetHost(t, ui);
  panelHistory(ui.win, '/connect');
  await ui.render(h(Models, { directory: { models: ['a', 'team/a+b'].map(id => ({ id, availability: 'disabled' })) } }));
  const row = id => ui.el.by('data-model', id).all(n => n.getAttribute('aria-haspopup') === 'dialog')[0];
  await row('a').click();
  await openPanel(ui).emit('keydown', { key: 'ArrowDown' });
  assert.equal(openPanel(ui).by('data-copy-name', 'team/a+b').getAttribute('aria-label'), 'Copy team/a+b');
  await openPanel(ui).by('aria-label', 'Close').click();
  await later(5);
  assert.ok(!openPanel(ui));
  assert.ok(ui.doc.activeElement === row('team/a+b'));
});

test('the panel of a model has the focus itself and follows the choice of another model', async t => {
  const { Models } = await load('pages/connect/models.tsx');
  const ui = await mount(t, null);
  keySheetHost(t, ui, true);
  panelHistory(ui.win, '/connect');
  const input = { modalities: { input: ['text', 'video'] } };
  const video = accepted => ({ accepted, catalog_supported: true, route_allowed: true, api_formats: ['gemini'], probe_status: 'unknown' });
  await ui.render(h(Models, { directory: { models: [{ ...input, id: 'off', availability: 'disabled', video: video(false) }, { ...input, id: 'clips', availability: 'ready', video: video(true) }] } }));
  const row = id => ui.el.by('data-model', id).all(n => n.getAttribute('aria-haspopup') === 'dialog')[0];
  await row('off').click();
  assert.ok(ui.doc.activeElement === openPanel(ui), 'the focus of a new panel does not land on the copy icon or in the field of the trial');
  await openPanel(ui).tags('button').find(n => n.textContent === 'clips').click();
  assert.ok(openPanel(ui).by('data-copy-name', 'clips'));
  await openPanel(ui).by('aria-label', 'Close').click();
  await later(5);
  assert.ok(ui.doc.activeElement === row('clips'));
});

const address = ui => ui.win.location.pathname + ui.win.location.search;
const memberApi = (models, capabilities = []) => path => json({
  '/portal/api/me': { principal: { user: 'alice' }, public_url: 'https://gateway.test', capability_hub: true, capabilities },
  '/portal/api/me/limits': { limits: [] }, '/portal/api/models': { models }, '/portal/api/keys': { keys: [] },
  '/portal/api/usage?n=50': { recent: [] },
  '/portal/api/usage/daily': { days: [], by_capability: [], has_external_request: true }, '/portal/api/sessions/live?limit=50&offset=0': { sessions: [] },
}[path] ?? {});

test('a model of a member has an address: a link opens it, the next one takes its place and Back closes it', async t => {
  const { default: Connect } = await load('pages/connect.tsx');
  const models = ['a', 'b', 'c/d+e'].map(id => ({ id, availability: 'disabled', retired: id === 'b' }));
  const ui = await mount(t, null, { api: memberApi(models) });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/connect?q=');
  await ui.render(h(Connect, { hash: '#connect' }));
  const row = id => ui.el.by('data-model', id).all(n => n.getAttribute('aria-haspopup') === 'dialog')[0];
  await row('a').click();
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), 'a');
  assert.equal(row('a').getAttribute('aria-expanded'), 'true');
  assert.equal(openPanel(ui).by('aria-label', 'Previous model').getAttribute('disabled'), '');
  await openPanel(ui).by('aria-label', 'Next model').click();
  assert.match(openPanel(ui).textContent, /^bRetired/);
  await openPanel(ui).by('aria-label', 'Next model').click();
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), 'c/d+e');
  await goBack(ui);
  assert.ok(!openPanel(ui));
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), null, 'one step back leaves the panel, not only the last model');
  assert.ok(ui.doc.activeElement === row('c/d+e'));
});

test('a link to a model that is gone says so, and closing it leaves the list', async t => {
  const { default: Connect } = await load('pages/connect.tsx');
  const ui = await mount(t, null, { api: memberApi([{ id: 'a', availability: 'disabled' }]) });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/connect?details=old');
  await ui.render(h(Connect, { hash: '#connect?details=old' }));
  assert.match(openPanel(ui).textContent, /This model is not in your list/);
  assert.doesNotMatch(openPanel(ui).textContent, /can't be tested/, 'one reason is enough');
  assert.ok(!openPanel(ui).by('aria-label', 'Next model'));
  await openPanel(ui).by('aria-label', 'Close').click();
  await later(5);
  assert.equal(address(ui), '/connect');
  assert.ok(ui.el.by('data-model', 'a'));
});

const trialModels = ['a', 'b', 'c'].map(id => ({ id, name: id, availability: 'ready', client_protocols: ['openai-chat'] }));

test('a model trial prompt asks before closing, keeps it on Cancel and drops it on discard', async t => {
  const { default: Connect } = await load('pages/connect.tsx');
  const ui = await mount(t, null, { api: memberApi(trialModels) });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/connect?q=');
  await ui.render(h(Connect, { hash: '#connect' }));
  const row = id => ui.el.by('data-model', id).all(n => n.getAttribute('aria-haspopup') === 'dialog')[0];
  const field = () => openPanel(ui).by('aria-label', 'Enter a short message');
  const dialog = () => ui.doc.body.by('data-dialog', '');
  const close = () => openPanel(ui).by('aria-label', 'Close').click();
  await row('a').click();
  assert.equal(field().value, 'Say hello in one sentence.');
  await close();
  await later(5);
  assert.ok(!openPanel(ui));
  assert.equal(dialog(), undefined);
  assert.equal(address(ui), '/connect?q=');
  await row('a').click();
  await field().input('a custom prompt');
  await close();
  assert.match(dialog()?.textContent ?? '', /Discard your input\?You will lose the message you entered\./);
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), 'a');
  assert.equal(ui.win.dispatchEvent(new Event('beforeunload', { cancelable: true })), false);
  await ui.doc.body.button('Keep editing').click();
  assert.equal(dialog(), undefined);
  assert.equal(field().value, 'a custom prompt');
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), 'a');
  await close();
  await ui.doc.body.button('Discard changes').click();
  await later(5);
  assert.ok(!openPanel(ui));
  assert.equal(dialog(), undefined);
  assert.equal(address(ui), '/connect?q=');
  assert.equal(ui.win.dispatchEvent(new Event('beforeunload', { cancelable: true })), true);
  await row('a').click();
  assert.equal(field().value, 'Say hello in one sentence.');
  // Blanks and the sample again are not a draft, as for the tool trial.
  await field().input('a custom prompt');
  await field().input('   ');
  await close();
  await later(5);
  assert.ok(!openPanel(ui));
  assert.equal(dialog(), undefined);
  await row('a').click();
  await field().input('Say hello in one sentence.');
  await close();
  await later(5);
  assert.ok(!openPanel(ui));
  assert.equal(dialog(), undefined);
  assert.equal(ui.calls.filter(c => c.url.endsWith('/portal/api/try')).length, 0);
});

test('a model trial prompt follows the panel guard when switching models, going back or pressing Escape', async t => {
  const { default: Connect } = await load('pages/connect.tsx');
  const ui = await mount(t, null, { api: memberApi(trialModels) });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/connect?q=');
  await ui.render(h(Connect, { hash: '#connect' }));
  const row = id => ui.el.by('data-model', id).all(n => n.getAttribute('aria-haspopup') === 'dialog')[0];
  const field = () => openPanel(ui).by('aria-label', 'Enter a short message');
  const dialog = () => ui.doc.body.by('data-dialog', '');
  await row('a').click();
  await field().input('custom on a');
  await openPanel(ui).by('aria-label', 'Next model').click();
  assert.match(dialog()?.textContent ?? '', /You will lose the message you entered\./);
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), 'a');
  assert.equal(field().value, 'custom on a');
  await ui.doc.body.button('Keep editing').click();
  assert.equal(dialog(), undefined);
  assert.equal(field().value, 'custom on a');
  await openPanel(ui).by('aria-label', 'Next model').click();
  await ui.doc.body.button('Discard changes').click();
  await later(5);
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), 'b');
  assert.equal(field().value, 'Say hello in one sentence.');
  // A row of the list uses the same guard.
  await field().input('custom on b');
  await row('c').click();
  assert.match(dialog()?.textContent ?? '', /You will lose the message you entered\./);
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), 'b');
  assert.equal(field().value, 'custom on b');
  await ui.doc.body.button('Keep editing').click();
  await row('c').click();
  await ui.doc.body.button('Discard changes').click();
  await later(5);
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), 'c');
  assert.equal(field().value, 'Say hello in one sentence.');
  // Back keeps the panel and the text until the member discards.
  await field().input('custom on c');
  await goBack(ui);
  assert.match(dialog()?.textContent ?? '', /You will lose the message you entered\./);
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), 'c');
  await ui.doc.body.button('Keep editing').click();
  assert.equal(field().value, 'custom on c');
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), 'c');
  await goBack(ui);
  await ui.doc.body.button('Discard changes').click();
  await later(5);
  assert.ok(!openPanel(ui));
  assert.equal(address(ui), '/connect?q=');
  // Escape asks on the panel too.
  await row('a').click();
  await field().input('escape draft');
  await act(async () => ui.doc.emit('keydown', { key: 'Escape', isComposing: false, keyCode: 27 }));
  assert.match(dialog()?.textContent ?? '', /You will lose the message you entered\./);
  assert.equal(new URLSearchParams(ui.win.location.search).get('details'), 'a');
  await ui.doc.body.button('Keep editing').click();
  assert.equal(field().value, 'escape draft');
  await act(async () => ui.doc.emit('keydown', { key: 'Escape', isComposing: false, keyCode: 27 }));
  await ui.doc.body.button('Discard changes').click();
  await later(5);
  assert.ok(!openPanel(ui));
  assert.equal(address(ui), '/connect?q=');
});

test('a model trial prompt asks before leaving the page and keeps it on Cancel', async t => {
  const { default: Connect } = await load('pages/connect.tsx');
  const { leavePage } = await load('lib/use-page-leave.ts');
  const ui = await mount(t, null, { api: memberApi(trialModels) });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/connect?q=');
  await ui.render(h(Connect, { hash: '#connect' }));
  const row = id => ui.el.by('data-model', id).all(n => n.getAttribute('aria-haspopup') === 'dialog')[0];
  const field = () => openPanel(ui).by('aria-label', 'Enter a short message');
  const dialog = () => ui.doc.body.by('data-dialog', '');
  const leave = () => act(async () => leavePage('/usage', () => ui.win.history.pushState(null, '', '/usage')));
  await row('a').click();
  await field().input('leave draft');
  ui.win.confirm = t.mock.fn(() => false);
  await leave();
  assert.equal(ui.win.confirm.mock.calls.length, 0);
  assert.match(dialog()?.textContent ?? '', /Discard your input\?You will lose the message you entered\./);
  assert.equal(address(ui), '/connect?q=&details=a');
  await ui.doc.body.button('Keep editing').click();
  assert.equal(field().value, 'leave draft');
  assert.equal(address(ui), '/connect?q=&details=a');
  await leave();
  await ui.doc.body.button('Discard changes').click();
  assert.equal(address(ui), '/usage');
  assert.equal(dialog(), undefined);
});

const skills = ['one', 'two'].map(name => ({ id: 'skill:' + name, kind: 'skill', name, plugin: 'skill-' + name, available: true, entitled: false }));

test('a tool of a member has an address in both places, and the list stays after it closes', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const { default: Keys } = await load('pages/keys.tsx');
  for (const [Page, page, start, closed] of [[Tools, 'member-connect', '/connect/tools?tab=mcp', '/connect/tools?tab=mcp'], [Keys, 'member-tools', '/keys?open=', '/keys?open=']]) {
    await t.test(page, async t => {
      const ui = await mount(t, null, { api: memberApi([], skills) });
      keySheetHost(t, ui);
      panelHistory(ui.win, start);
      const show = () => ui.render(h(Page, { hash: '#' + page + ui.win.location.search }));
      await show();
      const row = id => ui.el.by('data-tool', id);
      await row('skill:one').click();
      await show();
      assert.equal(new URLSearchParams(ui.win.location.search).get('open'), 'skill:one');
      await openPanel(ui).by('aria-label', 'Next item').click();
      await show();
      assert.match(openPanel(ui).textContent, /^two/);
      await goBack(ui);
      await show();
      assert.ok(!openPanel(ui));
      assert.equal(address(ui), closed);
      assert.ok(ui.doc.activeElement === row('skill:two'));
      // A link made before names the plugin.
      panelHistory(ui.win, start.split('?')[0] + '?tab=mcp&open=skill-one');
      await show();
      assert.match(openPanel(ui).textContent, /^one/);
    });
  }
});

test('a personal token names the server that it is for, also when the server has no name of its own', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const server = (plugin, name) => ({ id: 'mcp:' + plugin, kind: 'mcp', name, plugin, available: true, entitled: true, credential: 'per_user_oauth', connected: false });
  const ui = await mount(t, null, { api: memberApi([], [server('notes', 'Team notes'), server('wiki', ' ')]) });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/connect/tools?tab=mcp');
  const show = () => ui.render(h(Tools, { hash: '#member-connect' + ui.win.location.search }));
  await show();
  for (const [id, name] of [['mcp:notes', 'Team notes'], ['mcp:wiki', 'wiki']]) {
    assert.ok(ui.el.by('data-tool', id).textContent.includes(name));
    await ui.el.by('data-tool', id).click();
    await show();
    assert.ok(openPanel(ui).textContent.startsWith(name));
    assert.ok(openPanel(ui).textContent.includes(`Enter a token of your own account at ${name}. You create it there, not in Tollarch`));
    assert.equal(openPanel(ui).tags('button').find(n => n.textContent === 'Save token').getAttribute('disabled'), '');
    await openPanel(ui).by('aria-label', 'Close').click();
    await later(5);
    await show();
  }
});

test('a reason typed for a tool is not lost without a question', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const ui = await mount(t, null, { api: memberApi([], skills) });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/connect/tools?tab=mcp');
  const show = () => ui.render(h(Tools, { hash: '#member-connect' + ui.win.location.search }));
  await show();
  await ui.el.by('data-tool', 'skill:one').click();
  await show();
  const field = () => openPanel(ui).tags('input')[0];
  await field().input('for the release notes');
  await openPanel(ui).by('aria-label', 'Next item').click();
  assert.match(ui.doc.body.textContent, /Leave without saving\?These changes will be lost: one/);
  assert.equal(new URLSearchParams(ui.win.location.search).get('open'), 'skill:one');
  await ui.doc.body.all(n => n.tagName === 'BUTTON' && n.textContent === 'Keep editing')[0].click();
  assert.equal(field().value, 'for the release notes');
  await openPanel(ui).by('aria-label', 'Next item').click();
  await ui.doc.body.all(n => n.tagName === 'BUTTON' && n.textContent === 'Discard changes')[0].click();
  await show();
  assert.match(openPanel(ui).textContent, /^two/);
  assert.equal(field().value, '');
  // Another tab of the page takes the panel away too.
  await field().input('for the release notes');
  const tab = () => ui.el.all(n => n.getAttribute('role') === 'tab' && n.textContent === 'API reference')[0];
  await tab().click();
  assert.match(ui.doc.body.textContent, /Leave without saving\?These changes will be lost: two/);
  assert.equal(address(ui), '/connect/tools?tab=mcp&open=skill%3Atwo');
  await ui.doc.body.all(n => n.tagName === 'BUTTON' && n.textContent === 'Discard changes')[0].click();
  assert.equal(address(ui), '/connect/tools?tab=api');
});

test('a tool trial keeps search terms and image prompts until a member discards or clears them', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const { default: Keys } = await load('pages/keys.tsx');
  const capabilities = ['web-search', 'image-generation'].map(name => ({ id: 'tool:' + name, kind: 'tool', name, plugin: name, available: true, entitled: true }));
  for (const [Page, page, start] of [[Tools, 'member-connect', '/connect/tools?tab=mcp'], [Keys, 'member-tools', '/keys?open=']]) {
    await t.test(page, async t => {
      const ui = await mount(t, null, { api: memberApi([], capabilities) });
      keySheetHost(t, ui);
      panelHistory(ui.win, start);
      const show = () => ui.render(h(Page, { hash: '#' + page + ui.win.location.search }));
      const field = () => openPanel(ui).tags('input')[0];
      const next = () => openPanel(ui).by('aria-label', 'Next item').click();
      const answer = text => ui.doc.body.button(text).click();
      await show();
      await ui.el.by('data-tool', 'tool:web-search').click();
      await show();
      await field().input('release dates');
      await next();
      assert.match(ui.doc.body.textContent, /Discard your input\?You will lose the search terms you entered\./);
      await answer('Keep editing');
      assert.equal(field().value, 'release dates');
      await next();
      await answer('Discard changes');
      await show();
      assert.equal(field().value, '');
      await field().input('a blue bird');
      await goBack(ui);
      assert.match(ui.doc.body.textContent, /Discard your input\?You will lose the image description you entered\./);
      await answer('Keep editing');
      assert.equal(field().value, 'a blue bird');
      await field().input('  ');
      await openPanel(ui).by('aria-label', 'Close').click();
      await later(5);
      await show();
      assert.equal(address(ui), start);
      assert.ok(!openPanel(ui));
      assert.ok(!JSON.stringify(ui.writes).includes('a blue bird'));
    });
  }
});

test('a failed token save leaves the field empty and the page says the token was cleared', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const { SessionContext, useSessionReads } = await load('lib/portal.ts');
  const tool = { id: 'tool:web-search', kind: 'tool', name: 'web-search', plugin: 'search', available: true, entitled: true, credential: 'per_user_oauth', connected: false };
  const profile = { ...me, capabilities: [tool] };
  const save = Promise.withResolvers();
  const ui = await mount(t, null, { api(path, options) {
    if (path === '/portal/api/me') return json(profile);
    if (path === '/portal/api/vault/search' && options.method === 'PUT') return save.promise;
    if (path === '/portal/api/keys') return json({ keys: [] });
    return json({ service_accounts: [], requests: [] });
  } });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/keys?open=');
  const show = () => {
    function Page() {
      return h(SessionContext.Provider, { value: useSessionReads(profile) }, h(Keys, { hash: '#keys' + ui.win.location.search }));
    }
    return ui.render(h(Page));
  };
  await show();
  await ui.el.by('data-tool', tool.id).click();
  await show();
  const panel = openPanel(ui);
  const hint = 'For safety, the token field is cleared as soon as you press “Save token”. If saving fails, paste it again.';
  assert.ok(panel.textContent.includes(hint));
  const token = panel.by('type', 'password');
  await token.input('local sample');
  await token.closest('form').emit('submit');
  assert.equal(token.value, '', 'the token leaves the field before the save answers');
  await act(async () => save.resolve(json({}, 500, 'save-failed')));
  assert.equal(token.value, '');
  assert.match(panel.textContent, /save-failed/);
  assert.ok(panel.textContent.includes(hint));
});

test('a tool trial and a personal token have independent drafts', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const tool = { id: 'tool:web-search', kind: 'tool', name: 'web-search', plugin: 'search', available: true, entitled: true, credential: 'per_user_oauth', connected: false };
  const read = memberApi([], [tool]);
  const reply = Promise.withResolvers();
  const ui = await mount(t, null, { api: path => path === '/portal/api/try/search' ? reply.promise : read(path) });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/connect/tools?tab=mcp&open=search');
  await ui.render(h(Tools, { hash: '#member-connect' + ui.win.location.search }));
  const panel = openPanel(ui);
  const token = panel.by('type', 'password');
  const trial = panel.by('aria-label', 'Search terms');
  const keep = async expected => {
    await panel.by('aria-label', 'Close').click();
    await later(5);
    const question = ui.doc.body.by('data-dialog', '');
    assert.ok(question, address(ui));
    assert.match(question.textContent, expected);
    assert.doesNotMatch(question.textContent, /private|revised|draft/);
    await question.button('Keep editing').click();
  };
  await token.input('private');
  assert.equal(panel.button('Save token').disabled, false);
  await trial.input('draft');
  await keep(/You will lose your search terms and the unsaved personal access token\. Saved tokens will not change\./);
  await trial.input('');
  await keep(/Leave without saving\?These changes will be lost: Web search/);
  assert.equal(token.value, 'private');
  await trial.input('first');
  await trial.closest('form').emit('submit');
  await trial.input('revised');
  await act(async () => reply.resolve(json({ results: [] })));
  assert.ok(panel.by('data-state', 'empty'));
  await token.input('');
  await keep(/You will lose the search terms you entered\./);
  assert.equal(trial.value, 'revised');
});

async function refreshToolProfile(t, { personal, name = 'web-search', legacy, service, access } = {}) {
  const { default: Keys } = await load('pages/keys.tsx');
  const { SessionContext, useSessionReads } = await load('lib/portal.ts');
  const { leavePage } = await load('lib/use-page-leave.ts');
  const tool = { id: 'tool:' + name, kind: 'tool', name, plugin: personal || legacy ? 'search' : 'first, second', available: true, entitled: !access,
    credential: personal ? 'per_user_oauth' : 'org', connected: false };
  const other = { ...tool, id: 'tool:image-generation', name: 'image-generation' };
  const profile = { ...me, capabilities: service ? [tool, other] : [tool] };
  const pending = Promise.withResolvers(), post = Promise.withResolvers();
  let answer = () => pending.promise;
  const ui = await mount(t, null, { api(path, options) {
    if (path === '/portal/api/me') return answer();
    if (path === '/portal/api/service-accounts' && options.method === 'POST') {
      post.signal = options.signal;
      return post.promise;
    }
    if (path === '/portal/api/vault/search' && options.method === 'PUT') return json({ plugin: 'search', connected: true });
    if (path === '/portal/api/keys') return json({ keys: [] });
    return json({ service_accounts: [], requests: [] });
  } });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/keys?open=');
  function Shell({ owner }) {
    return h(SessionContext.Provider, { value: useSessionReads(owner) }, h(Keys, { hash: '#keys' + ui.win.location.search }));
  }
  const show = (owner = profile) => ui.render(h(Shell, { owner }));
  const field = () => openPanel(ui)?.by('aria-label', name === 'web-search' ? 'Search terms' : 'Describe an image');
  const get = id => ui.el.by('data-testid', id);
  const purpose = () => get('service-request-name');
  await show();
  if (service) {
    const details = get('managed-services');
    details.open = true;
    await details.emit('toggle');
    await purpose().input('weekly report');
    if (service === 'pending') await get('service-request-form').emit('submit');
    ui.win.confirm = t.mock.fn(() => false);
  }
  // A refresh keeps the prior listing while in flight. The member can open a trial then.
  if (!personal) await ui.click('Refresh');
  if (legacy) panelHistory(ui.win, '/keys?open=' + encodeURIComponent(tool.plugin));
  else await ui.el.by('data-tool', tool.id).click();
  await show();
  if (access) await openPanel(ui).tags('input')[0].input('research');
  else await field().input('release dates');
  if (personal) {
    // Also cover the two fields together if the profile ever supplies both.
    const token = openPanel(ui).by('type', 'password');
    await token.input('local sample');
    await token.closest('form').emit('submit');
    assert.equal(token.value, '');
  }
  assert.ok(ui.calls.some(c => c.url.endsWith('/portal/api/me')));
  const finish = (status, changes = {}) => act(async () => pending.resolve(json(
    status === 200 ? { ...profile, capabilities: [{ ...tool, ...changes }] } : {}, status, 'profile-down')));
  const leave = () => act(async () => leavePage('/usage', () => ui.win.history.pushState(null, '', '/usage')));
  const retry = async (changes = {}) => {
    answer = () => json({ ...profile, capabilities: [{ ...tool, connected: personal, ...changes }] });
    await ui.click('Try again');
  };
  return { ui, field, finish, leave, retry, show, profile, purpose, post };
}

for (const personal of [false, true]) test('a tool trial survives a failed profile read after ' + (personal ? 'saving a token' : 'Refresh'), async t => {
  const { ui, field, finish, leave, retry } = await refreshToolProfile(t, { personal });
  await finish(500);
  assert.match(ui.el.textContent, /profile-down/);
  assert.ok(!openPanel(ui));
  await leave();
  assert.equal(address(ui), '/keys?open=tool%3Aweb-search');
  const question = ui.doc.body.by('data-dialog', '');
  assert.match(question?.textContent ?? '', /If you leave, you will lose your search terms\./);
  assert.match(question.textContent, /Choose “Keep editing” to stay on this page, then “Try again” to reload your tools\./);
  assert.doesNotMatch(question.textContent, /release dates|personal access token|local sample/);
  await question.button('Keep editing').click();
  await retry();
  assert.equal(field().value, 'release dates');
  assert.ok(!openPanel(ui).by('type', 'password'));
  await field().input('');
  await leave();
  assert.equal(address(ui), '/usage');
  assert.ok(!JSON.stringify(ui.writes).includes('release dates'));
});

test('a tool trial does not mistake a former access request for a token', async t => {
  const { ui, field, finish, leave } = await refreshToolProfile(t, { access: true });
  await finish(200, { entitled: true });
  await field().input('release dates');
  await leave();
  const question = ui.doc.body.by('data-dialog', '');
  assert.match(question?.textContent ?? '', /You will lose the search terms you entered/);
  assert.doesNotMatch(question.textContent, /token|research/);
  await question.button('Keep editing').click();
  await field().input('');
  await leave();
  assert.equal(address(ui), '/usage');
});

test('a tool trial survives hiding the provider list', async t => {
  const { field, finish } = await refreshToolProfile(t);
  await finish(200, { plugin: 'managed' });
  assert.equal(field().value, 'release dates');
});

for (const failed of [false, true]) test('a tool trial survives a change to the order of vendors on ' + (failed ? 'retry' : 'refresh'), async t => {
  const { field, finish, retry } = await refreshToolProfile(t);
  const reorder = { plugin: 'second, first' };
  if (failed) {
    await finish(500);
    await retry(reorder);
  } else await finish(200, reorder);
  assert.equal(field().value, 'release dates');
});

test('a tool trial cannot follow an old plugin link to a different tool', async t => {
  const { ui, finish, leave } = await refreshToolProfile(t, { legacy: true });
  await finish(200, { id: 'tool:image-generation', name: 'image-generation' });
  assert.equal(openPanel(ui).by('aria-label', 'Describe an image').value, '');
  await leave();
  assert.equal(address(ui), '/usage');
});

for (const service of ['draft', 'pending']) test('a tool trial and a service request share a page leave question: ' + service, async t => {
  const { ui, field, leave, purpose, post, finish, retry } = await refreshToolProfile(t, { service });
  const question = () => ui.doc.body.by('data-dialog', '');
  await leave();
  assert.equal(ui.win.confirm.mock.calls.length, 0);
  assert.match(question().textContent, /search terms/);
  assert.match(question().textContent, service === 'pending' ? /service account request is still being submitted/ : /purpose.*service account request/);
  assert.doesNotMatch(question().textContent, /release dates|weekly report/);
  await question().button('Keep editing').click();
  assert.equal(field().value, 'release dates');
  assert.equal(purpose().value, 'weekly report');
  assert.equal(ui.win.dispatchEvent(new Event('beforeunload', { cancelable: true })), false);
  await finish(500);
  await leave();
  assert.match(question().textContent, /Try again/);
  assert.match(question().textContent, /service account request/);
  await question().button('Keep editing').click();
  await retry();
  assert.equal(field().value, 'release dates');
  assert.equal(purpose().value, 'weekly report');
  await leave();
  if (service === 'pending') {
    assert.equal(post.signal.aborted, false);
    await act(async () => post.resolve(json({ id: 'proposal', name: 'weekly report', status: 'pending', revision: 1 }, 201)));
    assert.doesNotMatch(question().textContent, /service account request/);
    assert.match(question().textContent, /search terms/);
  }
  await question().button('Discard changes').click();
  assert.equal(address(ui), '/usage');
  assert.ok(!JSON.stringify(ui.writes).includes('weekly report'));
});

for (const step of ['Back', 'Close', 'Next item']) test('a tool trial leaves a service request alone on ' + step, async t => {
  const { ui, field, purpose, show, leave } = await refreshToolProfile(t, { service: 'draft' });
  const go = () => step === 'Back' ? goBack(ui) : openPanel(ui).by('aria-label', step).click();
  await go();
  const question = ui.doc.body.by('data-dialog', '');
  assert.match(question?.textContent ?? '', /search terms/);
  assert.doesNotMatch(question.textContent, /service account request|weekly report/);
  await question.button('Keep editing').click();
  assert.equal(field().value, 'release dates');
  await go();
  await ui.doc.body.button('Discard changes').click();
  await later(5);
  await show();
  assert.equal(ui.win.confirm.mock.calls.length, 0);
  assert.equal(purpose().value, 'weekly report');
  if (step === 'Next item') assert.equal(openPanel(ui).by('aria-label', 'Describe an image').value, '');
  else assert.ok(!openPanel(ui));
  await leave();
  assert.equal(ui.win.confirm.mock.calls.length, 1);
  assert.equal(purpose().value, 'weekly report');
});

test('a tool trial and a pending service request can be discarded together during a failed refresh', async t => {
  const { ui, finish, leave, post } = await refreshToolProfile(t, { service: 'pending' });
  await finish(500);
  await leave();
  const question = ui.doc.body.by('data-dialog', '');
  assert.match(question?.textContent ?? '', /search terms.*Try again.*service account request is still being submitted/);
  assert.equal(post.signal.aborted, false);
  await question.button('Discard changes').click();
  assert.equal(address(ui), '/usage');
  await ui.render(null);
  assert.equal(post.signal.aborted, true);
});

test('a tool trial and a pending service request cannot pass to another member', async t => {
  const { ui, field, finish, leave, post, show, profile, purpose } = await refreshToolProfile(t, { service: 'pending' });
  await finish(500);
  await show({ ...profile, principal: { user: 'another' } });
  assert.equal(post.signal.aborted, true);
  assert.equal(field().value, '');
  const services = ui.el.by('data-testid', 'managed-services');
  services.open = true;
  await services.emit('toggle');
  assert.equal(purpose().value, '');
  await leave();
  assert.equal(address(ui), '/usage');
  assert.equal(ui.win.confirm.mock.calls.length, 0);
});

test('a tool trial cannot outlive permission to use the tool', async t => {
  const { ui, field, finish, leave, retry } = await refreshToolProfile(t);
  await finish(500);
  await retry({ entitled: false });
  assert.ok(!field());
  assert.ok(openPanel(ui).button('Request access'));
  await leave();
  assert.equal(address(ui), '/usage');
});

test('a tool trial can be discarded while a profile is unavailable', async t => {
  const { ui, finish, leave } = await refreshToolProfile(t, { name: 'image-generation' });
  await finish(500);
  await leave();
  const question = ui.doc.body.by('data-dialog', '');
  assert.match(question?.textContent ?? '', /If you leave, you will lose your image description\./);
  assert.match(question.textContent, /Choose “Keep editing” to stay on this page, then “Try again” to reload your tools\./);
  await ui.doc.body.button('Discard changes').click();
  assert.equal(address(ui), '/usage');
});

for (const status of [401, 403]) test('a tool trial cannot block leaving after a profile refusal ' + status, async t => {
  const { ui, finish, leave } = await refreshToolProfile(t);
  await finish(status);
  assert.ok(!openPanel(ui));
  await leave();
  assert.equal(address(ui), '/usage');
});

test('a tool trial cannot pass to another member on retry', async t => {
  const { ui, field, finish, leave, show, profile } = await refreshToolProfile(t);
  await finish(500);
  await show({ ...profile, principal: { user: 'another' } });
  assert.equal(field().value, '');
  await leave();
  assert.equal(address(ui), '/usage');
});

async function changesPage(t, path, answer) {
  const { default: Changes } = await load('pages/changes.tsx');
  const ui = await mount(t, null, { api: answer });
  keySheetHost(t, ui);
  panelHistory(ui.win, path);
  await ui.render(h(Changes));
  return ui;
}

test('a change opens in the shared panel with an address, and Back returns to its row in the same list', async t => {
  const path = '/changes?q=exit&period=7d&page=2';
  const ui = await changesPage(t, path, () => json({ rows: ['a', 'b', 'c'].map(id => change(id)), matched: 60 }));
  const row = id => ui.el.by('data-change-id', id);
  const page = ui.el.by('data-testid', 'changes-page');
  page.scrollTop = 320;
  assert.equal(row('b').tags('button').length, 1);
  const button = row('b').tags('button')[0];
  assert.equal(button.getAttribute('aria-haspopup'), 'dialog');
  assert.equal(row('b').tags('svg').length, 0, 'no chevron');
  await button.emit('keydown', { key: 'ArrowDown' });
  assert.ok(ui.doc.activeElement === row('c').tags('button')[0]);
  await button.click();
  const asked = ui.calls.length;
  assert.equal(ui.win.location.search, '?q=exit&period=7d&page=2&change=b');
  assert.equal(row('b').getAttribute('data-state'), 'selected');
  assert.match(openPanel(ui).getAttribute('class'), /max-w-3xl/);
  assert.match(openPanel(ui).textContent, /Robin.*old b → Exit b/);
  await openPanel(ui).by('aria-label', 'Next change').click();
  assert.match(openPanel(ui).textContent, /old c → Exit c/);
  assert.equal(row('c').getAttribute('data-state'), 'selected');
  page.scrollTop = 0;
  await goBack(ui);
  assert.ok(!openPanel(ui));
  assert.equal(ui.win.location.pathname + ui.win.location.search, path);
  assert.equal(page.scrollTop, 320);
  assert.ok(ui.doc.activeElement === row('c').tags('button')[0], 'the row viewed last has the focus');
  assert.equal(ui.calls.length, asked, 'the list is not read again');
});

test('a click anywhere in a change opens it, and the end of a selection only selects its text', async t => {
  const ui = await changesPage(t, '/changes', () => json({ rows: [change('a')], matched: 1 }));
  const cell = () => ui.el.by('data-change-id', 'a').tags('td').at(-1);
  let selected = 'old a';
  ui.win.getSelection = () => ({ toString: () => selected });
  await cell().click();
  assert.ok(!openPanel(ui));
  assert.equal(ui.win.location.search, '');
  selected = '';
  await cell().click();
  assert.match(openPanel(ui).textContent, /old a → Exit a/);
  assert.equal(ui.win.location.search, '?change=a');
});

for (const [name, status, answer, seen, unseen] of [
  ['that the list does not have says so', 200, { rows: [change('a')], matched: 1 }, /This change is not in the list.*another page/, /Exit a/],
  ['without the permission shows the refusal', 403, {}, /req-test/, /not in the list/],
]) {
  test('an address of a change ' + name + ', and never shows another one', async t => {
    const ui = await changesPage(t, '/changes?change=gone', () => json(answer, status));
    assert.match(openPanel(ui).textContent, seen);
    assert.doesNotMatch(openPanel(ui).textContent, unseen);
    await goBack(ui);
    assert.equal(ui.win.location.pathname + ui.win.location.search, '/changes');
    assert.ok(!openPanel(ui));
  });
}

test('an open failure and its neighbors stay as they were while the list refreshes', async t => {
  const { EventList } = await load('pages/status.tsx');
  const { usePanelAddress } = await load('components/side-panel.tsx');
  const ui = await mount(t, null);
  keySheetHost(t, ui);
  panelHistory(ui.win, '/status');
  const List = ({ events }) => h(EventList, { events, panel: usePanelAddress('request') });
  const show = events => ui.render(h(List, { events }));
  const row = id => ui.el.by('data-request-id', id);
  await show([failure('a'), failure('b')]);
  assert.equal(row('a').getAttribute('aria-haspopup'), 'dialog');
  assert.equal(row('a').tags('svg').length, 0);
  await row('a').click();
  assert.equal(ui.win.location.search, '?request=a');
  // The refresh has newer failures, no longer has this one and changed the other.
  const newer = [failure('new'), failure('b', { model: 'changed' })];
  await show(newer);
  assert.match(openPanel(ui).textContent, /model-a/);
  assert.equal(row('a').getAttribute('aria-expanded'), 'true');
  assert.ok(!row('new'));
  await openPanel(ui).by('aria-label', 'Next event').click();
  assert.match(openPanel(ui).textContent, /model-b/);
  await goBack(ui);
  assert.ok(!openPanel(ui));
  assert.ok(row('new'));
  assert.ok(!row('a'));
  assert.match(row('b').textContent, /changed/);
  assert.ok(ui.doc.activeElement === row('b'));
});

for (const events of [[failure('a')], []]) {
  test(`a link to a failure that left a list of ${events.length} says so and leads to its record`, async t => {
    const { EventList } = await load('pages/status.tsx');
    const { usePanelAddress } = await load('components/side-panel.tsx');
    const ui = await mount(t, null);
    keySheetHost(t, ui);
    panelHistory(ui.win, '/status?request=old%261');
    await ui.render(h(() => h(EventList, { events, panel: usePanelAddress('request') })));
    assert.match(openPanel(ui).textContent, /not among the recent failures/);
    assert.doesNotMatch(openPanel(ui).textContent, /model-a/);
    assert.equal(openPanel(ui).tags('a')[0].getAttribute('href'), '/traces?id=old%261');
    await goBack(ui);
  });
}

test('a panel that closes leaves an empty surface at once, and the next record never waits for it', async t => {
  const { SidePanel, usePanelAddress } = await load('components/side-panel.tsx');
  // Mount copies the timers to window. Keep Radix focus and the 150 ms exit on the same clock.
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const advance = ms => act(async () => t.mock.timers.tick(ms));
  const ui = await mount(t, null);
  keySheetHost(t, ui);
  panelHistory(ui.win, '/usage');
  let panel;
  function Record() {
    panel = usePanelAddress('record');
    return [h('button', { key: 'row', 'data-testid': 'row' }, 'row'), h(SidePanel, { key: 'panel', panel, kind: 'record', title: 'Title ' + panel.id, description: 'x',
      returnFocus: () => ui.el.by('data-testid', 'row') }, 'secret-' + panel.id)];
  }
  await ui.render(h(Record));
  const closing = () => ui.doc.body.by('data-testid', 'panel-closing');
  const open = id => act(async () => panel.select(id));
  await open('a');
  assert.ok(!closing());
  await openPanel(ui).by('aria-label', 'Close').click();
  assert.ok(!openPanel(ui));
  assert.equal(ui.win.location.search, '');
  assert.ok(closing());
  assert.equal(closing().textContent, '');
  assert.match(closing().getAttribute('class'), /pointer-events-none.*motion-reduce:hidden/);
  assert.doesNotMatch(ui.doc.body.textContent, /secret|Title/);
  await advance(5);
  assert.ok(ui.doc.activeElement === ui.el.by('data-testid', 'row'), 'the focus does not wait for the end');
  assert.ok(closing());
  await open('b');
  assert.ok(!closing(), 'the next record replaces it');
  assert.match(openPanel(ui).textContent, /secret-b/);
  await advance(250);
  assert.match(openPanel(ui).textContent, /secret-b/);
  await act(async () => ui.win.history.back());
  await advance(149);
  assert.ok(closing());
  await advance(1);
  assert.ok(!closing());
});

test('a second step while the browser goes back neither opens a record nor leaves the page', async t => {
  const { SidePanel, usePanelAddress } = await load('components/side-panel.tsx');
  const ui = await mount(t, null);
  keySheetHost(t, ui);
  panelHistory(ui.win, '/usage?record=a');
  let panel;
  const Record = () => h(SidePanel, { panel: panel = usePanelAddress('record'), kind: 'record', title: 'Record', description: 'a' }, 'Body');
  await ui.render(h(Record));
  const { back } = ui.win.history;
  ui.win.history.back = t.mock.fn();
  await act(async () => panel.select(''));
  await act(async () => panel.select('b'));
  await act(async () => panel.select(''));
  assert.equal(ui.win.history.back.mock.calls.length, 1);
  assert.equal(ui.win.location.search, '?record=a');
  await act(async () => back());
  await later(5); // Radix restores focus after unmount.
  assert.equal(ui.win.location.pathname + ui.win.location.search, '/usage');
});

test('replacing a key hands off last_client to manual setup without leaking the secret (#624)', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const row = { ...issued.meta, prefix: 'old-claude', last_client: 'claude-code' };
  let replaced = false;
  const ui = await signedIn(t, h(Keys, { hash: '#keys' }), (path, { method }) => {
    if (method === 'GET') return json({ keys: [row] });
    assert.equal(path, '/portal/api/keys/issued/replace');
    replaced = true;
    return json(issued, 201);
  });
  keySheetHost(t, ui);
  await ui.click('Replace');
  const dialog = () => ui.doc.body.by('data-slot', 'dialog-content');
  await dialog().button('Replace key').click();
  assert.ok(replaced);
  ui.win.history = { pushState: t.mock.fn() };
  await dialog().button('Copy and set up a client').click();
  assert.deepEqual(ui.copies, [issued.key]);
  assert.deepEqual(ui.win.history.pushState.mock.calls[0].arguments, [null, '', '/connect/tools?path=manual&client=claude']);
  assert.ok(!JSON.stringify(ui.writes).includes(issued.key));
  assert.ok(!JSON.stringify(ui.prefs).includes(issued.key));
  assert.ok(!JSON.stringify([ui.win.location.href, ui.win.history.pushState.mock.calls]).includes(issued.key));
});

test('creating a key never writes the plaintext secret into storage (#624)', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const ui = await signedIn(t, h(Keys, { hash: '#keys' }), (path, { method }) =>
    method === 'GET' ? json({ keys: [] }) : json(issued, 201));
  keySheetHost(t, ui);
  await createKey(ui);
  const dialog = () => ui.doc.body.by('data-slot', 'dialog-content');
  ui.win.history = { pushState: t.mock.fn() };
  await dialog().button('Copy and set up a client').click();
  assert.deepEqual(ui.copies, [issued.key]);
  assert.ok(!JSON.stringify(ui.writes).includes(issued.key));
  assert.ok(!JSON.stringify(ui.prefs).includes(issued.key));
  assert.ok(!JSON.stringify([ui.win.location.href, ui.win.history.pushState.mock.calls]).includes(issued.key));
});

test('ClientSetup saves chosen client and restores it after code-only /cli/login approval (#624)', async t => {
  const { ClientSetup } = await load('pages/tools.tsx');
  const { default: CliLogin } = await load('pages/cli-login.tsx');
  const { SETUP_CONTEXT_KEY } = await load('lib/setup-context.ts');
  const prefs = {};
  const models = [
    { id: 'claude-sonnet-4', availability: 'ready', protocols: ['anthropic'] },
    { id: 'gpt-5', availability: 'ready', protocols: ['openai-responses'] },
  ];
  const ui = await mount(t, h(ClientSetup, {
    base: 'https://portal.invalid',
    models,
    hash: '#connect-tools',
    user: me.principal.user,
  }), {
    prefs,
    api: path => {
      if (path.includes('manifest.json')) return json({ available: true, targets: ['linux', 'windows', 'darwin'].map(os =>
        ({ os, arch: 'amd64', filename: 'tollarch-' + os + '-amd64', url: '/connect/bin/' + os + '/amd64' })) });
      if (path.endsWith('/lookup')) return json({ status: 'pending', name: 'laptop', system: 'linux/amd64', started_at: '2026-12-20T00:00:00Z', expires_at: '2026-12-20T00:10:00Z', expires_in: 600 });
      if (path.endsWith('/allow')) return json({ status: 'approved' });
      return json({ recent: [] });
    },
  });
  // Just opening bare /connect/tools must not write anything.
  assert.equal(prefs[SETUP_CONTEXT_KEY], undefined);
  await ui.el.by('data-client-pick', 'codex').click();
  const saved = JSON.parse(prefs[SETUP_CONTEXT_KEY]);
  assert.equal(saved.user, me.principal.user);
  assert.match(saved.params, /client=codex/);
  assert.match(saved.params, /model=gpt-5/);

  // A choice inside the client counts too, and so does the command that was copied last.
  const params = () => new URLSearchParams(JSON.parse(prefs[SETUP_CONTEXT_KEY]).params);
  const system = ['windows', 'macos'].find(os => os !== params().get('os'));
  await ui.find('button', n => n.getAttribute('data-os') === system || n.textContent === { windows: 'Windows', macos: 'macOS' }[system]).click();
  assert.equal(params().get('os'), system);
  prefs[SETUP_CONTEXT_KEY] = JSON.stringify({ user: me.principal.user, params: 'client=claude&model=claude-sonnet-4' });
  await ui.find('button', n => /^Copy/.test(n.getAttribute('aria-label') ?? '')).click();
  assert.ok(ui.copies.at(-1).includes('codex'), ui.copies.at(-1));
  assert.equal(params().get('client'), 'codex');

  await ui.render(h(CliLogin, { me, code: 'K7QF-29XM' }));
  await ui.click('Allow');
  const setupLink = ui.find('a', n => n.textContent === 'Choose another client or model');
  assert.match(setupLink.getAttribute('href'), /^\/connect\/tools\?client=codex&model=gpt-5/);
});

test('creating a key and copying its configuration keeps the client that was copied (#624)', async t => {
  const { ClientSetup } = await load('pages/tools.tsx');
  const { SETUP_CONTEXT_KEY } = await load('lib/setup-context.ts');
  const prefs = { [SETUP_CONTEXT_KEY]: JSON.stringify({ user: me.principal.user, params: 'client=codex&model=gpt-5' }) };
  const ui = await mount(t, h(ClientSetup, {
    base: 'https://portal.invalid', hash: '#connect-tools?client=claude&path=manual', user: me.principal.user,
    models: [{ id: 'claude-sonnet-4', availability: 'ready', protocols: ['anthropic'] }],
  }), {
    prefs,
    api: (path, { method } = {}) => path === '/portal/api/keys' && method === 'POST' ? json({ key: 'synthetic-key' }, 201)
      : path.includes('manifest.json') ? json({ available: true, targets: [] }) : json({ recent: [] }),
  });
  const params = () => new URLSearchParams(JSON.parse(prefs[SETUP_CONTEXT_KEY]).params);
  assert.equal(params().get('client'), 'codex', 'opening the page writes nothing');
  await ui.click('Create key & copy ready config');
  assert.ok(ui.copies.at(-1).includes('synthetic-key'));
  assert.equal(params().get('client'), 'claude');
  assert.ok(!JSON.stringify([ui.writes, ui.prefs, prefs]).includes('synthetic-key'));
});

// The dialog of a new key, Client setup and the shell between them, with one clipboard.
async function keyJourney(t, { cli = false, existing = false, tools, receipt, catalog } = {}) {
  const { default: Keys } = await load('pages/keys.tsx');
  const { default: Tools } = await load('pages/tools.tsx');
  const { SessionContext, useSessionReads } = await load('lib/portal.ts');
  const { leavePage } = await load('lib/use-page-leave.ts');
  const models = catalog ?? ['anthropic', 'openai-responses'].map(protocol => ({ id: protocol + '-model', availability: 'ready', client_protocols: [protocol] }));
  const profile = tools ? { ...me, capability_hub: true, capabilities: tools } : me;
  const listed = existing ? [{ ...issued.meta, id: 'older' }] : [];
  const usage = { recent: [] };
  const ui = await mount(t, null, { api: (path, { method }) => {
    if (path === '/portal/api/me') return json(profile);
    if (path === '/portal/api/keys' && method === 'POST') { if (receipt) return receipt.promise; listed.push(issued.meta); return json(issued, 201); }
    if (path === '/portal/api/keys') return json({ keys: listed, cli_computers: 1 });
    if (path === '/portal/api/models') return json({ models });
    if (path.includes('manifest.json')) return json({ available: cli, targets: cli ? [{ os: 'linux', arch: 'amd64', filename: 'tollarch-linux-amd64', url: '/connect/bin/linux/amd64' }] : [] });
    return json(path.includes('key=') ? usage : { recent: [] });
  } });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/keys');
  function Shell({ at }) {
    const url = new URL(at, 'https://portal.invalid');
    const search = url.search || '';
    return h(SessionContext.Provider, { value: useSessionReads(profile) },
      url.pathname === '/keys' ? h(Keys, { hash: '#keys' + search }) : url.pathname === '/connect/tools' ? h(Tools, { hash: '#member-connect' + search }) : h('p', null, 'another page'));
  }
  const show = () => ui.render(h(Shell, { at: ui.win.location.pathname + ui.win.location.search }));
  const go = async to => {
    leavePage(to, () => ui.win.history.pushState(null, '', to));
    await show();
  };
  await show();
  const stored = () => JSON.stringify([ui.writes, ui.prefs, ui.win.location.href, ui.calls]);
  const leave = () => act(async () => leavePage('/usage', () => ui.win.history.pushState(null, '', '/usage')));
  return { ui, usage, go, show, stored, leave, dialog: () => ui.doc.body.by('data-slot', 'dialog-content'), clipboard: () => ui.copies.at(-1) };
}

async function wizardDraft(t, source, form = 'search') {
  const search = { id: 'tool:web-search', kind: 'tool', name: 'web-search', plugin: 'search', available: true, entitled: true, credential: 'org' };
  const image = { ...search, id: 'tool:image-generation', name: 'image-generation', plugin: 'images' };
  const service = { id: 'mcp:docs', kind: 'mcp', name: 'Docs', plugin: 'docs', available: true, entitled: form !== 'reason',
    credential: 'per_user_oauth', connected: false };
  const receipt = source === 'handoff' ? undefined : Promise.withResolvers();
  const journey = await keyJourney(t, { tools: [search, image, service], receipt });
  const { ui, go, show, dialog } = journey;
  if (receipt) {
    await go('/connect/tools?client=claude&path=manual');
    const create = ui.el.by('data-testid', 'tools-one-click-setup');
    await create.click();
    assert.equal(create.disabled, true);
  } else {
    await createKey(ui);
    await dialog().button('Copy and set up a client').click();
    await show();
    assert.ok(ui.el.textContent.includes(key));
  }
  const tab = async name => { await ui.click(name); await show(); };
  await tab('MCP & skills');
  const item = form === 'search' ? search : form === 'image' ? image : service;
  await ui.el.by('data-tool', item.id).click();
  await show();
  const field = () => openPanel(ui).tags('input')[0];
  await field().input('field contents');
  ui.win.confirm = t.mock.fn(() => false);
  const finish = (status = 201) => act(async () => receipt.resolve(status === 201 ? json(issued, 201) : json({}, status)));
  return { ...journey, tab, field, finish, dialog: () => ui.doc.body.by('data-dialog', '') };
}

for (const source of ['handoff', 'late receipt', 'while asking']) test('a wizard key and a tool trial share one page leave question: ' + source, async t => {
  const form = source === 'late receipt' ? 'image' : 'search';
  const { ui, show, field, finish, leave, stored, dialog } = await wizardDraft(t, source, form);
  if (source === 'late receipt') await finish();
  await leave();
  assert.equal(ui.win.confirm.mock.calls.length, 0);
  assert.equal(ui.win.location.pathname, '/connect/tools');
  if (source === 'while asking') {
    assert.match(dialog().textContent, /new key is still being created/);
    assert.match(dialog().textContent, /search terms/);
    assert.ok(dialog().button('Discard input and leave'));
    await finish();
  }
  assert.match(dialog().textContent, form === 'image' ? /image description/ : /search terms/);
  assert.match(dialog().textContent, /new key is shown only once/);
  assert.doesNotMatch(dialog().textContent, /still being created|field contents/);
  assert.ok(!ui.doc.body.textContent.includes(key));
  assert.equal(ui.win.dispatchEvent(new Event('beforeunload', { cancelable: true })), false);
  await dialog().button('Keep editing').click();
  assert.equal(field().value, 'field contents');
  await leave();
  await dialog().button('I saved the key. Leave').click();
  await show();
  assert.equal(address(ui), '/usage');
  assert.equal(ui.win.dispatchEvent(new Event('beforeunload', { cancelable: true })), true);
  assert.ok(!stored().includes(key) && !stored().includes('field contents'));
});

for (const state of ['two', 'failed', 'three', 'hidden', 'used']) test('a wizard key warning counts the keys still at risk: ' + state, async t => {
  const search = { id: 'tool:web-search', kind: 'tool', name: 'web-search', plugin: 'search', available: true, entitled: true, credential: 'org' };
  const catalog = [{ id: 'shared', availability: 'ready', client_protocols: ['anthropic', 'openai-responses'] }];
  const receipt = {};
  const { ui, go, show, leave, stored, usage } = await keyJourney(t, { tools: [search], receipt, catalog });
  const dialog = () => ui.doc.body.by('data-dialog', '');
  const issue = async client => {
    await ui.el.by('data-client-pick', client).click();
    const next = Promise.withResolvers();
    receipt.promise = next.promise;
    const create = ui.el.by('data-testid', 'tools-one-click-setup');
    await create.click();
    assert.equal(create.disabled, true);
    const result = { key: key + client, meta: { ...issued.meta, id: 'new-' + client } };
    return (status = 201) => act(async () => next.resolve(json(status === 201 ? result : {}, status)));
  };
  await go('/connect/tools?client=claude&path=manual');
  const timers = new Map();
  if (state === 'used') {
    ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
    ui.win.clearTimeout = ms => timers.delete(ms);
  }
  const first = await issue('claude');
  await first();
  assert.ok(ui.el.textContent.includes(key + 'claude'));
  if (state === 'hidden') await ui.click('I saved it, hide the key');
  if (state === 'used') {
    usage.recent = [{ time: new Date().toISOString(), request_id: 'first', key_id: 'new-claude', client: 'claude-code', status: 'ok', capability: 'model:shared' }];
    await act(timers.get(4000));
    assert.ok(ui.el.tags('a').some(a => a.getAttribute('href') === '/usage?record=first&key=new-claude'));
  }
  let last = await issue('codex');
  if (state === 'three') {
    await last();
    last = await issue('pi');
  }
  const copies = ui.copies.length;
  await ui.click('MCP & skills');
  await show();
  await ui.el.by('data-tool', search.id).click();
  await show();
  const field = () => openPanel(ui).tags('input')[0];
  await field().input('field contents');
  ui.win.confirm = t.mock.fn(() => false);
  await leave();
  assert.equal(ui.win.confirm.mock.calls.length, 0);
  assert.match(dialog().textContent, /search terms/);
  const held = state === 'three' ? 2 : state === 'hidden' || state === 'used' ? 0 : 1;
  if (held) assert.match(dialog().textContent, /Another key is being created/);
  else assert.match(dialog().textContent, /new key is still being created/);
  if (held === 2) assert.match(dialog().textContent, /2 new keys are shown only once/);
  await last(state === 'failed' ? 500 : 201);
  assert.equal(ui.copies.length, copies, 'the issuing client is no longer mounted');
  const count = state === 'failed' ? held : held + 1;
  assert.ok(![key, 'new-claude', 'new-codex', 'new-pi', 'field contents'].some(value => dialog().textContent.includes(value)));
  assert.doesNotMatch(dialog().textContent, /being created/);
  assert.match(dialog().textContent, /search terms/);
  if (count === 1) assert.match(dialog().textContent, /new key is shown only once/);
  else assert.ok(dialog().textContent.includes(count + ' new keys are shown only once'));
  const confirm = count === 1 ? 'I saved the key. Leave' : 'I saved all keys. Leave';
  assert.ok(dialog().button(confirm));
  await dialog().button('Keep editing').click();
  assert.equal(field().value, 'field contents');
  await leave();
  await dialog().button(confirm).click();
  await show();
  assert.equal(address(ui), '/usage');
  assert.ok(!stored().includes(key) && !stored().includes('field contents'));
});

for (const step of ['Back', 'Close', 'Next item', 'API reference']) test('a wizard key stays on the page when discarding only a trial: ' + step, async t => {
  const { ui, show, tab, dialog } = await wizardDraft(t, 'handoff');
  if (step === 'Back') await goBack(ui);
  else if (step === 'API reference') await ui.click(step);
  else await openPanel(ui).by('aria-label', step).click();
  assert.match(dialog().textContent, /search terms/);
  assert.doesNotMatch(dialog().textContent, /new key/);
  await dialog().button('Discard changes').click();
  await later(5);
  await show();
  if (step === 'Next item') {
    assert.equal(openPanel(ui).tags('input')[0].value, '');
    await openPanel(ui).by('aria-label', 'Close').click();
    await later(5);
    await show();
  }
  assert.ok(!openPanel(ui));
  assert.equal(ui.win.confirm.mock.calls.length, 0);
  await tab('Client wizard');
  assert.ok(ui.el.textContent.includes(key));
  await ui.click('I saved it, hide the key');
  assert.equal(ui.win.dispatchEvent(new Event('beforeunload', { cancelable: true })), true);
});

test('a wizard key failure drops only the warning about key creation', async t => {
  const { leave, dialog, finish, field } = await wizardDraft(t, 'pending');
  await leave();
  assert.match(dialog().textContent, /new key is still being created/);
  await finish(500);
  assert.match(dialog().textContent, /search terms/);
  assert.doesNotMatch(dialog().textContent, /new key/);
  await dialog().button('Keep editing').click();
  assert.equal(field().value, 'field contents');
});

for (const form of ['reason', 'token']) test('a wizard key does not hide a tool access draft: ' + form, async t => {
  const { ui, field, leave, dialog } = await wizardDraft(t, 'handoff', form);
  await leave();
  assert.equal(ui.win.confirm.mock.calls.length, 0);
  assert.match(dialog().textContent, /new key is shown only once/);
  assert.match(dialog().textContent, form === 'reason' ? /reason for requesting access/ : /unsaved personal access token/);
  assert.ok(!dialog().textContent.includes(key) && !dialog().textContent.includes('field contents'));
  await dialog().button('Keep editing').click();
  assert.equal(field().value, 'field contents');
});

const settingsButton = 'Copy ~/.claude/settings.json';
const tokenOf = text => JSON.parse(text).env.ANTHROPIC_AUTH_TOKEN;

test('a key copied on the way to Client setup is already in the settings there', async t => {
  const { ui, show, stored, dialog, clipboard, usage, go } = await keyJourney(t);
  await createKey(ui);
  await dialog().button('Copy and set up a client').click();
  assert.equal(clipboard(), key);
  await show();
  assert.equal(ui.win.location.pathname + ui.win.location.search.replace(/&(model|protocol|client)=[^&]*/g, ''), '/connect/tools?path=manual');
  assert.doesNotMatch(ui.el.textContent, /YOUR_TOLLARCH_API_KEY/);
  assert.match(ui.el.textContent, /shown only this once and is gone when you leave or reload/);
  const before = ui.copies.length;
  await ui.click(settingsButton);
  assert.equal(ui.copies.length, before + 1);
  assert.equal(tokenOf(clipboard()), key);
  assert.ok(ui.calls.some(c => c.url.endsWith('/usage?n=20&key=issued')), 'the check waits for this key');
  assert.equal(ui.calls.filter(c => c.method === 'POST').length, 1);
  assert.ok(!JSON.stringify(ui.doc.body.all(() => true).map(n => [...n.attrs])).includes(key));
  assert.ok(!stored().includes(key), 'never in the address, storage or a request');
  // Leaving asks until a request with the key arrived.
  ui.win.confirm = t.mock.fn(() => false);
  await go('/usage');
  assert.equal(ui.win.confirm.mock.calls[0].arguments[0], 'Your new key is shown only once and is gone when you leave this page. Have you saved it?');
  assert.equal(ui.win.location.pathname, '/connect/tools');
  assert.ok(ui.el.textContent.includes(key));
  assert.equal(ui.win.dispatchEvent(new Event('beforeunload', { cancelable: true })), false);
  await act(async () => ui.win.dispatchEvent(new Event('pagehide')));
  assert.ok(!ui.doc.body.textContent.includes(key));
});

test('no change on Client setup puts a template without the key in its place', async t => {
  const { ui, show, dialog, clipboard } = await keyJourney(t, { cli: true });
  await createKey(ui);
  await dialog().button('Copy and set up a client').click();
  await show();
  const intact = (text, step) => {
    assert.ok(text.includes(key), step);
    assert.doesNotMatch(ui.el.textContent, /YOUR_TOLLARCH_API_KEY/, step);
  };
  await ui.click(settingsButton);
  intact(clipboard(), 'first copy');
  await ui.click('Windows');
  await ui.click('Copy %USERPROFILE%\\.claude\\settings.json');
  intact(clipboard(), 'another system after a copy');
  await ui.el.by('data-client-pick', 'codex').click();
  await ui.click('Manual setup');
  intact(ui.el.textContent, 'another client');
  await ui.click('Ask an assistant');
  assert.match(ui.el.textContent, /Your new key is still under Manual setup\./);
  await ui.click('Manual setup');
  intact(ui.el.textContent, 'another way and back');
  await ui.click('API reference');
  await show();
  assert.ok(!ui.el.textContent.includes(key));
  await ui.click('Client wizard');
  await show();
  intact(ui.el.textContent, 'another tab and back');
  // Only the person can say that the key is no longer needed here.
  await ui.click('I saved it, hide the key');
  assert.ok(!ui.el.textContent.includes(key));
  assert.equal(ui.win.dispatchEvent(new Event('beforeunload', { cancelable: true })), true);
  await ui.click('API reference');
  await show();
  await ui.click('Client wizard');
  await show();
  assert.ok(!ui.el.textContent.includes(key), 'hidden keys stay hidden');
});

test('a key that is only on the clipboard cannot be left behind without saying that it is saved', async t => {
  const { ui, dialog } = await keyJourney(t);
  await createKey(ui);
  await dialog().button('Copy key').click();
  assert.ok(!dialog().tags('button').some(b => b.textContent.trim() === 'Close' && b.getAttribute('data-variant') !== 'ghost'));
  await dialog().tags('button').find(b => b.getAttribute('data-variant') === 'ghost').click();
  assert.match(dialog().textContent, /Have you saved this key\?/);
  assert.ok(dialog().textContent.includes(key));
  await dialog().button('Cancel').click();
  await dialog().button('I saved it, close').click();
  assert.ok(!ui.doc.body.textContent.includes(key));
});

test('a key handed over for one person never shows for the next one', async t => {
  const { handOverKey, peekHandedKey } = await load('lib/key-handoff.ts');
  handOverKey({ text: key, id: 'issued', user: 'somebody-else' });
  const { ui, go } = await keyJourney(t, { existing: true });
  await go('/connect/tools?path=manual');
  assert.ok(!ui.doc.body.textContent.includes(key));
  assert.match(ui.el.textContent, /YOUR_TOLLARCH_API_KEY/);
  assert.equal(peekHandedKey(), undefined);
});

test('the note in the dialog that replaces a key follows the choice', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const ui = await signedIn(t, h(Keys, { hash: '#keys' }), () => json({ keys: [issued.meta] }));
  keySheetHost(t, ui);
  await ui.click('Replace');
  const dialog = () => ui.doc.body.by('data-slot', 'dialog-content');
  const opener = ui.el.tags('button').find(button => button.attrs.has('data-revoke-opener'));
  assert.ok(opener);
  const now = /old key stops working as soon as you replace it/, grace = /Both keys work until the old key is revoked/;
  assert.match(dialog().textContent, now);
  assert.doesNotMatch(dialog().textContent, grace);
  const choose = async hours => {
    const select = dialog().tags('select')[0];
    select.value = String(hours);
    await select.emit('change');
  };
  for (const hours of [1, 24]) {
    await choose(hours);
    assert.match(dialog().textContent, grace);
    assert.doesNotMatch(dialog().textContent, now);
  }
  await choose(0);
  assert.match(dialog().textContent, now);
  await dialog().button('Cancel').click();
  await act(async () => { await new Promise(resolve => setTimeout(resolve, 5)); });
  assert.ok(ui.doc.activeElement === opener, 'return focus to the menu of the key being replaced');
});

test('the page that allowed a sign-in waits for a request from that computer', async t => {
  const row = { status: 'ok', capability: 'model:any', client: 'codex', key: 'erin-dev-tollarch', key_id: 'a'.repeat(32) };
  const usage = { recent: [] };
  const device = { name: waiting.name, system: waiting.system, signed_in_at: new Date().toISOString(), key_id: row.key_id };
  const computers = [{ ...device, key_id: 'old-device', signed_in_at: new Date(Date.parse(waiting.started_at) - 1000).toISOString() }];
  const ui = await cliLogin(t, path => {
    if (path.endsWith('/lookup')) return json(waiting);
    if (path.endsWith('/allow')) return new Response(null, { status: 204, headers: { 'X-Tollarch-Cli-Key-Id': row.key_id } });
    if (path.endsWith('/sign-ins')) return json({ computers });
    assert.equal(path, '/portal/api/usage?n=20&key=' + row.key_id);
    return json(usage);
  });
  const timers = new Map();
  ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
  // The timer that ends the confirmation was set before and is a real one.
  ui.win.clearTimeout = id => typeof id === 'number' ? timers.delete(id) : clearTimeout(id);
  const poll = () => act(async () => { const next = timers.get(4000); timers.delete(4000); await next(); });
  await ui.click('Allow');
  assert.match(ui.el.textContent, /Return to the terminal.*send a message.*First request.*Waiting for a request from this computer/s);
  assert.equal(ui.el.all(n => n.getAttribute('data-variant') === 'default').length, 0, 'nothing here looks like the next step but the steps');
  const at = () => new Date(Date.parse(waiting.started_at) + 1000).toISOString();
  assert.ok(ui.calls.some(c => c.url.endsWith('/usage?n=20&key=' + row.key_id)), 'check only the ID assigned by the gateway');
  computers.push(device);
  usage.recent = [{ ...row, time: at(), request_id: 'previous', key_id: 'old-device' },
    { ...row, time: at(), request_id: 'elsewhere', key: 'other-pc-tollarch' },
    { ...row, time: at(), request_id: 'refused', status: 'denied' }];
  await poll();
  assert.doesNotMatch(ui.el.textContent, /Setup is complete/);
  usage.recent = [{ ...row, time: at(), request_id: 'first' }, ...usage.recent];
  await poll();
  assert.match(ui.el.textContent, /This computer sent a request and got a reply\. Setup is complete\./);
  assert.doesNotMatch(ui.el.textContent, /send a message|may cost money/i, 'success must not ask for a second paid request');
  assert.ok(ui.el.tags('a').some(a => a.getAttribute('href') === '/usage?record=first'));
  assert.equal(timers.has(4000), false);
  assert.ok(!ui.calls.some(c => c.url.includes('/portal/api/cli-login/') && !/lookup|allow/.test(c.url)));
});

test('overlapping sign-ins with the same name and system never verify one another', async t => {
  const current = 'a'.repeat(32), other = 'b'.repeat(32);
  for (const both of [false, true]) await t.test(both ? 'both collected' : 'only the other collected', async t => {
    const device = { name: waiting.name, system: waiting.system, signed_in_at: waiting.started_at };
    const computers = [{ ...device, key_id: other }];
    if (both) computers.push({ ...device, key_id: current });
    const success = { status: 'ok', capability: 'model:any', client: 'codex', key: 'erin-dev-tollarch', time: waiting.started_at };
    const recent = [{ ...success, key_id: other, request_id: 'other' }];
    const ui = await cliLogin(t, path => {
      if (path.endsWith('/lookup')) return json(waiting);
      if (path.endsWith('/allow')) return new Response(null, { status: 204, headers: { 'X-Tollarch-Cli-Key-Id': current } });
      if (path.endsWith('/sign-ins')) return json({ computers });
      return json({ recent });
    });
    const timers = new Map();
    ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
    ui.win.clearTimeout = id => typeof id === 'number' ? timers.delete(id) : clearTimeout(id);
    await ui.click('Allow');
    assert.doesNotMatch(ui.el.textContent, /Setup is complete/, 'the other computer cannot confirm this approval');
    if (!both) computers.push({ ...device, key_id: current });
    recent.push({ ...success, key_id: current, request_id: 'this-approval' });
    await act(async () => timers.get(4000)());
    assert.match(ui.el.textContent, /Setup is complete/);
    assert.ok(ui.el.tags('a').some(a => a.getAttribute('href') === '/usage?record=this-approval'));
    assert.ok(!ui.calls.some(c => c.url.endsWith('/sign-ins')));
    assert.deepEqual(ui.calls.filter(c => c.url.includes('/usage?')).map(c => new URL(c.url).searchParams.get('key')), [current, current]);
  });
});

test('a CLI approval checks the full ten minutes even while the tab is hidden', async t => {
  const minute = 60000;
  const start = Date.parse('2026-12-18T09:00:00Z');
  const stamp = offset => new Date(start + offset).toISOString();
  const keyId = 'a'.repeat(32);
  const row = { key_id: keyId, key: 'erin-dev-tollarch', status: 'ok', capability: 'model:any', client: 'codex' };
  for (const mode of ['visible first', 'hidden first', 'no clock headers', 'keep checking', 'unseen at timeout']) await t.test(mode, async t => {
    let elapsed = 0;
    t.mock.method(performance, 'now', () => elapsed);
    // The browser clock is deliberately different from the gateway clock.
    t.mock.timers.enable({ apis: ['Date'], now: start + 30 * minute });
    const recent = [];
    const ui = await cliLogin(t, path => {
      if (path.endsWith('/lookup')) return json({ ...waiting, started_at: stamp(0), expires_at: stamp(10 * minute) });
      if (path.endsWith('/allow')) return new Response(null, { status: 204, headers: { 'X-Tollarch-Cli-Key-Id': keyId } });
      assert.equal(path, '/portal/api/usage?n=20&key=' + keyId);
      const reply = json({ recent });
      if (mode !== 'no clock headers') reply.headers.set('X-Tollarch-Usage-Started', stamp(elapsed));
      return reply;
    });
    const timers = new Map();
    ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
    ui.win.clearTimeout = id => typeof id === 'number' ? timers.delete(id) : clearTimeout(id);
    const poll = () => act(async () => { const fn = timers.get(4000); timers.delete(4000); await fn(); });
    ui.doc.hidden = mode === 'hidden first';
    await ui.click('Allow');
    const reads = ui.calls.length;
    ui.doc.hidden = true;
    elapsed = minute;
    recent.push({ ...row, request_id: 'first', time: stamp(elapsed) });
    await poll();
    assert.equal(ui.calls.length, reads, 'the hidden tab must not poll');
    if (mode === 'keep checking' || mode === 'unseen at timeout') {
      if (mode === 'unseen at timeout') recent.push({ ...row, request_id: 'last', time: stamp(9 * minute) });
      elapsed = 10 * minute;
      await act(async () => timers.get(10 * minute)());
      assert.match(ui.el.textContent, /No matching request in 10 minutes/);
      elapsed = 12 * minute;
      ui.doc.hidden = false;
      await ui.click('Keep checking');
      if (mode === 'unseen at timeout') {
        assert.match(ui.el.textContent, /Setup is complete/);
        assert.ok(ui.el.tags('a').some(a => a.getAttribute('href') === '/usage?record=last'));
        return;
      }
      assert.doesNotMatch(ui.el.textContent, /Setup is complete/, 'the previous request aged out');
      ui.doc.hidden = true;
      recent.push({ ...row, request_id: 'resumed', time: stamp(13 * minute) });
    }
    elapsed = (mode === 'keep checking' ? 19 : 7) * minute;
    ui.doc.hidden = false;
    recent.unshift({ ...row, request_id: 'future', time: stamp(elapsed + 2 * minute) },
      { ...row, request_id: 'another', time: stamp(elapsed), key_id: 'b'.repeat(32) });
    await poll();
    const id = mode === 'keep checking' ? 'resumed' : 'first';
    assert.match(ui.el.textContent, /Setup is complete/);
    assert.ok(ui.el.tags('a').some(a => a.getAttribute('href') === '/usage?record=' + id));
    assert.doesNotMatch(ui.el.textContent, /send a message/);
  });
});

test('approval without a valid key ID cannot attribute another computer’s request', async t => {
  for (const id of ['', 'invalid']) await t.test(id || 'old gateway', async t => {
    const ui = await cliLogin(t, path => {
      if (path.endsWith('/lookup')) return json(waiting);
      if (path.endsWith('/allow')) return new Response(null, { status: 204, headers: id ? { 'X-Tollarch-Cli-Key-Id': id } : {} });
      return json({ computers: [], recent: [] });
    });
    await ui.click('Allow');
    assert.match(ui.el.textContent, /Sign-in allowed.*My usage/s);
    assert.doesNotMatch(ui.el.textContent, /Setup is complete|Waiting for a request/);
    assert.ok(!ui.calls.some(c => c.url.includes('/usage?') || c.url.endsWith('/sign-ins')));
  });
});

test('coming back from a sign-in starts the check, and a timeout offers to go on', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const manifest = Promise.withResolvers();
  const timers = new Map();
  const ui = await mount(t, null, { api: path => {
    if (path === '/portal/api/me') return json(me);
    if (path === '/portal/api/keys') return json({ keys: [issued.meta], cli_computers: 1 });
    if (path === '/portal/api/models') return json({ models: [{ id: 'one', availability: 'ready', client_protocols: ['anthropic'] }] });
    if (path.includes('manifest.json')) return manifest.promise;
    return json({ recent: [] });
  } });
  ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
  ui.win.clearTimeout = ms => timers.delete(ms);
  panelHistory(ui.win, '/connect/tools?client=claude&check=1');
  await ui.render(h(Tools, { hash: '#member-connect?client=claude&check=1' }));
  // The way to set up is known only with the download list.
  await act(async () => manifest.resolve(json({ available: true, targets: [{ os: 'linux', arch: 'amd64', filename: 'tollarch-linux-amd64', url: '/connect/bin/linux/amd64' }] })));
  assert.match(ui.el.textContent, /Checking for up to 10 minutes/);
  assert.equal(ui.el.tags('button').some(b => b.textContent === 'Start checking'), false);
  assert.ok(!ui.win.location.search.includes('check'), 'a reload does not start it again');
  await act(async () => timers.get(600000)());
  assert.match(ui.el.textContent, /No matching request in 10 minutes/);
  await ui.click('Keep checking');
  assert.match(ui.el.textContent, /Checking for up to 10 minutes/);
});

test('Client setup starts with the installation only when no computer is signed in', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const install = /curl -fsS https:\/\/gateway\.test\/install\.sh \| sh/;
  for (const [name, answer, first] of [['none', { cli_computers: 0 }, true], ['one', { cli_computers: 1 }, false], ['unknown', {}, false]]) await t.test(name, async t => {
    const ui = await mount(t, h(Tools, { hash: '#member-connect?client=claude&os=linux' }), { api: path => {
      if (path === '/portal/api/me') return json(me);
      if (path === '/portal/api/keys') return json({ keys: [], ...answer });
      if (path === '/portal/api/models') return json({ models: [{ id: 'one', availability: 'ready', client_protocols: ['anthropic'] }] });
      if (path.includes('manifest.json')) return json({ available: true, targets: [{ os: 'linux', arch: 'amd64', filename: 'tollarch-linux-amd64', url: '/connect/bin/linux/amd64' }] });
      return json({ recent: [] });
    } });
    const primary = ui.el.all(n => n.getAttribute('data-variant') === 'default' && n.getAttribute('data-slot') === 'button');
    assert.equal(primary.length, 1);
    await primary[0].click();
    if (first) assert.match(ui.copies[0], install);
    else assert.match(ui.copies[0], /^tollarch setup claude/);
    assert.equal(install.test(ui.el.textContent), first);
    assert.equal(ui.el.tags('a').some(a => a.textContent === 'Install it first'), !first);
    assert.match(ui.el.textContent, /tollarch setup claude/);
    if (first) {
      const optional = ui.el.tags('details').find(d => d.textContent.includes('tollarch setup claude'));
      assert.ok(optional && !optional.open, 'the installer works on its own');
      assert.match(optional.tags('summary')[0].textContent, /Optional/);
    }
    // Somebody without a key starts here, so the header leads to the other page.
    assert.ok(ui.el.tags('a').some(a => a.textContent === 'See models and limits' && a.getAttribute('href') === '/connect'));
  });
});

test('cli selection copies default command and cli login approval restores it from code-only link (#624)', async t => {
  const { default: Cli } = await load('pages/cli.tsx');
  const { default: CliLogin } = await load('pages/cli-login.tsx');
  const { SETUP_CONTEXT_KEY } = await load('lib/setup-context.ts');
  const prefs = {};
  const ui = await mount(t, h(Cli, { hash: '#cli?client=codex&model=gpt-5&os=linux', title: 'Command line' }), {
    prefs,
    api: path => {
      if (path === '/portal/api/me') return json({ ...me, public_url: 'https://portal.invalid' });
      if (path === '/connect/bin/manifest.json') return json({ available: true, targets: [{ os: 'linux', arch: 'amd64', filename: 'tollarch-linux-amd64', url: '/connect/bin/linux/amd64' }] });
      if (path.endsWith('/lookup')) return json({ status: 'pending', name: 'laptop', system: 'linux/amd64', started_at: '2026-12-20T00:00:00Z', expires_at: '2026-12-20T00:10:00Z', expires_in: 600 });
      if (path.endsWith('/allow')) return json({ status: 'approved' });
      return json({ cli_computers: 0 });
    },
  });
  // Opening /cli alone does not overwrite saved context.
  assert.equal(prefs[SETUP_CONTEXT_KEY], undefined);
  // Copying the install command saves the explicit URL's client/model/os.
  await ui.click('Copy Install command');
  assert.deepEqual(JSON.parse(prefs[SETUP_CONTEXT_KEY]), {
    user: me.principal.user,
    params: 'client=codex&model=gpt-5&os=linux',
  });
  // Now open /cli/login with ONLY ?code=, approve, and verify the restored link.
  await ui.render(h(CliLogin, { me, code: 'K7QF-29XM' }));
  await ui.click('Allow');
  const setupLink = ui.find('a', n => n.textContent === 'Choose another client or model');
  assert.equal(setupLink.getAttribute('href'), '/connect/tools?client=codex&model=gpt-5&os=linux&check=1');
});

test('opening /cli without query params does not overwrite saved setup context, and switching OS only merges os (#624)', async t => {
  const { default: Cli } = await load('pages/cli.tsx');
  const { SETUP_CONTEXT_KEY } = await load('lib/setup-context.ts');
  const existing = JSON.stringify({ user: me.principal.user, params: 'client=codex&model=gpt-5&os=windows' });
  const prefs = { [SETUP_CONTEXT_KEY]: existing };
  const ui = await mount(t, h(Cli, { hash: '#cli', title: 'Command line' }), {
    prefs,
    api: path => {
      if (path === '/portal/api/me') return json({ ...me, public_url: 'https://portal.invalid' });
      if (path === '/connect/bin/manifest.json') return json({ available: true, targets: [{ os: 'linux', arch: 'amd64', filename: 'tollarch-linux-amd64', url: '/connect/bin/linux/amd64' }] });
      return json({ cli_computers: 0 });
    },
  });
  assert.equal(prefs[SETUP_CONTEXT_KEY], existing);
  // Switching OS on bare /cli only updates os; client and model remain codex + gpt-5.
  await ui.click('macOS');
  assert.deepEqual(JSON.parse(prefs[SETUP_CONTEXT_KEY]), {
    user: me.principal.user,
    params: 'client=codex&model=gpt-5&os=macos',
  });
});

test('cli login approval clears context on signOut and ignores another user (#624)', async t => {
  const { default: CliLogin } = await load('pages/cli-login.tsx');
  const { signOut } = await load('lib/session.ts');
  const { SETUP_CONTEXT_KEY } = await load('lib/setup-context.ts');
  const prefs = { [SETUP_CONTEXT_KEY]: JSON.stringify({ user: 'other-user', params: 'client=codex&model=gpt-5&os=linux' }) };
  const ui = await mount(t, h(CliLogin, { me, code: 'K7QF-29XM' }), {
    prefs,
    api: path => path.endsWith('/lookup')
      ? json({ status: 'pending', name: 'laptop', system: 'linux/amd64', started_at: '2026-12-20T00:00:00Z', expires_at: '2026-12-20T00:10:00Z', expires_in: 600 })
      : json({ status: 'approved' }),
  });
  await ui.click('Allow');
  assert.equal(ui.find('a', n => n.textContent === 'Choose another client or model').getAttribute('href'), '/connect/tools?check=1');
  assert.equal(prefs[SETUP_CONTEXT_KEY], undefined);

  prefs[SETUP_CONTEXT_KEY] = JSON.stringify({ user: me.principal.user, params: 'client=codex&os=linux' });
  await signOut();
  assert.equal(prefs[SETUP_CONTEXT_KEY], undefined);
});

const liveSessionFixture624 = {
  id: 'a'.repeat(64), source: 'header', model: 'gpt-5', client: 'codex', key_name: 'Laptop',
  requests: 2, started_at: '2026-12-20T00:00:00Z', last_at: '2026-12-20T00:05:00Z',
  errors: 0, retries: 0, failovers: 0, denied: 0, unpriced_rows: 0, latency_ms: 0, ttft_p50_ms: null,
  cost_microdollars: { USD: 0 }, pending_cost_rows: 0, most_expensive_request_id: null, cache_reports: 0,
  cache_input_reports: 0, cache_input_fraction: null, cache_savings_microdollars: null, cache_savings_pending: 0,
  state: 'paused', in_flight: 0, cost_pending: false,
  pause: { revision: 1, paused_until: '2026-12-20T01:00:00Z', admin_paused: true, reason: 'loop' },
};
const baseReply624 = {
  '/portal/api/me': me,
  '/portal/api/me/limits': { limits: [] },
  '/portal/api/models': { models: [] },
  '/portal/api/keys': { keys: [{ id: 'k1', name: 'Other', prefix: 'tla_1111' }, { id: 'k2', name: 'Exhausted', prefix: 'tla_2222' }] },
  '/portal/api/usage/daily': { daily: [], by_capability: [] },
  '/portal/api/sessions/live?limit=50&offset=0': { sessions: [liveSessionFixture624], total: 1 },
};

test('usage Requests tab omits LiveSessions and Tasks tab mounts LiveSessions directly and refreshes both (#624)', async t => {
  const { default: Usage } = await load('pages/usage.tsx');
  const ui = await mount(t, h(Usage, { hash: '#usage' }), {
    api: path => path.startsWith('/portal/api/usage?') ? json({ recent: [], matched: 0 }) : json(baseReply624[path] ?? { sessions: [], total: 0 }),
  });
  assert.equal(ui.el.by('data-testid', 'live-sessions'), undefined);
  await ui.render(h(Usage, { hash: '#usage?view=sessions' }));
  assert.ok(ui.el.by('data-testid', 'live-sessions'));
  await act(async () => { await new Promise(r => setTimeout(r, 250)); });
  const liveBefore = ui.calls.filter(c => c.url.includes('/portal/api/sessions/live')).length;
  await ui.click('Refresh');
  const liveAfter = ui.calls.filter(c => c.url.includes('/portal/api/sessions/live')).length;
  assert.ok(liveAfter > liveBefore, 'Tasks refresh reloads LiveSessions');
});

test('a pause in one session list of the Tasks tab reads the other list again (#624)', async t => {
  const { default: Usage } = await load('pages/usage.tsx');
  const later = new Date(Date.now() + 3600_000).toISOString();
  let pause = { revision: 1 };
  const session = () => ({ ...liveSessionFixture624, active: true, state: pause.paused_until ? 'paused' : 'passive_observed', pause });
  const ui = await mount(t, null, {
    api: (path, { method } = {}) => {
      if (path.endsWith('/pause')) {
        pause = { revision: pause.revision + 1, ...(method === 'POST' ? { paused_until: later } : {}) };
        return json(pause);
      }
      if (path.startsWith('/portal/api/sessions/live')) return json({ sessions: [session()], total: 1 });
      if (path.startsWith('/portal/api/sessions/')) return json({ session: session(), steps: [], total: 0 });
      if (path.startsWith('/portal/api/sessions')) return json({ sessions: [session()], total: 1 });
      return json(baseReply624[path] ?? { recent: [], matched: 0 });
    },
  });
  keySheetHost(t, ui);
  panelHistory(ui.win, '/usage?view=sessions');
  Object.assign(globalThis, { history: ui.win.history, CSS: { escape: String } });
  t.after(() => { delete globalThis.history; delete globalThis.CSS; });
  await ui.render(h(Usage, { hash: '#usage?view=sessions' }));
  const settle = () => act(async () => { await new Promise(r => setTimeout(r, 300)); });
  const reads = part => ui.calls.filter(c => (c.method ?? 'GET') === 'GET' && new URL(c.url).pathname === '/portal/api/sessions' + part).length;
  const confirm = async () => {
    await ui.doc.body.by('data-testid', 'confirm-change').click();
    await settle();
  };
  await settle();

  let before = reads('');
  await ui.el.by('data-testid', 'live-sessions').by('data-pause-id', liveSessionFixture624.id).click();
  await confirm();
  assert.equal(pause.revision, 2);
  assert.ok(reads('') > before, 'the session list follows the live list');

  await ui.el.by('data-session-id', liveSessionFixture624.id).click();
  await settle();
  before = reads('/live');
  const controls = ui.doc.body.tags('button').filter(b => b.getAttribute('data-pause-id') === liveSessionFixture624.id);
  await controls.at(-1).click();
  await confirm();
  assert.equal(pause.revision, 3);
  assert.ok(reads('/live') > before, 'the live list follows the drawer');

  await act(async () => ui.win.history.back());
  await settle();
});

test('connect displays admin_paused sessions read-only without session link (#624)', async t => {
  const { default: Connect } = await load('pages/connect.tsx');
  const ui = await mount(t, h(Connect, { hash: '#connect' }), {
    api: path => json(baseReply624[path] ?? { models: [] }),
  });
  const banner = ui.el.by('data-testid', 'connect-alert-banner');
  assert.ok(banner);
  assert.match(banner.textContent, /gpt-5.*Paused by policy/);
  assert.equal(banner.tags('a').length, 0);
});

test('keys highlights the target key across pages with aria-current and notes missing keys (#624)', async t => {
  const { default: Keys } = await load('pages/keys.tsx');
  const manyKeys = Array.from({ length: 51 }, (_, i) => ({ id: 'k' + i, name: 'Key ' + i, prefix: 'tla_' + String(i).padStart(4, '0') }));
  const ui = await signedIn(t, h(Keys, { hash: '#keys?key=k50' }), path =>
    path === '/portal/api/keys' ? json({ keys: manyKeys }) : json(baseReply624[path] ?? { keys: [] }));
  const targetRow = ui.el.by('data-key-id', 'k50');
  assert.ok(targetRow, 'k50 on page 2 must be visible and highlighted');
  assert.equal(targetRow.getAttribute('data-highlighted'), 'true');
  assert.equal(targetRow.getAttribute('aria-current'), 'true');
  assert.equal(ui.el.by('data-testid', 'keys-highlight-missing'), undefined);

  await ui.render(h(Keys, { hash: '#keys?key=missing-id' }));
  const missingNotice = ui.el.by('data-testid', 'keys-highlight-missing');
  assert.ok(missingNotice, 'missing linked key shows a calm status notice');
  assert.match(missingNotice.textContent, /no longer in this list/);
});

test('when both clock headers are missing only a new request ID confirms a check', async t => {
  const { Verification } = await load('pages/tools/installer.tsx');
  for (const kind of ['pending manual', 'installer ahead', 'installer behind']) await t.test(kind, async t => {
    const manual = kind === 'pending manual';
    const gateway = Date.now() + (manual ? 30000 : kind.endsWith('ahead') ? 120000 : -600000);
    const row = { key_id: 'active', client: 'claude-code', status: 'ok', capability: 'model:code' };
    const recent = [{ ...row, request_id: 'initial', time: new Date(gateway).toISOString(), status: manual ? 'pending' : 'ok' }];
    const onSuccess = t.mock.fn();
    const ui = await mount(t, null, { api: () => json({ recent }) });
    const timers = new Map();
    ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
    ui.win.clearTimeout = ms => timers.delete(ms);
    await ui.render(h(Verification, { client: 'claude', model: 'code', models: [{ id: 'code' }], keyId: manual ? 'active' : undefined, observeOnly: !manual, active: true, onSuccess }));
    assert.equal(onSuccess.mock.callCount(), 0);
    if (manual) {
      recent[0].status = 'ok';
      await act(timers.get(4000));
      assert.equal(onSuccess.mock.callCount(), 0);
      assert.match(ui.el.textContent, /Current setup untested/);
      await ui.click('Check a new request');
    }
    recent.unshift({ ...row, request_id: 'fresh', time: new Date(gateway + 3000).toISOString() });
    await act(timers.get(4000));
    assert.equal(onSuccess.mock.callCount(), 1);
    assert.ok(ui.el.tags('a').some(n => n.getAttribute('href')?.includes('record=fresh')));
  });
});

test('one-line setup starts with the code field and keeps server commands in closed help', async t => {
  const { default: Setup } = await load('pages/setup.tsx');
  const ui = await mount(t, h(Setup));
  const first = ui.find('form').tags('input')[0];
  assert.equal(first.name ?? first.getAttribute('name'), 'token');
  const help = ui.el.by('data-testid', 'setup-command-help');
  assert.ok(help);
  assert.equal(help.tagName, 'DETAILS');
  assert.equal(help.getAttribute('open'), null);
  assert.match(help.textContent, /docker exec tollarch tollarch-server setup-token/);
});

test('after setup the success page goes straight to Add provider without repeating the guide', async t => {
  const { default: Setup } = await load('pages/setup.tsx');
  const ui = await mount(t, h(Setup), { api: path => path === '/setup' ? json({ backup_available: false }) : json({}, 404) });
  const form = ui.find('form');
  form.querySelectorAll = () => [];
  for (const [name, value] of [['token', 'setup-code'], ['email', 'alice@example.test'], ['password', 'long-enough-pass'], ['publicURL', 'https://gateway.test']]) {
    const input = form.tags('input').find(n => (n.name ?? n.getAttribute('name')) === name);
    assert.ok(input, name);
    input.value = value;
  }
  await form.emit('submit');
  await act(async () => new Promise(done => setTimeout(done, 20)));
  assert.equal(ui.el.by('data-testid', 'setup-page').getAttribute('data-state'), 'success', ui.el.textContent + ' ' + JSON.stringify(ui.calls.map(c => [c.url, c.method])));
  assert.match(ui.el.textContent, /You're signed in as the first administrator\./);
  assert.equal(ui.el.by('data-testid', 'startup-steps'), undefined);
  const next = ui.el.all(n => n.tagName === 'A' && n.getAttribute('href') === '/vendors?add=1');
  assert.equal(next.length, 1);
  assert.equal(next[0].textContent, 'Add provider');
  assert.ok(ui.doc.activeElement === next[0]);
});

test('after setup the backup branch still goes straight to Add provider without repeating the guide', async t => {
  const { default: Setup } = await load('pages/setup.tsx');
  const ui = await mount(t, h(Setup), { api: path => path === '/setup' ? json({ backup_available: true }) : json({}, 404) });
  const form = ui.find('form');
  form.querySelectorAll = () => [];
  for (const [name, value] of [['token', 'setup-code'], ['email', 'alice2@example.test'], ['password', 'long-enough-pass'], ['publicURL', 'https://gateway.test']]) {
    const input = form.tags('input').find(n => (n.name ?? n.getAttribute('name')) === name);
    assert.ok(input, name);
    input.value = value;
  }
  await form.emit('submit');
  await act(async () => new Promise(done => setTimeout(done, 20)));
  assert.equal(ui.el.by('data-testid', 'setup-page').getAttribute('data-state'), 'success');
  assert.match(ui.el.textContent, /Download the credential encryption key before leaving this page/);
  assert.match(ui.el.textContent, /Download key backup/);
  assert.equal(ui.el.by('data-testid', 'startup-steps'), undefined);
  const backupLink = ui.el.all(n => n.tagName === 'A' && n.getAttribute('href') === '/vendors?add=1');
  assert.equal(backupLink.length, 1);
  assert.equal(backupLink[0].textContent, 'Add provider');
  assert.ok(ui.doc.activeElement === ui.el.by('id', 'backup'), 'focus the one-time backup first');
});
