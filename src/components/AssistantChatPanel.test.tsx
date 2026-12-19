import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { AssistantChatPanel, AssistantMessageBubble, newAssistantMessageId } from './AssistantChatPanel.tsx';
import type { AssistantChatMessage } from '../utils/assistantClient.ts';

test('the assistant panel renders nothing while closed', () => {
  const html = renderToString(React.createElement(AssistantChatPanel, { open: false, onClose: () => {} }));
  assert.equal(html, '');
});

test('the assistant panel renders its header, suggestions and composer when open', () => {
  const html = renderToString(React.createElement(AssistantChatPanel, { open: true, onClose: () => {} }));
  assert.match(html, /ATC Assistant/);
  assert.match(html, /read-only homelab copilot/);
  assert.match(html, /Read-only: I can inspect ATC state but never change a host\./);
  assert.match(html, /Which hosts are in the inventory\?/);
  assert.match(html, /aria-label="Assistant message"/);
  assert.match(html, /aria-label="Send message"/);
  assert.match(html, /aria-label="Close assistant"/);
  assert.match(html, /aria-label="Clear conversation"/);
});

test('message bubbles render user and assistant turns with tool traces', () => {
  const user: AssistantChatMessage = { id: 'u1', role: 'user', content: 'list the web hosts' };
  const assistant: AssistantChatMessage = {
    id: 'a1',
    role: 'assistant',
    content: 'Found one.',
    toolCalls: [
      { id: 'c1', name: 'list_hosts', ok: true },
      { id: 'c2', name: 'run_shell', ok: false, error: 'unknown tool' },
    ],
  };
  const userHtml = renderToString(React.createElement(AssistantMessageBubble, { message: user }));
  assert.match(userHtml, /Operator/);
  assert.match(userHtml, /list the web hosts/);

  const assistantHtml = renderToString(React.createElement(AssistantMessageBubble, { message: assistant }));
  assert.match(assistantHtml, /ATC Assistant/);
  assert.match(assistantHtml, /Found one\./);
  assert.match(assistantHtml, /list_hosts/);
  assert.match(assistantHtml, /run_shell/);
});

test('assistant message ids are unique', () => {
  const a = newAssistantMessageId('user');
  const b = newAssistantMessageId('user');
  assert.notEqual(a, b);
  assert.match(a, /^user-/);
});
