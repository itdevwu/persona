import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import * as kernel from '../entry/src/main/ets/core/TasksKernel.ts';

// Run the component's state and async handlers without the ArkUI builders.
const source = readFileSync(new URL('../entry/src/main/ets/components/CoreTasksView.ets', import.meta.url), 'utf8');
const handlers = source.slice(source.indexOf('@Local private paneWidth'), source.indexOf('@Builder filterBar'))
  .replace(/@(Local|Computed|Monitor\([^)]*\))\s*/g, '');
const deps = {
  ...kernel, CORE_TASKS_PAGE_LIMIT: 50, Haptics: { selection() {}, tap() {}, success() {}, error() {} },
  Tokens: { isCompactWidth: () => true }, HttpFailure: class extends Error {},
  toastCenter: { error: assert.fail, success() {} }, trError: code => code, tr: key => key
};
const View = new Function(...Object.keys(deps), 'return ' + stripTypeScriptTypes('class View {' + handlers + '}'))(...Object.values(deps));

function viewFor(repo) {
  return Object.assign(new View(), {
    mounted: true, visible: true, directDetailOnly: false, lastScope: 'hub', onTitle() {},
    canWriteTasks: () => true, closeDetailSheet() { this.detailSheetOpen = false; },
    model: { profile: { manager: 'work' }, connected: true, repo: () => repo, scope: () => 'hub',
      connectionGeneration: () => 1, owns: () => true, taskChangeRevision: 0 }
  });
}

const row = (id, manager = 'work') => ({ id, manager, title: id, phase: 'working' });
const page = (id, rev, tag, next = '') => ({ status: id ? 200 : 304,
  headers: { etag: tag, [kernel.TASK_REVISION_HEADER]: rev },
  data: id ? { tasks: [row(id)], next_cursor: next, counts: { open: 3 } } : {} });

test('a late mutation refreshes the board without superseding the selected detail', async () => {
  const write = Promise.withResolvers(), readB = Promise.withResolvers(), calls = [];
  const view = viewFor({
    call(path, method) {
      calls.push(method + ' ' + path);
      if (method === 'PATCH') return write.promise;
      return path.endsWith('/b') ? readB.promise : { task: row('a') };
    },
    callWithHeaders() { calls.push('board'); return page('b', 'r2', 'e2'); }
  });
  await view.openTaskById('a', 'work');
  const pending = view.runTaskMutation('/api/v1/tasks/a', 'PATCH', {}, {}, 'a', 'work');
  const selection = view.openTaskById('b', 'work');
  const duringLoad = view.detail;
  write.resolve({});
  await pending;
  readB.resolve({ task: row('b') });
  await selection;
  assert.deepEqual([duringLoad, view.detail?.task.id, view.detailLoading, calls], [
    undefined, 'b', false, ['GET /api/v1/tasks/a', 'PATCH /api/v1/tasks/a', 'GET /api/v1/tasks/b', 'board']
  ]);
});

test('reselecting the same task after another manager rejects the old write and delayed delete', async () => {
  const write = Promise.withResolvers(), remove = Promise.withResolvers(), calls = [];
  const view = viewFor({ call(path, method) {
    calls.push(method);
    if (method === 'PATCH') return write.promise;
    if (method === 'DELETE') return remove.promise;
    return { task: row('a', view.selectedTaskManager) };
  } });
  view.directDetailOnly = true;
  await view.openTaskById('a', 'work');
  const pending = view.runTaskMutation('/a', 'PATCH', {}, {}, 'a', 'work');
  await view.openTaskById('a', 'other');
  await view.openTaskById('a', 'work');
  write.resolve({});
  await pending;
  const deletion = view.performDeleteTask('a', 'work');
  await view.openTaskById('a', 'other');
  remove.resolve({});
  await deletion;
  assert.deepEqual([calls, view.detail?.task.manager], [['GET', 'PATCH', 'GET', 'GET', 'DELETE', 'GET'], 'other']);
});

test('a selection change while the mutation is being recorded prevents dispatch', async () => {
  const recorded = Promise.withResolvers();
  let sent = false;
  const view = viewFor({ async call(path, method, body, op, admit) {
    if (method === 'GET') return { task: row(path.split('/').at(-1)) };
    await recorded.promise;
    sent = !admit || admit();
    return {};
  } });
  view.directDetailOnly = true;
  await view.openTaskById('a', 'work');
  const saving = view.runTaskMutation('/api/v1/tasks/a', 'PATCH', {}, {}, 'a', 'work');
  await view.openTaskById('b', 'work');
  await view.openTaskById('a', 'work');
  recorded.resolve();
  await saving;
  assert.equal(sent, false);
});

test('a mismatched detail response cannot authorize a write', async () => {
  const calls = [];
  const view = viewFor({ call(path, method) { calls.push(method); return { task: row('a', 'other') }; } });
  view.directDetailOnly = true;
  await view.openTaskById('a', 'work');
  await view.runTaskMutation('/a', 'PATCH', {}, {}, 'a', 'other');
  assert.deepEqual([calls, view.detail, view.detailLoading], [['GET'], undefined, false]);
});

test('visible task invalidation refreshes selected detail, hidden views wait for visibility', async () => {
  let reads = 0;
  const view = viewFor({ call: () => ({ task: { ...row('a'), title: String(++reads) } }) });
  view.directDetailOnly = true;
  view.initialTaskId = 'a';
  await view.openTaskById('a', 'work');
  view.visible = false;
  view.model.taskChangeRevision++;
  view.onContextChanged();
  assert.equal(reads, 1);
  view.visible = true;
  view.onContextChanged();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(view.detail.task.title, '2');
});

test('paging preserves the first ETag and a changed revision on 304 discards the tail', async () => {
  const pages = [page('a', 'r1', 'e1', 'next'), page('b', 'r1', 'e2'), page('', 'r2', 'e1')];
  const tags = [];
  const view = viewFor({ callWithHeaders(path, method, body, op, headers) {
    tags.push(headers['If-None-Match']);
    return pages.shift();
  } });
  await view.loadList(true);
  await view.loadMore();
  await view.loadList(false);
  assert.deepEqual([tags, view.tasks.map(t => t.id), view.nextCursor, view.revision],
    [[undefined, undefined, 'e1'], ['a'], 'next', 'r2']);
});

test('a first-page 304 without a collection revision cannot validate later pages', async () => {
  const pages = [page('a', 'r1', 'e1', 'next'), page('b', 'r1', 'e2'), { status: 304, headers: {} }];
  const view = viewFor({ callWithHeaders: () => pages.shift() });
  await view.loadList(true);
  await view.loadMore();
  await view.loadList(false);
  assert.deepEqual([view.tasks.map(t => t.id), view.nextCursor, view.etag, view.revision], [['a'], 'next', 'e1', '']);
});

test('a page from another revision restarts at the first page without a validator', async () => {
  const pages = [page('old', 'r1', 'e1', 'c'), page('tail', 'r2', 'e2'), page('new', 'r2', 'e3')];
  const view = viewFor({ callWithHeaders: () => pages.shift() });
  await view.loadList(true);
  await view.loadMore();
  assert.deepEqual([view.tasks.map(t => t.id), view.etag, view.loadingMore], [['new'], 'e3', false]);
});

test('a filter switch takes ownership of pagination while the old page is pending', async () => {
  const old = Promise.withResolvers();
  const pages = [page('a', 'r1', 'e1', 'c'), old.promise, page('b', 'r2', 'e2', 'd'), page('c', 'r2', 'e3')];
  const view = viewFor({ callWithHeaders: () => pages.shift() });
  await view.loadList(true);
  const pending = view.loadMore();
  view.filter = 'closed';
  await view.loadList(true);
  await view.loadMore();
  old.resolve(page('late', 'r1', 'e4'));
  await pending;
  assert.deepEqual([view.loadingMore, view.tasks.map(t => t.id)], [false, ['b', 'c']]);
});

test('Needs you includes pending review and honors filtered and mixed-page cursors', () => {
  const review = { ...row('review'), phase: 'pending_review' };
  const more = (tasks, open) => kernel.shouldContinueCoreTaskPaging({
    filter: 'needs_you', tasks, counts: { open, closed: 0, needs_you: 0 }, nextCursor: 'next'
  });
  assert.deepEqual(kernel.filterCoreTaskSummaries([row('a'), review], 'needs_you'), [review]);
  assert.equal(more([], 0), true);
  assert.equal(more([review], 1), true);
  assert.equal(more([review, row('a')], 3), true);
  assert.equal(more([review, row('a')], 2), false);
});

test('Needs you can page past an empty match set once the first-page refresh finishes', async () => {
  const refresh = Promise.withResolvers();
  const next = page('review', 'r1', 'e2');
  next.data.tasks[0].phase = 'pending_review';
  const pages = [page('working', 'r1', 'e1', 'next'), refresh.promise, next];
  const view = viewFor({ callWithHeaders: () => pages.shift() });
  view.filter = 'needs_you';
  await view.loadList(true);
  const pending = view.loadList(false);
  assert.equal(view.canLoadMore(), false);
  refresh.resolve(page('', 'r1', 'e1'));
  await pending;
  assert.deepEqual(view.visibleTasks(), []);
  assert.equal(view.canLoadMore(), true);
  await view.loadMore();
  assert.deepEqual(view.visibleTasks().map(task => task.id), ['review']);
});
