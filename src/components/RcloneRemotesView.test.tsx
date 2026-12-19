import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { RcloneRemotesView } from './RcloneRemotesView.tsx';
import type { NodeItem } from '../types/index.ts';

/**
 * SSR-only render matrix for RcloneRemotesView.
 *
 * Under `react-dom/server` there is no DOM and no event loop: `useEffect`
 * never runs and no handler ever fires, so the provider / remote / mount /
 * node fetches never resolve, `refresh()` never executes and every
 * state-gated region (notice banner, GlobalSettingsPanel, install panel,
 * remotes table, mounts table, provider field inputs) stays on its initial
 * closed / empty arm. The reachable surface is exactly the `node` / `mode`
 * prop matrix exercised here; the effect and handler bodies are documented
 * residual.
 */

const node: NodeItem = {
  id: 'node-1',
  name: 'atc-node',
  shortName: 'atc-node',
  group: 'tag:host',
  datacenter: 'homelab',
  nodeType: 'linux',
  ip: '192.168.16.50',
  port: 22,
  sshUser: 'core',
  tailscaleIp: '100.64.1.10',
  tailscaleHost: 'atc-node.ts.net',
  osDescription: 'Fedora CoreOS',
  status: 'online',
  uptime: '10d',
  hasGlances: false,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'Intel',
    vcpus: 4,
    ramGiB: 16,
    motherboard: 'B650',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
};

const noop = () => {};

/**
 * `onBack` is not part of RcloneRemotesViewProps, but the view is also embedded
 * in shells that pass it, so the matrix proves it is ignored rather than leaked
 * into the markup.
 */
type RenderProps = React.ComponentProps<typeof RcloneRemotesView> & { onBack?: () => void };

const render = (props: RenderProps = {}): string =>
  renderToStaticMarkup(React.createElement(RcloneRemotesView, props));

/** Decodes the entities React emits so text assertions read naturally. */
function textOf(html: string): string {
  return html
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/\s+/g, ' ')
    .trim();
}

/** Opening tag of the button carrying `label`, for attribute assertions. */
function buttonTag(html: string, label: string): string {
  const at = html.indexOf(label);
  assert.notEqual(at, -1, `button "${label}" must render`);
  const start = html.lastIndexOf('<button', at);
  return html.slice(start, html.indexOf('>', start) + 1);
}

/** Regions that only open from a settled fetch or a click can never open under SSR. */
function assertInitialState(html: string): void {
  assert.equal(html.includes('<table'), false, 'no remotes/mounts table before their fetches resolve');
  assert.equal(html.includes('rclone-install-panel'), false, 'install panel opens only from a click');
  assert.equal(html.includes('Error:'), false, 'no notice banner before a fetch settles');
  assert.equal(html.includes('Save Settings'), false, 'GlobalSettingsPanel needs its fetched page');
  assert.equal(
    buttonTag(html, 'Refresh').includes('disabled=""'),
    false,
    'Refresh is enabled while idle'
  );
}

test('without props it renders the datacenter shell and guided setup card', () => {
  const html = render();

  assertInitialState(html);

  // Explicit datacenter mode renders the same shell as the no-prop default.
  assert.equal(html, render({ mode: 'datacenter' }));

  assert.match(html, /data-testid="datacenter-rclone-remotes-settings"/);
  assert.match(html, /Datacenter rclone Remotes &amp; Vault Store/);
  assert.match(
    html,
    /0 remote\(s\) stored in ATC DB · Secrets encrypted in Ansible Vault \(vault_variables\)/
  );

  // Guided setup: provider select is empty until the providers fetch resolves,
  // the remote name starts blank and the Save button is disabled without it.
  assert.match(html, /data-testid="rclone-guided-setup-card"/);
  assert.match(html, /Guided remote setup \(datacenter rclone\.conf\)/);
  assert.match(html, /<select[^>]*><\/select>/);
  assert.match(html, /placeholder="hetzner" value=""/);
  assert.match(html, /<input type="checkbox" checked=""\/>Verify against the provider before saving/);
  assert.match(buttonTag(html, 'Verify &amp; Save'), /disabled=""/);
  assert.match(html, /<code>vault_variables<\/code>/);

  // Configured remotes card shows the datacenter empty state, no client link.
  assert.match(html, /data-testid="rclone-configured-remotes-card"/);
  assert.match(html, /No remotes yet\. Create one above\./);
  assert.equal(html.includes('Open in Datacenter Settings'), false);

  // No per-client mounts card: neither client mode nor a node is passed.
  assert.equal(html.includes('rclone-client-mounts-card'), false);
});

test('a node alone selects client mode and interpolates its name', () => {
  const html = render({ node });

  assertInitialState(html);

  assert.match(html, /data-testid="client-rclone-mounts-view"/);
  assert.match(textOf(html), /rclone Mount Policies — atc-node/);
  assert.match(html, /0 mount\(s\) on atc-node · 0 datacenter remote\(s\) available/);

  // Client shell links back to the datacenter remotes page.
  assert.match(html, /href="#\/datacenter\/settings\/storage\/rclone-remotes"/);
  assert.match(html, /No remotes yet\. Create one in Datacenter Settings\./);

  // Mounts card renders its empty state for the selected client.
  assert.match(html, /data-testid="rclone-client-mounts-card"/);
  assert.match(html, /Per-client mount policy on atc-node/);
  assert.match(html, /No remotes installed on this client\./);

  // Guided datacenter setup is not part of the client shell.
  assert.equal(html.includes('rclone-guided-setup-card'), false);
});

test('mode="client" without a node falls back to "this client"', () => {
  const html = render({ mode: 'client' });

  assertInitialState(html);

  assert.match(html, /data-testid="client-rclone-mounts-view"/);
  assert.match(textOf(html), /rclone Mount Policies — this client/);
  assert.match(html, /0 mount\(s\) on this client · 0 datacenter remote\(s\) available/);
  assert.match(html, /Per-client mount policy on this client/);
  assert.equal(html.includes('atc-node'), false);
});

test('an explicit datacenter mode wins over the node default but still shows the mounts card', () => {
  const html = render({ mode: 'datacenter', node });

  assertInitialState(html);

  assert.match(html, /data-testid="datacenter-rclone-remotes-settings"/);
  assert.match(html, /Datacenter rclone Remotes &amp; Vault Store/);
  assert.equal(html.includes('rclone Mount Policies'), false);
  assert.match(html, /rclone-guided-setup-card/);

  // The mounts card condition is `client || node`, so a node shows it even in datacenter mode.
  assert.match(html, /data-testid="rclone-client-mounts-card"/);
  assert.match(html, /Per-client mount policy on atc-node/);
});

test('an extra onBack prop does not change the markup', () => {
  assert.equal(render({ node, onBack: noop }), render({ node }));
  assert.equal(render({ mode: 'client', node, onBack: noop }), render({ mode: 'client', node }));
});

test('the same props render identical markup twice', () => {
  assert.equal(render({ mode: 'datacenter', node }), render({ mode: 'datacenter', node }));
  assert.equal(render({ mode: 'client' }), render({ mode: 'client' }));
});
