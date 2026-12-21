const filters = [
  ['open', 'Open', 'circle'],
  ['needs', 'Needs you', 'message-circle-question-mark'],
  ['mine', 'Assigned to you', 'user-round'],
  ['done', 'Done', 'circle-check']
];

function el(tag, name, text) {
  const item = document.createElement(tag);
  if (name) item.className = 'work-' + name;
  if (text != null) item.textContent = text;
  return item;
}

function control(label, run, name = 'button') {
  const button = el('button', name);
  button.type = 'button';
  button.title = label;
  button.setAttribute('aria-label', label);
  button.onclick = run;
  return button;
}

function options(label, entries, value, change) {
  const select = el('select', 'picker');
  select.setAttribute('aria-label', label);
  for (const [id, title] of entries) select.add(new Option(title, id));
  select.value = value;
  select.onchange = () => change(select.value);
  return select;
}

function distinct(first, next) {
  return [...new Map([...first, ...next].map(row => [row.id, row])).values()];
}

function describe(error) {
  return error?.message || 'Could not load tasks.';
}

// The desktop supplies its existing sidebar. The phone uses the same queries
// with two compact pickers and pushes details over the list in its sheet.
export class WorkView {
  constructor({request, icon, icons, openFile, openAttachment, external, pending, scope, storage = globalThis.localStorage}) {
    Object.assign(this, {request, icon, icons, openFile, openAttachment, external, pending, scope, storage});
    this.generation = 0;
    this.boards = [];
    this.tasks = [];
    this.filter = 'open';
    this.board = '';
    this.query = '';
    this.drafts = new Map();
    this.attempts = new Map();
    this.outbox = [];
    this.saving = new Set();
  }

  bindScope(scope) {
    if (scope === this.scopeKey) return;
    this.scopeKey = scope;
    this.drafts = new Map();
    this.attempts = new Map();
    this.saving = new Set();
    Object.assign(this, {boards:[], tasks:[], outbox:[], board:'', selected:null, current:null,
      boardInfo:null, next:'', nextBoard:'', filter:'open', explicitFilter:false, needsYou:false, filed:false});
    if (!scope) return;
    this.draftStoreError = false;
    try {
      const saved = JSON.parse(this.storage?.getItem(this.draftStorageKey(scope)) || '{}');
      this.drafts = new Map(saved.drafts);
      this.attempts = new Map(saved.attempts);
    } catch { this.draftStoreError = true; }
  }

  draftStorageKey(scope) {
    return 'loom-task-drafts-v1:' + scope;
  }

  persistDrafts(scope = this.scopeKey, drafts = this.drafts, attempts = this.attempts) {
    if (!scope || !this.storage || this.scopeKey === scope && this.draftStoreError) {
      throw Error('Reply drafts cannot be saved on this device right now.');
    }
    const key = this.draftStorageKey(scope);
    if (!drafts.size && !attempts.size) this.storage.removeItem(key);
    else this.storage.setItem(key, JSON.stringify({drafts:[...drafts], attempts:[...attempts]}));
  }

  setDraft(key, value) {
    const hadDraft = this.drafts.has(key);
    if (value) this.drafts.set(key, value);
    else this.drafts.delete(key);
    try { this.persistDrafts(); }
    catch { this.error('Your reply is open, but its draft could not be saved on this device.'); }
    if (this.view && hadDraft !== this.drafts.has(key)) this.renderQueue();
  }

  mount(container, navigation) {
    if (this.container === container && this.view?.isConnected) return this.refresh();
    this.hide();
    this.container = container;
    this.navigation = navigation;
    this.view = el('div', 'view');
    this.view.classList.toggle('work-phone', !navigation);
    this.alert = el('div', 'alert');
    this.alert.setAttribute('role', 'status');
    this.queue = el('div', 'queue');
    this.columns = el('div', 'columns');
    this.list = el('div', 'list');
    this.rows = el('div', 'rows');
    this.rows.setAttribute('aria-label', 'Tasks');
    this.detail = el('article', 'detail');
    this.detail.setAttribute('aria-label', 'Task details');
    this.toolbar = el('div', 'toolbar');
    this.heading = el('div', 'heading');
    this.pickers = el('div', 'pickers');
    this.search = el('input', 'search');
    this.search.type = 'search';
    this.search.maxLength = 256;
    this.search.placeholder = 'Search tasks';
    this.search.setAttribute('aria-label', 'Search tasks');
    this.search.value = this.query;
    this.search.oninput = () => {
      clearTimeout(this.searchTimer);
      this.searchTimer = setTimeout(() => this.select(this.filter, this.board, this.search.value.trim()), 240);
    };
    const field = el('label', 'search-box');
    field.append(this.icon('search'), this.search);
    this.toolbar.append(field);
    if (!navigation) this.toolbar.append(this.action('Refresh tasks', 'refresh-cw', () => this.refresh(true)));
    this.list.append(this.pickers, this.heading, this.toolbar, this.rows);
    this.columns.append(this.list, this.detail);
    this.view.append(this.alert, this.queue, this.columns);
    container.replaceChildren(this.view);
    this.view.setAttribute('aria-busy', 'true');
    this.refreshTimer = setInterval(() => {
      if (this.view?.isConnected && !document.hidden && document.hasFocus() &&
          !this.view.hasAttribute('aria-busy') && !this.saving.size) void this.refresh(false, true);
    }, 20_000);
    return this.refresh();
  }

  hide() {
    clearTimeout(this.searchTimer);
    clearInterval(this.refreshTimer);
    this.generation++;
    this.view?.remove();
    this.nav?.remove();
    this.container = this.navigation = this.view = null;
  }

  action(label, symbol, run, show = false) {
    const button = control(label, run, show ? 'action' : 'icon');
    button.append(this.icon(symbol));
    if (show) button.append(el('span', null, label));
    return button;
  }

  error(message) {
    this.alert.replaceChildren();
    if (!message) return;
    this.alert.append(el('span', null, message), this.action('Retry', 'refresh-cw', () => this.refresh()));
    this.icons(this.alert);
  }

  select(filter, board, query = this.query) {
    clearTimeout(this.searchTimer);
    if (board !== this.board) this.boardInfo = null;
    Object.assign(this, {filter, board, query, selected: null, current: null, tasks: [], next: ''});
    this.search.value = query;
    this.rows.scrollTop = 0;
    this.view.setAttribute('aria-busy', 'true');
    this.renderNavigation();
    this.renderRows();
    this.renderDetail();
    return this.refresh();
  }

  async send(input) {
    const result = await this.request(input, this.scopeKey);
    if (result?.accessDenied) {
      throw Object.assign(Error('This connection doesn’t have access to tasks.'), {accessDenied:true});
    }
    return result;
  }

  failure(error) {
    if (error?.accessDenied) {
      // Retain pending text, not the last remote query, after a revoked grant.
      ++this.generation;
      this.view.removeAttribute('aria-busy');
      Object.assign(this, {boards:[], tasks:[], board:'', selected:null, current:null, boardInfo:null, next:'', nextBoard:''});
      this.renderNavigation();
      this.renderRows(true);
      this.renderDetail();
    }
    this.error(describe(error));
  }

  async load(input) {
    const result = await this.send(input);
    if (result.cached) this.cached = true;
    if (!result.data) throw Error('Tasks are unavailable.');
    return result.data;
  }

  async pages(input, length) {
    let items = [], cursor;
    do {
      const result = await this.load({...input, cursor});
      if (!Array.isArray(result.items)) throw Error('Main did not return a task list.');
      items = distinct(items, result.items);
      if (cursor && result.next_cursor === cursor) break;
      cursor = result.next_cursor;
    } while (cursor && items.length < length);
    return {items, cursor};
  }

  queryTasks() {
    return {action:'tasks', filter:this.filter, board:this.board, text:this.query};
  }

  async showFiledBoards() {
    this.filed = !this.filed;
    this.boards = [];
    this.nextBoard = '';
    return this.select(this.filter, '');
  }

  chooseFilter(filter) {
    this.explicitFilter = true;
    return this.select(filter, this.board);
  }

  async refresh(retryPending = false, background = false) {
    if (!this.view || background && document.hidden) return;
    const generation = ++this.generation;
    this.view.setAttribute('aria-busy', 'true');
    this.cached = false;
    this.error('');
    try {
      const scope = await this.scope();
      if (generation !== this.generation) return;
      this.bindScope(scope);
      if (!scope) throw Error('Connect this device to Main to see tasks.');
    } catch (error) {
      if (generation !== this.generation) return;
      this.failure(Object.assign(error, {accessDenied:true}));
      return;
    }
    const selected = this.selected;
    const tasksRequest = this.filed && !this.board ? null : this.pages(this.queryTasks(), this.tasks.length);
    const requests = [
      !background || !this.boards.length ? this.pages({action:'boards', filed:this.filed}, this.boards.length) : null,
      tasksRequest,
      this.selected ? this.load({action:'task', task:this.selected}) : null,
      this.board && (!background || !this.boardInfo) ? this.load({action:'board', board:this.board}) : null,
      this.pending?.(undefined, retryPending),
      this.filter === 'needs' && !this.board && !this.query && !this.filed ? tasksRequest :
        this.load({action:'tasks', filter:'needs', limit:1})
    ];
    const [boards, tasks, detail, board, pending, needs] = await Promise.allSettled(requests);
    if (generation !== this.generation) return;
    this.view.removeAttribute('aria-busy');
    if (pending.value) this.outbox = pending.value;
    this.renderQueue();
    const denied = [tasks,detail,boards,board].find(result => result.reason?.accessDenied);
    if (denied) return this.failure(denied.reason);
    if (boards.value) {
      this.boards = boards.value.items;
      this.nextBoard = boards.value.cursor;
    }
    if (tasks.value) {
      this.tasks = tasks.value.items;
      this.next = tasks.value.cursor;
    }
    if (board.value) this.boardInfo = board.value;
    if (detail.value && detail.value.id === this.selected) this.current = detail.value;
    if (needs.value) this.needsYou = Boolean(needs.value.items?.length);
    if (this.needsYou && !this.explicitFilter && this.filter === 'open' && !this.board &&
        !this.filed && !this.query && !this.search.value && !this.selected) {
      return this.select('needs', '');
    }
    const failure = [tasks,selected === this.selected && detail,boards,board,pending].find(result => result.status === 'rejected');
    if (failure) this.error(describe(failure.reason));
    else if (this.cached) this.error('Offline · Last saved tasks');
    this.renderNavigation();
    this.renderRows(Boolean(tasks.reason));
    const focused = document.activeElement;
    // Keep the textarea attached to the document while a person types.
    const activeReply = this.current?.question ? this.selected + '/' + this.current.question.id : null;
    if (selected === this.selected && !(background && activeReply &&
        this.detail.contains(focused) && focused.dataset.key === activeReply)) this.renderDetail(Boolean(detail.reason));
  }

  more(cursor, input, append, label = 'Show more') {
    const generation = this.generation;
    const button = this.action(label, 'chevron-down', async () => {
      button.disabled = true;
      try {
        const result = await this.load({...input, cursor});
        if (generation === this.generation) append(result);
      } catch (error) {
        if (generation === this.generation) this.failure(error);
      } finally { button.disabled = false; }
    }, true);
    return button;
  }

  renderNavigation() {
    const current = this.boardInfo;
    const label = current?.title || this.board || (this.filed ? 'Filed boards' : 'All boards');
    const boards = current ? distinct(this.boards, [current]) : this.boards;
    const more = this.nextBoard && this.more(this.nextBoard, {action:'boards', filed:this.filed}, page => {
      this.boards = distinct(this.boards, page.items);
      this.nextBoard = page.next_cursor;
      this.renderNavigation();
    }, 'More boards');
    if (this.navigation) {
      this.nav = el('div', 'nav');
      const row = (title, symbol, pressed, run, count) => {
        const button = control(title, run, 'nav-row');
        button.setAttribute('aria-pressed', String(pressed));
        button.append(this.icon(symbol), el('span', null, title));
        if (count != null) button.append(el('small', null, count));
        this.nav.append(button);
      };
      for (const [id, title, symbol] of filters) row(title, symbol, this.filter === id, () => this.chooseFilter(id), id === 'needs' && this.needsYou ? '•' : null);
      this.nav.append(el('h3', 'caption', 'Boards'));
      row(this.filed ? 'Filed boards' : 'All boards', 'layers', !this.board, () => this.select(this.filter, ''));
      for (const b of boards) row(b.title, b.inbox ? 'inbox' : 'list', b.id === this.board, () => this.select(this.filter, b.id), b.open_count);
      if (more) this.nav.append(more);
      row(this.filed ? 'Show active boards' : 'Show filed boards', 'archive', false, () => this.showFiledBoards());
      const top = this.navigation.scrollTop;
      this.navigation.replaceChildren(this.nav);
      this.navigation.scrollTop = top;
      this.icons(this.nav);
    } else {
      this.pickers.replaceChildren(
        options('Filter tasks', filters, this.filter, id => this.chooseFilter(id)),
        options('Board', [['', this.filed ? 'Filed boards' : 'All boards'], ...boards.map(b => [b.id,b.title])],
          this.board, id => id === 'toggle-filed' ? this.showFiledBoards() : this.select(this.filter, id))
      );
      this.pickers.querySelector('[aria-label="Board"]').add(new Option(this.filed ? 'Show active boards' : 'Show filed boards', 'toggle-filed'));
      if (this.needsYou && this.filter !== 'needs') this.pickers.append(this.action('Needs you', 'message-circle-question-mark', () => {
        this.explicitFilter = true;
        if (this.filed) { this.filed = false; this.boards = []; this.nextBoard = ''; }
        return this.select('needs', '', '');
      }, true));
      if (more) this.pickers.append(more);
      this.icons(this.pickers);
    }
    this.heading.replaceChildren();
    if (this.navigation) this.heading.append(el('h2', null, label));
    if (current) {
      this.heading.append(el('small', null, current.id + ' · ' + current.open_count + ' open · ' + current.done_count + ' done'));
      if (current.purpose) this.heading.append(el('p', null, current.purpose));
      this.renderLinks(this.heading, current, true);
      this.icons(this.heading);
    }
  }

  home(task) {
    return this.boards.find(b => b.id === task.board_id)?.title || task.board_id;
  }

  renderRows(failed = false) {
    const scroll = this.rows.scrollTop;
    const focused = this.rows.contains(document.activeElement) ? document.activeElement.dataset.id : null;
    this.rows.replaceChildren();
    if (!this.tasks.length && !failed && !this.view.hasAttribute('aria-busy')) {
      this.rows.append(el('p', 'empty', this.filed && !this.board ? 'Choose a filed board to see its tasks.' :
        this.query ? 'No matching tasks' : this.filter === 'needs' ? 'No unanswered questions' : 'No tasks in this view'));
    }
    for (const task of this.tasks) {
      const row = control(task.id + ' · ' + task.title, () => this.showTask(task.id), 'row');
      row.dataset.id = task.id;
      row.setAttribute('aria-current', String(this.selected === task.id));
      const body = el('div', 'row-body');
      body.append(el('strong', null, task.title), el('small', null,
        [task.id, task.referenced ? 'Linked · ' + this.home(task) : !this.board && this.home(task),task.assignee,task.due_date].filter(Boolean).join(' · ')));
      row.append(this.icon(task.status === 'done' ? 'circle-check' : 'circle'), body);
      this.rows.append(row);
    }
    if (this.next) this.rows.append(this.more(this.next, this.queryTasks(), page => {
      this.tasks = distinct(this.tasks, page.items);
      this.next = page.next_cursor;
      this.renderRows();
    }));
    this.rows.scrollTop = scroll;
    if (focused) [...this.rows.querySelectorAll('[data-id]')].find(row => row.dataset.id === focused)?.focus({preventScroll:true});
    this.icons(this.rows);
  }

  async showTask(id) {
    const previous = this.selected;
    if (id && !previous) this.listPosition = {top:this.list.scrollTop, rows:this.rows.scrollTop, id};
    this.selected = id;
    this.current = null;
    this.detail.scrollTop = 0;
    this.renderQueue();
    this.renderRows();
    this.renderDetail();
    if (!id) {
      if (this.listPosition) {
        [...this.rows.querySelectorAll('[data-id]')].find(row => row.dataset.id === this.listPosition.id)?.focus({preventScroll:true});
        this.list.scrollTop = this.listPosition.top;
        this.rows.scrollTop = this.listPosition.rows;
      }
      return;
    }
    if (!this.navigation) this.detail.querySelector('button')?.focus({preventScroll:true});
    const generation = this.generation;
    try {
      const current = await this.load({action:'task', task:id});
      if (generation !== this.generation || id !== this.selected) return;
      this.current = current;
      if (this.cached) this.error('Offline · Last saved tasks');
      this.renderDetail();
    } catch (error) {
      if (generation !== this.generation || id !== this.selected) return;
      this.failure(error);
      this.renderDetail(true);
    }
  }

  renderLinks(container, item, isBoard = false) {
    for (const [field, reverse] of [['links', false], ['backlinks', true]]) {
      const cursor = item[field + '_next_cursor'];
      const links = item[field] || [];
      if (links.length === 0 && !cursor) continue;
      const group = el('div', 'links');
      if (!isBoard) group.append(el('h3', 'caption', reverse ? 'Referenced by' : 'Links'));
      for (const link of links) {
        const task = reverse ? link.source_task_id : link.task_id;
        const board = reverse ? link.source_board_id : link.board_id;
        const file = !reverse && link.file;
        const url = !reverse && link.url;
        // A reference to a task is already visible in the selected board's list.
        if (isBoard && !reverse && task) continue;
        const target = task || board || file?.path || file?.id || url;
        if (!target) continue;
        const title = [link.label, target, task && !reverse && link.task_status].filter(Boolean).join(' · ');
        const run = task ? () => this.showTask(task) : board ? () => this.select('open', board, '') :
          file?.path && this.openFile ? () => this.openFile(file) :
          /^https?:\/\//i.test(url) && this.external ? () => this.external(url) : null;
        if (!run) {
          group.append(el('span', 'plain-link', title));
          continue;
        }
        const button = this.action(title, task ? 'list-checks' : board ? 'layers' : file ? 'file' : 'external-link',
          async () => {
            try { await run(); }
            catch (error) { if (this.view) this.error(describe(error)); }
          }, true);
        button.title = (reverse ? 'Referenced by ' : '') + title;
        group.append(button);
      }
      if (cursor) group.append(this.more(cursor, {action:'links', backlinks:reverse, [isBoard ? 'board' : 'task']:item.id}, page => {
        item[field] = distinct(links, page.items);
        item[field + '_next_cursor'] = page.next_cursor;
        if (isBoard) this.renderNavigation(); else this.renderDetail();
      }, 'More links'));
      if (group.childElementCount) container.append(group);
    }
  }

  renderDetail(failed = false) {
    const task = this.current;
    const selected = this.selected;
    const focused = this.detail.contains(document.activeElement) && document.activeElement.tagName === 'TEXTAREA' ? document.activeElement : null;
    const scroll = this.detail.scrollTop;
    this.columns.classList.toggle('work-show-detail', Boolean(selected));
    this.detail.replaceChildren();
    if (!selected) {
      const empty = el('div', 'none');
      empty.append(this.icon('list-checks'), el('span', null, 'No task selected'));
      this.detail.append(empty);
      this.icons(this.detail);
      return;
    }
    const bar = el('div', 'detail-head');
    const back = this.action('Back to tasks', 'arrow-left', () => this.showTask(null));
    bar.append(back, el('small', null, selected));
    this.detail.append(bar);
    if (!task || task.id !== selected) {
      this.detail.append(el('p', 'empty', failed ? 'Task unavailable' : 'Loading task…'));
      this.icons(this.detail);
      return;
    }
    const pending = this.outbox.filter(row => row.task === selected);
    const done = task.status === 'done';
    const status = done ? 'open' : 'done';
    const change = this.action(done ? 'Reopen' : 'Mark done', done ? 'undo-2' : 'check', () =>
      this.save({action:'status', task:selected, version:task.version, status}), true);
    change.disabled = failed || this.saving.has(selected) || pending.some(row => row.status);
    bar.append(this.action(this.home(task), 'layers', () => this.select('open', task.board_id, ''), true), change);
    this.detail.append(el('h2', 'title', task.title));
    const meta = [done ? 'Done' : 'Open', task.assignee, task.due_date && 'Due ' + task.due_date,
      ...(task.tags || []).map(tag => '#' + tag)];
    this.detail.append(el('div', 'meta', meta.filter(Boolean).join(' · ')));
    if (task.body) {
      const body=el('p','body');
      let offset=0;
      for (const match of task.body.matchAll(/!\[([^\]\n]*)\]\(inbox:([\w.-]+)\/([a-f0-9-]{36})\/([1-9]\d?)\)/gi)) {
        const [token,label,box,id,n]=match;
        const link=this.action(label||'Attachment','paperclip',async()=>{
          try { await this.openAttachment({box,id,index:Number(n)-1}); }
          catch (error) { if (this.view) this.error(describe(error)); }
        },true);
        body.append(task.body.slice(offset,match.index),link);
        offset=match.index+token.length;
      }
      body.append(task.body.slice(offset));
      this.detail.append(body);
    }
    const fields = el('dl', 'fields');
    for (const [key, value] of Object.entries(task.values || {})) {
      fields.append(el('dt', null, key), el('dd', null, value));
    }
    if (fields.childElementCount) this.detail.append(fields);
    const question = task.question;
    if (question) {
      const box = el('div', 'question');
      box.append(el('h3', 'caption', question.needs === 'operator' ? 'Needs you' : 'Waiting for ' + question.needs),
        el('p', 'body', question.text));
      if (question.needs === 'operator' && !pending.some(row => row.question === question.id)) {
        const key = selected + '/' + question.id;
        const input = focused?.dataset.key === key ? focused : el('textarea', 'answer');
        const attempt = this.attempts.get(key);
        input.dataset.key = key;
        input.rows = 3;
        input.maxLength = 8000;
        input.setAttribute('aria-label', 'Answer ' + question.id);
        input.placeholder = 'Your reply';
        if (input !== focused) input.value = attempt?.text ?? this.drafts.get(key) ?? '';
        input.readOnly = Boolean(attempt);
        const send = this.action(attempt ? 'Retry reply' : 'Reply', 'send', () => this.save({
          action:'answer', task:selected, question:question.id, text:input.value.trim()
        }), true);
        input.disabled = failed || this.saving.has(selected);
        send.disabled = input.disabled || !input.value.trim();
        input.oninput = () => {
          this.setDraft(key, input.value);
          send.disabled = !input.value.trim();
        };
        box.append(input, send);
        if (attempt) box.append(el('small', null, 'Confirmation pending. Retry sends the same reply.'));
      }
      this.detail.append(box);
    }
    for (const [key, value] of this.drafts) {
      if (value && key.startsWith(selected + '/') && key !== selected + '/' + question?.id) {
        this.detail.append(el('h3', 'caption', 'Saved reply · Question changed'), el('p', 'body', value));
        this.detail.append(this.action('Dismiss saved reply', 'x', () => {
          if (!window.confirm('Dismiss this saved reply to the previous question?')) return;
          this.attempts.delete(key);
          this.setDraft(key, '');
          this.renderDetail();
        }, true));
      }
    }
    this.renderLinks(this.detail, task);
    const notes = (task.notes || []).filter(note => note.id !== question?.id);
    if (notes.length || task.notes_next_cursor) this.detail.append(el('h3', 'caption', 'Notes'));
    for (const note of notes) {
      const row = el('div', 'note');
      const date = note.created_at && new Date(note.created_at).toLocaleString(undefined, {dateStyle:'medium',timeStyle:'short'});
      row.append(el('small', null, [note.author, note.kind !== 'note' && note.kind, date].filter(Boolean).join(' · ')),
        el('p', 'body', note.text));
      this.detail.append(row);
    }
    if (task.notes_next_cursor) this.detail.append(this.more(task.notes_next_cursor, {action:'notes', task:selected}, page => {
      task.notes = distinct(task.notes, page.items);
      task.notes_next_cursor = page.next_cursor;
      this.renderDetail();
    }, 'Earlier notes'));
    this.icons(this.detail);
    if (focused?.isConnected && !focused.disabled) focused.focus({preventScroll:true});
    this.detail.scrollTop = scroll;
  }

  renderQueue() {
    this.queue.replaceChildren();
    for (const row of this.outbox) {
      const item = el('div', 'pending');
      const held = row.state === 'held';
      const label = row.task + ' · ' + (held ? 'Needs review' : 'Not sent') + ' · ' +
        (row.question ? 'Reply' : row.status === 'done' ? 'Mark done' : 'Reopen');
      item.append(this.action(label, held ? 'triangle-alert' : 'clock', () => this.showTask(row.task), true));
      if (row.message) item.append(el('small', null, row.message));
      if (row.text) item.append(el('p', 'body', row.text));
      if (held) {
        const discard = this.action('Discard unsent change', 'trash-2', async () => {
          if (!window.confirm('Discard this unsent change to ' + row.task + '?')) return;
          try {
            await this.pending(row.id);
            await this.refresh();
          } catch (error) { this.error(describe(error)); }
        });
        item.append(discard);
      }
      this.queue.append(item);
    }
    for (const [key] of this.drafts) {
      const [task,question] = key.split('/');
      if (task === this.selected || this.outbox.some(row => row.task === task && row.question === question)) continue;
      const item = el('div', 'pending');
      item.append(this.action(task + ' · Reply draft', 'file-text', () => this.showTask(task), true));
      this.queue.append(item);
    }
    this.icons(this.queue);
  }

  async save(change) {
    if (this.saving.has(change.task)) return;
    if (change.question && new TextEncoder().encode(change.text).length > 16000) {
      this.error('The reply exceeds the task system’s text limit. Shorten it before retrying.');
      return;
    }
    const scope = this.scopeKey;
    const {drafts, attempts, saving} = this;
    const key = change.question ? change.task + '/' + change.question : JSON.stringify(change);
    const previous = attempts.get(key);
    const attempt = previous ?? {id:crypto.randomUUID(), text:change.text};
    attempts.set(key, attempt);
    try { if (change.question) this.persistDrafts(scope, drafts, attempts); }
    catch {
      if (!previous) attempts.delete(key);
      this.error('The reply could not be saved on this device. It is still open.');
      return;
    }
    saving.add(change.task);
    this.renderDetail();
    try {
      await this.send({...change, text:attempt.text, request:attempt.id});
    } catch (error) {
      saving.delete(change.task);
      if (this.view && this.scopeKey === scope) {
        this.failure(error);
        this.renderDetail();
      }
      return;
    }
    saving.delete(change.task);
    attempts.delete(key);
    if (change.question) {
      drafts.delete(key);
      try { this.persistDrafts(scope, drafts, attempts); }
      catch {
        if (this.view && this.scopeKey === scope) this.error('The reply was submitted, but its saved draft may still appear after restart.');
        return;
      }
    }
    if (this.scopeKey === scope) await this.refresh();
  }
}
