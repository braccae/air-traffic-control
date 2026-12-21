import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  SystemServicesView,
  UnitDetailDrawer,
  fetchWindowsEventLog,
  formatHttpError,
  type ServiceUnitItem,
  type SystemdUnitState,
  type UnitDetailDrawerProps,
} from './SystemServicesView.tsx';
import { EMPTY_EVENT_LOG_DATA, normalizeEventLogResponse } from './WindowsEventLogView.tsx';
import type { NodeItem } from '../types/index.ts';

/** React inserts `<!-- -->` between adjacent text nodes; strip it before matching prose. */
const text = (html: string): string => html.replace(/<!--.*?-->/g, '');

const count = (html: string, testId: string): number =>
  (html.match(new RegExp(`data-testid="${testId}"`, 'g')) || []).length;

const mockNode: NodeItem = {
  id: 'node-test-1',
  name: 'prod-edge-01',
  shortName: 'edge-01',
  group: 'servers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.100',
  port: 22,
  tailscaleIp: '100.64.0.10',
  tailscaleHost: 'prod-edge-01.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '5 days',
  hasGlances: true,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: true,
  specs: {
    cpu: '8 Cores',
    vcpus: 8,
    ramGiB: 16,
    motherboard: 'Supermicro X11SSH',
    bios: 'v2.4a',
    ipmi: 'Enabled',
    ecc: 'Yes',
    secureBoot: 'Enabled',
    iommu: 'Active',
  },
};

test('SystemServicesView renders header, daemon reload, reboot, and metric cards', () => {
  const html = renderToString(
    React.createElement(SystemServicesView, {
      node: mockNode,
    })
  );

  assert.ok(html.includes('System Services &amp; Lifecycle') || html.includes('System Services'), 'Must render title');
  assert.ok(html.includes('Daemon Reload'), 'Must render Daemon Reload button');
  assert.ok(html.includes('Reboot'), 'Must render Reboot button');
  assert.ok(html.includes('Total Services'), 'Must render Total Services stat');
  assert.ok(html.includes('Running'), 'Must render Running stat');
  assert.ok(html.includes('Failed'), 'Must render Failed stat');
});

test('Windows nodes render the Service Control Manager branch without systemd controls', () => {
  const windowsNode: NodeItem = {
    ...mockNode,
    nodeType: 'windows',
    osDescription: 'Windows Server 2022',
    winrmPort: 5986,
    authMethod: 'ntlm',
  };

  const html = renderToString(React.createElement(SystemServicesView, { node: windowsNode }));

  assert.ok(html.includes('Windows Services'), 'Must render the Windows services title');
  assert.ok(
    !html.includes('Daemon Reload'),
    'systemd daemon reload must not be offered on a Windows host'
  );
  assert.ok(html.includes('Reboot'), 'Reboot stays available through win_reboot');
  assert.ok(
    !html.includes('systemd-user-selector'),
    'the per-user systemd selector must not render on Windows'
  );
});

const spooler: ServiceUnitItem = {
  unit: 'Spooler',
  load: 'loaded',
  active: 'active',
  sub: 'running',
  description: 'Print Spooler',
};

const drawer = (overrides: Partial<UnitDetailDrawerProps> = {}) => (
  <UnitDetailDrawer
    unit={spooler}
    scope="system"
    isWindows={false}
    loading={false}
    unitState={null}
    unitStateError={null}
    journal={[]}
    journalError={null}
    eventLog={EMPTY_EVENT_LOG_DATA}
    eventLogLoading={false}
    eventLogError=""
    onClose={() => {}}
    onReload={() => {}}
    {...overrides}
  />
);

test('UnitDetailDrawer renders the Windows event log instead of the journal', () => {
  const eventLog = normalizeEventLogResponse({
    log: 'System',
    count: 1,
    entries: [
      {
        time: '2024-01-02T03:04:05Z',
        id: 42,
        level: 'Error',
        provider: 'Service Control Manager',
        message: 'The service failed.',
      },
    ],
  });
  const html = text(renderToString(drawer({ isWindows: true, eventLog })));

  assert.equal(count(html, 'windows-event-log-row'), 1);
  assert.ok(html.includes('Service Control Manager'));
  assert.ok(html.includes('Error'));
  assert.ok(html.includes('The service failed.'));
  assert.ok(html.includes('Event log'));
  assert.ok(!html.includes('Journal ('), 'Windows must not show the journal title');
  assert.ok(
    html.includes(
      'Service Control Manager state read over WinRM; events from the logs/wineventlog plugin (log and provider from the node settings).'
    )
  );
});

test('UnitDetailDrawer shows a Windows event log error without the journal', () => {
  const html = text(
    renderToString(drawer({ isWindows: true, eventLogError: 'HTTP 500: winrm unreachable' }))
  );

  assert.equal(count(html, 'windows-event-log-error'), 1);
  assert.ok(html.includes('HTTP 500: winrm unreachable'));
  assert.ok(!html.includes('Journal ('), 'Windows must not show the journal title');
});

test('UnitDetailDrawer shows the Windows event log empty state', () => {
  const html = text(renderToString(drawer({ isWindows: true })));

  assert.equal(count(html, 'windows-event-log-empty'), 1);
  assert.ok(html.includes('No Windows event log entries'));
  assert.equal(count(html, 'windows-event-log-row'), 0);
});

test('UnitDetailDrawer keeps the systemd journal for Linux units', () => {
  const unitState: SystemdUnitState = {
    unit: 'sshd.service',
    scope: 'system',
    loadState: 'loaded',
    activeState: 'active',
    subState: 'running',
    enabled: true,
  };
  const html = text(
    renderToString(
      drawer({
        isWindows: false,
        unitState,
        journal: [
          {
            timestamp: '2024-01-02 03:04:05',
            priority: 3,
            level: 'err',
            identifier: 'sshd',
            message: 'auth failure',
          },
        ],
      })
    )
  );

  assert.ok(html.includes('Journal ('), 'Linux keeps the journal title');
  assert.ok(html.includes('2024-01-02 03:04:05'));
  assert.ok(html.includes('auth failure'));
  assert.equal(count(html, 'windows-event-log-view'), 0);
});

test('fetchWindowsEventLog maps a non-2xx body into the error state', async () => {
  const original = (globalThis as any).fetch;
  const requested: string[] = [];
  (globalThis as any).fetch = async (input: any) => {
    requested.push(String(input));
    return {
      ok: false,
      status: 500,
      statusText: 'Internal Server Error',
      text: async () => 'winrm unreachable',
    };
  };
  try {
    const result = await fetchWindowsEventLog('node 1');
    assert.deepEqual(result, { data: EMPTY_EVENT_LOG_DATA, error: 'HTTP 500: winrm unreachable' });
    assert.deepEqual(requested, ['/api/nodes/node%201/plugins/logs/wineventlog']);
  } finally {
    (globalThis as any).fetch = original;
  }
});

test('fetchWindowsEventLog normalizes a successful payload', async () => {
  const original = (globalThis as any).fetch;
  (globalThis as any).fetch = async () => ({
    ok: true,
    status: 200,
    statusText: 'OK',
    json: async () => ({
      entries: [{ id: 7, level: 'Warning', provider: 'SCM', message: 'slow' }],
      log: 'System',
    }),
  });
  try {
    const result = await fetchWindowsEventLog('n1');
    assert.equal(result.error, '');
    assert.equal(result.data.entries.length, 1);
    assert.equal(result.data.entries[0].provider, 'SCM');
  } finally {
    (globalThis as any).fetch = original;
  }
});

test('formatHttpError prefers the body and falls back to the status text', () => {
  assert.equal(formatHttpError(500, 'Internal Server Error', 'boom'), 'HTTP 500: boom');
  assert.equal(formatHttpError(500, 'Internal Server Error', '   '), 'HTTP 500: Internal Server Error');
  assert.equal(formatHttpError(500, '', ''), 'HTTP 500');
});
