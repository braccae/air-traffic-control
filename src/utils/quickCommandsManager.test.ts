import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  DEFAULT_QUICK_COMMANDS,
  QUICK_COMMAND_STORAGE_KEY,
  QUICK_COMMAND_EVENT,
  loadQuickCommands,
  saveQuickCommands,
  addQuickCommand,
  updateQuickCommand,
  deleteQuickCommand,
  resetQuickCommands,
  type QuickCommandItem,
} from './quickCommandsManager.ts';

class MockStorage {
  private store = new Map<string, string>();

  getItem(key: string): string | null {
    return this.store.get(key) ?? null;
  }

  setItem(key: string, value: string): void {
    this.store.set(key, value);
  }

  removeItem(key: string): void {
    this.store.delete(key);
  }

  clear(): void {
    this.store.clear();
  }
}

class MockEventTarget {
  public dispatchedEvents: Array<{ type: string; detail?: unknown }> = [];

  dispatchEvent(event: Event): boolean {
    const detail = (event as CustomEvent).detail;
    this.dispatchedEvents.push({ type: event.type, detail });
    return true;
  }
}

/** Temporarily replaces a global property and returns a restore function. */
function replaceGlobal(key: string, descriptor: PropertyDescriptor): () => void {
  const original = Object.getOwnPropertyDescriptor(globalThis, key);
  Object.defineProperty(globalThis, key, { configurable: true, ...descriptor });
  return () => {
    if (original) {
      Object.defineProperty(globalThis, key, original);
    } else {
      delete (globalThis as unknown as Record<string, unknown>)[key];
    }
  };
}

describe('quickCommandsManager', () => {
  it('loads default quick commands when storage is empty', () => {
    const storage = new MockStorage();
    const commands = loadQuickCommands(storage);

    assert.equal(commands.length, DEFAULT_QUICK_COMMANDS.length);
    assert.equal(commands[0].label, 'htop');
    assert.equal(commands[0].cmd, 'htop');
    assert.equal(commands[1].label, 'podman ps');
    assert.equal(commands[1].cmd, 'podman ps');
    assert(commands.some((c) => c.label === 'ip a'));
    assert(commands.some((c) => c.label === 'df -h'));
  });

  it('loads saved commands from localStorage', () => {
    const storage = new MockStorage();
    const customList: QuickCommandItem[] = [
      {
        id: 'cmd-custom-1',
        label: 'zpool status',
        cmd: 'zpool status -v',
        description: 'Check ZFS storage pool health',
        category: 'storage',
      },
      {
        id: 'cmd-custom-2',
        label: 'tailscale status',
        cmd: 'tailscale status',
        description: 'Tailnet mesh node connectivity',
        category: 'network',
      },
    ];
    storage.setItem(QUICK_COMMAND_STORAGE_KEY, JSON.stringify(customList));

    const loaded = loadQuickCommands(storage);
    assert.equal(loaded.length, 2);
    assert.equal(loaded[0].label, 'zpool status');
    assert.equal(loaded[0].cmd, 'zpool status -v');
    assert.equal(loaded[0].category, 'storage');
    assert.equal(loaded[1].label, 'tailscale status');
  });

  it('falls back to defaults if stored data is corrupted JSON', () => {
    const storage = new MockStorage();
    storage.setItem(QUICK_COMMAND_STORAGE_KEY, '{not-valid-json');

    const loaded = loadQuickCommands(storage);
    assert.equal(loaded.length, DEFAULT_QUICK_COMMANDS.length);
    assert.equal(loaded[0].label, 'htop');
  });

  it('falls back to defaults if stored data is an empty array', () => {
    const storage = new MockStorage();
    storage.setItem(QUICK_COMMAND_STORAGE_KEY, '[]');

    const loaded = loadQuickCommands(storage);
    assert.equal(loaded.length, DEFAULT_QUICK_COMMANDS.length);
  });

  it('saves quick commands to storage and broadcasts custom event', () => {
    const storage = new MockStorage();
    const eventTarget = new MockEventTarget();

    const sample: QuickCommandItem[] = [
      { id: '1', label: 'uptime', cmd: 'uptime', category: 'system' },
    ];

    saveQuickCommands(sample, storage, eventTarget);

    assert.equal(
      storage.getItem(QUICK_COMMAND_STORAGE_KEY),
      JSON.stringify(sample)
    );
    assert.equal(eventTarget.dispatchedEvents.length, 1);
    assert.equal(eventTarget.dispatchedEvents[0].type, QUICK_COMMAND_EVENT);
    assert.deepEqual(eventTarget.dispatchedEvents[0].detail, sample);
  });

  it('adds a quick command with a generated unique ID', () => {
    const storage = new MockStorage();
    const eventTarget = new MockEventTarget();

    const updated = addQuickCommand(
      {
        label: 'docker ps',
        cmd: 'docker ps -a',
        description: 'Show all docker containers',
        category: 'containers',
      },
      storage,
      eventTarget
    );

    assert.equal(updated.length, DEFAULT_QUICK_COMMANDS.length + 1);
    const added = updated[updated.length - 1];
    assert.equal(added.label, 'docker ps');
    assert.equal(added.cmd, 'docker ps -a');
    assert.equal(added.description, 'Show all docker containers');
    assert.equal(added.category, 'containers');
    assert(typeof added.id === 'string' && added.id.length > 0);

    // Verify persisted
    const reloaded = loadQuickCommands(storage);
    assert.equal(reloaded.length, updated.length);
    assert.equal(reloaded[reloaded.length - 1].label, 'docker ps');
  });

  it('updates an existing quick command by id', () => {
    const storage = new MockStorage();
    const eventTarget = new MockEventTarget();

    // Start with defaults
    const initial = loadQuickCommands(storage);
    const targetId = initial[0].id; // 'qc-htop'

    const updated = updateQuickCommand(
      targetId,
      {
        label: 'htop (filtered)',
        cmd: 'htop -u root',
        description: 'View root processes only',
      },
      storage,
      eventTarget
    );

    assert.equal(updated.length, initial.length);
    const modified = updated.find((c) => c.id === targetId);
    assert(modified);
    assert.equal(modified.label, 'htop (filtered)');
    assert.equal(modified.cmd, 'htop -u root');
    assert.equal(modified.description, 'View root processes only');
    assert.equal(modified.category, 'system'); // Preserved original category

    // Verify stored
    const reloaded = loadQuickCommands(storage);
    const reloadedItem = reloaded.find((c) => c.id === targetId);
    assert.equal(reloadedItem?.cmd, 'htop -u root');
  });

  it('deletes a quick command by id', () => {
    const storage = new MockStorage();
    const eventTarget = new MockEventTarget();

    const initial = loadQuickCommands(storage);
    const targetId = initial[0].id;

    const updated = deleteQuickCommand(targetId, storage, eventTarget);
    assert.equal(updated.length, initial.length - 1);
    assert(!updated.some((c) => c.id === targetId));

    // Verify stored
    const reloaded = loadQuickCommands(storage);
    assert.equal(reloaded.length, initial.length - 1);
    assert(!reloaded.some((c) => c.id === targetId));
  });

  it('resets commands to homelab defaults', () => {
    const storage = new MockStorage();
    const eventTarget = new MockEventTarget();

    // Add a custom command first
    addQuickCommand(
      { label: 'custom', cmd: 'echo custom', category: 'custom' },
      storage,
      eventTarget
    );
    assert.equal(loadQuickCommands(storage).length, DEFAULT_QUICK_COMMANDS.length + 1);

    // Now reset
    const reset = resetQuickCommands(storage, eventTarget);
    assert.equal(reset.length, DEFAULT_QUICK_COMMANDS.length);
    assert.equal(reset[0].label, 'htop');

    // Reload check
    const reloaded = loadQuickCommands(storage);
    assert.equal(reloaded.length, DEFAULT_QUICK_COMMANDS.length);
  });

  it('uses the global localStorage when no storage argument is given', () => {
    const storage = new MockStorage();
    storage.setItem(
      QUICK_COMMAND_STORAGE_KEY,
      JSON.stringify([{ id: 'global-1', label: 'global', cmd: 'global-cmd' }])
    );
    const restore = replaceGlobal('localStorage', { value: storage });
    try {
      const loaded = loadQuickCommands();
      assert.equal(loaded.length, 1);
      assert.equal(loaded[0].label, 'global');
    } finally {
      restore();
    }
  });

  it('falls back to defaults when reading the global localStorage throws', () => {
    const restore = replaceGlobal('localStorage', {
      get() {
        throw new Error('SecurityError');
      },
    });
    try {
      const loaded = loadQuickCommands();
      assert.equal(loaded.length, DEFAULT_QUICK_COMMANDS.length);
      assert.equal(loaded[0].label, 'htop');
    } finally {
      restore();
    }
  });

  it('returns defaults when neither storage nor a storage global exists', () => {
    const restore = replaceGlobal('localStorage', { value: undefined });
    try {
      const loaded = loadQuickCommands();
      assert.equal(loaded.length, DEFAULT_QUICK_COMMANDS.length);
    } finally {
      restore();
    }
  });

  it('dispatches on the global window when no event target is given', () => {
    const dispatched: Event[] = [];
    const windowStub = {
      dispatchEvent(event: Event): boolean {
        dispatched.push(event);
        return true;
      },
    };
    const restore = replaceGlobal('window', { value: windowStub });
    try {
      const sample: QuickCommandItem[] = [
        { id: '1', label: 'uptime', cmd: 'uptime' },
      ];
      saveQuickCommands(sample, new MockStorage());
      assert.equal(dispatched.length, 1);
      assert.equal(dispatched[0].type, QUICK_COMMAND_EVENT);
      assert.deepEqual((dispatched[0] as CustomEvent).detail, sample);
    } finally {
      restore();
    }
  });

  it('skips dispatch when reading the global window throws', () => {
    const restore = replaceGlobal('window', {
      get() {
        throw new Error('no window here');
      },
    });
    try {
      const storage = new MockStorage();
      const sample: QuickCommandItem[] = [
        { id: '1', label: 'uptime', cmd: 'uptime' },
      ];
      assert.doesNotThrow(() => saveQuickCommands(sample, storage));
      assert.equal(storage.getItem(QUICK_COMMAND_STORAGE_KEY), JSON.stringify(sample));
    } finally {
      restore();
    }
  });

  it('does nothing when no storage or event target is available', () => {
    const restoreLocalStorage = replaceGlobal('localStorage', { value: undefined });
    const restoreWindow = replaceGlobal('window', { value: undefined });
    try {
      assert.doesNotThrow(() =>
        saveQuickCommands([{ id: '1', label: 'uptime', cmd: 'uptime' }])
      );
    } finally {
      restoreWindow();
      restoreLocalStorage();
    }
  });

  it('skips dispatch when CustomEvent is unavailable', () => {
    const restore = replaceGlobal('CustomEvent', { value: undefined });
    try {
      const eventTarget = new MockEventTarget();
      saveQuickCommands(
        [{ id: '1', label: 'uptime', cmd: 'uptime' }],
        new MockStorage(),
        eventTarget
      );
      assert.equal(eventTarget.dispatchedEvents.length, 0);
    } finally {
      restore();
    }
  });

  it('swallows errors thrown by dispatchEvent', () => {
    const eventTarget = {
      dispatchEvent(): boolean {
        throw new Error('dispatch failed');
      },
    };
    assert.doesNotThrow(() =>
      saveQuickCommands([{ id: '1', label: 'uptime', cmd: 'uptime' }], new MockStorage(), eventTarget)
    );
  });

  it('warns once and does not throw when setItem fails', () => {
    const originalWarn = console.warn;
    const warnings: unknown[][] = [];
    console.warn = (...args: unknown[]) => {
      warnings.push(args);
    };
    try {
      const storage = {
        getItem: () => null,
        setItem: () => {
          throw new Error('quota exceeded');
        },
      };
      assert.doesNotThrow(() =>
        saveQuickCommands([{ id: '1', label: 'uptime', cmd: 'uptime' }], storage)
      );
      assert.equal(warnings.length, 1);
      assert.equal(warnings[0][0], 'Failed to save quick commands to storage:');
      assert.equal((warnings[0][1] as Error).message, 'quota exceeded');
    } finally {
      console.warn = originalWarn;
    }
  });

  it('loads from the legacy storage key when the primary key is empty', () => {
    const storage = new MockStorage();
    storage.setItem(
      'prox_orch_quick_commands',
      JSON.stringify([{ id: 'legacy-1', label: 'legacy', cmd: 'legacy-cmd' }])
    );
    const loaded = loadQuickCommands(storage);
    assert.equal(loaded.length, 1);
    assert.equal(loaded[0].id, 'legacy-1');
    assert.equal(loaded[0].label, 'legacy');
  });

  it('falls back to defaults when stored JSON is not an array', () => {
    const storage = new MockStorage();
    storage.setItem(QUICK_COMMAND_STORAGE_KEY, '{"a":1}');
    const loaded = loadQuickCommands(storage);
    assert.equal(loaded.length, DEFAULT_QUICK_COMMANDS.length);
    assert.equal(loaded[0].label, 'htop');
  });

  it('falls back to defaults when every stored entry is invalid', () => {
    const storage = new MockStorage();
    storage.setItem(
      QUICK_COMMAND_STORAGE_KEY,
      JSON.stringify([
        {},
        null,
        'x',
        { label: '', cmd: 'x' },
        { label: 'a' },
        { label: ' a ', cmd: '  ' },
      ])
    );
    const loaded = loadQuickCommands(storage);
    assert.equal(loaded.length, DEFAULT_QUICK_COMMANDS.length);
    assert.equal(loaded[0].label, 'htop');
  });

  it('normalizes stored entries and generates ids when missing or blank', () => {
    const storage = new MockStorage();
    storage.setItem(
      QUICK_COMMAND_STORAGE_KEY,
      JSON.stringify([
        { id: '  x  ', label: '  L  ', cmd: '  C  ', description: '  D  ', category: 'system' },
        { label: '  B  ', cmd: '  E  ' },
        { id: '   ', label: 'F', cmd: 'G', description: '   ' },
      ])
    );
    const loaded = loadQuickCommands(storage);
    assert.equal(loaded.length, 3);

    assert.equal(loaded[0].id, 'x');
    assert.notEqual(loaded[0].id, '  x  ');
    assert.equal(loaded[0].label, 'L');
    assert.equal(loaded[0].cmd, 'C');
    assert.equal(loaded[0].description, 'D');
    assert.equal(loaded[0].category, 'system');

    assert(loaded[1].id.startsWith('qc-'));
    assert.equal(loaded[1].label, 'B');
    assert.equal(loaded[1].cmd, 'E');
    assert.equal(loaded[1].description, undefined);
    assert.equal(loaded[1].category, 'custom');

    assert(loaded[2].id.startsWith('qc-'));
    assert.notEqual(loaded[2].id, '   ');
    assert.notEqual(loaded[2].id, loaded[1].id);
    assert.equal(loaded[2].description, undefined);
  });

  it('generates a qc- prefixed id using crypto.randomUUID when available', () => {
    const updated = addQuickCommand({ label: 'a', cmd: 'b' }, new MockStorage());
    const added = updated[updated.length - 1];
    assert(added.id.startsWith('qc-'));
    assert.equal(updated.length, DEFAULT_QUICK_COMMANDS.length + 1);
  });

  it('generates a fallback id when crypto or randomUUID is unavailable', () => {
    const restoreCrypto = replaceGlobal('crypto', { value: undefined });
    try {
      const updated = addQuickCommand({ label: 'a', cmd: 'b' }, new MockStorage());
      assert(updated[updated.length - 1].id.startsWith('qc-'));
      assert.equal(updated.length, DEFAULT_QUICK_COMMANDS.length + 1);
    } finally {
      restoreCrypto();
    }

    const restoreNonFunction = replaceGlobal('crypto', { value: { randomUUID: 'nope' } });
    try {
      const updated = addQuickCommand({ label: 'a', cmd: 'b' }, new MockStorage());
      assert(updated[updated.length - 1].id.startsWith('qc-'));
      assert.equal(updated.length, DEFAULT_QUICK_COMMANDS.length + 1);
    } finally {
      restoreNonFunction();
    }
  });

  it('trims fields and defaults category and description when adding', () => {
    const withDescription = addQuickCommand(
      { label: '  padded  ', cmd: '  echo  ', description: '  desc  ' },
      new MockStorage()
    );
    const added = withDescription[withDescription.length - 1];
    assert.equal(added.label, 'padded');
    assert.equal(added.cmd, 'echo');
    assert.equal(added.description, 'desc');
    assert.equal(added.category, 'custom');

    const withoutDescription = addQuickCommand(
      { label: 'x', cmd: 'y' },
      new MockStorage()
    );
    assert.equal(withoutDescription[withoutDescription.length - 1].description, undefined);
  });

  it('leaves the list unchanged when updating an unknown id', () => {
    const storage = new MockStorage();
    const initial = loadQuickCommands(storage);
    const updated = updateQuickCommand('missing-id', { label: 'nope' }, storage);
    assert.deepEqual(updated, initial);
  });

  it('updates only the provided fields and preserves the rest', () => {
    const storage = new MockStorage();
    const initial = loadQuickCommands(storage);
    const target = initial[0];

    const labelOnly = updateQuickCommand(target.id, { label: '  new label  ' }, storage);
    const labelItem = labelOnly.find((c) => c.id === target.id);
    assert(labelItem);
    assert.equal(labelItem.label, 'new label');
    assert.equal(labelItem.cmd, target.cmd);
    assert.equal(labelItem.description, target.description);
    assert.equal(labelItem.category, target.category);

    const cmdOnly = updateQuickCommand(target.id, { cmd: '  new cmd  ' }, storage);
    const cmdItem = cmdOnly.find((c) => c.id === target.id);
    assert(cmdItem);
    assert.equal(cmdItem.cmd, 'new cmd');
    assert.equal(cmdItem.label, 'new label');
  });

  it('normalizes description updates, keeps category and ignores id changes', () => {
    const storage = new MockStorage();
    const initial = loadQuickCommands(storage);
    const target = initial[0];

    const cleared = updateQuickCommand(
      target.id,
      { description: '   ', category: undefined, id: 'hijacked' },
      storage
    );
    const clearedItem = cleared.find((c) => c.id === target.id);
    assert(clearedItem);
    assert.equal(clearedItem.description, undefined);
    assert.equal(clearedItem.category, target.category);
    assert.equal(clearedItem.id, target.id);
    assert(!cleared.some((c) => c.id === 'hijacked'));

    const emptied = updateQuickCommand(target.id, { description: '' }, storage);
    assert.equal(emptied.find((c) => c.id === target.id)?.description, undefined);

    const recategorized = updateQuickCommand(target.id, { category: 'network' }, storage);
    assert.equal(recategorized.find((c) => c.id === target.id)?.category, 'network');
  });

  it('keeps the list unchanged when deleting an unknown id', () => {
    const storage = new MockStorage();
    const initial = loadQuickCommands(storage);
    const updated = deleteQuickCommand('does-not-exist', storage);
    assert.equal(updated.length, initial.length);
    assert.deepEqual(updated, initial);
  });
});
