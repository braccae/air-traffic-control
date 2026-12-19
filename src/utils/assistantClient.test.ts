import test from 'node:test';
import assert from 'node:assert/strict';
import {
  applyAssistantEvent,
  ASSISTANT_HISTORY_KEY,
  buildChatHistory,
  clearAssistantHistory,
  loadAssistantHistory,
  parseSSEBuffer,
  saveAssistantHistory,
  type AssistantChatMessage,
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
