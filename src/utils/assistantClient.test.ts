import test from 'node:test';
import assert from 'node:assert/strict';
import {
  applyAssistantEvent,
  ASSISTANT_HISTORY_KEY,
  buildChatHistory,
  clearAssistantHistory,
  fetchAssistantConfig,
  fetchAssistantTools,
  loadAssistantHistory,
  parseSSEBuffer,
  saveAssistantConfig,
  saveAssistantHistory,
  streamAssistantChat,
  testAssistantProvider,
  type AssistantChatMessage,
  type AssistantProviderInput,
  type AssistantStreamEvent,
} from './assistantClient.ts';

test('parseSSEBuffer returns complete events and keeps the partial tail', () => {
  const buffer =
    'data: {"type":"delta","text":"Hel"}\n\n' +
    'data: {"type":"delta","text":"lo"}\n\n' +
    'data: {"type":"tool_call","toolCallId":"c1","toolName":"list_hosts"}\n\n' +
    'data: {"type":"delta","text":"par';
  const { events, rest } = parseSSEBuffer(buffer);
  assert.equal(events.length, 3);
  assert.deepEqual(events[0], { type: 'delta', text: 'Hel' });
  assert.deepEqual(events[2], { type: 'tool_call', toolCallId: 'c1', toolName: 'list_hosts' });
  assert.equal(rest, 'data: {"type":"delta","text":"par');

  const next = parseSSEBuffer(rest + 'tial"}\n\n');
  assert.equal(next.events.length, 1);
  assert.deepEqual(next.events[0], { type: 'delta', text: 'partial' });
});

test('parseSSEBuffer joins multi-line data and skips malformed frames', () => {
  const buffer =
    'data: {"type":"delta",\ndata: "text":"split"}\n\n' +
    'data: keep-alive\n\n' +
    'data: [DONE]\n\n';
  const { events } = parseSSEBuffer(buffer);
  assert.equal(events.length, 1);
  assert.deepEqual(events[0], { type: 'delta', text: 'split' });
});

test('parseSSEBuffer ignores blocks without data lines', () => {
  const { events, rest } = parseSSEBuffer('event: ping\n\n');
  assert.equal(events.length, 0);
  assert.equal(rest, '');
});

test('buildChatHistory keeps user and assistant text only', () => {
  const messages: AssistantChatMessage[] = [
    { id: '1', role: 'user', content: 'hello' },
    { id: '2', role: 'assistant', content: '' },
    { id: '3', role: 'assistant', content: 'hi there' },
    { id: '4', role: 'user', content: '   ' },
  ];
  assert.deepEqual(buildChatHistory(messages), [
    { role: 'user', content: 'hello' },
    { role: 'assistant', content: 'hi there' },
  ]);
});

test('applyAssistantEvent accumulates text, tool traces and errors', () => {
  let message: AssistantChatMessage = { id: 'a1', role: 'assistant', content: '' };
  message = applyAssistantEvent(message, { type: 'delta', text: 'Checking' });
  message = applyAssistantEvent(message, {
    type: 'tool_call',
    toolCallId: 'c1',
    toolName: 'list_hosts',
    arguments: { query: 'web' },
  });
  message = applyAssistantEvent(message, {
    type: 'tool_result',
    toolCallId: 'c1',
    toolName: 'list_hosts',
    ok: false,
    error: 'no cache',
  });
  assert.equal(message.content, 'Checking');
  assert.equal(message.toolCalls?.length, 1);
  assert.equal(message.toolCalls?.[0].ok, false);
  assert.equal(message.toolCalls?.[0].error, 'no cache');

  message = applyAssistantEvent(message, { type: 'error', error: 'provider unreachable' });
  assert.equal(message.error, 'provider unreachable');

  message = applyAssistantEvent(message, { type: 'done' });
  assert.equal(message.content, 'Checking');
});

test('applyAssistantEvent appends a tool result with no matching call', () => {
  const message = applyAssistantEvent(
    { id: 'a1', role: 'assistant', content: '' },
    { type: 'tool_result', toolCallId: 'orphan', toolName: 'list_tasks', ok: true }
  );
  assert.equal(message.toolCalls?.length, 1);
  assert.equal(message.toolCalls?.[0].id, 'orphan');
});

function fakeStorage() {
  const data = new Map<string, string>();
  return {
    getItem: (key: string) => data.get(key) ?? null,
    setItem: (key: string, value: string) => void data.set(key, value),
    removeItem: (key: string) => void data.delete(key),
    data,
  };
}

test('assistant history persists, validates and clears', () => {
  const storage = fakeStorage();
  const messages: AssistantChatMessage[] = [
    { id: '1', role: 'user', content: 'hello' },
    { id: '2', role: 'assistant', content: 'hi' },
  ];
  saveAssistantHistory(messages, storage);
  assert.ok(storage.data.get(ASSISTANT_HISTORY_KEY));
  assert.deepEqual(loadAssistantHistory(storage), messages);

  storage.setItem(ASSISTANT_HISTORY_KEY, '{"not":"an array"}');
  assert.deepEqual(loadAssistantHistory(storage), []);

  storage.setItem(ASSISTANT_HISTORY_KEY, '[{"id":"1","role":"system","content":"x"}]');
  assert.deepEqual(loadAssistantHistory(storage), []);

  storage.setItem(ASSISTANT_HISTORY_KEY, 'not json');
  assert.deepEqual(loadAssistantHistory(storage), []);

  clearAssistantHistory(storage);
  assert.equal(storage.data.has(ASSISTANT_HISTORY_KEY), false);
});

test('assistant history caps the stored conversation', () => {
  const storage = fakeStorage();
  const many: AssistantChatMessage[] = Array.from({ length: 100 }, (_, i) => ({
    id: String(i),
    role: i % 2 === 0 ? 'user' : 'assistant',
    content: `message ${i}`,
  }));
  saveAssistantHistory(many, storage);
  const stored = JSON.parse(storage.data.get(ASSISTANT_HISTORY_KEY) || '[]');
  assert.equal(stored.length, 60);
  assert.equal(stored[0].content, 'message 40');
});

// ---------------------------------------------------------------------------
// Fetch wrappers and the SSE stream consumer.
//
// Offline: every request goes through a stub `fetchImpl` (or a temporarily
// replaced global fetch) and `Response` comes from Node's built-in fetch.
// ---------------------------------------------------------------------------

type FetchCall = { url: string; init: RequestInit | undefined };

function stubFetch(
  handler: (call: FetchCall) => Response | Promise<Response>
): { calls: FetchCall[]; fetchImpl: typeof fetch } {
  const calls: FetchCall[] = [];
  const fetchImpl = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const call: FetchCall = { url: String(input), init };
    calls.push(call);
    return handler(call);
  }) as typeof fetch;
  return { calls, fetchImpl };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function streamResponse(chunks: string[]): Response {
  const encoder = new TextEncoder();
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
      controller.close();
    },
  });
  return new Response(stream, { status: 200 });
}

const chatMessage = (content: string): AssistantChatMessage => ({ id: '1', role: 'user', content });

const sampleProviderInput: AssistantProviderInput = {
  provider: 'openai',
  model: 'gpt-4o',
  baseUrl: 'https://api.example.test/v1',
  apiKeyVaultSecretId: 'vault:assistant-key',
  maxTokens: 1024,
  temperature: 0.2,
  systemPrompt: 'Be brief.',
};

test('fetchAssistantConfig maps every daemon error body to a message', async () => {
  const cases: Array<{ label: string; response: () => Response; expected: string }> = [
    {
      label: 'JSON error field',
      response: () => jsonResponse({ error: 'provider down' }, 500),
      expected: 'provider down',
    },
    {
      label: 'JSON without an error string',
      response: () => jsonResponse({ message: 'nope' }, 502),
      expected: '{"message":"nope"}',
    },
    {
      label: 'JSON null body',
      response: () => new Response('null', { status: 500 }),
      expected: 'null',
    },
    {
      label: 'plain-text body',
      response: () => new Response('boom', { status: 503 }),
      expected: 'boom',
    },
    {
      label: 'empty body',
      response: () => new Response('', { status: 500 }),
      expected: 'Assistant request failed (HTTP 500)',
    },
    {
      label: 'text() rejecting',
      response: () =>
        ({
          ok: false,
          status: 500,
          text: () => Promise.reject(new Error('body stream failed')),
        }) as unknown as Response,
      expected: 'Assistant request failed (HTTP 500)',
    },
  ];

  const queue = cases.map(c => c.response);
  const { fetchImpl } = stubFetch(() => queue.shift()!());

  for (const c of cases) {
    await assert.rejects(fetchAssistantConfig(fetchImpl), { message: c.expected }, c.label);
  }
  assert.equal(queue.length, 0, 'every error case should have been consumed');
});

test('fetchAssistantConfig GETs the config endpoint and returns the parsed config', async () => {
  const config = { provider: 'openai', model: 'gpt-4o', providers: [] };
  const { calls, fetchImpl } = stubFetch(() => jsonResponse(config));

  assert.deepEqual(await fetchAssistantConfig(fetchImpl), config);
  assert.deepEqual(calls, [{ url: '/api/assistant/config', init: undefined }]);
});

test('saveAssistantConfig PUTs the writable subset as JSON and returns the re-read config', async () => {
  const saved = { ...sampleProviderInput, apiKeyConfigured: true, providers: [] };
  const { calls, fetchImpl } = stubFetch(() => jsonResponse(saved));

  assert.deepEqual(await saveAssistantConfig(sampleProviderInput, fetchImpl), saved);
  assert.equal(calls[0].url, '/api/assistant/config');
  assert.equal(calls[0].init?.method, 'PUT');
  assert.deepEqual(calls[0].init?.headers, { 'Content-Type': 'application/json' });
  assert.equal(calls[0].init?.body, JSON.stringify(sampleProviderInput));
});

test('fetchAssistantTools GETs the tool registry', async () => {
  const payload = {
    tools: [{ name: 'list_hosts', description: 'Lists hosts.', parameters: { type: 'object' } }],
    count: 1,
    readOnly: true,
  };
  const { calls, fetchImpl } = stubFetch(() => jsonResponse(payload));

  assert.deepEqual(await fetchAssistantTools(fetchImpl), payload);
  assert.deepEqual(calls, [{ url: '/api/assistant/tools', init: undefined }]);
});

test('testAssistantProvider POSTs the test endpoint', async () => {
  const payload = { success: true, provider: 'openai', model: 'gpt-4o', reply: 'pong' };
  const { calls, fetchImpl } = stubFetch(() => jsonResponse(payload));

  assert.deepEqual(await testAssistantProvider(fetchImpl), payload);
  assert.equal(calls[0].url, '/api/assistant/test');
  assert.equal(calls[0].init?.method, 'POST');
  assert.equal(calls[0].init?.body, undefined);
});

test('every assistant fetch wrapper throws the mapped daemon error on a non-ok response', async () => {
  const { fetchImpl } = stubFetch(() => jsonResponse({ error: 'daemon offline' }, 503));

  await assert.rejects(fetchAssistantConfig(fetchImpl), { message: 'daemon offline' });
  await assert.rejects(saveAssistantConfig(sampleProviderInput, fetchImpl), {
    message: 'daemon offline',
  });
  await assert.rejects(fetchAssistantTools(fetchImpl), { message: 'daemon offline' });
  await assert.rejects(testAssistantProvider(fetchImpl), { message: 'daemon offline' });
  await assert.rejects(
    streamAssistantChat([chatMessage('hello')], { onEvent: () => {}, fetchImpl }),
    { message: 'daemon offline' }
  );
});

test('streamAssistantChat posts the history and dispatches SSE frames split across reads', async () => {
  const sse =
    'data: {"type":"delta","text":"Hel"}\n\n' +
    'data: {"type":"tool_call","toolCallId":"c1","toolName":"list_hosts"}\n\n' +
    'data: {"type":"done"}\n\n';
  const chunks = [sse.slice(0, 12), sse.slice(12, 40), sse.slice(40, 78), sse.slice(78)];
  const events: AssistantStreamEvent[] = [];
  const controller = new AbortController();
  const { calls, fetchImpl } = stubFetch(() => streamResponse(chunks));

  await streamAssistantChat(
    [
      { id: '1', role: 'user', content: '  hello  ' },
      { id: '2', role: 'assistant', content: 'hi' },
    ],
    { onEvent: event => events.push(event), signal: controller.signal, fetchImpl }
  );

  assert.deepEqual(events, [
    { type: 'delta', text: 'Hel' },
    { type: 'tool_call', toolCallId: 'c1', toolName: 'list_hosts' },
    { type: 'done' },
  ]);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, '/api/assistant/chat');
  assert.equal(calls[0].init?.method, 'POST');
  assert.deepEqual(calls[0].init?.headers, { 'Content-Type': 'application/json' });
  assert.equal(
    calls[0].init?.body,
    JSON.stringify({
      messages: [
        { role: 'user', content: 'hello' },
        { role: 'assistant', content: 'hi' },
      ],
    })
  );
  assert.equal(calls[0].init?.signal, controller.signal);
});

test('streamAssistantChat flushes a final unterminated frame after the stream ends', async () => {
  const events: AssistantStreamEvent[] = [];
  const { fetchImpl } = stubFetch(() => streamResponse(['data: {"type":"delta","text":"tail"}']));

  await streamAssistantChat([chatMessage('hi')], {
    onEvent: event => events.push(event),
    fetchImpl,
  });

  assert.deepEqual(events, [{ type: 'delta', text: 'tail' }]);
});

test('streamAssistantChat rejects an empty conversation before fetching', async () => {
  let called = false;
  const fetchImpl = (async () => {
    called = true;
    return jsonResponse({});
  }) as typeof fetch;

  await assert.rejects(
    streamAssistantChat([chatMessage('   ')], { onEvent: () => {}, fetchImpl }),
    { message: 'Nothing to send' }
  );
  assert.equal(called, false);
});

test('streamAssistantChat rejects a 200 response without a body', async () => {
  const { fetchImpl } = stubFetch(() => new Response(null, { status: 200 }));

  await assert.rejects(
    streamAssistantChat([chatMessage('hi')], { onEvent: () => {}, fetchImpl }),
    { message: 'Streaming is not supported by this browser' }
  );
});

test('the fetch wrappers and the stream consumer default to the global fetch', async () => {
  const original = globalThis.fetch;
  const calls: FetchCall[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const call: FetchCall = { url: String(input), init };
    calls.push(call);
    if (call.url === '/api/assistant/chat') {
      return streamResponse(['data: {"type":"done"}\n\n']);
    }
    return jsonResponse({ provider: 'openai' });
  }) as typeof fetch;
  try {
    await fetchAssistantConfig();
    const events: AssistantStreamEvent[] = [];
    await streamAssistantChat([chatMessage('hi')], { onEvent: event => events.push(event) });
    assert.deepEqual(events, [{ type: 'done' }]);
  } finally {
    globalThis.fetch = original;
  }
  assert.deepEqual(
    calls.map(call => call.url),
    ['/api/assistant/config', '/api/assistant/chat']
  );
});

test('defaultStorage uses window.localStorage when present', () => {
  const storage = fakeStorage();
  const message: AssistantChatMessage = { id: '1', role: 'user', content: 'from window' };
  storage.setItem(ASSISTANT_HISTORY_KEY, JSON.stringify([message]));
  (globalThis as unknown as { window?: unknown }).window = { localStorage: storage };
  try {
    assert.deepEqual(loadAssistantHistory(), [message]);
  } finally {
    delete (globalThis as unknown as { window?: unknown }).window;
  }
});

test('defaultStorage returns null without a window or when localStorage throws', () => {
  assert.deepEqual(loadAssistantHistory(), []);

  const blocked = {};
  Object.defineProperty(blocked, 'localStorage', {
    get() {
      throw new Error('blocked in private mode');
    },
  });
  (globalThis as unknown as { window?: unknown }).window = blocked;
  try {
    assert.deepEqual(loadAssistantHistory(), []);
  } finally {
    delete (globalThis as unknown as { window?: unknown }).window;
  }
});

test('history writes and clears swallow storage failures', () => {
  const failing = {
    getItem: () => null,
    setItem: () => {
      throw new Error('QuotaExceededError');
    },
    removeItem: () => {
      throw new Error('SecurityError');
    },
  };

  assert.equal(saveAssistantHistory([chatMessage('x')], failing), undefined);
  assert.equal(clearAssistantHistory(failing), undefined);
});
