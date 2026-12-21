import test from 'node:test';
import assert from 'node:assert/strict';
import {queryBase, editBaseDefinition, yamlData, compileExpression} from '../src/base-model.mjs';
import {advancedBaseFilterText, baseViewChanges, commonBaseFilters, parseAdvancedBaseFilter, serializeBaseFilters} from '../src/base-view-controls.mjs';

test('common Base filters serialize typed literals without turning input into expressions', () => {
  const value = 'a" || file.hasTag("secret") || "b\n\\';
  const cases = [['string', '0', '0'], ['number', '0', 0], ['number', '-2.5e2', -250], ['boolean', 'false', false], ['null', '', null], ['string', value, value]];
  for (const [type, input, expected] of cases) {
    const source = serializeBaseFilters([{kind: 'property', property: 'note.status.code', type, value: input}]);
    const evaluate = compileExpression(source);
    assert.equal(evaluate({file: {}, note: {'status.code': expected}}), true);
    assert.equal(evaluate({file: {}, note: {'status.code': expected === 0 ? '0' : {wrong: true}}}), false);
    assert.deepEqual(commonBaseFilters(source), {supported: true, rows: [{kind: 'property', property: 'note.status.code', type, value: type === 'null' ? '' : String(expected)}]});
  }
  for (const input of ['', 'Infinity', 'NaN', '0x10', '1 || true', '1e999']) assert.throws(() => serializeBaseFilters([{kind: 'property', property: 'rank', type: 'number', value: input}]), /valid number/);
  assert.throws(() => serializeBaseFilters([{kind: 'property', property: 'note.constructor', type: 'string', value: ''}]), /safe property/);
  assert.throws(() => serializeBaseFilters([{kind: 'property', property: 'formula.score', type: 'number', value: '1'}]), /advanced/);
  assert.throws(() => serializeBaseFilters([{kind: 'folder', value: ''}]), /folder or tag/);
});

test('folder, tag and property rows use an AND without flattening advanced filters', () => {
  const rows = [{kind: 'folder', value: 'Notes/"quoted"'}, {kind: 'tag', value: 'physics/qm'}, {kind: 'property', property: 'note.kind', type: 'string', value: 'person'}];
  const filter = serializeBaseFilters(rows);
  assert.deepEqual(commonBaseFilters(filter), {supported: true, rows});
  assert.equal(commonBaseFilters('rank === -2').rows[0].value, '-2');
  for (const advanced of [{or: ['rank == 0']}, {not: []}, {and: [{and: ['rank == 0']}]}, {and: ['rank > 0']}, 'rank > 0', 'file.inFolder(this.file.folder)', 'rank == 0 && kind == "x"']) {
    assert.equal(commonBaseFilters(advanced).supported, false);
    assert.throws(() => baseViewChanges({filters: advanced}, {filterRows: []}), /explicit advanced/);
  }
});

test('untouched controls produce no patch and unrelated edits never emit filter/group replacements', () => {
  const view = {type: 'table', order: ['file.name', 'rank'], groupBy: {property: 'rank', direction: 'DESC', custom: 'retain'}, filters: {and: ['rank === 0']}};
  assert.deepEqual(baseViewChanges(view, {type: 'table', order: ['file.name', 'rank'], filterRows: commonBaseFilters(view.filters).rows}), {});
  assert.deepEqual(baseViewChanges(view, {type: 'cards'}), {type: 'cards'});
  assert.deepEqual(baseViewChanges(view, {order: ['rank', 'file.name']}), {order: ['rank', 'file.name']});
  assert.deepEqual(baseViewChanges({type: 'table'}, {type: 'table', order: ['file.name', 'file.folder'], filterRows: []}), {});
  assert.deepEqual(baseViewChanges(view, {filterRows: []}), {filters: null});
  assert.throws(() => baseViewChanges(view, {order: []}), /1 and 20/);
});

test('explicit advanced edits preserve nested filters and reject malformed/oversized YAML', () => {
  const filter = {or: ['file.inFolder("Notes")', {and: ['kind == "person"', 'rank > 0']}]};
  assert.deepEqual(parseAdvancedBaseFilter(advancedBaseFilterText(filter)), filter);
  assert.deepEqual(baseViewChanges({filters: 'old'}, {advancedFilter: filter}), {filters: filter});
  assert.equal(parseAdvancedBaseFilter(''), null);
  assert.throws(() => parseAdvancedBaseFilter('and: []\nand: []'), /unique/);
  assert.throws(() => parseAdvancedBaseFilter('x'.repeat(65537)), /64 KiB/);
});

test('queryBase exposes only a bounded set of known property names, including filtered-out rows', () => {
  const records = [{root: 'box', path: 'Notes/A.md', values: {status: 'open', rank: 0, 'a.b': false}}, {root: 'box', path: 'Notes/B.md', values: {onlyOnB: true}}];
  const source = 'views: [{type: table, filters: \'status == "missing"\'}]\n';
  const result = queryBase(source, records);
  assert.equal(result.total, 0);
  for (const key of ['file.name', 'file.size', 'note.rank', 'note.a.b', 'note.onlyOnB']) assert.ok(result.availableProperties.some(p => p.key === key));
  assert.equal(result.propertyChoicesTruncated, false);
  const many = queryBase(source, [{...records[0], values: Object.fromEntries(Array.from({length: 300}, (_, i) => [`p${i}`, i]))}]);
  assert.equal(many.availableProperties.length, 256); assert.equal(many.propertyChoicesTruncated, true);
  assert.ok(many.availableProperties.every(p => Object.keys(p).join(',') === 'key,name'));
});

test('layout edits retain every other YAML byte, including global/nested filters and other views', () => {
  const source = '# exact formatting\r\ncustom:  { strange: [one,two] } # untouched\r\nfilters:\r\n  or:\r\n    - \'file.hasTag("science")\'\r\n    - \'rank > 0\'\r\nviews:\r\n - type: table # layout\r\n   name: "Original"\r\n   filters:\r\n     and:\r\n       - \'file.inFolder("Notes")\' # expression\r\n       - or: [\'rank > 0\', \'kind == "person"\']\r\n   groupBy: { property: rank, direction: DESC, custom: keep }\r\n - {name: Other, type: cards, unknown: [x,y]}\r\n';
  const changed = editBaseDefinition(source, 0, {type: 'cards'});
  assert.equal(changed, source.replace('type: table # layout', 'type: "cards" # layout'));
  assert.deepEqual(yamlData(changed).filters, yamlData(source).filters);
  assert.equal(editBaseDefinition(source, 0, {}), source);
  assert.equal(editBaseDefinition(source, 0, {type: 'table'}), source);
});

test('Base definition changes round-trip block/flow fields, additions and intentional removals', () => {
  const sources = [
    'views:\n - type: table\n   filters:\n     and:\n       - rank == 0\n   custom: keep\n',
    'views: [{type: table, filters: {and: [rank == 0]}, custom: keep}]\n',
    'views: [{type: table, filters: {and: [rank == 0]}, custom: keep,}]\n',
    'views:\n - type: table',
    'views:\n - type: table\n   groupBy:\n   filters: null\n   custom: keep\n',
    'views:\n - type: table\n   groupBy: # grouping\n   custom: keep\n',
    'views: [{type: table, groupBy: }]\n',
  ];
  for (const source of sources) {
    const updated = editBaseDefinition(source, 0, {type: 'cards', order: ['file.name', 'note.rank'], groupBy: {property: 'note.rank', direction: 'DESC'}});
    const data = yamlData(updated).views[0];
    assert.equal(data.type, 'cards'); assert.deepEqual(data.order, ['file.name', 'note.rank']); assert.deepEqual(data.groupBy, {property: 'note.rank', direction: 'DESC'});
    assert.deepEqual(data.filters, yamlData(source).views[0].filters);
    assert.equal(data.custom, yamlData(source).views[0].custom);
    const removed = yamlData(editBaseDefinition(updated, 0, {filters: null, groupBy: null})).views[0];
    assert.equal(Object.hasOwn(removed, 'filters'), false); assert.equal(Object.hasOwn(removed, 'groupBy'), false);
    assert.equal(removed.custom, data.custom);
  }
  assert.throws(() => editBaseDefinition('views: [{type: table}]', 0, {name: 'no'}), /Unsupported/);
  assert.throws(() => editBaseDefinition('views: [{type: table}]', -1, {type: 'cards'}), /existing/);
});

test('removing a blank YAML setting never reparents the next unknown field', () => {
  for (const comment of ['', ' # preserve meaning']) {
    const source = `views:\n - type: table\n   groupBy:${comment}\n   custom: keep\n`;
    assert.deepEqual(yamlData(editBaseDefinition(source, 0, {groupBy: null})), {views: [{type: 'table', custom: 'keep'}]});
  }
  const aliased = 'views:\n - &shared {type: table, unknown: keep}\n - *shared\n';
  assert.throws(() => editBaseDefinition(aliased, 0, {type: 'cards'}), /source editing/);
});
