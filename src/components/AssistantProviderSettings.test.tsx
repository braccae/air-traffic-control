import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { AssistantProviderForm, AssistantProviderSettings } from './AssistantProviderSettings.tsx';
import type { AssistantProviderConfig } from '../utils/assistantClient.ts';
import { formatDatacenterRoute, parseDatacenterRoute } from '../utils/navigationViewModel.ts';

const fixture: AssistantProviderConfig = {
  provider: 'anthropic',
  model: 'claude-test',
  baseUrl: 'https://api.anthropic.com',
  apiKeyVaultSecretId: 'assistant_api_key',
  maxTokens: 1024,
  temperature: 0.2,
  systemPrompt: 'Be terse.',
  providers: [
    { id: 'openai', label: 'OpenAI-compatible', defaultModel: 'gpt-4o-mini', defaultUrl: 'https://api.openai.com/v1', requiresKey: true },
    { id: 'anthropic', label: 'Anthropic', defaultModel: 'claude-sonnet-4-5', defaultUrl: 'https://api.anthropic.com', requiresKey: true },
    { id: 'ollama', label: 'Ollama (local)', defaultModel: 'llama3.1', defaultUrl: 'http://127.0.0.1:11434', requiresKey: false },
  ],
  apiKeyConfigured: true,
  apiKeySource: 'vault',
  apiKeyHint: 'assistant_api_key',
  apiKeyMasked: '•••••••• (vault: assistant_api_key)',
};

test('provider form renders every field from the daemon view', () => {
  const html = renderToString(
    React.createElement(AssistantProviderForm, {
      config: fixture,
      onChange: () => {},
      onSave: () => {},
      onTest: () => {},
    })
  );
  for (const label of ['Provider', 'Model', 'Base URL', 'API Key Vault Variable', 'Max Tokens', 'Temperature']) {
    assert.ok(html.includes(label), `missing field ${label}`);
  }
  assert.match(html, /<option value="openai">OpenAI-compatible<\/option>/);
  assert.match(html, /<option value="anthropic"[^>]*>Anthropic<\/option>/);
  assert.match(html, /<option value="ollama">Ollama \(local\)<\/option>/);
  assert.match(html, /value="claude-test"/);
  assert.match(html, /value="assistant_api_key"/);
  assert.match(html, /Save provider settings/);
  assert.match(html, /Test connection/);
});

test('provider form shows the masked key, never a raw secret', () => {
  const html = renderToString(
    React.createElement(AssistantProviderForm, {
      config: fixture,
      onChange: () => {},
      onSave: () => {},
      onTest: () => {},
    })
  );
  assert.match(html, /Key: •••••••• \(vault: assistant_api_key\)/);
  // The vault reference is a name, not the key material.
  assert.equal(html.includes('sk-'), false);
});

test('provider form reports feedback and disabled actions', () => {
  const html = renderToString(
    React.createElement(AssistantProviderForm, {
      config: fixture,
      onChange: () => {},
      onSave: () => {},
      onTest: () => {},
      saving: true,
      testing: true,
      feedback: { type: 'error', message: 'provider unreachable' },
    })
  );
  assert.match(html, /Saving…/);
  assert.match(html, /Testing…/);
  assert.match(html, /provider unreachable/);
  assert.match(html, /role="alert"/);
});

test('settings container renders its loading shell before the daemon answers', () => {
  const html = renderToString(React.createElement(AssistantProviderSettings));
  assert.match(html, /Loading assistant provider settings…/);
  assert.equal(html.includes('Model Provider'), false);
});

test('the assistant provider page is deep-linkable', () => {
  const route = { kind: 'setting' as const, setting: 'assistant-provider' as const };
  const url = formatDatacenterRoute(route);
  assert.equal(url, '#/datacenter/settings/assistant/provider');
  assert.deepEqual(parseDatacenterRoute(url), route);
});
