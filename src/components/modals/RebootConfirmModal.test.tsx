import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { RebootConfirmModal } from './RebootConfirmModal.tsx';
import type { NodeItem } from '../../types/index.ts';

/**
 * SSR-only render matrix for RebootConfirmModal.
 *
 * Under `react-dom/server` there are no DOM events and state setters never
 * fire: only the `useState` initializers run. The click-only paths
 * (`handleStageReboot`, the three radio `onChange` arrows and the
 * confirmation `onClick` arrow) cannot execute here and are documented as
 * residual in the PR.
 */

const rebootNode: NodeItem = {
  id: 'node-reboot-test',
  name: 'Reboot Target Alpha',
  shortName: 'reboot-alpha',
  group: 'servers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.100',
  port: 22,
  tailscaleIp: '100.64.0.1',
  tailscaleHost: 'reboot-alpha.ts.net',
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
};

const renderModal = (props: Partial<React.ComponentProps<typeof RebootConfirmModal>> = {}) =>
  renderToStaticMarkup(
    React.createElement(RebootConfirmModal, {
      node: rebootNode,
      isOpen: true,
      onClose: () => {},
      onConfirmReboot: () => {},
      ...props,
    })
  );

const buttonTags = (html: string): string[] => html.match(/<button\b[^>]*>/g) ?? [];

const radioTags = (html: string): string[] =>
  (html.match(/<input\b[^>]*>/g) ?? []).filter((tag) => tag.includes('type="radio"'));

test('renders the empty string when isOpen is false', () => {
  assert.strictEqual(renderModal({ isOpen: false }), '');
});

test('open dialog renders the header, warning icon and close control', () => {
  const html = renderModal();

  assert.ok(html.includes('Confirm Safety Reboot: reboot-alpha'));
  assert.ok(html.includes('>warning<'));
  assert.ok(html.includes('>close<'));

  const close = buttonTags(html)[0];
  assert.ok(close, 'close button must render');
  assert.ok(close.includes('type="button"'));
});

test('open dialog renders the target node identity in the body paragraph', () => {
  const html = renderModal();

  assert.ok(html.includes('You are about to restart node'));
  assert.ok(html.includes('<strong class="text-[#b0c9ff]">Reboot Target Alpha</strong>'));
  assert.ok(html.includes('All active container workloads and KVM virtual machines will be notified.'));
});

test('renders exactly three reboot-mode radios with graceful checked by default', () => {
  const html = renderModal();
  const radios = radioTags(html);

  assert.strictEqual(radios.length, 3);
  assert.ok(radios.every((tag) => tag.includes('name="reboot-mode"')));
  assert.deepStrictEqual(
    radios.map((tag) => tag.match(/value="([^"]+)"/)?.[1]),
    ['graceful', 'soft', 'hard']
  );

  const checked = radios.filter((tag) => tag.includes('checked'));
  assert.strictEqual(checked.length, 1);
  assert.ok(checked[0].includes('value="graceful"'), 'graceful is the useState default');
});

test('renders the label and description of every reboot mode', () => {
  const html = renderModal();

  assert.ok(html.includes('Graceful ACPI Shutdown &amp; Reboot'));
  assert.ok(html.includes('Flushes ZFS write buffers and syncs disk states.'));
  assert.ok(html.includes('Soft Reboot (systemctl reboot)'));
  assert.ok(html.includes('Invokes systemd target reboot.target directly.'));
  assert.ok(html.includes('Hard Reset (BMC / IPMI Chassis Power)'));
  assert.ok(html.includes('Immediate hardware reset. Use only if kernel panic.'));
});

test('renders exactly four buttons, every one of them type="button"', () => {
  const html = renderModal();
  const buttons = buttonTags(html);

  assert.strictEqual(buttons.length, 4);
  assert.ok(
    buttons.every((tag) => tag.includes('type="button"')),
    'every button must declare type="button"'
  );
  assert.ok(html.includes('>Cancel<'));
  assert.ok(html.includes('>Proceed with Reboot<'));
});

test('stage control carries its title and hides the staging label until clicked', () => {
  const html = renderModal();

  assert.ok(
    html.includes('title="Stage reboot task into Ansible Mutation Queue without immediate execution"')
  );
  assert.ok(html.includes('>Stage in Queue<'));
  assert.ok(!html.includes('Staging...'));
  assert.ok(!html.includes('disabled=""'), 'the stage button is enabled on first render');
});

test('renders deterministically for identical props', () => {
  assert.strictEqual(renderModal(), renderModal());
});

test('reflects a different node through the same prop-driven arms', () => {
  const html = renderModal({ node: { ...rebootNode, name: 'Cold Storage Box', shortName: 'cold-1' } });

  assert.ok(html.includes('Confirm Safety Reboot: cold-1'));
  assert.ok(html.includes('Cold Storage Box'));
  assert.ok(!html.includes('reboot-alpha'));
  assert.ok(!html.includes('Reboot Target Alpha'));
});
