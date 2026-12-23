import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { ZfsSnapshotSendPanel, ZfsSendRemoteFields } from './ZfsSnapshotSendPanel.tsx';

/**
 * Offline SSR coverage for the replication panel. The suite has no DOM, so
 * events are never dispatched: we assert the rendered markup (fields,
 * datalists, warning, busy/error/notice states) and pin that the panel only
 * renders what its props carry.
 */

const noop = () => {};

const render = (overrides: Partial<React.ComponentProps<typeof ZfsSnapshotSendPanel>> = {}) =>
  renderToStaticMarkup(
    <ZfsSnapshotSendPanel
      datasetNames={[]}
      snapshotNames={[]}
      busy={false}
      error={null}
      notice={null}
      onSend={noop}
      {...overrides}
    />
  );

test('renders the five inputs and the staging action', () => {
  const html = render();

  assert.ok(html.includes('data-testid="zfs-snapshot-send-panel"'));
  for (const label of [
    'Send source dataset',
    'Send snapshot',
    'Send target dataset',
    'Send from snapshot',
    'Force receive',
  ]) {
    assert.ok(html.includes(`aria-label="${label}"`), `${label} must render`);
  }
  assert.ok(html.includes('aria-label="Stage snapshot replication"'));
  assert.ok(html.includes('type="submit"'));
  assert.strictEqual(html.includes('disabled=""'), false, 'nothing is disabled while idle');
});

test('offers the passed names through datalists without restricting free text', () => {
  const html = render({
    datasetNames: ['tank/data', 'tank/backup'],
    snapshotNames: ['daily', 'hourly'],
  });

  for (const id of [
    'zfs-send-dataset-names',
    'zfs-send-snapshot-names',
    'zfs-send-target-names',
    'zfs-send-from-names',
  ]) {
    assert.ok(html.includes(`<datalist id="${id}">`), `${id} must render`);
  }
  assert.ok(html.includes('<option value="tank/data"'));
  assert.ok(html.includes('<option value="tank/backup"'));
  assert.ok(html.includes('<option value="daily"'));
  assert.ok(html.includes('<option value="hourly"'));
  // Datalists are suggestions: the inputs are plain text, never selects.
  assert.strictEqual(html.includes('<select'), false);
  assert.ok(html.includes('list="zfs-send-dataset-names"'));
  assert.ok(html.includes('list="zfs-send-snapshot-names"'));
  assert.ok(html.includes('list="zfs-send-target-names"'));
  assert.ok(html.includes('list="zfs-send-from-names"'));
});

test('defaults the source dataset to the first passed name', () => {
  const html = render({ datasetNames: ['tank/data', 'tank/media'] });
  assert.match(html, /aria-label="Send source dataset"[^>]*value="tank\/data"/);
  assert.doesNotMatch(html, /aria-label="Send source dataset"[^>]*value="tank\/media"/);
});

test('labels the force checkbox with the exact -F consequence', () => {
  const html = render();
  assert.ok(html.includes('Force (-F)'));
  assert.ok(html.includes('can discard newer data on the target'));
});

test('disables the submit while busy', () => {
  const html = render({ busy: true });
  assert.ok(html.includes('aria-label="Stage snapshot replication"'));
  assert.ok(html.includes('disabled=""'));
});

test('renders the error and notice each as one line', () => {
  const html = render({
    error: 'replication failed: HTTP 500\nserver stack trace line two',
    notice: 'Replication staged into the mutation queue (Task 42).\nsecond notice line',
  });

  assert.ok(html.includes('replication failed: HTTP 500'));
  assert.strictEqual(html.includes('server stack trace line two'), false);
  assert.ok(html.includes('Replication staged into the mutation queue (Task 42).'));
  assert.strictEqual(html.includes('second notice line'), false);
});

test('renders no error or notice slots for empty strings', () => {
  const html = render({ error: '   ', notice: '' });
  assert.strictEqual(html.includes('bg-[#311c1c]'), false);
  assert.strictEqual(html.includes('rounded p-2 text-[11px] text-[#8cd6cb]'), false);
});

test('defaults to local mode with the mode selector and no remote inputs', () => {
  const html = render();

  assert.ok(html.includes('aria-label="Send mode same host"'));
  assert.ok(html.includes('aria-label="Send mode remote"'));
  assert.ok(html.includes('Same host'));
  assert.ok(html.includes('Remote over ssh'));
  assert.match(html, /aria-label="Send mode same host"[^>]*checked=""/, 'local is the default');
  assert.doesNotMatch(html, /aria-label="Send mode remote"[^>]*checked=""/);
  for (const label of ['Send remote host', 'Send remote user', 'Send remote port']) {
    assert.strictEqual(html.includes(`aria-label="${label}"`), false, `${label} is remote only`);
  }
  assert.ok(html.includes('zfs send | zfs receive to another dataset on this host.'));
});

test('ZfsSendRemoteFields renders the three labelled inputs and placeholders', () => {
  const html = renderToStaticMarkup(
    <ZfsSendRemoteFields
      remoteHost="backup.example"
      remoteUser="zfs"
      remotePort="2222"
      onRemoteHostChange={noop}
      onRemoteUserChange={noop}
      onRemotePortChange={noop}
    />
  );

  for (const label of ['Send remote host', 'Send remote user', 'Send remote port']) {
    assert.ok(html.includes(`aria-label="${label}"`), `${label} must render`);
  }
  assert.ok(html.includes('placeholder="backup.example"'));
  assert.ok(html.includes('placeholder="22"'));
  assert.ok(html.includes('value="backup.example"'));
  assert.ok(html.includes('value="zfs"'));
  assert.ok(html.includes('value="2222"'));
  assert.match(html, /aria-label="Send remote host"[^>]*required=""/, 'the host is required');
  assert.ok(html.includes('placeholder="22"'));
});

test('ZfsSendRemoteFields accepts empty optional values', () => {
  const html = renderToStaticMarkup(
    <ZfsSendRemoteFields
      remoteHost=""
      remoteUser=""
      remotePort=""
      onRemoteHostChange={noop}
      onRemoteUserChange={noop}
      onRemotePortChange={noop}
    />
  );
  assert.ok(html.includes('aria-label="Send remote host"'));
  assert.ok(html.includes('value=""'));
  assert.strictEqual(html.includes('checked'), false);
});

test('markup is deterministic for identical props', () => {
  assert.equal(render(), render());
  assert.equal(render({ busy: true }), render({ busy: true }));
});
