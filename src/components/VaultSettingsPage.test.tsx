import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup, renderToString } from 'react-dom/server';
import {
  VaultSettingsPage,
  formatTimestamp,
  sourceLabel,
} from './VaultSettingsPage.tsx';
import {
  VAULT_VALUE_MASK,
  isValidVaultVariableName,
  maskVaultValue,
} from '../utils/vaultMasking.ts';

/**
 * Offline SSR and pure-helper tests for VaultSettingsPage.
 *
 * No jsdom, no network calls, no timers or mocks: renderToStaticMarkup /
 * renderToString exercise the initial shell without running effects, while
 * exported pure helpers cover status labelling, timestamp formatting, and the
 * write-only masking & identifier validation invariants.
 */

const noop = () => {};
/** React SSR separates adjacent text nodes with `<!-- -->`. */
const plain = (html: string): string => html.replace(/<!--.*?-->/g, '');

// ---------------------------------------------------------------------------
// Initial SSR shell & loading state
// ---------------------------------------------------------------------------

test('VaultSettingsPage renders initial shell and loading state without onBack', () => {
  const html = renderToString(React.createElement(VaultSettingsPage));
  const text = plain(html);

  // Header, badges, and write-only description.
  assert.ok(html.includes('Ansible Vault'));
  assert.ok(html.includes('AES256'));
  assert.ok(text.includes('0 variables'));
  assert.ok(
    text.includes(
      'Encrypted variables persisted in the coordinator vault store. Values are write-only and never rendered or logged in plaintext.',
    ),
  );

  // Initial status badge and primary actions.
  assert.ok(text.includes('password source: unknown'));
  assert.ok(html.includes('>Refresh</button>'));
  assert.ok(html.includes('Add Variable'));

  // No back button when onBack is omitted.
  assert.ok(!html.includes('Back to datacenter overview'));
  assert.ok(!html.includes('arrow_back'));

  // Editor starts closed; table starts in the honest loading state.
  assert.ok(!html.includes('New vault variable'));
  assert.ok(!html.includes('Encrypt &amp; Store'));
  assert.ok(html.includes('>Variable</th>'));
  assert.ok(html.includes('>Value</th>'));
  assert.ok(html.includes('>Last updated</th>'));
  assert.ok(html.includes('>Actions</th>'));
  assert.ok(html.includes('Loading vault variables…'));
  assert.ok(!html.includes('data-testid="vault-variable-row"'));

  // Footer documents ephemeral ciphertext delivery and audit trail.
  assert.ok(text.includes('--extra-vars @vault.yml'));
  assert.ok(text.includes('vault audit trail'));
});

test('VaultSettingsPage renders back button when onBack is provided', () => {
  const markup = renderToStaticMarkup(
    React.createElement(VaultSettingsPage, { onBack: noop }),
  );

  assert.ok(markup.includes('Ansible Vault'));
  assert.ok(markup.includes('aria-label="Back to datacenter overview"'));
  assert.ok(markup.includes('title="Back to datacenter overview"'));
  assert.ok(markup.includes('arrow_back'));
  assert.ok(markup.includes('Values are write-only and never rendered or logged in plaintext.'));
  assert.ok(markup.includes('Loading vault variables…'));
});

// ---------------------------------------------------------------------------
// sourceLabel
// ---------------------------------------------------------------------------

test('sourceLabel maps null, missing password source, env, file, and unknown sources', () => {
  assert.equal(sourceLabel(null), 'unknown');
  assert.equal(
    sourceLabel({ hasPasswordSource: false, source: 'ask_password' }),
    'prompt per save',
  );
  assert.equal(
    sourceLabel({ hasPasswordSource: false, source: 'env' }),
    'prompt per save',
  );
  assert.equal(
    sourceLabel({ hasPasswordSource: true, source: 'env' }),
    'environment',
  );
  assert.equal(
    sourceLabel({ hasPasswordSource: true, source: 'file' }),
    'vault_password_file',
  );
  assert.equal(
    sourceLabel({ hasPasswordSource: true, source: 'kms_provider' }),
    'kms_provider',
  );
  assert.equal(
    sourceLabel({ hasPasswordSource: true, source: '' }),
    '',
  );
});

// ---------------------------------------------------------------------------
// formatTimestamp
// ---------------------------------------------------------------------------

test('formatTimestamp formats valid timestamps with zero-padded fields', () => {
  // Construct local timestamps so expected strings are timezone-independent.
  const padded = new Date(2026, 0, 5, 4, 7).getTime();
  assert.equal(formatTimestamp(padded), '2026-01-05 04:07');

  const doubleDigits = new Date(2026, 11, 25, 14, 30).getTime();
  assert.equal(formatTimestamp(doubleDigits), '2026-12-25 14:30');
});

test('formatTimestamp returns an em-dash for zero and negative timestamps', () => {
  assert.equal(formatTimestamp(0), '—');
  assert.equal(formatTimestamp(-1), '—');
  assert.equal(formatTimestamp(-86_400_000), '—');
});

test('formatTimestamp handles out-of-range and non-finite timestamps without throwing', () => {
  const invalidValues = [
    Number.NaN,
    Number.POSITIVE_INFINITY,
    Number.NEGATIVE_INFINITY,
    8.64e15 + 1,
    Number.MAX_SAFE_INTEGER,
    1e20,
    -1e20,
  ];

  for (const value of invalidValues) {
    assert.doesNotThrow(() => {
      assert.equal(
        formatTimestamp(value),
        '—',
        `expected em-dash for invalid timestamp ${String(value)}`,
      );
    });
  }
});

// ---------------------------------------------------------------------------
// Write-only masking and variable name validation used by VaultSettingsPage
// ---------------------------------------------------------------------------

test('maskVaultValue enforces write-only display format', () => {
  assert.equal(maskVaultValue('restic_password'), '•••••••• (vault: restic_password)');
  assert.equal(maskVaultValue('ssh_key_prod'), `${VAULT_VALUE_MASK} (vault: ssh_key_prod)`);
  assert.equal(maskVaultValue('_internal_token'), '•••••••• (vault: _internal_token)');
  assert.ok(maskVaultValue('db_pass').startsWith(VAULT_VALUE_MASK));
});

test('isValidVaultVariableName accepts valid Ansible identifiers and rejects edge cases', () => {
  const valid = ['restic_password', 'API_KEY', '_private', 'a', 'db_pass_2', 'VaultVar_01'];
  for (const name of valid) {
    assert.equal(isValidVaultVariableName(name), true, `expected ${name} to be valid`);
  }

  const invalid = [
    '',
    ' ',
    '   ',
    '1leading_digit',
    '0_var',
    '-leading_dash',
    'has-dash',
    'has.dot',
    'has space',
    'has$sigil',
    'path/sep',
    'line\nbreak',
    'semi;colon',
  ];
  for (const name of invalid) {
    assert.equal(
      isValidVaultVariableName(name),
      false,
      `expected ${JSON.stringify(name)} to be invalid`,
    );
  }
});
