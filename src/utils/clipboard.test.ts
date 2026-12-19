import test, { type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import {
  TOAST_EVENT_NAME,
  emitToast,
  copyTextToClipboard,
  type ToastPayload,
} from './clipboard.ts';

type GlobalName = 'window' | 'document' | 'navigator';

/**
 * Install fake globals for a single test and restore the previous state
 * afterwards, including deleting globals that did not exist before.
 */
function installGlobals(t: TestContext, values: Partial<Record<GlobalName, unknown>>): void {
  const saved: Array<{ name: GlobalName; descriptor: PropertyDescriptor | undefined }> = [];
  for (const name of Object.keys(values) as GlobalName[]) {
    saved.push({ name, descriptor: Object.getOwnPropertyDescriptor(globalThis, name) });
    const value = values[name];
    if (value === undefined) {
      Reflect.deleteProperty(globalThis, name);
    } else {
      Object.defineProperty(globalThis, name, {
        value,
        configurable: true,
        writable: true,
        enumerable: true,
      });
    }
  }
  t.after(() => {
    for (const { name, descriptor } of saved) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else Reflect.deleteProperty(globalThis, name);
    }
  });
}

interface FakeWindow {
  events: CustomEvent<ToastPayload>[];
  dispatchEvent(event: Event): boolean;
}

function fakeWindow(): FakeWindow {
  const events: CustomEvent<ToastPayload>[] = [];
  return {
    events,
    dispatchEvent(event: Event) {
      events.push(event as CustomEvent<ToastPayload>);
      return true;
    },
  };
}

function toastDetails(win: FakeWindow): ToastPayload[] {
  return win.events.map((event) => event.detail);
}

interface FakeArea {
  value: string;
  attributes: Record<string, string>;
  style: Record<string, string>;
  selected: number;
  setAttribute(name: string, value: string): void;
  select(): void;
}

interface FakeDocument {
  createElement(tag: string): FakeArea;
  body: {
    appendChild(node: unknown): unknown;
    removeChild(node: unknown): unknown;
  };
  execCommand?: (command: string) => boolean;
}

interface LegacyRecorder {
  area: FakeArea;
  created: string[];
  appended: unknown[];
  removed: unknown[];
  execCalls: string[];
}

/** Install a fake `document` wired to a recorder for the legacy copy path. */
function installFakeDocument(
  t: TestContext,
  opts: { execCommand?: boolean; createElementThrows?: boolean; appendChildThrows?: boolean } = {},
): LegacyRecorder {
  const area: FakeArea = {
    value: '',
    attributes: {},
    style: {},
    selected: 0,
    setAttribute(name: string, value: string) {
      this.attributes[name] = value;
    },
    select() {
      this.selected += 1;
    },
  };
  const recorder: LegacyRecorder = { area, created: [], appended: [], removed: [], execCalls: [] };
  const doc: FakeDocument = {
    createElement(tag: string) {
      if (opts.createElementThrows) throw new Error('createElement failed');
      recorder.created.push(tag);
      return area;
    },
    body: {
      appendChild(node: unknown) {
        if (opts.appendChildThrows) throw new Error('appendChild failed');
        recorder.appended.push(node);
        return node;
      },
      removeChild(node: unknown) {
        recorder.removed.push(node);
        return node;
      },
    },
  };
  if (opts.execCommand !== undefined) {
    const result = opts.execCommand;
    doc.execCommand = (command: string) => {
      recorder.execCalls.push(command);
      return result;
    };
  }
  installGlobals(t, { document: doc });
  return recorder;
}

const payload: ToastPayload = { type: 'success', title: 'Copied', message: 'Value: hello' };

// ---------------------------------------------------------------------------
// emitToast
// ---------------------------------------------------------------------------

test('emitToast does nothing when window is undefined', (t) => {
  installGlobals(t, { window: undefined });
  assert.doesNotThrow(() => emitToast(payload));
});

test('emitToast does nothing when window cannot dispatch events', (t) => {
  installGlobals(t, { window: {} });
  assert.doesNotThrow(() => emitToast(payload));
});

test('emitToast dispatches exactly one TOAST_EVENT_NAME CustomEvent carrying the payload', (t) => {
  const win = fakeWindow();
  installGlobals(t, { window: win });
  emitToast(payload);
  assert.equal(win.events.length, 1);
  const [event] = win.events;
  assert.ok(event instanceof CustomEvent);
  assert.equal(event.type, TOAST_EVENT_NAME);
  assert.deepEqual(event.detail, payload);
});

test('emitToast swallows a throwing dispatchEvent', (t) => {
  installGlobals(t, {
    window: {
      dispatchEvent() {
        throw new Error('dispatch failed');
      },
    },
  });
  assert.doesNotThrow(() => emitToast(payload));
});

test('emitToast swallows a throwing CustomEvent constructor', (t) => {
  const win = fakeWindow();
  installGlobals(t, { window: win });
  const original = Object.getOwnPropertyDescriptor(globalThis, 'CustomEvent');
  Object.defineProperty(globalThis, 'CustomEvent', {
    value: class {
      constructor() {
        throw new Error('CustomEvent unavailable');
      }
    },
    configurable: true,
    writable: true,
  });
  try {
    assert.doesNotThrow(() => emitToast(payload));
    assert.equal(win.events.length, 0);
  } finally {
    if (original) Object.defineProperty(globalThis, 'CustomEvent', original);
    else Reflect.deleteProperty(globalThis, 'CustomEvent');
  }
});

// ---------------------------------------------------------------------------
// copyTextToClipboard - empty input
// ---------------------------------------------------------------------------

test('copyTextToClipboard warns and skips the clipboard for empty text', async (t) => {
  const win = fakeWindow();
  const writes: string[] = [];
  installGlobals(t, {
    window: win,
    navigator: {
      clipboard: {
        writeText: async (text: string) => {
          writes.push(text);
        },
      },
    },
  });
  assert.equal(await copyTextToClipboard(''), false);
  assert.deepEqual(writes, []);
  assert.deepEqual(toastDetails(win), [
    { type: 'warning', title: 'Nothing to copy', message: 'Value is empty.' },
  ]);
});

test('copyTextToClipboard names the label when the text is empty', async (t) => {
  const win = fakeWindow();
  installGlobals(t, { window: win });
  assert.equal(await copyTextToClipboard('', 'Hostname'), false);
  assert.deepEqual(toastDetails(win), [
    { type: 'warning', title: 'Nothing to copy', message: 'Hostname is empty.' },
  ]);
});

// ---------------------------------------------------------------------------
// copyTextToClipboard - modern clipboard path
// ---------------------------------------------------------------------------

test('copyTextToClipboard writes verbatim through navigator.clipboard and reports success', async (t) => {
  const win = fakeWindow();
  const writes: string[] = [];
  installGlobals(t, {
    window: win,
    navigator: {
      clipboard: {
        writeText: async (text: string) => {
          writes.push(text);
        },
      },
    },
  });
  const text = '  spaced\ntext  ';
  assert.equal(await copyTextToClipboard(text), true);
  assert.deepEqual(writes, [text]);
  assert.deepEqual(toastDetails(win), [
    { type: 'success', title: 'Copied', message: `Value: ${text}` },
  ]);
});

test('copyTextToClipboard uses the supplied label in the success toast', async (t) => {
  const win = fakeWindow();
  installGlobals(t, {
    window: win,
    navigator: { clipboard: { writeText: async () => {} } },
  });
  assert.equal(await copyTextToClipboard('abc', 'Hostname'), true);
  assert.deepEqual(toastDetails(win), [
    { type: 'success', title: 'Copied', message: 'Hostname: abc' },
  ]);
});

// ---------------------------------------------------------------------------
// copyTextToClipboard - legacy fallback path
// ---------------------------------------------------------------------------

/** Assert a rejected/unavailable modern clipboard still copies via execCommand. */
async function expectLegacySuccess(
  t: TestContext,
  globals: Partial<Record<GlobalName, unknown>>,
): Promise<void> {
  const win = fakeWindow();
  installGlobals(t, { window: win, ...globals });
  const recorder = installFakeDocument(t, { execCommand: true });
  assert.equal(await copyTextToClipboard('legacy text'), true);
  assert.deepEqual(recorder.created, ['textarea']);
  assert.equal(recorder.area.value, 'legacy text');
  assert.deepEqual(recorder.area.attributes, { readonly: 'true' });
  assert.deepEqual(recorder.area.style, { position: 'fixed', top: '-1000px', opacity: '0' });
  assert.equal(recorder.area.selected, 1);
  assert.deepEqual(recorder.appended, [recorder.area]);
  assert.deepEqual(recorder.removed, [recorder.area]);
  assert.deepEqual(recorder.execCalls, ['copy']);
  assert.deepEqual(toastDetails(win), [
    { type: 'success', title: 'Copied', message: 'Value: legacy text' },
  ]);
}

test('copyTextToClipboard falls back when navigator is undefined', async (t) => {
  await expectLegacySuccess(t, { navigator: undefined });
});

test('copyTextToClipboard falls back when navigator.clipboard is undefined', async (t) => {
  await expectLegacySuccess(t, { navigator: {} });
});

test('copyTextToClipboard falls back when clipboard.writeText is not a function', async (t) => {
  await expectLegacySuccess(t, { navigator: { clipboard: { writeText: 'not a function' } } });
});

test('copyTextToClipboard falls back when clipboard.writeText rejects', async (t) => {
  await expectLegacySuccess(t, {
    navigator: {
      clipboard: {
        writeText: async () => {
          throw new Error('denied');
        },
      },
    },
  });
});

// ---------------------------------------------------------------------------
// copyTextToClipboard - failure and exception safety
// ---------------------------------------------------------------------------

test('copyTextToClipboard reports an error when execCommand refuses', async (t) => {
  const win = fakeWindow();
  installGlobals(t, { window: win, navigator: undefined });
  const recorder = installFakeDocument(t, { execCommand: false });
  assert.equal(await copyTextToClipboard('nope', 'Hostname'), false);
  assert.deepEqual(recorder.appended, [recorder.area]);
  assert.deepEqual(recorder.removed, [recorder.area]);
  assert.deepEqual(toastDetails(win), [
    {
      type: 'error',
      title: 'Copy Failed',
      message: 'The browser refused clipboard access for Hostname.',
    },
  ]);
});

test('copyTextToClipboard reports an error when execCommand is missing', async (t) => {
  const win = fakeWindow();
  installGlobals(t, { window: win, navigator: undefined });
  const recorder = installFakeDocument(t);
  assert.equal(await copyTextToClipboard('nope'), false);
  assert.deepEqual(recorder.appended, [recorder.area]);
  assert.deepEqual(recorder.removed, [recorder.area]);
  assert.deepEqual(toastDetails(win), [
    {
      type: 'error',
      title: 'Copy Failed',
      message: 'The browser refused clipboard access for Value.',
    },
  ]);
});

test('copyTextToClipboard reports an error without a legacy attempt when document is undefined', async (t) => {
  const win = fakeWindow();
  installGlobals(t, { window: win, navigator: undefined, document: undefined });
  assert.equal(await copyTextToClipboard('text'), false);
  assert.deepEqual(toastDetails(win), [
    {
      type: 'error',
      title: 'Copy Failed',
      message: 'The browser refused clipboard access for Value.',
    },
  ]);
});

test('the legacy fallback is exception safe when createElement throws', async (t) => {
  const win = fakeWindow();
  installGlobals(t, { window: win, navigator: undefined });
  installFakeDocument(t, { execCommand: true, createElementThrows: true });
  assert.equal(await copyTextToClipboard('text'), false);
  assert.equal(win.events.length, 1);
  assert.equal(win.events[0].detail.title, 'Copy Failed');
});

test('the legacy fallback is exception safe when appendChild throws', async (t) => {
  const win = fakeWindow();
  installGlobals(t, { window: win, navigator: undefined });
  const recorder = installFakeDocument(t, { execCommand: true, appendChildThrows: true });
  assert.equal(await copyTextToClipboard('text'), false);
  assert.deepEqual(recorder.appended, []);
  assert.deepEqual(recorder.removed, []);
  assert.deepEqual(recorder.execCalls, []);
  assert.equal(win.events.length, 1);
  assert.equal(win.events[0].detail.title, 'Copy Failed');
});
