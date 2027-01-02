// Run the real TSX pages and hooks on Node 22 using the web build's dependencies.
const { before, after } = require('node:test')
const assert = require('node:assert/strict')
const { resolve } = require('node:path')
const webRoot = resolve(__dirname, '../web')
const web = require('node:module').createRequire(resolve(webRoot, 'package.json'))
const { act, createElement: h } = web('react')
const { renderToStaticMarkup } = web('react-dom/server')

// Tests look for the English texts, also on a computer with another language.
Object.defineProperty(navigator, 'languages', { configurable: true, value: ['en-US'] })

// Menus, dropdowns and panels open in a portal that needs real layout. These pages
// get plain buttons here, always present, with the same props and callbacks.
const plainControls = {
  popover: `import { cloneElement, createContext, createElement as h, useContext, useEffect } from 'react'
    const Picker = createContext(null)
    export const Popover = ({ open, onOpenChange, children }) =>
      h(Picker.Provider, { value: { open, onOpenChange } }, children)
    export const PopoverAnchor = ({ children }) => children
    export const PopoverTrigger = ({ children }) => {
      // There is no click outside that closes a list here, so the trigger only opens it.
      const { onOpenChange } = useContext(Picker)
      return cloneElement(children, { onClick: () => { if (!children.props.disabled) onOpenChange(true) } })
    }
    const OpenContent = ({ children, onEscapeKeyDown, onCloseAutoFocus, onKeyDownCapture }) => {
      useEffect(() => () => onCloseAutoFocus?.(new Event('close', { cancelable: true })), [])
      return h('div', { onKeyDownCapture, onKeyDown: e => { if (e.key === 'Escape') onEscapeKeyDown?.(e) } }, children)
    }
    export const PopoverContent = (props) => useContext(Picker).open ? h(OpenContent, props) : null`,
  // Model panels use a portal with a focus trap. Run the page's real close
  // handlers at dismissal and unmount, without simulating browser layout.
  'model-sheet': `import { cloneElement, createContext, createElement as h, useContext, useEffect } from 'react'
    const Dismiss = createContext(null)
    const pass = ({ children }) => children
    export const SheetHeader = pass, SheetTitle = pass, SheetDescription = pass
    export const Sheet = ({ open, onOpenChange, children }) =>
      open ? h(Dismiss.Provider, { value: onOpenChange }, children) : null
    export const SheetClose = ({ children }) => {
      const change = useContext(Dismiss)
      return cloneElement(children, { onClick: () => change(false) })
    }
    export const SheetContent = ({ children, onCloseAutoFocus }) => {
      useEffect(() => () => onCloseAutoFocus?.(new Event('close', { cancelable: true })), [])
      return h('div', { role: 'dialog' }, children)
    }`,
  'dropdown-menu': `import { createElement as h } from 'react'
    const pass = ({ children }) => children
    export const DropdownMenu = pass, DropdownMenuTrigger = pass, DropdownMenuContent = pass
    export const DropdownMenuSeparator = () => null, DropdownMenuLabel = () => null
    export const DropdownMenuItem = ({ onSelect, children, variant, className, ...rest }) =>
      h('button', { type: 'button', role: 'menuitem', ...rest, onClick: onSelect }, children)`,
  select: `import { createContext, createElement as h, useContext } from 'react'
    const Choice = createContext({})
    const pass = ({ children }) => children
    export const Select = ({ value, onValueChange, disabled, children }) =>
      h(Choice.Provider, { value: { value, onValueChange, disabled } }, h('div', { 'data-select': '' }, children))
    export const SelectTrigger = ({ children, prefix, className, ...rest }) => h('span', rest, children)
    export const SelectValue = ({ placeholder }) => useContext(Choice).value || placeholder || null
    export const SelectContent = pass
    export const SelectItem = ({ value, disabled, children }) => {
      const choice = useContext(Choice)
      return h('button', { type: 'button', role: 'option', disabled: disabled || choice.disabled,
        'data-option': value, 'aria-selected': choice.value === value, onClick: () => choice.onValueChange(value) }, children)
    }`,
  'trigger-dialog': `import { cloneElement, createContext, createElement as h, useContext } from 'react'
    const State = createContext(null)
    const pass = ({ children }) => children
    export const Dialog = ({ open, onOpenChange, children }) => h(State.Provider, { value: { open, onOpenChange } }, children)
    export const DialogTrigger = ({ children }) => {
      const { onOpenChange } = useContext(State)
      return cloneElement(children, { onClick: () => onOpenChange(true) })
    }
    export const DialogContent = ({ children }) => useContext(State).open
      ? h('div', { 'data-slot': 'dialog-content' }, children) : null
    export const DialogHeader = pass, DialogFooter = pass, DialogTitle = pass, DialogDescription = pass`,
  dialog: `import { createElement as h } from 'react'
    const pass = ({ children }) => children
    export const Dialog = ({ open, children }) => open ? h('div', { 'data-dialog': '' }, children) : null
    export const DialogContent = pass, DialogHeader = pass, DialogFooter = pass, DialogTitle = pass, DialogDescription = pass`,
  sheet: `import { cloneElement, createContext, createElement as h, useContext } from 'react'
    const Close = createContext(() => {})
    const pass = ({ children }) => children
    export const Sheet = ({ open, onOpenChange, children }) => open
      ? h(Close.Provider, { value: () => onOpenChange(false) }, h('div', { 'data-sheet': '' }, children)) : null
    export const SheetContent = pass, SheetHeader = pass, SheetTitle = pass, SheetDescription = pass
    export const SheetClose = ({ children }) => cloneElement(children, { onClick: useContext(Close) })`,
}
const memberPages = /\/src\/pages\/people\/(group|panel|member)/
const dialogPages = /\/src\/pages\/(people\/(group|panel|member|access|actions)|settings\/(leave|editor))/
const accountMenu = /\/src\/App\.tsx$/
const plainPages = { popover: /\/src\/(components\/group-tag-picker|pages\/models\/provider-model-combobox)\.tsx$/, dialog: dialogPages, sheet: memberPages } // other pages open theirs with a trigger
const menuPages = /\/src\/pages\/(models|tools|cli|reference|keys|people\/(group|panel|member))/
const plainControl = {
  name: 'plain-controls', enforce: 'pre',
  resolveId(source, importer) {
    if (source.endsWith('/components/ui/sheet') && importer?.endsWith('/src/pages/models.tsx')) return '\0plain:model-sheet'
    if (source.endsWith('/components/ui/dialog') && importer?.endsWith('/src/pages/vendors/detail.tsx')) return '\0plain:trigger-dialog'
    const name = source.split('/components/ui/')[1]
    if (Object.hasOwn(plainControls, name ?? '') && ((plainPages[name] ?? menuPages).test(importer ?? '') || name === 'dropdown-menu' && accountMenu.test(importer ?? ''))) return '\0plain:' + name
  },
  load: id => id.startsWith('\0plain:') ? plainControls[id.slice(7)] : undefined,
}

let server, I18nProvider
const load = name => server.ssrLoadModule('/src/' + name)

before(async () => {
  const { createServer } = await import(web.resolve('vite'))
  server = await createServer({
    root: webRoot, configFile: false, plugins: [plainControl], resolve: { alias: { '@': resolve(webRoot, 'src') } },
    server: { middlewareMode: true, watch: null, hmr: false, ws: false },
    optimizeDeps: { noDiscovery: true, include: [] },
  })
  // Radix checks once, when it loads, whether there is a document.
  globalThis.window = { document: { createElement() {} } }
  try {
    await load('components/ui/popover.tsx')
  } finally {
    delete globalThis.window
  }
  ;({ I18nProvider } = await load('i18n/index.ts'))
})
after(async () => server?.close())

function markup(Component, props, locale = 'en') {
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  try {
    Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: { getItem: () => locale } })
    return renderToStaticMarkup(h(I18nProvider, null, h(Component, props)))
  } finally {
    if (previous) Object.defineProperty(globalThis, 'localStorage', previous)
    else delete globalThis.localStorage
  }
}

// Small host for React DOM. React installs its own event listeners, updates the
// controls and runs effects. This host only models nodes, attributes and inputs.
// Browser behavior such as native validation, arrow keys and layout needs a browser.
class Host extends EventTarget {
  static ELEMENT_NODE = 1
  static DOCUMENT_NODE = 9
  static DOCUMENT_FRAGMENT_NODE = 11
  children = []
  attrs = new Map()
  listeners = new Map()
  classList = { toggle() {} }
  style = { setProperty(name, value) { this[name] = value } }
  constructor(tag, type = 1) {
    super()
    this.typeNumber = type
    this.nodeName = this.tagName = tag.toUpperCase()
    this.ownerDocument = globalThis.document
  }
  // Radix reads the prototype getters when hiding siblings of an open dialog.
  get nodeType() { return this.typeNumber }
  get parentNode() { return this.parent ?? null }
  set parentNode(node) { this.parent = node }
  get parentElement() { return this.parentNode?.nodeType === 1 ? this.parentNode : null }
  get localName() { return this.tagName.toLowerCase() }
  get firstElementChild() { return this.children.find(n => n.nodeType === 1) ?? null }
  get nextElementSibling() {
    const siblings = this.parentNode?.children
    return siblings?.slice(siblings.indexOf(this) + 1).find(n => n.nodeType === 1) ?? null
  }
  getRootNode() { return this.ownerDocument ?? this }
  getElementsByTagName(name) { return this.tags(name) }
  get firstChild() { return this.children[0] ?? null }
  get lastChild() { return this.children.at(-1) ?? null }
  get options() { return this.children }
  get textContent() { return this.nodeValue ?? this.children.map(n => n.textContent).join('') }
  set textContent(text) {
    this.children = []
    if (text !== '') this.appendChild(document.createTextNode(text))
  }
  get isConnected() { return this === document.body || !!this.parentNode?.isConnected }
  get dataset() { return { requestId: this.attrs.get('data-request-id') } }
  get disabled() { return this.attrs.has('disabled') }
  get value() { return this._value ?? this.attrs.get('value') ?? '' }
  set value(text) { this._value = String(text) }
  get checked() { return !!this._checked }
  set checked(checked) { this._checked = checked }
  get type() { return this.attrs.get('type') ?? (this.tagName === 'INPUT' ? 'text' : '') }
  set type(type) { this.setAttribute('type', type) }
  focus() { if (!this.disabled) document.activeElement = this }
  contains(node) { return this.all(n => n === node).length > 0 }
  scrollTo({ top }) { this.scrollTop = top }
  scrollIntoView() {} // nothing is laid out here
  getBoundingClientRect() { return { top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0, x: 0, y: 0 } }
  getClientRects() { return [] } // nothing is laid out here
  appendChild(node) { this.insertBefore(node, null) }
  insertBefore(node, next) {
    node.parentNode?.removeChild(node)
    node.parentNode = this
    this.children.splice(next ? this.children.indexOf(next) : this.children.length, 0, node)
  }
  removeChild(node) {
    assert.equal(node.parentNode, this)
    this.children.splice(this.children.indexOf(node), 1)
    node.parentNode = null
  }
  setAttribute(k, v) { this.attrs.set(k, String(v)) }
  setAttributeNS(_ns, k, v) { this.setAttribute(k, v) }
  removeAttribute(k) { this.attrs.delete(k) }
  getAttribute(k) { return this.attrs.get(k) ?? null }
  addEventListener(type, listener, capture) {
    const key = type + !!capture
    this.listeners.set(key, [...this.listeners.get(key) ?? [], listener])
  }
  removeEventListener(type, listener, capture) {
    const key = type + !!capture
    this.listeners.set(key, this.listeners.get(key)?.filter(fn => fn !== listener))
  }
  dispatchEvent() { return true } // only the hidden native select of the shared select uses it
  async emit(type, fields) {
    const event = { type, target: this, preventDefault() { this.defaultPrevented = true }, ...fields }
    const chain = []
    for (let n = this; n; n = n.parentNode) chain.push(n)
    await act(async () => {
      for (const capture of [true, false]) {
        for (const node of capture ? chain.toReversed() : chain) {
          for (const fn of node.listeners.get(type + capture) ?? []) fn.call(node, event)
        }
      }
    })
    return event
  }
  input(text) {
    this._value = text
    return this.emit('input')
  }
  click() {
    assert.equal(this.disabled, false, 'control is disabled')
    if (this.type === 'checkbox') this._checked = !this.checked
    if (this.type === 'radio') this._checked = true
    return this.emit('click')
  }
  querySelectorAll(selector) {
    if (selector === '[data-request-id]') return this.all(n => n.attrs.has('data-request-id'))
    if (selector === 'header') return this.tags('header')
    if (selector === '[aria-live], [data-radix-aria-hidden-exclude]') {
      return this.all(n => n.attrs.has('aria-live') || n.attrs.has('data-radix-aria-hidden-exclude'))
    }
    if (selector === 'button[aria-haspopup=dialog]') return this.tags('button').filter(n => n.getAttribute('aria-haspopup') === 'dialog')
    if (selector === 'input[type="password"]') return this.tags('input').filter(n => n.type === 'password')
    const radio = selector.match(/^input\[name="([^"]+)"\]\[type="radio"\]$/)
    if (radio) return this.tags('input').filter(n => n.name === radio[1] && n.type === 'radio')
    throw new Error('Unsupported selector ' + selector)
  }
  matches(selector) {
    return selector === ':disabled' ? this.disabled : assert.fail('Unsupported selector ' + selector)
  }
  querySelector(selector) {
    if (selector === 'input' || selector === 'button') return this.tags(selector)[0] ?? null
    if (selector === 'input:not(:disabled)') return this.tags('input').find(n => !n.disabled && !n.closest('fieldset')?.disabled) ?? null
    const [, name, value] = selector.match(/^a?\[([\w-]+)="([^"]*)"\]$/) ?? assert.fail('Unsupported selector ' + selector)
    return this.by(name, value) ?? null
  }
  closest(selector) {
    if (selector === '[role="dialog"]' && this.getAttribute('role') === 'dialog') return this
    if (selector.toUpperCase().split(',').includes(this.tagName)) return this
    return this.parentNode?.closest(selector) ?? null
  }
  all(predicate) {
    return [...(predicate(this) ? [this] : []), ...this.children.flatMap(n => n.all(predicate))]
  }
  tags(tag) { return this.all(n => n.tagName === tag.toUpperCase()) }
  by(name, value) { return this.all(n => n.getAttribute(name) === value)[0] }
  button(text) {
    const found = this.tags('button').find(b => b.textContent.trim() === text)
    assert.ok(found, 'missing button ' + text)
    return found
  }
}

function network(t, handle) {
  const requests = []
  t.mock.method(globalThis, 'fetch', async (url, { method = 'GET', body, signal }) => {
    const { pathname: path, search, origin } = new URL(url)
    assert.equal(origin, 'https://portal.invalid')
    const request = { path, method, body: body && JSON.parse(body), signal, search }
    requests.push(request)
    const result = await handle(request)
    return result instanceof Response ? result : Response.json(result)
  })
  return requests
}

// When a comparison fails, Node prints both sides without a depth limit. Behind a
// node stand the page and all of React: that took 20 GB. Name the nodes instead.
const nodeName = n => n instanceof Host ? `<${n.tagName.toLowerCase()}> "${n.textContent.slice(0, 60)}"` : String(n)
for (const [name, same] of [['equal', true], ['strictEqual', true], ['notEqual', false], ['notStrictEqual', false]]) {
  const compare = assert[name]
  assert[name] = (actual, expected, message) => {
    if (![actual, expected].some(v => v instanceof Host)) return compare(actual, expected, message)
    if (Object.is(actual, expected) !== same) assert.fail(`${message ?? name}: ${nodeName(actual)}, expected ${nodeName(expected)}`)
  }
}

const failure = (status, id) => Response.json({ message: 'private detail' }, { status, headers: { 'X-Tollarch-Request-Id': id } })

/** Lets a delayed read start and answer. */
const settle = () => act(() => new Promise(done => setTimeout(done, 10)))

async function mount(t, Component, props = {}) {
  const doc = new Host('document', 9)
  const win = Object.assign(new EventTarget(), {
    matchMedia: () => new EventTarget(),
    document: doc, location: new URL('https://portal.invalid/'), setTimeout, clearTimeout, HTMLIFrameElement: class {},
  })
  // Radix Select mirrors its value into a native select, looks for its form and
  // keeps the closed list in a fragment.
  class HTMLSelectElement extends Host { get value() { return super.value } set value(text) { super.value = text } }
  class HTMLFormElement extends Host {}
  class DocumentFragment extends Host { constructor() { super('#fragment', 11) } }
  const getComputedStyle = () => ({ animationName: 'none', display: 'block' })
  class MutationObserver { observe() {} disconnect() {} }
  Object.assign(win, { HTMLSelectElement, HTMLFormElement, getComputedStyle, Node: Host, MutationObserver })
  const globals = { window: win, document: doc, IS_REACT_ACT_ENVIRONMENT: true, Element: Host, HTMLElement: Host, HTMLSelectElement, HTMLFormElement, DocumentFragment,
    Node: Host, getComputedStyle, MutationObserver }
  let root
  const previous = Object.getOwnPropertyDescriptors(globalThis)
  const original = globalThis.FormData
  Object.assign(globalThis, globals)
  globalThis.FormData = class extends original {
    constructor(form) {
      super()
      if (!form) return
      for (const field of form.all(n => ['SELECT', 'INPUT'].includes(n.tagName))) {
        const name = field.name || field.getAttribute('name')
        if (!name || field.disabled || (['checkbox', 'radio'].includes(field.type) && !field.checked)) continue
        const selected = field.options.find(n => n.selected)
        this.append(name, selected?.value ?? field.value)
      }
    }
  }
  t.after(async () => {
    if (root) await act(async () => root.unmount())
    globalThis.FormData = original
    for (const key of Object.keys(globals)) {
      if (previous[key]) Object.defineProperty(globalThis, key, previous[key])
      else delete globalThis[key]
    }
  })
  Object.assign(doc, {
    defaultView: win, oninput: null, body: new Host('body'), documentElement: new Host('html'),
    createElement: tag => new Host(tag), createElementNS: (_, tag) => new Host(tag),
    getElementById: id => doc.body.by('id', id) ?? null,
    createTextNode: text => Object.assign(new Host('#text', 3), { nodeValue: String(text) }),
  })
  const page = new Host('div')
  page.setAttribute('role', 'dialog')
  doc.body.appendChild(page)
  root = web('react-dom/client').createRoot(page)
  page.render = (View, next) => act(async () => root.render(h(I18nProvider, null, h(View, next))))
  await page.render(Component, props)
  return page
}

/** A browser history that starts at `path`. Back asks the page first, like the shell. */
function panelHistory(win, path) {
  const entries = [{ url: new URL(path, win.location), state: null }]
  win.location = entries[0].url
  win.history = {
    get state() { return entries.at(-1).state; },
    get length() { return entries.length; },
    pushState(state, _, url) { entries.push({ state, url: new URL(url, win.location) }); win.location = entries.at(-1).url; },
    replaceState(state, _, url) { entries.pop(); this.pushState(state, _, url); },
    back() {
      assert.ok(entries.length > 1)
      entries.pop()
      win.location = entries.at(-1).url
      if (win.dispatchEvent(new Event('tollarch:before-popstate', { cancelable: true }))) win.dispatchEvent(new Event('popstate'))
    },
  }
}

module.exports = { load, markup, mount, network, failure, settle, panelHistory, plainPages, act, h }
