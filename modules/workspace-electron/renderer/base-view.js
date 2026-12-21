import {selectControl} from './choice-controls.js';
import {form} from './dialogs.js';
import {bindNavigation} from './navigation-intent.js';
import {advancedBaseFilterText, baseColumns, baseViewChanges, commonBaseFilters, parseAdvancedBaseFilter} from '../src/base-view-controls.mjs';

const el = (tag, className, text) => {const n = document.createElement(tag); n.className = className || ''; if (text !== undefined) n.textContent = text; return n;};
const display = v => Array.isArray(v) ? v.join(', ') : v == null ? '' : typeof v === 'object' ? JSON.stringify(v) : String(v);
const icons = root => globalThis.lucide?.createIcons({root});
function iconButton(name, symbol, run, disabled = false) {
  const button = el('button', 'icon'); button.type = 'button'; button.append(el('i'));
  button.firstChild.dataset.lucide = symbol; button.setAttribute('aria-label', name); button.dataset.tooltip = name; button.disabled = disabled;
  button.onclick = run; return button;
}
function field(label, control) {
  const row = el('label', control.type === 'checkbox' ? 'form-field checkbox-field' : 'form-field', label); row.append(control); return row;
}
const choiceValue = control => control.querySelector('input').value;
let baseSequence = 0;

async function configureView(result, index) {
  const view = result.definition.views[index], content = el('div', 'base-configuration');
  const choices = new Map((result.availableProperties || []).map(p => [p.key, p.name]));
  for (const key of baseColumns(view)) if (!choices.has(key)) choices.set(key, key);
  const groupProperty = typeof view.groupBy === 'string' ? view.groupBy : view.groupBy?.property;
  if (groupProperty && !choices.has(groupProperty)) choices.set(groupProperty, groupProperty);
  const common = commonBaseFilters(view.filters), rows = common.rows.map(row => ({...row}));
  for (const row of rows) if (row.property && !choices.has(row.property)) choices.set(row.property, row.property);
  const properties = [...choices].map(([value, label]) => ({value, label}));
  const layout = selectControl({name: 'layout', label: 'Layout', value: view.type, items: [{value: 'table', label: 'Table'}, {value: 'cards', label: 'Cards'}]});
  content.append(field('Layout', layout));

  let order = baseColumns(view);
  const columns = el('section', 'base-columns'), selected = el('ol', 'base-selected-columns'), source = el('input');
  source.type = 'hidden'; source.name = 'columns';
  const propertyPicker = el('details', 'base-property-picker'), search = el('input', 'base-property-search'), available = el('div', 'base-property-options');
  search.type = 'search'; search.placeholder = 'Search properties'; search.setAttribute('aria-label', 'Search Base properties');
  propertyPicker.append(el('summary', '', 'Properties'), search, available);
  const paintColumns = () => {
    source.value = JSON.stringify(order);
    selected.replaceChildren(...order.map((key, at) => {
      const row = el('li', 'base-column-row view-controls'); row.append(el('span', 'base-column-name', choices.get(key) || key));
      const move = direction => {const target = at + direction; [order[at], order[target]] = [order[target], order[at]]; paintColumns();};
      row.append(iconButton(`Move ${key} up`, 'arrow-up', () => move(-1), !at), iconButton(`Move ${key} down`, 'arrow-down', () => move(1), at === order.length - 1), iconButton(`Remove column ${key}`, 'x', () => {order.splice(at, 1); paintColumns();}, order.length === 1));
      return row;
    }));
    available.replaceChildren(...properties.filter(p => `${p.value} ${p.label}`.toLocaleLowerCase().includes(search.value.toLocaleLowerCase())).map(p => {
      const input = el('input'); input.type = 'checkbox'; input.checked = order.includes(p.value); input.disabled = !input.checked && order.length >= 20 || input.checked && order.length === 1;
      input.setAttribute('aria-label', `Column ${p.value}`);
      input.onchange = () => {order = input.checked ? [...order, p.value] : order.filter(key => key !== p.value); paintColumns();};
      return field(p.label, input);
    }));
    icons(columns);
  };
  search.oninput = paintColumns;
  columns.append(el('h3', '', 'Columns'), source, selected, propertyPicker);
  if (result.propertyChoicesTruncated) columns.append(el('p', 'section-qualification', 'Property choices limited to 256 known names.'));
  content.append(columns); paintColumns();

  const advancedGroup = view.groupBy != null && !groupProperty;
  const grouping = selectControl({name: 'group', label: 'Group by property', value: advancedGroup ? '@advanced' : groupProperty || '', items: [{value: '', label: 'No grouping'}, ...(advancedGroup ? [{value: '@advanced', label: 'Advanced grouping', disabled: true}] : []), ...properties]});
  const direction = selectControl({name: 'group-direction', label: 'Group direction', value: view.groupBy?.direction === 'DESC' ? 'DESC' : 'ASC', items: [{value: 'ASC', label: 'Ascending'}, {value: 'DESC', label: 'Descending'}]});
  let groupingChanged = false;
  grouping.addEventListener('change', () => {groupingChanged = true;}); direction.addEventListener('change', () => {groupingChanged = true;});
  content.append(field('Group by property', grouping), field('Group direction', direction));

  const filters = el('section', 'base-filter-configuration'), commonPanel = el('div', 'base-common-filters'), filterRows = el('div', 'base-filter-rows');
  const editableProperties = properties.filter(p => !p.value.startsWith('formula.'));
  const paintFilters = () => {
    filterRows.replaceChildren(...rows.map((row, at) => {
      const holder = el('div', 'base-filter-row');
      const kind = selectControl({name: `filter-kind-${at}`, label: `Filter ${at + 1} condition`, value: row.kind, items: [{value: 'folder', label: 'In folder'}, {value: 'tag', label: 'Has tag'}, {value: 'property', label: 'Property equals'}]});
      kind.addEventListener('change', () => {rows[at] = choiceValue(kind) === 'property' ? {kind: 'property', property: editableProperties[0]?.value || 'file.name', type: 'string', value: row.value} : {kind: choiceValue(kind), value: row.value}; paintFilters();});
      holder.append(kind);
      if (row.kind === 'property') {
        const property = selectControl({name: `filter-property-${at}`, label: `Filter ${at + 1} property`, value: row.property, items: editableProperties});
        property.addEventListener('change', () => {row.property = choiceValue(property);});
        const type = selectControl({name: `filter-type-${at}`, label: `Filter ${at + 1} value type`, value: row.type, items: [{value: 'string', label: 'Text'}, {value: 'number', label: 'Number'}, {value: 'boolean', label: 'Boolean'}, {value: 'null', label: 'Null'}]});
        type.addEventListener('change', () => {row.type = choiceValue(type); if (row.type === 'boolean') row.value = 'true'; if (row.type === 'null') row.value = ''; paintFilters();});
        holder.append(property, type);
      }
      if (row.kind === 'property' && row.type === 'boolean') {
        const value = selectControl({name: `filter-value-${at}`, label: `Filter ${at + 1} value`, value: row.value, items: ['true', 'false']});
        value.addEventListener('change', () => {row.value = choiceValue(value);}); holder.append(value);
      } else if (row.kind !== 'property' || row.type !== 'null') {
        const value = el('input', 'base-filter-value'); value.name = `filter-value-${at}`; value.value = row.value; value.setAttribute('aria-label', `Filter ${at + 1} value`); value.spellcheck = false;
        value.oninput = () => {row.value = value.value;}; holder.append(value);
      }
      holder.append(iconButton(`Remove filter ${at + 1}`, 'x', () => {rows.splice(at, 1); paintFilters();}));
      return holder;
    }));
    add.disabled = rows.length >= 100; icons(filters);
  };
  const add = iconButton('Add view filter', 'plus', () => {rows.push({kind: 'folder', value: ''}); paintFilters();});
  commonPanel.append(filterRows, add);
  if (!common.supported) commonPanel.replaceChildren(el('p', 'section-qualification', 'Advanced view filter retained.'));
  filters.append(el('h3', '', 'View filters'), commonPanel);
  const advanced = el('details', 'base-advanced-filter'), editAdvanced = el('input'), advancedInput = el('textarea', 'base-filter-source');
  editAdvanced.type = 'checkbox'; editAdvanced.name = 'edit-advanced-filter';
  const originalFilter = advancedBaseFilterText(view.filters); advancedInput.value = originalFilter; advancedInput.name = 'advanced-filter'; advancedInput.readOnly = true; advancedInput.spellcheck = false; advancedInput.setAttribute('aria-label', 'Advanced view filter YAML');
  editAdvanced.onchange = () => {advancedInput.readOnly = !editAdvanced.checked; commonPanel.hidden = editAdvanced.checked;};
  advanced.append(el('summary', '', 'Advanced view filter'), field('Edit advanced view filter', editAdvanced), advancedInput); filters.append(advanced);
  if (result.definition.filters != null) {
    const global = el('details', 'base-global-filter'); global.append(el('summary', '', 'Global filter (read-only)'), el('pre', 'base-filter-source', advancedBaseFilterText(result.definition.filters))); filters.append(global);
  }
  content.append(filters); if (common.supported) paintFilters();
  const error = el('p', 'form-error'); error.hidden = true; error.setAttribute('role', 'alert'); content.append(error);
  let changes;
  const completion = form('Configure Base view', [], {content, submit: 'Apply view'});
  content.closest('form')?.addEventListener('submit', event => {
    try {
      const settings = {type: choiceValue(layout), order};
      if (groupingChanged) {
        const property = choiceValue(grouping);
        if (property === '@advanced') throw Error('Choose a grouping property.');
        settings.groupBy = property ? {...(typeof view.groupBy === 'object' ? view.groupBy : {}), property, direction: choiceValue(direction)} : null;
      }
      if (editAdvanced.checked) {
        if (advancedInput.value !== originalFilter) settings.advancedFilter = parseAdvancedBaseFilter(advancedInput.value);
      } else if (common.supported) settings.filterRows = rows;
      changes = baseViewChanges(view, settings);
    } catch (failure) {event.preventDefault(); event.stopImmediatePropagation(); error.textContent = failure.message; error.hidden = false;}
  }, {capture: true});
  icons(content);
  return await completion ? changes : null;
}

export function interactiveBase({query, open, active, configure}) {
  const dom = el('div', 'base-view'), id = `base-view-${++baseSequence}`; let index = 0, offset = 0, search = '', sort, sequence = 0, timer;
  const error = failure => {
    if (!active()) return;
    const warning = el('p', 'base-error section-qualification warning', failure.message); warning.setAttribute('role', 'alert');
    const previous = dom.querySelector('.base-error'); if (previous) previous.replaceWith(warning); else dom.append(warning);
  };
  const button = (name, symbol, run, disabled = false) => iconButton(name, symbol, () => Promise.resolve().then(run).catch(error), disabled);
  const load = async ({more = false, refresh = false, focusTab = false} = {}) => {
    const token = ++sequence, displayedIndex = index, displayedOffset = offset, displayedSort = sort;
    let result;
    try {result = await query({viewIndex: index, offset, query: search, sort, more, refresh});} catch (failure) {if (active() && token === sequence) throw failure; return;}
    if (!active() || token !== sequence) return;
    const oldFilter = dom.querySelector('.table-filter'), focused = oldFilter && oldFilter === document.activeElement, selection = oldFilter?.selectionStart;
    const tabs = el('div', 'base-view-tabs view-controls'); tabs.setAttribute('role', 'tablist'); tabs.setAttribute('aria-label', 'Saved Base views');
    const chooseView = async next => {
      clearTimeout(timer); index = next; offset = 0; sort = undefined;
      try {await load({focusTab: true});} catch (failure) {index = displayedIndex; offset = displayedOffset; sort = displayedSort; error(failure);}
    };
    result.views.forEach((view, at) => {
      const tab = el('button', 'base-view-tab', view.name); tab.type = 'button'; tab.setAttribute('role', 'tab'); tab.setAttribute('aria-selected', String(at === displayedIndex)); tab.tabIndex = at === displayedIndex ? 0 : -1;
      tab.id = `${id}-tab-${at}`; tab.setAttribute('aria-controls', `${id}-panel`);
      tab.onclick = () => chooseView(at);
      tab.onkeydown = event => {
        const next = event.key === 'ArrowRight' ? (at + 1) % result.views.length : event.key === 'ArrowLeft' ? (at - 1 + result.views.length) % result.views.length : event.key === 'Home' ? 0 : event.key === 'End' ? result.views.length - 1 : null;
        if (next !== null) {event.preventDefault(); chooseView(next);}
      };
      tabs.append(tab);
    });
    const tools = el('div', 'view-controls'), filter = el('input', 'table-filter'); filter.type = 'search'; filter.placeholder = 'Filter notes'; filter.setAttribute('aria-label', 'Filter Base notes'); filter.value = search;
    filter.oninput = () => {search = filter.value; offset = 0; clearTimeout(timer); timer = setTimeout(() => {if (active()) load().catch(error);}, 180);}; tools.append(filter);
    if (configure) tools.append(button('Configure Base view', 'sliders-horizontal', async () => {
      const changes = await configureView(result, displayedIndex); if (!active() || !changes || !Object.keys(changes).length) return;
      await configure(displayedIndex, changes); offset = 0; await load();
    }));
    tools.append(button('Refresh known catalog', 'refresh-cw', () => load({refresh: true})), button('Previous rows', 'chevron-left', () => {offset = Math.max(0, offset - 100); return load();}, !offset), button('Next rows', 'chevron-right', () => {offset += 100; return load();}, !result.hasMore), el('span', 'section-qualification', `${result.total.toLocaleString()} files`));
    if (result.canLoadMoreMetadata) {const more = el('button', 'base-link', 'Load more known files'); more.onclick = () => {more.disabled = true; load({more: true}).catch(error);}; tools.append(more);}
    const output = el('div', result.type === 'cards' ? 'base-cards' : 'base-table-container'); output.setAttribute('role', 'tabpanel');
    output.id = `${id}-panel`; output.setAttribute('aria-labelledby', `${id}-tab-${displayedIndex}`); let previousGroup;
    const table = el('table', 'base-table'), head = el('thead'), headings = el('tr'), body = el('tbody');
    for (const column of result.columns) {const th = el('th'), b = el('button', 'base-link', column.name); b.onclick = () => {sort = [{property: column.key, direction: sort?.[0]?.property === column.key && sort[0].direction === 'ASC' ? 'DESC' : 'ASC'}]; offset = 0; load().catch(error);}; th.append(b); headings.append(th);} head.append(headings); table.append(head, body);
    for (const row of result.rows) {
      if (result.groupProperty && previousGroup !== row.group) {previousGroup = row.group; if (result.type === 'cards') output.append(el('h3', 'base-group', row.group)); else {const tr = el('tr', 'base-group'), td = el('td', '', row.group); td.colSpan = result.columns.length; tr.append(td); body.append(tr);}}
      const item = el(result.type === 'cards' ? 'article' : 'tr', result.type === 'cards' ? 'base-card' : '');
      for (const [i, column] of result.columns.entries()) {const cell = el(result.type === 'cards' ? 'div' : 'td'); if (!i) {const link = el('button', 'base-link', display(row.values[column.key]) || row.path); link.dataset.tooltip = `${row.root}/${row.path}`; bindNavigation(link, intent => open(row.path, row.root, intent)); cell.append(link);} else cell.textContent = (result.type === 'cards' ? column.name + ': ' : '') + display(row.values[column.key]); item.append(cell);}
      if (result.type === 'cards') output.append(item); else body.append(item);
    }
    if (result.type !== 'cards') output.append(table); if (!result.rows.length) output.append(el('p', 'empty', 'No notes in the current metadata coverage.'));
    const mode = el('p', 'base-edit-state section-qualification', configure ? 'Base configuration editable / Note properties read-only' : 'Read-only Base');
    dom.replaceChildren(tabs, tools, mode, el('p', 'section-qualification', result.qualification), output); icons(tools);
    if (focused) {filter.focus(); if (selection != null) filter.setSelectionRange(selection, selection);}
    else if (focusTab) tabs.children[displayedIndex]?.focus();
  };
  load().catch(error); return dom;
}
