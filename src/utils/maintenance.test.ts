import test from 'node:test';
import assert from 'node:assert/strict';
import {
  MAINTENANCE_DURATION_PRESETS,
  MAINTENANCE_ENDPOINT,
  MAX_MAINTENANCE_MINUTES,
  MAX_MAINTENANCE_REASON,
  activeMaintenanceHosts,
  createMaintenanceWindow,
  deleteMaintenanceWindow,
  formatWindowRange,
  isWindowActive,
  loadMaintenanceWindows,
  parseMaintenanceWindow,
  parseMaintenanceWindowsResponse,
  validateWindowInput,
  type MaintenanceWindow,
} from './maintenance.ts';

/** Minimal Response stand-in for safeFetchJson, which only reads ok/status/headers/text. */
const jsonResponse = (body: unknown, init: { ok?: boolean; status?: number } = {}) => ({
  ok: init.ok ?? true,
  status: init.status ?? 200,
  statusText: '',
  headers: { get: () => 'application/json' },
  text: async () => JSON.stringify(body),
  json: async () => body,
});

/** The real DELETE route answers 204 with no body. */
const noContentResponse = () => ({
  ok: true,
  status: 204,
  statusText: '',
  headers: { get: () => '' },
  text: async () => '',
  json: async () => undefined,
});

/** Run fn with global fetch replaced by mock, restoring the original afterwards. */
async function withFetch<T>(mock: typeof fetch, fn: () => Promise<T>): Promise<T> {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = mock;
  try {
    return await fn();
  } finally {
    globalThis.fetch = originalFetch;
  }
}

const wireWindow = {
  id: '3f2a9c1b7d40',
  hostId: 'node-a',
  startsAt: '2026-01-02T03:04:05Z',
  endsAt: '2026-01-02T05:04:05Z',
  reason: 'rack move',
  created: '2026-01-02T02:04:05Z',
};

const window = (overrides: Partial<MaintenanceWindow> = {}): MaintenanceWindow => ({ ...wireWindow, ...overrides });

test('constants mirror the daemon route, duration presets and limits', () => {
  assert.equal(MAINTENANCE_ENDPOINT, '/api/maintenance');
  assert.deepEqual([...MAINTENANCE_DURATION_PRESETS], [60, 240, 1440]);
  assert.equal(MAX_MAINTENANCE_REASON, 200);
  // 30 days, the daemon's MaxDuration in minutes.
  assert.equal(MAX_MAINTENANCE_MINUTES, 43200);
});

test('parseMaintenanceWindow normalizes a real payload and never throws', () => {
  const parsed = parseMaintenanceWindow({
    ...wireWindow,
    hostId: '  node-a  ',
    reason: '  rack move  ',
    extra: 'ignored',
  });
  assert.deepEqual(parsed, { ...wireWindow, reason: 'rack move' });

  // reason and created are optional degradations, not reasons to drop the row.
  assert.deepEqual(parseMaintenanceWindow({ ...wireWindow, reason: undefined, created: 'nope' }), {
    ...wireWindow,
    reason: '',
    created: '',
  });

  for (const raw of [
    null,
    undefined,
    42,
    'nope',
    [],
    ['window'],
    {},
    { ...wireWindow, id: '' },
    { ...wireWindow, id: '   ' },
    { ...wireWindow, hostId: '' },
    { ...wireWindow, hostId: 7 },
    { ...wireWindow, startsAt: 'not-a-date' },
    { ...wireWindow, endsAt: '' },
  ]) {
    assert.equal(parseMaintenanceWindow(raw), null, JSON.stringify(raw));
  }
});

test('parseMaintenanceWindowsResponse tolerates a missing or malformed envelope', () => {
  assert.deepEqual(
    parseMaintenanceWindowsResponse({
      success: true,
      now: '2026-01-02T03:04:05Z',
      windows: [wireWindow, null, 'nope', {}, { ...wireWindow, id: 'other', startsAt: 'bad' }],
    }),
    { now: '2026-01-02T03:04:05Z', windows: [wireWindow] }
  );

  // A bare array is accepted; `now` is absent.
  assert.deepEqual(parseMaintenanceWindowsResponse([wireWindow]), { now: '', windows: [wireWindow] });

  for (const raw of [null, undefined, 42, 'nope', {}, { now: 'nope', windows: 'nope' }, { windows: null }]) {
    assert.deepEqual(parseMaintenanceWindowsResponse(raw), { now: '', windows: [] }, JSON.stringify(raw));
  }
});

test('isWindowActive is start-inclusive and end-exclusive, and false on an unparseable bound', () => {
  const target = window({ startsAt: '2026-01-02T03:00:00Z', endsAt: '2026-01-02T05:00:00Z' });
  assert.equal(isWindowActive(target, new Date('2026-01-02T04:00:00Z')), true);
  // The daemon's predicate is StartsAt <= at && EndsAt > at.
  assert.equal(isWindowActive(target, new Date('2026-01-02T03:00:00Z')), true);
  assert.equal(isWindowActive(target, new Date('2026-01-02T05:00:00Z')), false);
  assert.equal(isWindowActive(target, new Date('2026-01-02T02:59:59Z')), false);
  assert.equal(isWindowActive(target, new Date('2026-01-02T05:00:01Z')), false);
  assert.equal(isWindowActive(window({ startsAt: 'nope' }), new Date('2026-01-02T04:00:00Z')), false);
  assert.equal(isWindowActive(window({ endsAt: 'nope' }), new Date('2026-01-02T04:00:00Z')), false);
});

test('activeMaintenanceHosts dedupes and sorts the hosts with an active window', () => {
  const at = new Date('2026-01-02T04:00:00Z');
  assert.deepEqual(
    activeMaintenanceHosts(
      [
        window({ id: 'b', hostId: 'node-b' }),
        window({ id: 'a1', hostId: 'node-a' }),
        // Same host twice: one entry only.
        window({ id: 'a2', hostId: 'node-a', endsAt: '2026-01-02T04:30:00Z' }),
        // Scheduled for later: not drained yet.
        window({ id: 'c', hostId: 'node-c', startsAt: '2026-01-03T00:00:00Z', endsAt: '2026-01-03T01:00:00Z' }),
        // Expired.
        window({ id: 'd', hostId: 'node-d', startsAt: '2026-01-01T00:00:00Z', endsAt: '2026-01-01T01:00:00Z' }),
      ],
      at
    ),
    ['node-a', 'node-b']
  );
  assert.deepEqual(activeMaintenanceHosts([], at), []);
});

test('validateWindowInput mirrors the daemon rules, one message per problem', () => {
  assert.deepEqual(validateWindowInput({ hostId: 'node-a' }), []);
  assert.deepEqual(validateWindowInput({ hostId: ' node-a ', durationMinutes: 60, reason: 'rack move' }), []);
  assert.deepEqual(validateWindowInput({ hostId: 'node-a', durationMinutes: 43200 }), []);

  assert.deepEqual(validateWindowInput({ hostId: '' }), ['hostId: must not be blank']);
  assert.deepEqual(validateWindowInput({ hostId: '   ' }), ['hostId: must not be blank']);

  // Runes, not UTF-16 units: 200 emoji pass, 201 do not.
  assert.deepEqual(validateWindowInput({ hostId: 'h', reason: '😀'.repeat(MAX_MAINTENANCE_REASON) }), []);
  assert.deepEqual(validateWindowInput({ hostId: 'h', reason: '😀'.repeat(MAX_MAINTENANCE_REASON + 1) }), [
    `reason: must be at most ${MAX_MAINTENANCE_REASON} characters`,
  ]);

  assert.deepEqual(validateWindowInput({ hostId: 'h', startsAt: 'nope' }), ['startsAt: must be an RFC3339 timestamp']);
  assert.deepEqual(validateWindowInput({ hostId: 'h', endsAt: 'nope' }), ['endsAt: must be an RFC3339 timestamp']);
  assert.deepEqual(
    validateWindowInput({ hostId: 'h', startsAt: '2026-01-02T05:00:00Z', endsAt: '2026-01-02T04:00:00Z' }),
    ['startsAt: must be before endsAt']
  );
  assert.deepEqual(
    validateWindowInput({ hostId: 'h', startsAt: '2026-01-02T05:00:00Z', endsAt: '2026-01-02T05:00:00Z' }),
    ['startsAt: must be before endsAt']
  );
  assert.deepEqual(
    validateWindowInput({ hostId: 'h', startsAt: '2026-01-02T03:00:00Z', endsAt: '2026-01-02T05:00:00Z' }),
    []
  );

  assert.deepEqual(validateWindowInput({ hostId: 'h', durationMinutes: 0 }), ['durationMinutes: must be at least 1']);
  assert.deepEqual(validateWindowInput({ hostId: 'h', durationMinutes: -5 }), ['durationMinutes: must be at least 1']);
  assert.deepEqual(validateWindowInput({ hostId: 'h', durationMinutes: 1.5 }), ['durationMinutes: must be at least 1']);
  assert.deepEqual(validateWindowInput({ hostId: 'h', durationMinutes: MAX_MAINTENANCE_MINUTES + 1 }), [
    `durationMinutes: must be at most ${MAX_MAINTENANCE_MINUTES}`,
  ]);
});

test('formatWindowRange prints the local compact range and blanks an invalid bound', () => {
  // Built from local components so the expectation is timezone independent.
  const at = (hours: number): string => new Date(2026, 11, 21, hours, 0).toISOString();
  assert.equal(formatWindowRange(window({ startsAt: at(11), endsAt: at(15) })), '12/21 11:00 -> 12/21 15:00');
  assert.equal(formatWindowRange(window({ startsAt: 'nope' })), '');
  assert.equal(formatWindowRange(window({ endsAt: 'nope' })), '');
});

test('loadMaintenanceWindows GETs the endpoint and decodes the payload', async () => {
  const calls: string[] = [];
  await withFetch(
    (async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return jsonResponse({ success: true, now: '2026-01-02T03:04:05Z', windows: [wireWindow] });
    }) as unknown as typeof fetch,
    async () => {
      const result = await loadMaintenanceWindows();
      assert.deepEqual(calls, ['/api/maintenance']);
      assert.ok(result.ok);
      if (result.ok) {
        assert.equal(result.now, '2026-01-02T03:04:05Z');
        assert.deepEqual(result.windows, [wireWindow]);
      }
    }
  );
});

test('loadMaintenanceWindows surfaces the daemon text and network failures honestly', async () => {
  await withFetch(
    (async () =>
      jsonResponse({ success: false, error: 'settings store unavailable' }, { ok: false, status: 503 })) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await loadMaintenanceWindows(), { ok: false, error: 'settings store unavailable' });
    }
  );

  await withFetch(
    (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await loadMaintenanceWindows(), { ok: false, error: 'socket hang up' });
    }
  );
});

test('createMaintenanceWindow POSTs the JSON input and decodes the stored window', async () => {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  await withFetch(
    (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init });
      return jsonResponse({ success: true, window: wireWindow }, { status: 201 });
    }) as unknown as typeof fetch,
    async () => {
      const result = await createMaintenanceWindow({ hostId: 'node-a', durationMinutes: 60, reason: 'rack move' });
      assert.deepEqual(result, { ok: true, window: wireWindow });
    }
  );

  assert.equal(calls[0].url, '/api/maintenance');
  assert.equal(calls[0].init?.method, 'POST');
  assert.equal((calls[0].init?.headers as Record<string, string>)['Content-Type'], 'application/json');
  assert.equal(calls[0].init?.body, '{"hostId":"node-a","durationMinutes":60,"reason":"rack move"}');
});

test('createMaintenanceWindow reports daemon and network errors without throwing', async () => {
  await withFetch(
    (async () =>
      jsonResponse({ success: false, error: 'hostId: must not be blank' }, { ok: false, status: 400 })) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await createMaintenanceWindow({ hostId: '' }), { ok: false, error: 'hostId: must not be blank' });
    }
  );

  await withFetch(
    (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await createMaintenanceWindow({ hostId: 'node-a' }), { ok: false, error: 'socket hang up' });
    }
  );

  // A success body without a window is still a success; the view refetches.
  await withFetch((async () => jsonResponse({ success: true })) as unknown as typeof fetch, async () => {
    assert.deepEqual(await createMaintenanceWindow({ hostId: 'node-a' }), { ok: true });
  });
});

test('deleteMaintenanceWindow DELETEs the encoded id and reports every outcome', async () => {
  const calls: Array<{ url: string; init?: RequestInit }> = [];
  await withFetch(
    (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({ url: String(input), init });
      return jsonResponse({ success: true, window: wireWindow });
    }) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await deleteMaintenanceWindow('a/b c'), { ok: true, window: wireWindow });
    }
  );
  assert.equal(calls[0].url, '/api/maintenance/a%2Fb%20c');
  assert.equal(calls[0].init?.method, 'DELETE');

  // The real route answers 204 No Content: success without a window.
  await withFetch((async () => noContentResponse()) as unknown as typeof fetch, async () => {
    assert.deepEqual(await deleteMaintenanceWindow('abc'), { ok: true });
  });

  await withFetch(
    (async () =>
      jsonResponse({ success: false, error: 'maintenance window not found' }, { ok: false, status: 404 })) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await deleteMaintenanceWindow('missing'), { ok: false, error: 'maintenance window not found' });
    }
  );

  await withFetch(
    (async () => {
      throw new Error('socket hang up');
    }) as unknown as typeof fetch,
    async () => {
      assert.deepEqual(await deleteMaintenanceWindow('missing'), { ok: false, error: 'socket hang up' });
    }
  );
});
