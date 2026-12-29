// Isolate browser credentials and preferences for each mounted page.
const assert = require('node:assert/strict');
const { act, h, load, mount: renderPage, markup } = require('./portal-react.cjs');

async function mount(t, child, { api, prefs = {}, dark = false } = {}) {
  const { ThemeProvider } = await load('lib/theme.tsx');
  const { setPortalKey } = await load('lib/portal.ts');
  const { dropHandedKey } = await load('lib/key-handoff.ts');
  const calls = [], writes = [], copies = [];
  const storage = { getItem: key => prefs[key], setItem(key, value) { writes.push([key, value]); prefs[key] = value; }, removeItem(key) { delete prefs[key]; } };
  const globals = {
    localStorage: storage, sessionStorage: storage,
    navigator: { userAgent: 'Browser', languages: ['en-US'], clipboard: { writeText: async value => copies.push(value) } },
    requestAnimationFrame: fn => setImmediate(fn),
  };
  const original = Object.getOwnPropertyDescriptors(globalThis);
  for (const [key, value] of Object.entries(globals)) Object.defineProperty(globalThis, key, { configurable: true, value });
  t.after(() => {
    setPortalKey('');
    dropHandedKey();
    for (const key of Object.keys(globals)) {
      if (original[key]) Object.defineProperty(globalThis, key, original[key]);
      else delete globalThis[key];
    }
  });
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    const { method, headers, body } = options;
    calls.push({ url, method, headers: Object.fromEntries(new Headers(headers)), body, credentials: options.credentials });
    const { origin, pathname, search } = new URL(url, window.location);
    assert.equal(origin, window.location.origin);
    return api(pathname + search, options);
  });
  const el = await renderPage(t, () => null);
  Object.assign(window, {
    matchMedia: () => Object.assign(new EventTarget(), { matches: dark }),
    localStorage: storage, sessionStorage: storage,
  });
  const render = node => el.render(ThemeProvider, { children: node });
  await render(child);
  function find(tag, match = () => true) {
    const target = el.tags(tag).find(match);
    assert.ok(target, tag + ' not found in ' + el.textContent);
    return target;
  }
  const emit = (target, type = 'click') => target.emit(type);
  const click = text => find('button', n => n.textContent === text || n.getAttribute('aria-label') === text).click();
  return { el, win: window, doc: document, calls, writes, copies, prefs, find, click, emit, render };
}

// Dropdowns render as plain option buttons here (see portal-react.cjs).
const options = (ui, label) => ui.el.by('aria-label', label).parentNode.all(n => n.getAttribute('role') === 'option');
const choose = (ui, label, value) => options(ui, label).find(n => n.getAttribute('data-option') === value).click();

// A filter is a chip with a menu below it, which opens only on a page that is `openable`.
const chip = (ui, id) => ui.find('button', n => n.getAttribute('data-filter') === id);
/** Opens the menu of a filter, or closes it, and returns its entries. */
async function filterMenu(ui, id) {
  await chip(ui, id).click();
  return document.body.all(n => n.getAttribute('role') === 'option');
}
async function pickFilter(ui, id, value) {
  if (!value) return ui.find('button', n => n.getAttribute('data-remove') === id).click();
  await (await filterMenu(ui, id)).find(n => n.getAttribute('data-value') === value).click();
}

/** Lets a dialog open here. */
function openable(t) {
  const Host = document.body.constructor;
  const types = { Node: class {}, NodeFilter: {}, ResizeObserver: class { observe() {} unobserve() {} disconnect() {} }, MutationObserver: class { observe() {} disconnect() {} } };
  const methods = {
    offsetParent: { then() {} }, // its place on the screen, which never comes here
    contains(node) { for (; node; node = node.parentNode) if (node === this) return true; return false; },
    remove() { this.parentNode?.removeChild(this); },
    insertAdjacentElement(_, node) { this.appendChild(node); },
  };
  Object.assign(document, { getElementById: () => null, querySelectorAll: () => [], createTreeWalker: () => ({ nextNode: () => false }), getElementsByTagName: () => [new Host('head')] });
  Object.assign(window, types, { getComputedStyle });
  Object.assign(globalThis, types);
  Object.assign(Host.prototype, methods);
  document.body.querySelectorAll = () => [];
  t.after(() => {
    for (const key of Object.keys(types)) delete globalThis[key];
    for (const key of Object.keys(methods)) delete Host.prototype[key];
  });
}

module.exports = { openable, act, choose, filterMenu, h, load, markup, mount, options, pickFilter };
