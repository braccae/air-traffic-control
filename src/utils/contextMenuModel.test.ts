import test from 'node:test';
import assert from 'node:assert/strict';
import {
  MENU_ITEM_HEIGHT_PX,
  MENU_PADDING_PX,
  MENU_SEPARATOR_PX,
  MENU_VIEWPORT_MARGIN_PX,
  MENU_WIDTH_PX,
  buildContainerContextMenu,
  buildFolderContextMenu,
  buildNodeContextMenu,
  buildShareContextMenu,
  buildTagContextMenu,
  buildTaskContextMenu,
  clampMenuPosition,
  estimateMenuSize,
  isContainerRunning,
  type ContextMenuItem,
} from './contextMenuModel.ts';

type Call = any[];

/** Plain-object spy: records the arguments of every invocation. */
function makeSpy(): { calls: Call[]; spy: (...args: any[]) => void } {
  const calls: Call[] = [];
  return {
    calls,
    spy: (...args: any[]) => {
      calls.push(args);
    },
  };
}

function ids(items: ContextMenuItem[]): string[] {
  return items.map((item) => item.id);
}

function byId(items: ContextMenuItem[], id: string): ContextMenuItem {
  const item = items.find((candidate) => candidate.id === id);
  assert.ok(item, `missing menu item ${id} in [${ids(items).join(', ')}]`);
  return item;
}

/** Everything except the callback, so an item's metadata can be compared exactly. */
function shape(item: ContextMenuItem): Omit<ContextMenuItem, 'onSelect'> {
  const { onSelect, ...rest } = item;
  void onSelect;
  return rest;
}

function invoke(items: ContextMenuItem[], id: string): void {
  byId(items, id).onSelect();
}

const menuItem = (overrides: Partial<ContextMenuItem> = {}): ContextMenuItem => ({
  id: 'item',
  label: 'Item',
  onSelect: () => {},
  ...overrides,
});

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

test('menu metrics mirror the ContextMenu styles', () => {
  assert.equal(MENU_WIDTH_PX, 236);
  assert.equal(MENU_ITEM_HEIGHT_PX, 28);
  assert.equal(MENU_PADDING_PX, 10);
  assert.equal(MENU_SEPARATOR_PX, 7);
  assert.equal(MENU_VIEWPORT_MARGIN_PX, 8);
});

// ---------------------------------------------------------------------------
// estimateMenuSize
// ---------------------------------------------------------------------------

test('estimateMenuSize returns only the panel padding for an empty menu', () => {
  assert.deepEqual(estimateMenuSize([]), { width: MENU_WIDTH_PX, height: MENU_PADDING_PX });
});

test('estimateMenuSize adds one row per item when there are no separators', () => {
  const items = [menuItem(), menuItem({ id: 'b' }), menuItem({ id: 'c' })];
  assert.deepEqual(estimateMenuSize(items), {
    width: MENU_WIDTH_PX,
    height: MENU_PADDING_PX + 3 * MENU_ITEM_HEIGHT_PX,
  });
});

test('estimateMenuSize adds separator height only for separatorBefore items', () => {
  const items = [
    menuItem(),
    menuItem({ id: 'sep', separatorBefore: true }),
    menuItem({ id: 'plain' }),
    menuItem({ id: 'sep2', separatorBefore: true }),
  ];
  assert.deepEqual(estimateMenuSize(items), {
    width: MENU_WIDTH_PX,
    height: MENU_PADDING_PX + 4 * MENU_ITEM_HEIGHT_PX + 2 * MENU_SEPARATOR_PX,
  });
});

// ---------------------------------------------------------------------------
// clampMenuPosition
// ---------------------------------------------------------------------------

test('clampMenuPosition leaves a menu that fits inside the viewport untouched', () => {
  const position = clampMenuPosition({ x: 120, y: 90 }, { width: 236, height: 200 }, { width: 1280, height: 800 });
  assert.deepEqual(position, { x: 120, y: 90 });
});

test('clampMenuPosition pushes positions below the margin back to the margin', () => {
  assert.deepEqual(
    clampMenuPosition({ x: -40, y: -12 }, { width: 236, height: 200 }, { width: 1280, height: 800 }),
    { x: MENU_VIEWPORT_MARGIN_PX, y: MENU_VIEWPORT_MARGIN_PX },
  );
});

test('clampMenuPosition pulls positions past the right and bottom edges inward', () => {
  const size = { width: 236, height: 300 };
  const viewport = { width: 800, height: 600 };
  const position = clampMenuPosition({ x: 790, y: 590 }, size, viewport);
  assert.deepEqual(position, {
    x: viewport.width - size.width - MENU_VIEWPORT_MARGIN_PX,
    y: viewport.height - size.height - MENU_VIEWPORT_MARGIN_PX,
  });
});

test('clampMenuPosition keeps the margin when the panel is wider than the viewport but fits vertically', () => {
  assert.deepEqual(
    clampMenuPosition({ x: 50, y: 100 }, { width: 236, height: 100 }, { width: 100, height: 600 }),
    { x: MENU_VIEWPORT_MARGIN_PX, y: 100 },
  );
});

test('clampMenuPosition keeps the margin when the panel is taller than the viewport but fits horizontally', () => {
  assert.deepEqual(
    clampMenuPosition({ x: 50, y: 20 }, { width: 236, height: 100 }, { width: 800, height: 50 }),
    { x: 50, y: MENU_VIEWPORT_MARGIN_PX },
  );
});

test('clampMenuPosition treats an exactly-fitting axis as inside the viewport', () => {
  // maxX === margin when viewport.width === size.width + 2 * margin.
  const margin = MENU_VIEWPORT_MARGIN_PX;
  assert.deepEqual(
    clampMenuPosition({ x: 500, y: 500 }, { width: 236, height: 100 }, { width: 236 + 2 * margin, height: 100 + 2 * margin }),
    { x: margin, y: margin },
  );
});

test('clampMenuPosition rounds fractional positions', () => {
  assert.deepEqual(
    clampMenuPosition({ x: 10.4, y: 20.6 }, { width: 100, height: 100 }, { width: 800, height: 600 }),
    { x: 10, y: 21 },
  );
});

test('clampMenuPosition rounds fractional clamped positions', () => {
  // maxX = maxY = 344.5 - 236 - 8 = 100.5, which Math.round turns into 101.
  assert.deepEqual(
    clampMenuPosition({ x: 500, y: 500 }, { width: 236, height: 236 }, { width: 344.5, height: 344.5 }),
    { x: 101, y: 101 },
  );
});

test('clampMenuPosition honours a custom margin', () => {
  assert.deepEqual(
    clampMenuPosition({ x: 0, y: 0 }, { width: 100, height: 100 }, { width: 800, height: 600 }, 20),
    { x: 20, y: 20 },
  );
  assert.deepEqual(
    clampMenuPosition({ x: 100, y: 100 }, { width: 100, height: 100 }, { width: 800, height: 600 }, 20),
    { x: 100, y: 100 },
  );
});

// ---------------------------------------------------------------------------
// isContainerRunning
// ---------------------------------------------------------------------------

test('isContainerRunning treats a missing or empty status as stopped', () => {
  assert.equal(isContainerRunning(undefined), false);
  assert.equal(isContainerRunning(''), false);
});

test('isContainerRunning accepts live container states', () => {
  for (const status of ['Up 3 minutes', 'running', 'Up (healthy)', 'Up 2 hours (healthy)', 'Restarting (1) 2 seconds ago']) {
    assert.equal(isContainerRunning(status), true, status);
  }
});

test('isContainerRunning rejects every terminal state regardless of case', () => {
  for (const status of ['Exited (0)', 'EXITED (1)', 'stopped', 'Stopped (5 minutes ago)', 'created', 'Created', 'dead', 'DeAd']) {
    assert.equal(isContainerRunning(status), false, status);
  }
});

// ---------------------------------------------------------------------------
// buildNodeContextMenu
// ---------------------------------------------------------------------------

const node = {
  id: 'node-1',
  name: 'alpha',
  ip: '192.168.8.10',
  tailscaleIp: '100.64.0.10',
  tailscaleHost: 'alpha.leo-banjo.ts.net',
  folder: 'folder-1',
};

test('buildNodeContextMenu returns an empty list without actions', () => {
  assert.deepEqual(buildNodeContextMenu(node, {}), []);
});

test('buildNodeContextMenu renders the select action alone', () => {
  const selectSpy = makeSpy();
  const items = buildNodeContextMenu(node, { onSelect: selectSpy.spy });
  assert.deepEqual(ids(items), ['node.select']);
  assert.deepEqual(shape(items[0]), { id: 'node.select', label: 'Select Node', icon: 'ads_click' });
  items[0].onSelect();
  assert.deepEqual(selectSpy.calls, [[node]]);
});

test('buildNodeContextMenu hints the terminal item with tailscale host, then ip, then nothing', () => {
  const terminal = makeSpy();

  const withHost = buildNodeContextMenu(node, { onOpenTerminal: terminal.spy });
  assert.deepEqual(shape(withHost[0]), {
    id: 'node.terminal',
    label: 'Open Terminal',
    icon: 'terminal',
    hint: node.tailscaleHost,
  });

  const ipOnly = buildNodeContextMenu({ ip: '10.0.0.5' }, { onOpenTerminal: terminal.spy });
  assert.equal(shape(ipOnly[0]).hint, '10.0.0.5');

  const bare = buildNodeContextMenu({}, { onOpenTerminal: terminal.spy });
  assert.equal(shape(bare[0]).hint, undefined);

  const missingNode = buildNodeContextMenu(undefined, { onOpenTerminal: terminal.spy });
  assert.equal(shape(missingNode[0]).hint, undefined);

  withHost[0].onSelect();
  assert.deepEqual(terminal.calls, [[node]]);
});

test('buildNodeContextMenu renders the logs action alone', () => {
  const logs = makeSpy();
  const items = buildNodeContextMenu(node, { onOpenLogs: logs.spy });
  assert.deepEqual(ids(items), ['node.logs']);
  assert.deepEqual(shape(items[0]), { id: 'node.logs', label: 'Open System Logs', icon: 'article' });
  items[0].onSelect();
  assert.deepEqual(logs.calls, [[node]]);
});

test('buildNodeContextMenu renders the edit action with a separator', () => {
  const edit = makeSpy();
  const items = buildNodeContextMenu(node, { onEdit: edit.spy });
  assert.deepEqual(ids(items), ['node.edit']);
  assert.deepEqual(shape(items[0]), { id: 'node.edit', label: 'Edit Node…', icon: 'edit', separatorBefore: true });
  items[0].onSelect();
  assert.deepEqual(edit.calls, [[node]]);
});

test('buildNodeContextMenu renders the delete action as dangerous', () => {
  const remove = makeSpy();
  const items = buildNodeContextMenu(node, { onDelete: remove.spy });
  assert.deepEqual(ids(items), ['node.delete']);
  assert.deepEqual(shape(items[0]), {
    id: 'node.delete',
    label: 'Remove From Inventory',
    icon: 'delete',
    danger: true,
  });
  items[0].onSelect();
  assert.deepEqual(remove.calls, [[node]]);
});

test('buildNodeContextMenu copies name, id, tailscale ip and tailscale host in order', () => {
  const copy = makeSpy();
  const items = buildNodeContextMenu(node, { onCopy: copy.spy });
  assert.deepEqual(ids(items), ['node.copyName', 'node.copyId', 'node.copyIp', 'node.copyTailscaleHost']);
  for (const item of items) {
    assert.equal(item.icon, 'content_copy');
    assert.equal(item.disabled, false);
  }
  for (const item of items) item.onSelect();
  assert.deepEqual(copy.calls, [
    ['alpha', 'Name'],
    ['node-1', 'Node ID'],
    ['100.64.0.10', 'IP Address'],
    ['alpha.leo-banjo.ts.net', 'Tailscale Host'],
  ]);
});

test('buildNodeContextMenu falls back to ip and omits the tailscale host copy when absent', () => {
  const copy = makeSpy();
  const items = buildNodeContextMenu({ ip: '10.0.0.5' }, { onCopy: copy.spy });
  assert.deepEqual(ids(items), ['node.copyName', 'node.copyId', 'node.copyIp']);
  assert.equal(items[2].disabled, false);
  invoke(items, 'node.copyIp');
  assert.deepEqual(copy.calls, [['10.0.0.5', 'IP Address']]);
});

test('buildNodeContextMenu disables copy entries with missing values and copies empty strings', () => {
  const copy = makeSpy();
  const items = buildNodeContextMenu({}, { onCopy: copy.spy });
  assert.deepEqual(ids(items), ['node.copyName', 'node.copyId', 'node.copyIp']);
  for (const item of items) assert.equal(item.disabled, true);
  for (const item of items) item.onSelect();
  assert.deepEqual(copy.calls, [
    ['', 'Name'],
    ['', 'Node ID'],
    ['', 'IP Address'],
  ]);
});

test('buildNodeContextMenu tolerates an undefined node', () => {
  const copy = makeSpy();
  const items = buildNodeContextMenu(undefined, { onCopy: copy.spy });
  assert.deepEqual(ids(items), ['node.copyName', 'node.copyId', 'node.copyIp']);
  for (const item of items) assert.equal(item.disabled, true);
});

test('buildNodeContextMenu only offers remove-from-folder when both the action and the folder exist', () => {
  const remove = makeSpy();
  assert.deepEqual(ids(buildNodeContextMenu({ id: 'n' }, { onRemoveFromFolder: remove.spy })), []);
  assert.deepEqual(ids(buildNodeContextMenu(node, {})), []);

  const items = buildNodeContextMenu(node, { onRemoveFromFolder: remove.spy });
  assert.deepEqual(ids(items), ['node.removeFromFolder']);
  assert.deepEqual(shape(items[0]), {
    id: 'node.removeFromFolder',
    label: 'Remove From Folder',
    icon: 'folder_off',
    separatorBefore: true,
  });
  items[0].onSelect();
  assert.deepEqual(remove.calls, [[node]]);
});

test('buildNodeContextMenu keeps the documented order for a full menu', () => {
  const items = buildNodeContextMenu(node, {
    onSelect: () => {},
    onOpenTerminal: () => {},
    onOpenLogs: () => {},
    onCopy: () => {},
    onRemoveFromFolder: () => {},
    onEdit: () => {},
    onDelete: () => {},
  });
  assert.deepEqual(ids(items), [
    'node.select',
    'node.terminal',
    'node.logs',
    'node.copyName',
    'node.copyId',
    'node.copyIp',
    'node.copyTailscaleHost',
    'node.removeFromFolder',
    'node.edit',
    'node.delete',
  ]);
});

test('every buildNodeContextMenu onSelect calls its matching action with the node', () => {
  const selectSpy = makeSpy();
  const terminal = makeSpy();
  const logs = makeSpy();
  const copy = makeSpy();
  const remove = makeSpy();
  const edit = makeSpy();
  const del = makeSpy();
  const items = buildNodeContextMenu(node, {
    onSelect: selectSpy.spy,
    onOpenTerminal: terminal.spy,
    onOpenLogs: logs.spy,
    onCopy: copy.spy,
    onRemoveFromFolder: remove.spy,
    onEdit: edit.spy,
    onDelete: del.spy,
  });
  for (const item of items) item.onSelect();
  assert.deepEqual(selectSpy.calls, [[node]]);
  assert.deepEqual(terminal.calls, [[node]]);
  assert.deepEqual(logs.calls, [[node]]);
  assert.deepEqual(copy.calls, [
    ['alpha', 'Name'],
    ['node-1', 'Node ID'],
    ['100.64.0.10', 'IP Address'],
    ['alpha.leo-banjo.ts.net', 'Tailscale Host'],
  ]);
  assert.deepEqual(remove.calls, [[node]]);
  assert.deepEqual(edit.calls, [[node]]);
  assert.deepEqual(del.calls, [[node]]);
});

// ---------------------------------------------------------------------------
// buildTagContextMenu
// ---------------------------------------------------------------------------

test('buildTagContextMenu returns an empty list without actions', () => {
  assert.deepEqual(buildTagContextMenu('tag:worker', 'chunk-1', {}), []);
});

test('buildTagContextMenu copies the tag name', () => {
  const copy = makeSpy();
  const items = buildTagContextMenu('tag:worker', null, { onCopy: copy.spy });
  assert.deepEqual(ids(items), ['tag.copyName']);
  assert.deepEqual(shape(items[0]), {
    id: 'tag.copyName',
    label: 'Copy Tag Name',
    icon: 'content_copy',
    disabled: false,
  });
  items[0].onSelect();
  assert.deepEqual(copy.calls, [['tag:worker', 'Tag Name']]);
});

test('buildTagContextMenu disables copying an empty tag name', () => {
  const copy = makeSpy();
  const items = buildTagContextMenu('', null, { onCopy: copy.spy });
  assert.equal(items[0].disabled, true);
  items[0].onSelect();
  assert.deepEqual(copy.calls, [['', 'Tag Name']]);
});

test('buildTagContextMenu refreshes members', () => {
  const refresh = makeSpy();
  const items = buildTagContextMenu('tag:worker', null, { onRefresh: refresh.spy });
  assert.deepEqual(ids(items), ['tag.refresh']);
  assert.deepEqual(shape(items[0]), { id: 'tag.refresh', label: 'Refresh Members', icon: 'refresh' });
  items[0].onSelect();
  assert.deepEqual(refresh.calls, [['tag:worker']]);
});

test('buildTagContextMenu only offers delete-chunk for a real chunk id and an action', () => {
  const del = makeSpy();
  assert.deepEqual(ids(buildTagContextMenu('tag:worker', null, { onDeleteChunk: del.spy })), []);
  assert.deepEqual(ids(buildTagContextMenu('tag:worker', '', { onDeleteChunk: del.spy })), []);
  assert.deepEqual(ids(buildTagContextMenu('tag:worker', 'chunk-1', {})), []);

  const items = buildTagContextMenu('tag:worker', 'chunk-1', { onDeleteChunk: del.spy });
  assert.deepEqual(ids(items), ['tag.deleteChunk']);
  assert.deepEqual(shape(items[0]), {
    id: 'tag.deleteChunk',
    label: 'Stop Following Tag',
    icon: 'link_off',
    danger: true,
    separatorBefore: true,
  });
  items[0].onSelect();
  assert.deepEqual(del.calls, [['chunk-1', 'tag:worker']]);
});

test('buildTagContextMenu keeps copy, refresh, delete-chunk order', () => {
  const items = buildTagContextMenu('tag:worker', 'chunk-1', {
    onCopy: () => {},
    onRefresh: () => {},
    onDeleteChunk: () => {},
  });
  assert.deepEqual(ids(items), ['tag.copyName', 'tag.refresh', 'tag.deleteChunk']);
});

// ---------------------------------------------------------------------------
// buildFolderContextMenu
// ---------------------------------------------------------------------------

const folder = { id: 'folder-1', name: 'Cold Storage' };

test('buildFolderContextMenu returns an empty list without actions', () => {
  assert.deepEqual(buildFolderContextMenu(folder, {}), []);
});

test('buildFolderContextMenu copies the folder name', () => {
  const copy = makeSpy();
  const items = buildFolderContextMenu(folder, { onCopy: copy.spy });
  assert.deepEqual(ids(items), ['folder.copyName']);
  assert.deepEqual(shape(items[0]), {
    id: 'folder.copyName',
    label: 'Copy Folder Name',
    icon: 'content_copy',
    disabled: false,
  });
  items[0].onSelect();
  assert.deepEqual(copy.calls, [['Cold Storage', 'Folder Name']]);
});

test('buildFolderContextMenu renames with the folder id and name', () => {
  const rename = makeSpy();
  const items = buildFolderContextMenu(folder, { onRename: rename.spy });
  assert.deepEqual(ids(items), ['folder.rename']);
  assert.deepEqual(shape(items[0]), { id: 'folder.rename', label: 'Rename Folder…', icon: 'edit' });
  items[0].onSelect();
  assert.deepEqual(rename.calls, [['folder-1', 'Cold Storage']]);
});

test('buildFolderContextMenu deletes by id with danger styling', () => {
  const del = makeSpy();
  const items = buildFolderContextMenu(folder, { onDelete: del.spy });
  assert.deepEqual(ids(items), ['folder.delete']);
  assert.deepEqual(shape(items[0]), {
    id: 'folder.delete',
    label: 'Delete Folder',
    icon: 'delete',
    danger: true,
    separatorBefore: true,
  });
  items[0].onSelect();
  assert.deepEqual(del.calls, [['folder-1']]);
});

test('buildFolderContextMenu keeps copy, rename, delete order', () => {
  const items = buildFolderContextMenu(folder, {
    onCopy: () => {},
    onRename: () => {},
    onDelete: () => {},
  });
  assert.deepEqual(ids(items), ['folder.copyName', 'folder.rename', 'folder.delete']);
});

// ---------------------------------------------------------------------------
// buildContainerContextMenu
// ---------------------------------------------------------------------------

const runningContainer = { id: 'ctr-1', name: 'web', image: 'nginx:latest', status: 'Up 3 minutes' };
const stoppedContainer = { id: 'ctr-2', name: 'db', image: 'postgres:16', status: 'Exited (0)' };

test('buildContainerContextMenu returns an empty list without actions', () => {
  assert.deepEqual(buildContainerContextMenu(runningContainer, {}), []);
});

test('buildContainerContextMenu disables start and enables stop/restart for a running container', () => {
  const items = buildContainerContextMenu(runningContainer, {
    onStart: () => {},
    onStop: () => {},
    onRestart: () => {},
  });
  assert.deepEqual(ids(items), ['container.start', 'container.stop', 'container.restart']);
  assert.deepEqual(shape(items[0]), {
    id: 'container.start',
    label: 'Start Container',
    icon: 'play_arrow',
    disabled: true,
  });
  assert.deepEqual(shape(items[1]), {
    id: 'container.stop',
    label: 'Stop Container',
    icon: 'stop_circle',
    disabled: false,
  });
  assert.deepEqual(shape(items[2]), {
    id: 'container.restart',
    label: 'Restart Container',
    icon: 'restart_alt',
    disabled: false,
  });
});

test('buildContainerContextMenu enables start and disables stop/restart for a stopped container', () => {
  const items = buildContainerContextMenu(stoppedContainer, {
    onStart: () => {},
    onStop: () => {},
    onRestart: () => {},
  });
  assert.deepEqual(items.map((item) => item.disabled), [false, true, true]);
});

test('buildContainerContextMenu marks the exec session with a separator and lists logs', () => {
  const exec = makeSpy();
  const logs = makeSpy();
  const items = buildContainerContextMenu(runningContainer, { onExec: exec.spy, onLogs: logs.spy });
  assert.deepEqual(ids(items), ['container.exec', 'container.logs']);
  assert.deepEqual(shape(items[0]), {
    id: 'container.exec',
    label: 'Open Exec Session',
    icon: 'terminal',
    separatorBefore: true,
  });
  assert.deepEqual(shape(items[1]), { id: 'container.logs', label: 'View Container Logs', icon: 'article' });
  items[0].onSelect();
  items[1].onSelect();
  assert.deepEqual(exec.calls, [[runningContainer]]);
  assert.deepEqual(logs.calls, [[runningContainer]]);
});

test('buildContainerContextMenu copies name and image always, id only when present', () => {
  const copy = makeSpy();
  const withId = buildContainerContextMenu(runningContainer, { onCopy: copy.spy });
  assert.deepEqual(ids(withId), ['container.copyName', 'container.copyId', 'container.copyImage']);
  const withoutId = buildContainerContextMenu({ name: 'web', image: 'nginx' }, { onCopy: copy.spy });
  assert.deepEqual(ids(withoutId), ['container.copyName', 'container.copyImage']);
  for (const item of withId) item.onSelect();
  assert.deepEqual(copy.calls, [
    ['web', 'Container Name'],
    ['ctr-1', 'Container ID'],
    ['nginx:latest', 'Image Reference'],
  ]);
});

test('buildContainerContextMenu disables copy entries with missing values', () => {
  const copy = makeSpy();
  const items = buildContainerContextMenu(undefined, { onCopy: copy.spy });
  assert.deepEqual(ids(items), ['container.copyName', 'container.copyImage']);
  for (const item of items) assert.equal(item.disabled, true);
  for (const item of items) item.onSelect();
  assert.deepEqual(copy.calls, [
    ['', 'Container Name'],
    ['', 'Image Reference'],
  ]);
});

test('every buildContainerContextMenu onSelect passes the container', () => {
  const start = makeSpy();
  const stop = makeSpy();
  const restart = makeSpy();
  const exec = makeSpy();
  const logs = makeSpy();
  const items = buildContainerContextMenu(runningContainer, {
    onStart: start.spy,
    onStop: stop.spy,
    onRestart: restart.spy,
    onExec: exec.spy,
    onLogs: logs.spy,
  });
  for (const item of items) item.onSelect();
  for (const spy of [start, stop, restart, exec, logs]) {
    assert.deepEqual(spy.calls, [[runningContainer]]);
  }
});

test('buildContainerContextMenu keeps the documented order for a full menu', () => {
  const items = buildContainerContextMenu(runningContainer, {
    onStart: () => {},
    onStop: () => {},
    onRestart: () => {},
    onExec: () => {},
    onLogs: () => {},
    onCopy: () => {},
  });
  assert.deepEqual(ids(items), [
    'container.start',
    'container.stop',
    'container.restart',
    'container.exec',
    'container.logs',
    'container.copyName',
    'container.copyId',
    'container.copyImage',
  ]);
});

// ---------------------------------------------------------------------------
// buildTaskContextMenu
// ---------------------------------------------------------------------------

const task = { id: 'task-1', description: 'Deploy nginx', nodeTarget: '100.64.0.5' };

test('buildTaskContextMenu returns an empty list without actions', () => {
  assert.deepEqual(buildTaskContextMenu(task, {}), []);
});

test('buildTaskContextMenu opens task details', () => {
  const details = makeSpy();
  const items = buildTaskContextMenu(task, { onOpenDetails: details.spy });
  assert.deepEqual(ids(items), ['task.details']);
  assert.deepEqual(shape(items[0]), { id: 'task.details', label: 'Open Task Details', icon: 'open_in_new' });
  items[0].onSelect();
  assert.deepEqual(details.calls, [[task]]);
});

test('buildTaskContextMenu copies id, description and target host', () => {
  const copy = makeSpy();
  const items = buildTaskContextMenu(task, { onCopy: copy.spy });
  assert.deepEqual(ids(items), ['task.copyId', 'task.copyDescription', 'task.copyTarget']);
  for (const item of items) assert.equal(item.disabled, false);
  for (const item of items) item.onSelect();
  assert.deepEqual(copy.calls, [
    ['task-1', 'Task ID'],
    ['Deploy nginx', 'Description'],
    ['100.64.0.5', 'Target Host'],
  ]);
});

test('buildTaskContextMenu disables copy entries with missing fields', () => {
  const copy = makeSpy();
  const items = buildTaskContextMenu(undefined, { onCopy: copy.spy });
  assert.deepEqual(ids(items), ['task.copyId', 'task.copyDescription', 'task.copyTarget']);
  for (const item of items) assert.equal(item.disabled, true);
  for (const item of items) item.onSelect();
  assert.deepEqual(copy.calls, [
    ['', 'Task ID'],
    ['', 'Description'],
    ['', 'Target Host'],
  ]);
});

test('buildTaskContextMenu keeps details before copy items', () => {
  const items = buildTaskContextMenu(task, { onOpenDetails: () => {}, onCopy: () => {} });
  assert.deepEqual(ids(items), ['task.details', 'task.copyId', 'task.copyDescription', 'task.copyTarget']);
});

// ---------------------------------------------------------------------------
// buildShareContextMenu
// ---------------------------------------------------------------------------

const share = { name: 'media', path: '/mnt/media', protocol: 'nfs' };

test('buildShareContextMenu returns an empty list without actions', () => {
  assert.deepEqual(buildShareContextMenu(share, {}), []);
});

test('buildShareContextMenu edits and refreshes the share', () => {
  const edit = makeSpy();
  const refresh = makeSpy();
  const items = buildShareContextMenu(share, { onEdit: edit.spy, onRefresh: refresh.spy });
  assert.deepEqual(ids(items), ['share.edit', 'share.refresh']);
  assert.deepEqual(shape(items[0]), { id: 'share.edit', label: 'Edit Share…', icon: 'edit' });
  assert.deepEqual(shape(items[1]), { id: 'share.refresh', label: 'Refresh Share List', icon: 'refresh' });
  items[0].onSelect();
  items[1].onSelect();
  assert.deepEqual(edit.calls, [[share]]);
  assert.deepEqual(refresh.calls, [[share]]);
});

test('buildShareContextMenu copies name, path and protocol', () => {
  const copy = makeSpy();
  const items = buildShareContextMenu(share, { onCopy: copy.spy });
  assert.deepEqual(ids(items), ['share.copyName', 'share.copyPath', 'share.copyProtocol']);
  for (const item of items) assert.equal(item.disabled, false);
  for (const item of items) item.onSelect();
  assert.deepEqual(copy.calls, [
    ['media', 'Share Name'],
    ['/mnt/media', 'Exported Path'],
    ['nfs', 'Protocol'],
  ]);
});

test('buildShareContextMenu disables copy entries with missing fields', () => {
  const copy = makeSpy();
  const items = buildShareContextMenu(undefined, { onCopy: copy.spy });
  assert.deepEqual(ids(items), ['share.copyName', 'share.copyPath', 'share.copyProtocol']);
  for (const item of items) assert.equal(item.disabled, true);
  for (const item of items) item.onSelect();
  assert.deepEqual(copy.calls, [
    ['', 'Share Name'],
    ['', 'Exported Path'],
    ['', 'Protocol'],
  ]);
});

test('buildShareContextMenu keeps edit, refresh, copy order', () => {
  const items = buildShareContextMenu(share, { onEdit: () => {}, onRefresh: () => {}, onCopy: () => {} });
  assert.deepEqual(ids(items), [
    'share.edit',
    'share.refresh',
    'share.copyName',
    'share.copyPath',
    'share.copyProtocol',
  ]);
});
