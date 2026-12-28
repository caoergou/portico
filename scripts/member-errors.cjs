// A link to one error code: the page loads its data first, so the browser itself cannot scroll to the entry.
const test = require('node:test');
const assert = require('node:assert/strict');
const { act, h, load, mount } = require('./member-fixture.cjs');

async function reference(t, address) {
  const { default: Reference } = await load('pages/reference.tsx');
  const ui = await mount(t, null, { api: path => Response.json({
    '/portal/api/me': { public_url: 'https://gateway.test' }, '/portal/api/models': { models: [] },
  }[path]) });
  const seen = [];
  Object.getPrototypeOf(ui.el).scrollIntoView = function (options) { seen.push([this.getAttribute('id'), options]); };
  const go = async hash => act(async () => { ui.win.location.hash = hash; ui.win.dispatchEvent(new Event('hashchange')); });
  ui.win.location = new URL('https://gateway.test/api-reference' + address);
  await ui.render(h(Reference, { hash: '#member-api' + ui.win.location.search }));
  const marked = () => ui.el.all(n => n.getAttribute('aria-current') === 'true').map(n => n.textContent);
  return { ui, seen, go, marked };
}

test('a link to an error code scrolls to its entry and marks it', async t => {
  const { ui, seen, go, marked } = await reference(t, '#error-rate_limited');
  assert.deepEqual(seen, [['error-rate_limited', { block: 'center' }]]);
  assert.deepEqual(marked(), ['rate_limited']);
  assert.equal(document.activeElement.textContent, 'rate_limited', 'Tab goes on from the entry');
  assert.match(ui.el.textContent, /not_entitled/, 'the other codes stay on the page');
  await go('#error-not_entitled');
  assert.equal(seen.at(-1)[0], 'error-not_entitled');
  assert.deepEqual(marked(), ['not_entitled']);
  // A search keeps the page where the reader is.
  await ui.find('input').input('rate');
  assert.equal(seen.length, 2);
});

test('the address with ?code= does the same, and an unknown code changes nothing', async t => {
  const { seen, marked, go } = await reference(t, '?code=rate_limited');
  assert.deepEqual(marked(), ['rate_limited']);
  assert.equal(seen[0][0], 'error-rate_limited');
  for (const hash of ['#error-nothing', '#other', '#error-"]']) {
    await go(hash);
    assert.equal(seen.length, 1);
  }
});
