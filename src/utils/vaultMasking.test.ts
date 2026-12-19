import { test } from 'node:test';
import assert from 'node:assert/strict';
import {
  VAULT_VALUE_MASK,
  isValidVaultVariableName,
  maskVaultValue,
} from './vaultMasking.ts';

/**
 * Offline tests for the client-side half of the Secret Protection Invariant
 * (AGENTS.md §5): a vault value is only ever represented by a mask carrying the
 * variable NAME, and names are validated as Ansible identifiers before use.
 */

// ---------------------------------------------------------------------------
// VAULT_VALUE_MASK
// ---------------------------------------------------------------------------

test('VAULT_VALUE_MASK is a non-empty run of mask characters with no letters or digits', () => {
  assert.equal(typeof VAULT_VALUE_MASK, 'string');
  assert.ok(VAULT_VALUE_MASK.length > 0, 'mask must not be empty');
  assert.match(VAULT_VALUE_MASK, /^•+$/, 'mask must consist only of bullet characters');
  assert.doesNotMatch(
    VAULT_VALUE_MASK,
    /[A-Za-z0-9]/,
    'mask must not contain ASCII letters or digits',
  );
});

// ---------------------------------------------------------------------------
// maskVaultValue
// ---------------------------------------------------------------------------

test('maskVaultValue renders exactly the mask and the variable name', () => {
  const masked = maskVaultValue('api_key');
  assert.equal(masked, '•••••••• (vault: api_key)');
  assert.equal(masked, `${VAULT_VALUE_MASK} (vault: api_key)`);
  assert.ok(masked.startsWith(VAULT_VALUE_MASK));
  // Nothing beyond the mask and the name may appear.
  assert.equal(masked.slice(VAULT_VALUE_MASK.length), ' (vault: api_key)');
});

test('maskVaultValue keeps an empty name inside the parenthesised suffix', () => {
  const masked = maskVaultValue('');
  assert.equal(masked, `${VAULT_VALUE_MASK} (vault: )`);
  assert.ok(masked.startsWith(VAULT_VALUE_MASK));
});

test('maskVaultValue does not validate unusual names, it only embeds them', () => {
  const unusualNames = ['has space', 'has-hyphen', 'has.dot', 'has$dollar', '1abc', '•secret•'];
  for (const name of unusualNames) {
    const masked = maskVaultValue(name);
    assert.equal(masked, `${VAULT_VALUE_MASK} (vault: ${name})`);
    assert.ok(masked.startsWith(VAULT_VALUE_MASK));
  }
});

// ---------------------------------------------------------------------------
// isValidVaultVariableName
// ---------------------------------------------------------------------------

test('isValidVaultVariableName accepts Ansible identifiers', () => {
  for (const name of ['api_key', 'API_KEY', '_private', 'a1', 'x']) {
    assert.equal(isValidVaultVariableName(name), true, `${name} should be valid`);
  }
});

test('isValidVaultVariableName rejects malformed names', () => {
  for (const name of ['', '1abc', 'has-hyphen', 'has space', 'has.dot', 'has$dollar']) {
    assert.equal(
      isValidVaultVariableName(name),
      false,
      `${JSON.stringify(name)} should be invalid`,
    );
  }
});

test('isValidVaultVariableName rejects non-strings despite the string type', () => {
  assert.equal(isValidVaultVariableName(123 as unknown as string), false);
  assert.equal(isValidVaultVariableName(null as unknown as string), false);
  assert.equal(isValidVaultVariableName(undefined as unknown as string), false);
  assert.equal(isValidVaultVariableName(['api_key'] as unknown as string), false);
  assert.equal(isValidVaultVariableName({} as unknown as string), false);
});
