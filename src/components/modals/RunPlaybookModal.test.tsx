import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { RunPlaybookModal } from './RunPlaybookModal.tsx';
import type { NodeItem } from '../../types/index.ts';

/**
 * SSR-only render matrix for RunPlaybookModal.
 *
 * Under `react-dom/server` there are no DOM events and no effects: the
 * `useEffect` body never runs, `useState` can never leave its initial value and
 * the event handlers are never invoked. Every case below asserts exactly what
 * the first render produces from props. Residual (documented in the PR):
 * - the `useEffect` body (lines 46-60) that fetches `/api/playbooks`,
 * - `handleSyntaxCheck` (64-84) and `handleSubmit` (86-95), which are wired to
 *   `onClick` / `onSubmit` and cannot fire under SSR,
 * - the `syntaxStatus` banner (191-197) and the `Checking...` label / spinner /
 *   `disabled` arms, which require the state setters those handlers own,
 * - the inline `onChange` arrows for the radios, target select, tags input and
 *   dry-run checkbox (179-182, 205, 226, 253),
 * - the second `if (!isOpen) return null` (line 97) can only be reached with
 *   `isOpen` true, so its returning arm never executes,
 * - the module prologue (imports and the type-only interface).
 */

const baseNode: NodeItem = {
  id: 'node-run-playbook-base',
  name: 'worker-1',
  shortName: 'worker-1',
  group: 'servers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.10',
  port: 22,
  tailscaleIp: '100.64.0.10',
  tailscaleHost: 'worker-1.leo-banjo.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '3 days',
  hasGlances: true,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'AMD Ryzen 9',
    vcpus: 16,
    ramGiB: 64,
    motherboard: 'ASRock Rack',
    bios: 'v1.0',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'enabled',
  },
};

const makeNode = (overrides: Partial<NodeItem> = {}): NodeItem => ({ ...baseNode, ...overrides });

const renderModal = (props: Partial<React.ComponentProps<typeof RunPlaybookModal>> = {}) =>
  renderToStaticMarkup(
    React.createElement(RunPlaybookModal, {
      isOpen: true,
      onClose: () => {},
      onRunPlaybook: () => {},
      ...props,
    })
  );

const buttonTags = (html: string): string[] => html.match(/<button\b[^>]*>/g) ?? [];

const inputTags = (html: string): string[] => html.match(/<input\b[^>]*>/g) ?? [];

const inputsOfType = (html: string, type: string): string[] =>
  inputTags(html).filter((tag) => tag.includes(`type="${type}"`));

const optionTags = (html: string): string[] => html.match(/<option\b[^>]*>/g) ?? [];

const countOccurrences = (html: string, needle: string): number => html.split(needle).length - 1;

const buttonWithTitle = (html: string, title: string): string | undefined =>
  buttonTags(html).find((tag) => tag.includes(`title="${title}"`));

test('renders the exact empty string when isOpen is false, whatever the other props', () => {
  assert.strictEqual(renderModal({ isOpen: false }), '');
  assert.strictEqual(
    renderModal({
      isOpen: false,
      isMinimized: true,
      onMinimize: () => {},
      initialPlaybook: 'podman-update.yml',
      onOpenEditor: () => {},
      nodes: [baseNode],
    }),
    ''
  );
});

test('open modal renders the header, form sections and footer controls', () => {
  const html = renderModal();

  assert.ok(html.includes('Ansible Production Playbook Runner'));
  assert.strictEqual(countOccurrences(html, '>play_arrow<'), 2, 'header icon plus submit icon');
  assert.ok(html.includes('<form'));
  assert.ok(html.includes('SELECT TARGET PLAYBOOK'));
  assert.ok(html.includes('INVENTORY LIMIT / TARGET'));
  assert.ok(html.includes('TAGS (--tags)'));
  assert.ok(html.includes('EXTRA VARIABLES &amp; SECRETS (--extra-vars)'));
  assert.ok(html.includes('Run in dry-run mode (--check --diff)'));
  assert.ok(html.includes('>Cancel<'));
  assert.ok(html.includes('Execute Playbook'));
});

test('renders the four default playbook radios with only site.yml checked', () => {
  const radios = inputsOfType(renderModal(), 'radio');

  assert.strictEqual(radios.length, 4);
  assert.ok(radios.every((tag) => tag.includes('name="playbook"')));
  assert.deepStrictEqual(
    radios.map((tag) => tag.match(/value="([^"]+)"/)?.[1]),
    ['site.yml', 'security-hardening.yml', 'tailscale-status.yml', 'podman-update.yml']
  );

  const checked = radios.filter((tag) => tag.includes('checked'));
  assert.strictEqual(checked.length, 1);
  assert.ok(checked[0].includes('value="site.yml"'), 'site.yml is the useState default');
});

test('initialPlaybook checks that radio instead of site.yml', () => {
  const radios = inputsOfType(renderModal({ initialPlaybook: 'security-hardening.yml' }), 'radio');

  const checked = radios.filter((tag) => tag.includes('checked'));
  assert.strictEqual(checked.length, 1);
  assert.ok(checked[0].includes('value="security-hardening.yml"'));

  const site = radios.find((tag) => tag.includes('value="site.yml"'));
  assert.ok(site);
  assert.ok(!site.includes('checked'));
});

test('an initialPlaybook outside the default list leaves every radio unchecked', () => {
  const radios = inputsOfType(renderModal({ initialPlaybook: 'inventory-drift.yml' }), 'radio');

  assert.strictEqual(radios.length, 4);
  assert.strictEqual(radios.filter((tag) => tag.includes('checked')).length, 0);
});

test('target select lists tag:host and all when no nodes are supplied', () => {
  const html = renderModal();
  const options = optionTags(html);

  assert.strictEqual(options.length, 2);
  assert.deepStrictEqual(
    options.map((tag) => tag.match(/value="([^"]+)"/)?.[1]),
    ['tag:host', 'all']
  );
  assert.ok(html.includes('tag:host (Cluster Nodes)'));
  assert.ok(html.includes('all (Full Tailnet)'));
});

test('nodes add a target option only when both shortName and tailscaleHost are set', () => {
  const html = renderModal({
    nodes: [
      makeNode({ id: 'node-complete', shortName: 'worker-1', tailscaleHost: 'worker-1.leo-banjo.ts.net' }),
      makeNode({ id: 'node-no-tailscale-host', shortName: 'worker-2', tailscaleHost: '' }),
      makeNode({ id: 'node-no-short-name', shortName: '', tailscaleHost: 'worker-3.leo-banjo.ts.net' }),
    ],
  });
  const options = optionTags(html);

  assert.strictEqual(options.length, 3);
  assert.deepStrictEqual(
    options.map((tag) => tag.match(/value="([^"]+)"/)?.[1]),
    ['tag:host', 'worker-1', 'all']
  );
  assert.ok(html.includes('>worker-1.leo-banjo.ts.net</option>'));
  assert.ok(!html.includes('worker-2'));
  assert.ok(!html.includes('worker-3'));
});

test('dry-run checkbox starts unchecked and is bound to its label', () => {
  const html = renderModal();
  const checkboxes = inputsOfType(html, 'checkbox');

  assert.strictEqual(checkboxes.length, 1);
  assert.ok(checkboxes[0].includes('id="check-mode"'));
  assert.ok(!checkboxes[0].includes('checked'));
  assert.ok(html.includes('for="check-mode"'));
});

test('minimize and editor controls only render when their callbacks are provided', () => {
  const bare = renderModal();

  assert.ok(!bare.includes('Minimize to bottom panel'));
  assert.ok(!bare.includes('Open in Playbook Editor'));
  assert.ok(!bare.includes('Edit / Manage Playbooks'));
  assert.ok(!bare.includes('>|<'), 'the separator is tied to onOpenEditor');

  const html = renderModal({ onMinimize: () => {}, onOpenEditor: () => {} });

  assert.ok(buttonWithTitle(html, 'Minimize to bottom panel')?.includes('type="button"'));
  assert.ok(buttonWithTitle(html, 'Open in Playbook Editor')?.includes('type="button"'));
  assert.ok(html.includes('Edit / Manage Playbooks'));
  assert.strictEqual(countOccurrences(html, '>|<'), 1);
});

test('isMinimized hides the outer container while the form still renders', () => {
  const open = renderModal();
  const minimized = renderModal({ isMinimized: true });

  assert.ok(open.includes('style="display:flex"'));
  assert.ok(minimized.includes('style="display:none"'));
  assert.ok(minimized.includes('Ansible Production Playbook Runner'));
  assert.ok(minimized.includes('Execute Playbook'));
});

test('syntax-check control renders in its idle state', () => {
  const html = renderModal();

  assert.ok(html.includes('Check Syntax (--syntax-check)'));
  assert.ok(!html.includes('Checking...'));
  assert.ok(!html.includes('Syntax OK'));
  assert.ok(!html.includes('Syntax Error'));
  assert.ok(!buttonTags(html).some((tag) => tag.includes('disabled')));
});

test('mounts the VarsSecretsEditor in compact structured mode', () => {
  const html = renderModal();

  assert.ok(html.includes('Structured Key-Value &amp; Vault Masking'));
  assert.ok(html.includes('Structured UI'));
  assert.ok(html.includes('Raw YAML'));
  assert.ok(html.includes('No variables defined'));
  assert.ok(html.includes('Mode: Structured Table'));
  assert.ok(html.includes('0 variables'));
  assert.ok(html.includes('0 entries'));
});

test('every button declares a type and only the execute control submits', () => {
  const html = renderModal({ onMinimize: () => {}, onOpenEditor: () => {} });
  const buttons = buttonTags(html);

  assert.ok(buttons.length > 0);
  assert.ok(
    buttons.every((tag) => tag.includes('type="button"') || tag.includes('type="submit"')),
    'no button may rely on the implicit submit type'
  );
  assert.strictEqual(countOccurrences(html, 'type="submit"'), 1);
  assert.strictEqual(buttons.filter((tag) => tag.includes('type="submit"')).length, 1);

  assert.strictEqual(countOccurrences(html, '>Cancel<'), 1);
  assert.strictEqual(countOccurrences(html, 'Check Syntax (--syntax-check)'), 1);
  for (const title of ['Minimize to bottom panel', 'Close', 'Open in Playbook Editor']) {
    assert.strictEqual(countOccurrences(html, `title="${title}"`), 1);
  }
});

test('renders identically for identical props', () => {
  const props = {
    initialPlaybook: 'podman-update.yml',
    isMinimized: true,
    onMinimize: () => {},
    onOpenEditor: () => {},
    nodes: [baseNode],
  };

  assert.strictEqual(renderModal(props), renderModal(props));
});
