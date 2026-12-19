import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { GlobalSettingsPanel, stripSecretValues } from './GlobalSettingsPanel.tsx';
import type { GlobalSettingsField, GlobalSettingsPage } from '../types/index.ts';

const atcTailscalePage: GlobalSettingsPage = {
  id: 'connection/tailscale',
  title: 'ATC Tailscale',
  icon: 'hub',
  description: "ATC's own Tailscale node",
  order: 15,
  fields: [
    {
      name: 'authKey',
      label: 'Tailscale Auth Key',
      type: 'secret',
      secret: true,
      placeholder: 'tskey-auth-...',
    },
    { name: 'hostname', label: 'Node Hostname', type: 'string', placeholder: 'atc-node' },
    { name: 'ephemeral', label: 'Ephemeral Node', type: 'bool', default: true },
  ],
  values: {
    authKey: '•••••••• (vault: authKey)',
    hostname: 'air-traffic-control-tsnet',
    ephemeral: true,
  },
};

test('secret fields render masked, never pre-filled with the stored value', () => {
  const html = renderToString(<GlobalSettingsPanel page={atcTailscalePage} />);

  // The write-only secret is a password input that starts empty.
  assert.match(html, /type="password"/);
  assert.match(html, /aria-label="Tailscale Auth Key"/);

  // The mask is shown as the stored-state hint (placeholder + caption) only.
  assert.match(html, /Stored: •••••••• \(vault: authKey\)/);
  assert.match(html, /placeholder="•••••••• \(vault: authKey\)"/);

  // A secret must never land in a value attribute.
  const passwordTag = html.slice(html.indexOf('type="password"'));
  const tagEnd = passwordTag.indexOf('>');
  assert.equal(/value="[^"]+"/.test(passwordTag.slice(0, tagEnd)), false);

  // Non-secret fields still render their persisted value.
  assert.match(html, /value="air-traffic-control-tsnet"/);
});

test('stripSecretValues blanks secrets but preserves non-secret drafts', () => {
  const values = stripSecretValues(atcTailscalePage.fields, atcTailscalePage.values);
  assert.equal(values.authKey, '', 'a stored secret must not seed the input value');
  assert.equal(values.hostname, 'air-traffic-control-tsnet');
  assert.equal(values.ephemeral, true);
});

test('a plaintext secret returned by the daemon is never rendered into the input', () => {
  const html = renderToString(
    <GlobalSettingsPanel
      page={{
        ...atcTailscalePage,
        values: { authKey: 'tskey-auth-should-not-render', hostname: 'atc-node' },
      }}
    />
  );
  assert.equal(html.includes('tskey-auth-should-not-render'), false);
  // The input is still a controlled, typeable field: empty value at rest.
  const passwordTag = html.slice(html.indexOf('type="password"'));
  assert.match(passwordTag.slice(0, passwordTag.indexOf('>')), /value=""/);
});

test('a page with no stored secret says so instead of showing a mask', () => {
  const html = renderToString(
    <GlobalSettingsPanel page={{ ...atcTailscalePage, values: { authKey: '', hostname: 'atc' } }} />
  );
  assert.match(html, /No value stored/);
  assert.equal(html.includes('Stored: ••••••••'), false);
});

/** One page exercising every GlobalSettingsFieldType arm of renderField. */
const allFieldTypesPage: GlobalSettingsPage = {
  id: 'demo/all-field-types',
  title: 'All Field Types',
  icon: 'hub',
  description: 'Every field type renders from its schema.',
  order: 42,
  fields: [
    {
      name: 'hostname',
      label: 'Hostname',
      type: 'string',
      placeholder: 'node-1',
      description: 'Plain string field.',
    },
    { name: 'apiKey', label: 'API Key', type: 'secret', placeholder: 'sk-...' },
    { name: 'enabled', label: 'Enabled Toggle', type: 'bool' },
    {
      name: 'mode',
      label: 'Mode',
      type: 'select',
      options: [
        { value: 'fast', label: 'Fast' },
        { value: 'safe', label: 'Safe' },
      ],
    },
    { name: 'retries', label: 'Retries', type: 'int', min: 1, max: 10 },
    { name: 'notes', label: 'Notes', type: 'text', placeholder: 'free-form notes' },
  ],
  values: {
    hostname: 'atc-1',
    apiKey: '•••••••• (vault: apiKey)',
    enabled: true,
    mode: 'fast',
    retries: 3,
    notes: 'hello',
  },
};

test('every field type arm renders its control from the schema', () => {
  const html = renderToString(<GlobalSettingsPanel page={allFieldTypesPage} />);

  // string (default arm): text input carrying the persisted value.
  assert.match(html, /<input type="text" placeholder="node-1"[^>]*aria-label="Hostname" value="atc-1"\/>/);

  // secret: password input that never carries the stored mask as its value.
  assert.match(html, /<input type="password"[^>]*aria-label="API Key" value=""/);

  // bool: checkbox plus the value-derived Enabled/Disabled text.
  assert.match(html, /<input type="checkbox"[^>]*aria-label="Enabled Toggle" checked=""/);
  assert.match(html, />Enabled<\/span>/);

  // select: placeholder option, every schema option, and the selected value.
  assert.match(html, /<select[^>]*aria-label="Mode">/);
  assert.match(html, /<option value="">-- select --<\/option>/);
  assert.match(html, /<option value="fast" selected="">Fast<\/option>/);
  assert.match(html, /<option value="safe">Safe<\/option>/);

  // int: number input with bounds and the draft value.
  assert.match(html, /<input type="number" min="1" max="10"[^>]*aria-label="Retries" value="3"\/>/);

  // text: textarea with placeholder, fixed rows and the draft value as children.
  assert.match(html, /<textarea placeholder="free-form notes" rows="3"[^>]*aria-label="Notes">hello<\/textarea>/);

  // every field card shows its schema type badge.
  for (const type of ['string', 'secret', 'bool', 'select', 'int', 'text']) {
    assert.match(html, new RegExp(`shrink-0">${type}</span>`));
  }
});

test('bool fields render Disabled and stay unchecked when the value is absent', () => {
  const html = renderToString(<GlobalSettingsPanel page={{ ...allFieldTypesPage, values: {} }} />);
  assert.match(html, />Disabled<\/span>/);
  assert.equal(html.includes('checked'), false);
  assert.equal(html.includes('Enabled</span>'), false);
});

test('int fields render an empty value for null and undefined drafts', () => {
  const nullHtml = renderToString(
    <GlobalSettingsPanel page={{ ...allFieldTypesPage, values: { retries: null } }} />
  );
  assert.match(nullHtml, /<input type="number"[^>]*aria-label="Retries" value=""/);

  const undefinedHtml = renderToString(
    <GlobalSettingsPanel page={{ ...allFieldTypesPage, values: {} }} />
  );
  assert.match(undefinedHtml, /<input type="number"[^>]*aria-label="Retries" value=""/);
});

test('a select field without options renders only the placeholder option', () => {
  const html = renderToString(
    <GlobalSettingsPanel
      page={{
        ...allFieldTypesPage,
        fields: [{ name: 'mode', label: 'Mode', type: 'select' }],
        values: { mode: 'not-an-option' },
      }}
    />
  );
  assert.match(html, /<option value="">-- select --<\/option><\/select>/);
});

test('a non-secret field flagged secret renders as a write-only password input', () => {
  const html = renderToString(
    <GlobalSettingsPanel
      page={{
        ...allFieldTypesPage,
        fields: [
          { name: 'token', label: 'Token', type: 'string', secret: true },
          { name: 'plain', label: 'Plain', type: 'string' },
        ],
        values: { token: '•••••••• (vault: token)', plain: 'visible' },
      }}
    />
  );
  assert.match(html, /<input type="password"[^>]*aria-label="Token" value=""/);
  assert.match(html, /Stored: •••••••• \(vault: token\)/);
  assert.match(html, /<input type="text"[^>]*aria-label="Plain" value="visible"\/>/);
});

test('a secret with no stored value and no placeholder falls back to "not set"', () => {
  const html = renderToString(
    <GlobalSettingsPanel
      page={{
        ...allFieldTypesPage,
        fields: [{ name: 'token', label: 'Token', type: 'secret' }],
        values: {},
      }}
    />
  );
  assert.match(html, /placeholder="not set"/);
  assert.match(html, /No value stored/);
});

test('the header shows the icon, title, field count and an enabled save button', () => {
  const html = renderToString(<GlobalSettingsPanel page={allFieldTypesPage} />);

  assert.match(html, />hub<\/span>/);
  assert.match(html, /<h2[^>]*>All Field Types<\/h2>/);
  assert.match(html, />6<!-- --> settings<\/span>/);

  const buttonStart = html.indexOf('<button');
  const buttonTag = html.slice(buttonStart, html.indexOf('>', buttonStart) + 1);
  assert.match(buttonTag, /type="button"/);
  assert.match(buttonTag, /title="Persist these values to the datacenter settings store"/);
  assert.equal(buttonTag.includes('disabled=""'), false);
  assert.match(html, /text-\[15px\]">save<\/span><span>Save Settings<\/span>/);
});

test('an empty page icon falls back to the tune glyph', () => {
  const html = renderToString(<GlobalSettingsPanel page={{ ...allFieldTypesPage, icon: '' }} />);
  assert.match(html, />tune<\/span>/);
  assert.equal(html.includes('>hub</span>'), false);
});

test('the page description renders only when provided', () => {
  const withDescription = renderToString(<GlobalSettingsPanel page={allFieldTypesPage} />);
  assert.match(withDescription, />Every field type renders from its schema\.<\/p>/);

  const withoutDescription = renderToString(
    <GlobalSettingsPanel page={{ ...allFieldTypesPage, description: '' }} />
  );
  assert.equal(withoutDescription.includes('Every field type renders from its schema.'), false);
  assert.equal(withoutDescription.includes('<p class="text-[11px]'), false);
});

test('required fields get a star marker and field descriptions render only when present', () => {
  const html = renderToString(
    <GlobalSettingsPanel
      page={{
        ...allFieldTypesPage,
        fields: [
          { name: 'hostname', label: 'Hostname', type: 'string', required: true },
          { name: 'plain', label: 'Plain', type: 'string' },
        ],
        values: {},
      }}
    />
  );

  assert.equal(html.split('text-[#ffb4ab] ml-1').length - 1, 1);
  assert.match(html, /<span class="text-\[#ffb4ab\] ml-1">\*<\/span>/);
  assert.equal(html.split('leading-tight').length - 1, 0);
});

test('a page with no fields renders the grid empty', () => {
  const html = renderToString(
    <GlobalSettingsPanel
      page={{ id: 'demo/empty', title: 'Empty', icon: '', description: '', order: 0, fields: [], values: {} }}
    />
  );
  assert.match(html, /<div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-3"><\/div>/);
  assert.equal(html.includes('p-3 rounded-lg'), false);
  assert.match(html, />0<!-- --> settings<\/span>/);
});

test('stripSecretValues blanks secrets by type and by flag but keeps other drafts', () => {
  const fields: GlobalSettingsField[] = [
    { name: 'byType', label: 'By Type', type: 'secret' },
    { name: 'byFlag', label: 'By Flag', type: 'string', secret: true },
    { name: 'plain', label: 'Plain', type: 'string' },
    { name: 'count', label: 'Count', type: 'int' },
  ];
  const stripped = stripSecretValues(fields, {
    byType: 'masked',
    byFlag: 'masked',
    plain: 'keep-me',
    count: 3,
  });

  assert.equal(stripped.byType, '');
  assert.equal(stripped.byFlag, '');
  assert.equal(stripped.plain, 'keep-me');
  assert.equal(stripped.count, 3);
});

test('stripSecretValues tolerates undefined values and never mutates its input', () => {
  const fields: GlobalSettingsField[] = [{ name: 'token', label: 'Token', type: 'secret' }];
  const values: Record<string, unknown> = { token: 'masked', other: 'kept' };
  const snapshot = { ...values };

  const stripped = stripSecretValues(fields, values);

  assert.deepEqual(values, snapshot);
  assert.notEqual(stripped, values);
  assert.equal(stripped.other, 'kept');
  assert.deepEqual(stripSecretValues(fields, undefined), { token: '' });
});

test('rendering the same page twice produces identical markup', () => {
  const first = renderToString(<GlobalSettingsPanel page={allFieldTypesPage} />);
  const second = renderToString(<GlobalSettingsPanel page={allFieldTypesPage} />);
  assert.equal(first, second);
});
