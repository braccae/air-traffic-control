import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  CronSchedulesPanel,
  buildSchedulePayload,
  describeScheduleScope,
  describeScheduleWork,
  formatCronRunTime,
} from './CronSchedulesPanel.tsx';
import type { NodeItem } from '../types/index.ts';
import type { CronSchedule } from '../types/cron.ts';

const baseForm = {
  name: 'Nightly baseline',
  cronExpression: '0 3 * * *',
  enabled: true,
  scopeKind: 'host' as const,
  scopeTarget: 'alpha',
  taskKind: 'playbook' as const,
  playbook: 'site.yml',
  stepsJson: '[]',
};

const makeNode = (overrides: Partial<NodeItem> = {}): NodeItem => ({
  id: 'node-1',
  name: 'Alpha Node',
  shortName: 'alpha',
  group: 'default',
  datacenter: 'dc-east',
  nodeType: 'linux',
  ip: '10.0.0.1',
  port: 22,
  tailscaleIp: '100.64.0.1',
  tailscaleHost: 'alpha.example.ts.net',
  osDescription: 'Fedora Linux',
  status: 'online',
  uptime: '1d',
  hasGlances: true,
  hasCockpit: true,
  hasPodman: true,
  hasRestic: false,
  specs: {
    cpu: 'AMD EPYC',
    vcpus: 8,
    ramGiB: 16,
    motherboard: 'Board',
    bios: 'BIOS',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'on',
  },
  ...overrides,
});

const assertLoadingShell = (html: string) => {
  // React SSR separates adjacent text nodes with <!-- --> markers.
  const text = html.replace(/<!-- -->/g, '');
  assert.ok(html.includes('data-testid="datacenter-cron-schedules"'));
  assert.ok(html.includes('id="datacenter-schedules"'));
  assert.ok(text.includes('Scheduled Playbooks &amp; Tasks'));
  assert.ok(text.includes('0/0 enabled'));
  assert.ok(html.includes('driven by the ATC scheduler (in-process)'));
  assert.ok(html.includes('+ New Schedule'));
  assert.ok(html.includes('Loading schedules…'));
  // Loading state: the empty-state line and the create form are not rendered yet.
  assert.ok(!html.includes('No schedules yet'));
  assert.ok(!html.includes('Cron expression (minute hour dom month dow)'));
  assert.ok(!html.includes('<form'));
};

test('CronSchedulesPanel renders the schedule section header', () => {
  const html = renderToString(<CronSchedulesPanel nodes={[]} />);
  assert.ok(html.includes('Scheduled Playbooks'));
  assert.ok(html.includes('datacenter-schedules'));
  assert.ok(html.includes('New Schedule'));
});

test('CronSchedulesPanel renders the loading shell with no nodes', () => {
  assertLoadingShell(renderToString(<CronSchedulesPanel nodes={[]} />));
});

test('CronSchedulesPanel renders the loading shell for nodes with shortName, tags and tailscaleTag', () => {
  const nodes = [
    makeNode({ shortName: 'alpha', tags: ['web', 'tag:db'], tailscaleTag: 'tag:edge' }),
    makeNode({ id: 'node-2', shortName: 'beta', tags: [], tailscaleTag: 'worker' }),
  ];
  assertLoadingShell(renderToString(<CronSchedulesPanel nodes={nodes} />));
});

test('CronSchedulesPanel renders the loading shell when nodes fall back to name or id', () => {
  const nodes = [
    makeNode({ id: 'node-2', shortName: '', name: 'Bravo Node' }),
    makeNode({ id: 'node-3', shortName: '', name: '', tags: undefined, tailscaleTag: undefined }),
  ];
  assertLoadingShell(renderToString(<CronSchedulesPanel nodes={nodes} />));
});

test('formatCronRunTime renders placeholders for missing and invalid values', () => {
  assert.equal(formatCronRunTime(undefined), '—');
  assert.equal(formatCronRunTime(null), '—');
  assert.equal(formatCronRunTime(0), '—');
  assert.equal(formatCronRunTime(Number.POSITIVE_INFINITY), '—');
});

test('formatCronRunTime formats a valid timestamp', () => {
  const value = new Date(2026, 0, 15, 12, 30).getTime();
  const formatted = formatCronRunTime(value);
  assert.notEqual(formatted, '—');
  assert.match(formatted, /Jan/);
  assert.match(formatted, /15/);
});

test('describeScheduleScope covers every scope kind', () => {
  assert.equal(describeScheduleScope({ scope: { kind: 'host', target: 'alpha' } }), 'Host: alpha');
  assert.equal(
    describeScheduleScope({ scope: { kind: 'group', target: 'worker' } }),
    'Group: tag:worker'
  );
  assert.equal(
    describeScheduleScope({ scope: { kind: 'group', target: 'tag:worker' } }),
    'Group: tag:worker'
  );
  assert.equal(
    describeScheduleScope({ scope: { kind: 'datacenter', target: 'dc-east' } }),
    'Datacenter: dc-east'
  );
  assert.equal(
    describeScheduleScope({ scope: { kind: 'datacenter', target: '' } }),
    'Datacenter: all'
  );
});

test('describeScheduleWork covers playbook and ansible steps arms', () => {
  assert.equal(
    describeScheduleWork({ taskKind: 'playbook', payload: { playbook: 'site.yml' } }),
    'ansible-playbook site.yml'
  );
  assert.equal(
    describeScheduleWork({
      taskKind: 'playbook',
      payload: {} as CronSchedule['payload'],
    }),
    'ansible-playbook (missing)'
  );
  assert.equal(
    describeScheduleWork({
      taskKind: 'ansible_steps',
      payload: {
        title: 'Restart',
        steps: [{ name: 'a', module: 'ansible.builtin.systemd', parameters: {} }],
      },
    }),
    'Restart (1 step)'
  );
  assert.equal(
    describeScheduleWork({
      taskKind: 'ansible_steps',
      payload: {
        title: 'Restart',
        steps: [
          { name: 'a', module: 'ansible.builtin.systemd', parameters: {} },
          { name: 'b', module: 'ansible.builtin.systemd', parameters: {} },
        ],
      },
    }),
    'Restart (2 steps)'
  );
  assert.equal(
    describeScheduleWork({
      taskKind: 'ansible_steps',
      payload: { title: '', steps: [] } as unknown as CronSchedule['payload'],
    }),
    'Ansible steps (0 steps)'
  );
  assert.equal(
    describeScheduleWork({
      taskKind: 'ansible_steps',
      payload: {} as CronSchedule['payload'],
    }),
    'Ansible steps (0 steps)'
  );
});

test('buildSchedulePayload rejects every invalid form arm', () => {
  assert.deepEqual(buildSchedulePayload({ ...baseForm, name: '' }), {
    error: 'Name is required',
  });
  assert.deepEqual(buildSchedulePayload({ ...baseForm, name: '   ' }), {
    error: 'Name is required',
  });
  assert.deepEqual(buildSchedulePayload({ ...baseForm, cronExpression: '  ' }), {
    error: 'Cron expression is required',
  });
  assert.deepEqual(buildSchedulePayload({ ...baseForm, scopeTarget: '  ' }), {
    error: 'Target is required for host scopes',
  });
  assert.deepEqual(buildSchedulePayload({ ...baseForm, scopeKind: 'group', scopeTarget: '' }), {
    error: 'Target is required for group scopes',
  });
  assert.deepEqual(buildSchedulePayload({ ...baseForm, playbook: '  ' }), {
    error: 'Playbook name is required',
  });

  const invalidJson = buildSchedulePayload({
    ...baseForm,
    taskKind: 'ansible_steps',
    stepsJson: '{oops',
  });
  assert.equal(invalidJson.body, undefined);
  assert.match(invalidJson.error || '', /^Steps JSON is invalid: /);

  assert.deepEqual(
    buildSchedulePayload({ ...baseForm, taskKind: 'ansible_steps', stepsJson: '{"a":1}' }),
    { error: 'At least one Ansible step is required' }
  );
  assert.deepEqual(
    buildSchedulePayload({ ...baseForm, taskKind: 'ansible_steps', stepsJson: '[]' }),
    { error: 'At least one Ansible step is required' }
  );
});

test('buildSchedulePayload builds a playbook schedule body', () => {
  const { body, error } = buildSchedulePayload(baseForm);
  assert.equal(error, undefined);
  assert.deepEqual(body, {
    name: 'Nightly baseline',
    cronExpression: '0 3 * * *',
    enabled: true,
    scope: { kind: 'host', target: 'alpha' },
    taskKind: 'playbook',
    payload: { playbook: 'site.yml' },
  });
});

test('buildSchedulePayload trims fields and passes disabled schedules through', () => {
  const { body } = buildSchedulePayload({
    ...baseForm,
    name: '  Nightly baseline  ',
    cronExpression: ' 0 3 * * * ',
    scopeTarget: ' alpha ',
    playbook: ' site.yml ',
    enabled: false,
  });
  assert.deepEqual(body, {
    name: 'Nightly baseline',
    cronExpression: '0 3 * * *',
    enabled: false,
    scope: { kind: 'host', target: 'alpha' },
    taskKind: 'playbook',
    payload: { playbook: 'site.yml' },
  });
});

test('buildSchedulePayload requires a target for host and group scopes but defaults datacenter to all', () => {
  assert.match(
    buildSchedulePayload({ ...baseForm, scopeTarget: '  ' }).error || '',
    /Target is required/
  );
  const datacenter = buildSchedulePayload({
    ...baseForm,
    scopeKind: 'datacenter',
    scopeTarget: '',
  });
  assert.equal(datacenter.error, undefined);
  assert.deepEqual((datacenter.body as any).scope, { kind: 'datacenter', target: 'all' });
});

test('buildSchedulePayload parses ansible_steps JSON and titles the payload after the schedule', () => {
  const steps = [
    { name: 'Restart', module: 'ansible.builtin.systemd', parameters: { name: 'podman.socket' } },
  ];
  const ok = buildSchedulePayload({
    ...baseForm,
    name: ' Restart socket ',
    taskKind: 'ansible_steps',
    stepsJson: JSON.stringify(steps),
  });
  assert.equal(ok.error, undefined);
  assert.deepEqual(ok.body, {
    name: 'Restart socket',
    cronExpression: '0 3 * * *',
    enabled: true,
    scope: { kind: 'host', target: 'alpha' },
    taskKind: 'ansible_steps',
    payload: { title: 'Restart socket', steps },
  });
});
