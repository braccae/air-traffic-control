import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { CreateVmModal } from './CreateVmModal.tsx';
import type { NodeItem } from '../../types/index.ts';

/**
 * SSR-only render matrix for CreateVmModal.
 *
 * Under `react-dom/server` there are no DOM events and state setters never
 * fire: only the `useState` initializers run. The two `useEffect` bodies, the
 * `handleSubmit` async POST, the error banner and the loading spinner arm
 * cannot execute here and are documented as residual in the PR.
 */

const makeNode = (overrides: Partial<NodeItem> = {}): NodeItem => ({
  id: 'node-createvm-a',
  name: 'Hypervisor Alpha',
  shortName: 'hv-alpha',
  group: 'servers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.10',
  port: 22,
  tailscaleIp: '100.64.0.1',
  tailscaleHost: 'hv-alpha.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '2 days',
  hasGlances: true,
  hasCockpit: true,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'AMD Ryzen',
    vcpus: 8,
    ramGiB: 32,
    motherboard: 'ASRock Rack',
    bios: 'v1.2',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'enabled',
  },
  ...overrides,
});

const nodeAlpha = makeNode();
const nodeBeta = makeNode({
  id: 'node-createvm-b',
  name: 'Hypervisor Beta',
  shortName: 'hv-beta',
  tailscaleIp: '',
  ip: '10.0.0.2',
});

const renderModal = (props: Partial<React.ComponentProps<typeof CreateVmModal>> = {}): string =>
  renderToStaticMarkup(
    React.createElement(CreateVmModal, {
      isOpen: true,
      onClose: () => {},
      ...props,
    })
  );

const selectBlocks = (html: string): string[] =>
  [...html.matchAll(/<select\b[^>]*>([\s\S]*?)<\/select>/g)].map(match => match[1]);

const optionTags = (selectInner: string): string[] => selectInner.match(/<option\b[^>]*>/g) ?? [];

const optionValues = (selectInner: string): (string | undefined)[] =>
  optionTags(selectInner).map(tag => tag.match(/value="([^"]*)"/)?.[1]);

const selectedValues = (selectInner: string): (string | undefined)[] =>
  optionTags(selectInner)
    .filter(tag => tag.includes('selected'))
    .map(tag => tag.match(/value="([^"]*)"/)?.[1]);

const inputTags = (html: string): string[] => html.match(/<input\b[^>]*>/g) ?? [];

const inputsOfType = (html: string, type: string): string[] =>
  inputTags(html).filter(tag => tag.includes(`type="${type}"`));

const attr = (tag: string, name: string): string | undefined =>
  tag.match(new RegExp(`${name}="([^"]*)"`))?.[1];

const buttonTags = (html: string): string[] => html.match(/<button\b[^>]*>/g) ?? [];

test('renders the exact empty string when isOpen is false', () => {
  assert.strictEqual(renderModal({ isOpen: false }), '');
  assert.strictEqual(
    renderModal({ isOpen: false, node: nodeAlpha, nodes: [nodeAlpha, nodeBeta], onMinimize: () => {} }),
    ''
  );
});

test('open modal renders the header title, icon and close control', () => {
  const html = renderModal();

  assert.ok(html.includes('Create Virtual Machine (KVM/QEMU)'));
  assert.ok(html.includes('>desktop_windows<'));
  assert.ok(html.includes('>close<'));
  assert.ok(html.includes('title="Close"'));
});

test('node prop seeds the target select value and renders its single option', () => {
  const html = renderModal({ node: nodeAlpha, nodes: [nodeAlpha] });
  const [target] = selectBlocks(html);

  assert.ok(target, 'target select must render');
  assert.deepStrictEqual(optionValues(target), [nodeAlpha.id]);
  assert.deepStrictEqual(selectedValues(target), [nodeAlpha.id]);
  assert.ok(target.includes('Hypervisor Alpha (100.64.0.1)'));
  assert.ok(html.includes('TARGET HOST HYPERVISOR'));
});

test('default form state renders every field value, suffix and enabled submit', () => {
  const html = renderModal({ node: nodeAlpha });
  const [, template, bridge] = selectBlocks(html);
  assert.strictEqual(selectBlocks(html).length, 3, 'target, template and bridge selects render');

  const nameInput = inputsOfType(html, 'text')[0];
  assert.ok(nameInput, 'name input must render');
  assert.strictEqual(attr(nameInput, 'value'), 'vm-ubuntu-svc-01');
  assert.strictEqual(attr(nameInput, 'placeholder'), 'vm-ubuntu-svc-01');
  assert.ok(nameInput.includes('required'));

  assert.deepStrictEqual(selectedValues(template), ['Ubuntu 24.04']);
  assert.deepStrictEqual(selectedValues(bridge), ['virbr0']);
  assert.ok(html.includes('VM NAME / IDENTIFIER'));
  assert.ok(html.includes('OS / TEMPLATE'));
  assert.ok(html.includes('NETWORK BRIDGE'));

  const numbers = inputsOfType(html, 'number');
  assert.strictEqual(numbers.length, 3);
  assert.deepStrictEqual(
    numbers.map(tag => attr(tag, 'value')),
    ['2', '4', '20']
  );
  assert.deepStrictEqual(
    numbers.map(tag => [attr(tag, 'min'), attr(tag, 'max')]),
    [
      ['1', '32'],
      ['1', '128'],
      ['5', '1000'],
    ]
  );
  assert.ok(html.includes('vCPUs ALLOCATION (1-32)'));
  assert.ok(html.includes('MEMORY ALLOCATION (GiB)'));
  assert.ok(html.includes('DISK STORAGE (GB)'));
  assert.ok(html.includes('>Cores<'));
  assert.ok(html.includes('>GiB<'));
  assert.ok(html.includes('>GB<'));

  const checkbox = inputsOfType(html, 'checkbox')[0];
  assert.ok(checkbox, 'autostart checkbox must render');
  assert.ok(!checkbox.includes('checked'), 'autostart is unchecked by default');
  assert.ok(html.includes('Autostart guest VM when host powers on'));

  const submit = buttonTags(html).find(tag => tag.includes('type="submit"'));
  assert.ok(submit, 'submit button must render');
  assert.ok(!/ disabled[=]/.test(submit), 'submit is enabled while the default name is non-empty');
  assert.ok(html.includes('Create Virtual Machine'));
  assert.ok(!html.includes('Creating VM...'));
});

test('template select offers five options and bridge select offers three', () => {
  const html = renderModal();
  const [, template, bridge] = selectBlocks(html);

  assert.deepStrictEqual(optionValues(template), [
    'Ubuntu 24.04',
    'Debian 12',
    'AlmaLinux 9',
    'Alpine 3.20',
    'Windows Server',
  ]);
  assert.deepStrictEqual(optionValues(bridge), ['virbr0', 'br0', 'tailscale0']);
  assert.ok(html.includes('Ubuntu 24.04 LTS (Noble Numbat)'));
  assert.ok(html.includes('Windows Server 2022 (UEFI/VirtIO)'));
  assert.ok(html.includes('virbr0 (NAT Default)'));
  assert.ok(html.includes('tailscale0 (Tailnet Interface)'));
});

test('nodes without a node prop render one option each in order with nothing selected', () => {
  const html = renderModal({ nodes: [nodeBeta, nodeAlpha] });
  const [target] = selectBlocks(html);

  assert.deepStrictEqual(optionValues(target), [nodeBeta.id, nodeAlpha.id]);
  assert.deepStrictEqual(selectedValues(target), []);
  assert.ok(target.includes('Hypervisor Beta (10.0.0.2)'), 'empty tailscaleIp falls back to ip');
  assert.ok(target.includes('Hypervisor Alpha (100.64.0.1)'));
});

test('node wins over nodes even when it is not the first node', () => {
  const html = renderModal({ node: nodeAlpha, nodes: [nodeBeta, nodeAlpha] });
  const [target] = selectBlocks(html);

  assert.deepStrictEqual(optionValues(target), [nodeBeta.id, nodeAlpha.id]);
  assert.deepStrictEqual(selectedValues(target), [nodeAlpha.id]);
});

test('no node and no nodes leaves the target select empty', () => {
  const html = renderModal();
  const [target] = selectBlocks(html);

  assert.deepStrictEqual(optionTags(target), []);
});

test('isMinimized hides the outer container while the form still renders', () => {
  const html = renderModal({ isMinimized: true, node: nodeAlpha });

  assert.ok(html.includes('style="display:none"'));
  assert.ok(html.includes('Create Virtual Machine (KVM/QEMU)'));
  assert.ok(html.includes('TARGET HOST HYPERVISOR'));
  assert.ok(!renderModal({ node: nodeAlpha }).includes('display:none'));
  assert.ok(renderModal({ node: nodeAlpha }).includes('style="display:flex"'));
});

test('onMinimize adds the minimize button with its exact title', () => {
  const withMinimize = renderModal({ onMinimize: () => {} });

  assert.ok(withMinimize.includes('title="Minimize to bottom panel"'));
  assert.ok(withMinimize.includes('>remove<'));
  assert.ok(withMinimize.includes('title="Close"'));

  const withoutMinimize = renderModal();
  assert.ok(!withoutMinimize.includes('Minimize to bottom panel'));
  assert.ok(!withoutMinimize.includes('>remove<'));
  assert.ok(withoutMinimize.includes('title="Close"'));
});

test('header holds one type="button" close control and Cancel is the only other', () => {
  const plain = renderModal();
  const plainButtons = buttonTags(plain);
  const plainTypeButton = plainButtons.filter(tag => tag.includes('type="button"'));
  const plainTypeSubmit = plainButtons.filter(tag => tag.includes('type="submit"'));

  assert.strictEqual(plainTypeButton.length, 2, 'close + Cancel');
  assert.strictEqual(plainTypeSubmit.length, 1);
  assert.ok(plainTypeSubmit[0].includes('type="submit"'));
  assert.ok(plain.includes('>Cancel<'));

  const minimized = renderModal({ onMinimize: () => {} });
  assert.strictEqual(buttonTags(minimized).filter(tag => tag.includes('type="button"')).length, 3);
  assert.strictEqual(buttonTags(minimized).filter(tag => tag.includes('type="submit"')).length, 1);
});

test('renders deterministically for identical props', () => {
  const props = { node: nodeAlpha, nodes: [nodeBeta, nodeAlpha], onMinimize: () => {} };
  assert.strictEqual(renderModal(props), renderModal(props));
});
