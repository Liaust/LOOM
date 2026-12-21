import jsep from 'jsep';
import {parseDocument, stringify} from 'yaml';

export const baseFileProperties = ['file.name', 'file.folder', 'file.path', 'file.ext', 'file.tags', 'file.links', 'file.size', 'file.mtime'];
const denied = new Set(['__proto__', 'prototype', 'constructor']);
const equal = (a, b) => JSON.stringify(a) === JSON.stringify(b);
export const baseColumns = view => Array.isArray(view.order) && view.order.length ? [...view.order] : ['file.name', 'file.folder'];

function propertyName(node) {
  if (node?.type === 'Identifier' && !['file', 'note', 'this', 'formula', 'null'].includes(node.name) && !denied.has(node.name)) return `note.${node.name}`;
  if (node?.type !== 'MemberExpression' || node.object.type !== 'Identifier') return null;
  const key = node.computed ? node.property.type === 'Literal' && node.property.value : node.property.name;
  if (typeof key !== 'string' || !key || denied.has(key)) return null;
  if (node.object.name === 'note') return `note.${key}`;
  return node.object.name === 'file' && baseFileProperties.includes(`file.${key}`) ? `file.${key}` : null;
}
function literal(node) {
  if (node?.type === 'Literal' && (node.value === null || ['string', 'number', 'boolean'].includes(typeof node.value))) return {value: node.value};
  if (node?.type === 'UnaryExpression' && ['-', '+'].includes(node.operator) && node.argument.type === 'Literal' && typeof node.argument.value === 'number') return {value: node.operator === '-' ? -node.argument.value : node.argument.value};
  return null;
}
function commonRow(source) {
  if (typeof source !== 'string' || source.length > 4096) return null;
  let ast; try { ast = jsep(source); } catch { return null; }
  if (ast.type === 'CallExpression' && ast.arguments.length === 1 && ast.callee.type === 'MemberExpression' && !ast.callee.computed && ast.callee.object.type === 'Identifier' && ast.callee.object.name === 'file') {
    const value = literal(ast.arguments[0]), method = ast.callee.property.name;
    if (value && typeof value.value === 'string' && ['inFolder', 'hasTag'].includes(method)) return {kind: method === 'inFolder' ? 'folder' : 'tag', value: value.value};
  }
  if (ast.type !== 'BinaryExpression' || !['==', '==='].includes(ast.operator)) return null;
  const property = propertyName(ast.left), value = literal(ast.right);
  if (!property || !value || typeof value.value === 'number' && !Number.isFinite(value.value)) return null;
  return {kind: 'property', property, type: value.value === null ? 'null' : typeof value.value, value: value.value === null ? '' : String(value.value)};
}

// Deliberately do not flatten nested/OR/NOT expressions into editable rows.
export function commonBaseFilters(filter) {
  if (filter == null) return {supported: true, rows: []};
  const terms = typeof filter === 'string' ? [filter] : filter && !Array.isArray(filter) && Object.keys(filter).length === 1 && Array.isArray(filter.and) ? filter.and : null;
  if (!terms || terms.length > 100) return {supported: false, rows: []};
  const rows = terms.map(commonRow);
  return rows.every(Boolean) ? {supported: true, rows} : {supported: false, rows: []};
}
function typedLiteral(type, value) {
  if (type === 'null') return 'null';
  if (type === 'string') return JSON.stringify(String(value ?? ''));
  if (type === 'boolean' && ['true', 'false'].includes(String(value))) return String(value);
  if (type === 'number' && /^-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?$/.test(String(value)) && Number.isFinite(Number(value))) return JSON.stringify(Number(value));
  throw Error(`Enter a valid ${type} filter value.`);
}
export function serializeBaseFilters(rows) {
  if (!Array.isArray(rows) || rows.length > 100) throw Error('A Base supports at most 100 common filters.');
  const terms = rows.map(row => {
    let source;
    if (row.kind === 'folder' || row.kind === 'tag') {
      if (typeof row.value !== 'string' || !row.value.trim()) throw Error('Enter a folder or tag.');
      source = `file.${row.kind === 'folder' ? 'inFolder' : 'hasTag'}(${JSON.stringify(row.value)})`;
    } else if (row.kind === 'property') {
      const key = String(row.property || ''), name = key.replace(/^note\./, '');
      if (!key || key.length > 256 || denied.has(name)) throw Error('Choose a safe property.');
      const property = key.startsWith('file.') ? baseFileProperties.includes(key) && key : `note[${JSON.stringify(name)}]`;
      if (!property || key.startsWith('formula.')) throw Error('This property requires an advanced filter.');
      source = `${property} == ${typedLiteral(row.type, row.value)}`;
    } else throw Error('Choose a supported filter condition.');
    if (source.length > 4096) throw Error('Base filter exceeds its expression limit.');
    return source;
  });
  return terms.length === 0 ? null : terms.length === 1 ? terms[0] : {and: terms};
}
export function advancedBaseFilterText(filter) {
  return filter == null ? '' : stringify(filter, {lineWidth: 0});
}
export function parseAdvancedBaseFilter(text) {
  if (text.length > 65536) throw Error('Advanced filter exceeds its 64 KiB limit.');
  if (!text.trim()) return null;
  const doc = parseDocument(text, {uniqueKeys: true});
  if (doc.errors.length) throw Error(doc.errors[0].message);
  return doc.toJS({maxAliasCount: 32});
}
export function baseViewChanges(view, settings) {
  const changes = {};
  if (Object.hasOwn(settings, 'type') && settings.type !== view.type) {
    if (!['table', 'cards'].includes(settings.type)) throw Error('Choose Table or Cards.');
    changes.type = settings.type;
  }
  if (Object.hasOwn(settings, 'order') && !equal(settings.order, baseColumns(view))) {
    if (!Array.isArray(settings.order) || !settings.order.length || settings.order.length > 20 || settings.order.some(key => typeof key !== 'string' || !key)) throw Error('Choose between 1 and 20 columns.');
    changes.order = [...settings.order];
  }
  if (Object.hasOwn(settings, 'groupBy') && !equal(settings.groupBy, view.groupBy ?? null)) changes.groupBy = settings.groupBy;
  if (Object.hasOwn(settings, 'filterRows')) {
    const current = commonBaseFilters(view.filters);
    if (!current.supported) throw Error('This view requires an explicit advanced filter edit.');
    if (!equal(current.rows, settings.filterRows)) changes.filters = serializeBaseFilters(settings.filterRows);
  }
  if (Object.hasOwn(settings, 'advancedFilter') && !equal(settings.advancedFilter, view.filters ?? null)) changes.filters = settings.advancedFilter;
  return changes;
}
