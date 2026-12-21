import test from 'node:test';
import assert from 'node:assert/strict';
import {interactiveBase} from '../renderer/base-view.js';
import {queryBase, editBaseDefinition} from '../src/base-model.mjs';

function element(tag) {
  const attributes = new Map(), listeners = new Map();
  return {tagName: tag.toUpperCase(), children: [], dataset: {}, className: '', value: '', textContent: '',
    get firstChild() {return this.children[0];},
    append(...children) {for (const child of children) {child.parentElement = this; this.children.push(child);}},
    replaceChildren(...children) {this.children = []; this.append(...children);},
    replaceWith(node) {const list = this.parentElement.children; list.splice(list.indexOf(this), 1, node); node.parentElement = this.parentElement;},
    setAttribute(name, value) {attributes.set(name, String(value));}, getAttribute(name) {return attributes.get(name) ?? null;}, removeAttribute(name) {attributes.delete(name);},
    matches(selector) {
      if (selector.includes(',')) return selector.split(',').some(s => this.matches(s));
      if (selector.startsWith('.')) return this.className.split(' ').includes(selector.slice(1));
      const match = /^(\w+)?(?:\[([\w-]+)=['"]?([^'"\]]+)['"]?\])?$/.exec(selector);
      return Boolean(match && (!match[1] || this.tagName === match[1].toUpperCase()) && (!match[2] || this.getAttribute(match[2]) === match[3]));
    },
    querySelectorAll(selector) {return this.children.flatMap(child => [...(child.matches(selector) ? [child] : []), ...child.querySelectorAll(selector)]);},
    querySelector(selector) {return this.querySelectorAll(selector)[0] || null;},
    closest(selector) {return this.matches(selector) ? this : this.parentElement?.closest(selector);},
    focus() {document.activeElement = this;}, setSelectionRange(start, end) {this.selectionStart = start; this.selectionEnd = end;},
    addEventListener(type, fn, options = {}) {
      if (!listeners.has(type)) listeners.set(type, []);
      const entry = {fn, ...options}; listeners.get(type).push(entry);
      options.signal?.addEventListener('abort', () => {listeners.set(type, listeners.get(type).filter(item => item !== entry));}, {once: true});
    },
    dispatchEvent(event) {
      event.preventDefault ||= function () {this.defaultPrevented = true;}; event.stopImmediatePropagation ||= function () {this.stopped = true;};
      const entries = [...(listeners.get(event.type) || [])];
      for (const entry of entries.filter(e => e.capture)) {entry.fn(event); if (event.stopped) return false;}
      this[`on${event.type}`]?.(event);
      for (const entry of entries.filter(e => !e.capture)) {entry.fn(event); if (entry.once) listeners.set(event.type, listeners.get(event.type).filter(item => item !== entry)); if (event.stopped) break;}
      return !event.defaultPrevented;
    },
    showModal() {this.open = true;}, close() {this.open = false; this.dispatchEvent({type: 'close'});}, checkValidity() {return true;},
  };
}
const tick = () => new Promise(resolve => setImmediate(resolve));
const button = (root, label) => root.querySelectorAll('button').find(b => b.getAttribute('aria-label') === label);
const choice = (root, name) => root.querySelectorAll('.choice-select').find(n => n.querySelector('input').name === name);

function fixture(t, {text = 'views: [{name: Table, type: table}, {name: Cards, type: cards}]', records = [], readOnly = false, query: overrideQuery} = {}) {
  const previous = {document: globalThis.document, FormData: globalThis.FormData};
  const dialog = element('dialog'), calls = [], writes = [], opens = [];
  globalThis.document = {createElement: element, activeElement: element('body'), querySelector: selector => selector === '#action-dialog' ? dialog : null};
  globalThis.FormData = class extends Array {
    constructor(form) {super(...form.querySelectorAll('input,textarea').filter(n => n.name && !n.disabled && (n.type !== 'checkbox' || n.checked)).map(n => [n.name, n.value]));}
  };
  let live = true;
  const dom = interactiveBase({query: async options => {calls.push(options); return overrideQuery ? overrideQuery(options) : queryBase(text, records, options);}, open: (...args) => opens.push(args), active: () => live, configure: readOnly ? null : async (index, changes) => {writes.push({index, changes}); text = editBaseDefinition(text, index, changes);}});
  t.after(() => {live = false; for (const [key, value] of Object.entries(previous)) if (value === undefined) delete globalThis[key]; else globalThis[key] = value;});
  return {dom, dialog, calls, writes, opens, text: () => text};
}

test('saved Base tabs support clicks, keyboard selection, and read-only note navigation', async t => {
  const f = fixture(t, {readOnly: true, records: [{root: 'box', path: 'Notes/A.md', values: {rank: 0}}]}); await tick();
  assert.equal(f.dom.querySelectorAll('.base-view-tab').length, 2);
  assert.equal(f.dom.querySelector('.base-view-tabs').getAttribute('role'), 'tablist');
  assert.equal(button(f.dom, 'Configure Base view'), undefined);
  assert.equal(f.dom.querySelector('.base-edit-state').textContent, 'Read-only Base');
  const tabs = f.dom.querySelectorAll('.base-view-tab'); await tabs[1].onclick();
  assert.equal(f.calls.at(-1).viewIndex, 1); assert.equal(f.calls.at(-1).offset, 0); assert.equal(f.calls.at(-1).sort, undefined);
  assert.equal(document.activeElement.textContent, 'Cards');
  const selected = f.dom.querySelectorAll('.base-view-tab')[1]; selected.onkeydown({key: 'Home', preventDefault() {}}); await tick();
  assert.equal(f.calls.at(-1).viewIndex, 0);
  const note = f.dom.querySelectorAll('.base-link').find(n => n.dataset.tooltip === 'box/Notes/A.md'); note.onclick({metaKey: true, preventDefault() {}});
  assert.deepEqual(f.opens[0], ['Notes/A.md', 'box', {newTab: true, background: false}]); assert.equal(f.writes.length, 0);
});

test('layout-only dialog edits submit only layout and retain unsupported nested/global filters exactly', async t => {
  const text = '# preserve\nfilters: { or: [\'rank > 0\', \'kind == "person"\'] }\nviews:\n - name: Notes\n   type: table # style\n   groupBy: {property: rank, direction: DESC, unknown: keep}\n   filters:\n     and:\n       - or: [\'rank > 0\', \'kind == "person"\']\n';
  const f = fixture(t, {text}); await tick();
  const saving = button(f.dom, 'Configure Base view').onclick(); await tick();
  assert.equal(f.dialog.open, true); assert.equal(f.dialog.querySelector('.base-filter-source').readOnly, true);
  assert.equal(button(f.dialog, 'Add view filter'), undefined);
  choice(f.dialog, 'layout').setValue('cards'); f.dialog.querySelector('form').dispatchEvent({type: 'submit'}); await saving;
  assert.deepEqual(f.writes, [{index: 0, changes: {type: 'cards'}}]);
  assert.equal(f.text(), text.replace('type: table # style', 'type: "cards" # style'));
});

test('unchanged dialog does not call configure, and invalid common rows remain open without writes', async t => {
  const f = fixture(t); await tick();
  let saving = button(f.dom, 'Configure Base view').onclick(); await tick();
  f.dialog.querySelector('form').dispatchEvent({type: 'submit'}); await saving; assert.equal(f.writes.length, 0);
  saving = button(f.dom, 'Configure Base view').onclick(); await tick(); button(f.dialog, 'Add view filter').onclick();
  f.dialog.querySelector('form').dispatchEvent({type: 'submit'});
  assert.equal(f.dialog.open, true); assert.equal(f.writes.length, 0); assert.match(f.dialog.querySelector('.form-error').textContent, /folder or tag/);
  const value = f.dialog.querySelector('.base-filter-value'); value.value = 'Notes/"x"'; value.oninput();
  f.dialog.querySelector('form').dispatchEvent({type: 'submit'}); await saving;
  assert.deepEqual(f.writes, [{index: 0, changes: {filters: 'file.inFolder("Notes/\\"x\\"")'}}]);
});

test('view query failure retains the last honest saved tab and retry controls', async t => {
  const source = 'views: [{name: Good, type: table}, {name: Unknown, type: map}]';
  const f = fixture(t, {query: options => queryBase(source, [], options)}); await tick();
  await f.dom.querySelectorAll('.base-view-tab')[1].onclick();
  assert.match(f.dom.querySelector('.base-error').textContent, /not supported/);
  assert.equal(f.dom.querySelectorAll('.base-view-tab')[0].getAttribute('aria-selected'), 'true');
  await button(f.dom, 'Refresh known catalog').onclick(); assert.equal(f.calls.at(-1).viewIndex, 0);
  assert.equal(f.dom.querySelector('.base-error'), null);
});

test('column reorder and grouping pickers preserve unedited descending/custom grouping fields', async t => {
  const text = 'views: [{type: table, order: [file.name, note.rank], groupBy: {property: note.rank, direction: DESC, custom: keep}, filters: {or: [\'rank > 0\']}}]';
  const f = fixture(t, {text}); await tick();
  const saving = button(f.dom, 'Configure Base view').onclick(); await tick();
  button(f.dialog, 'Move note.rank up').onclick();
  const group = choice(f.dialog, 'group'); group.setValue('file.folder'); group.dispatchEvent({type: 'change'});
  f.dialog.querySelector('form').dispatchEvent({type: 'submit'}); await saving;
  assert.deepEqual(f.writes, [{index: 0, changes: {order: ['note.rank', 'file.name'], groupBy: {property: 'file.folder', direction: 'DESC', custom: 'keep'}}}]);
});

test('property filter type picker changes text zero to numeric zero without widening equality', async t => {
  const f = fixture(t, {text: 'views: [{type: table, filters: \'rank == "0"\'}]', records: [{root: 'box', path: 'Text.md', values: {rank: '0'}}, {root: 'box', path: 'Number.md', values: {rank: 0}}]}); await tick();
  const saving = button(f.dom, 'Configure Base view').onclick(); await tick();
  const type = choice(f.dialog, 'filter-type-0'); assert.equal(type.querySelector('input').value, 'string'); type.setValue('number'); type.dispatchEvent({type: 'change'});
  f.dialog.querySelector('form').dispatchEvent({type: 'submit'}); await saving;
  assert.deepEqual(f.writes, [{index: 0, changes: {filters: 'note["rank"] == 0'}}]);
  assert.ok(f.dom.querySelectorAll('.base-link').some(n => n.dataset.tooltip === 'box/Number.md'));
  assert.ok(!f.dom.querySelectorAll('.base-link').some(n => n.dataset.tooltip === 'box/Text.md'));
});

test('advanced view filter replacement requires explicit opt-in and never changes global filters', async t => {
  const text = 'filters: \'file.hasTag("physics")\'\nviews: [{type: table, filters: {or: [\'rank > 0\']}}]\n';
  const f = fixture(t, {text}); await tick();
  const saving = button(f.dom, 'Configure Base view').onclick(); await tick();
  const advanced = f.dialog.querySelector('.base-filter-source'); advanced.value = 'file.inFolder("Notes")\n';
  const toggle = f.dialog.querySelectorAll('input').find(n => n.name === 'edit-advanced-filter'); toggle.checked = true; toggle.onchange();
  assert.equal(advanced.readOnly, false); assert.equal(f.dialog.querySelector('.base-common-filters').hidden, true);
  f.dialog.querySelector('form').dispatchEvent({type: 'submit'}); await saving;
  assert.deepEqual(f.writes, [{index: 0, changes: {filters: 'file.inFolder("Notes")'}}]);
  assert.ok(f.text().startsWith('filters: \'file.hasTag("physics")\'\n'));
});
