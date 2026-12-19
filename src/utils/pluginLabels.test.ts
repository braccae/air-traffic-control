import test from 'node:test';
import assert from 'node:assert/strict';
import {
  shortenPluginLabel,
  expandDatabaseEntries,
  extractDetectedEngines,
  type PluginDetection,
  type PluginLike,
} from './pluginLabels.ts';

function plugin(overrides: Partial<PluginLike> = {}): PluginLike {
  return {
    id: 'database/sql',
    kind: 'database',
    name: 'sql',
    label: 'SQL Databases',
    icon: 'database',
    section: 'database',
    order: 9,
    detection: { detected: true, status: 'ONLINE', details: '' },
    ...overrides,
  };
}

test('shortenPluginLabel drops redundant group words from user-facing labels', () => {
  assert.strictEqual(
    shortenPluginLabel('System Services & Power', 'service', 'system'),
    'Services'
  );
  assert.strictEqual(
    shortenPluginLabel('Podman & Rootless Containers', 'podman', 'container'),
    'Podman'
  );
  assert.strictEqual(shortenPluginLabel('Zfs Storage', 'zfs', 'storage'), 'ZFS');
  assert.strictEqual(shortenPluginLabel('Btrfs Storage', 'btrfs', 'storage'), 'Btrfs');
  assert.strictEqual(shortenPluginLabel('LVM Storage', 'lvm', 'storage'), 'LVM');
  assert.strictEqual(shortenPluginLabel('Docker & Containers', 'docker', 'container'), 'Docker');
  assert.strictEqual(shortenPluginLabel('LXC Containers', 'lxc', 'container'), 'LXC');
  assert.strictEqual(shortenPluginLabel('Firewalld Rules', 'firewalld', 'firewall'), 'Firewall');
});

test('shortenPluginLabel falls back to stripping the group suffix for unknown names', () => {
  assert.strictEqual(shortenPluginLabel('Mystery Storage', 'mystery', 'storage'), 'Mystery');
  assert.strictEqual(shortenPluginLabel('Mystery Containers', 'mystery', 'container'), 'Mystery');
  assert.strictEqual(shortenPluginLabel('Mystery Databases', 'mystery', 'database'), 'Mystery');
  assert.strictEqual(shortenPluginLabel('Untouched Label', 'other', 'network'), 'Untouched Label');
});

test('extractDetectedEngines prefers the details payload and falls back to status', () => {
  assert.deepStrictEqual(
    extractDetectedEngines({ detected: true, status: 'ONLINE (x)', details: 'Engines: mariadb, postgres' }),
    ['mariadb', 'postgres']
  );
  assert.deepStrictEqual(
    extractDetectedEngines({ detected: true, status: 'ONLINE (mongodb, redis)' }),
    ['mongodb', 'redis']
  );
  assert.deepStrictEqual(
    extractDetectedEngines({ detected: true, status: 'ONLINE' }),
    []
  );
});

test('expandDatabaseEntries expands detected SQL engines into friendly per-engine entries', () => {
  const entries = expandDatabaseEntries(
    plugin({
      detection: {
        detected: true,
        status: 'ONLINE (mariadb, postgres)',
        details: 'Engines: mariadb, postgres',
      },
    })
  );

  assert.strictEqual(entries.length, 2);
  assert.deepStrictEqual(entries.map(e => e.label), ['MariaDB', 'Postgres']);
  // Entries keep the original id/name so clicking opens the same view.
  assert.ok(entries.every(e => e.id === 'database/sql' && e.name === 'sql'));
  assert.deepStrictEqual(entries.map(e => e.engine), ['mariadb', 'postgres']);
});

test('expandDatabaseEntries deduplicates engines and maps MySQL/MSSQL/NoSQL names', () => {
  const sqlEntries = expandDatabaseEntries(
    plugin({
      detection: {
        detected: true,
        status: 'ONLINE',
        details: 'Engines: mysql, mysql, mssql',
      },
    })
  );
  assert.deepStrictEqual(sqlEntries.map(e => e.label), ['MySQL', 'MSSQL']);

  const nosqlEntries = expandDatabaseEntries(
    plugin({
      id: 'database/nosql',
      name: 'nosql',
      label: 'NoSQL Databases',
      detection: { detected: true, status: 'ONLINE (mongodb, redis, couchdb, rocksdb)' },
    })
  );
  assert.deepStrictEqual(nosqlEntries.map(e => e.label), ['MongoDB', 'Redis', 'CouchDB', 'RocksDB']);
});

test('expandDatabaseEntries never fabricates engines when the payload has none', () => {
  const entries = expandDatabaseEntries(
    plugin({ detection: { detected: true, status: 'ONLINE', details: '' } })
  );
  assert.strictEqual(entries.length, 1);
  assert.strictEqual(entries[0].label, 'SQL');
  assert.strictEqual(entries[0].engine, undefined);
});

test('expandDatabaseEntries leaves undetected and non-database plugins untouched', () => {
  const undetected = plugin({
    detection: { detected: false, status: 'UNAVAILABLE', details: 'No supported SQL database engines found' },
  });
  assert.deepStrictEqual(expandDatabaseEntries(undetected), [undetected]);

  const storage = plugin({
    id: 'storage/zfs',
    kind: 'storage',
    name: 'zfs',
    label: 'ZFS Storage',
    section: 'storage',
  });
  assert.deepStrictEqual(expandDatabaseEntries(storage), [storage]);
});

test('extractDetectedEngines falls back to status when details carry no readable engine list', () => {
  // Details present but without any "Engine(s):" marker.
  assert.deepStrictEqual(
    extractDetectedEngines({
      detected: true,
      status: 'ONLINE (postgres)',
      details: 'No supported SQL database engines found',
    }),
    ['postgres']
  );
  // Details present with an engine marker but only empty/whitespace entries.
  assert.deepStrictEqual(
    extractDetectedEngines({ detected: true, status: 'ONLINE (redis)', details: 'Engines: , ,' }),
    ['redis']
  );
});

test('extractDetectedEngines accepts the singular Engine: spelling and normalizes entries', () => {
  assert.deepStrictEqual(
    extractDetectedEngines({ detected: true, status: 'ONLINE', details: 'Engine: PostgreSQL' }),
    ['postgresql']
  );
  assert.deepStrictEqual(
    extractDetectedEngines({
      detected: true,
      status: 'ONLINE',
      details: '  ENGINES:  mysql , , MYSQL , MariaDB  ',
    }),
    ['mysql', 'mariadb']
  );
});

test('extractDetectedEngines ignores empty status lists, parentless status and missing fields', () => {
  assert.deepStrictEqual(extractDetectedEngines({ detected: true, status: 'ONLINE ()' }), []);
  assert.deepStrictEqual(extractDetectedEngines({ detected: true, status: 'ONLINE' }), []);
  assert.deepStrictEqual(extractDetectedEngines({ detected: false, status: '' }), []);
  assert.deepStrictEqual(extractDetectedEngines({} as PluginDetection), []);
});

test('shortenPluginLabel special-cases System Services & Power before section stripping', () => {
  assert.strictEqual(
    shortenPluginLabel('System Services & Power', 'mystery', 'system'),
    'Services'
  );
});

test('shortenPluginLabel strips container suffixes for unknown names', () => {
  assert.strictEqual(
    shortenPluginLabel('Mystery & Rootless Containers', 'mystery', 'container'),
    'Mystery'
  );
  assert.strictEqual(shortenPluginLabel('Mystery Pods', 'mystery', 'container'), 'Mystery Pods');
});

test('shortenPluginLabel strips singular Database suffixes and leaves unrelated labels alone', () => {
  assert.strictEqual(shortenPluginLabel('Mystery Database', 'mystery', 'database'), 'Mystery');
  assert.strictEqual(shortenPluginLabel('Mystery Cluster', 'mystery', 'database'), 'Mystery Cluster');
  assert.strictEqual(shortenPluginLabel('Mystery Volume', 'mystery', 'storage'), 'Mystery Volume');
});

test('shortenPluginLabel falls back to the original label when stripping leaves nothing', () => {
  // `shortened` is empty after trimming but the original label is preserved.
  assert.strictEqual(shortenPluginLabel('   ', 'mystery', 'network'), '   ');
  // Empty name, label and section all take their fallback arms.
  assert.strictEqual(shortenPluginLabel('', '', ''), '');
});

test('expandDatabaseEntries derives the section from kind when section is missing', () => {
  const entries = expandDatabaseEntries(
    plugin({
      section: '',
      detection: { detected: true, status: 'ONLINE', details: 'Engines: postgres' },
    })
  );
  assert.deepStrictEqual(entries.map(e => e.label), ['Postgres']);

  const nonDatabase = plugin({ id: 'storage/zfs', kind: 'storage', name: 'zfs', section: '' });
  assert.deepStrictEqual(expandDatabaseEntries(nonDatabase), [nonDatabase]);
});

test('expandDatabaseEntries handles a plugin without a detection payload', () => {
  const noDetection = plugin({ detection: undefined as unknown as PluginDetection });
  assert.deepStrictEqual(expandDatabaseEntries(noDetection), [noDetection]);
});

test('expandDatabaseEntries capitalizes engines that have no friendly label', () => {
  const entries = expandDatabaseEntries(
    plugin({
      detection: {
        detected: true,
        status: 'ONLINE',
        details: 'Engines: duckdb, sqlite, postgres',
      },
    })
  );
  assert.deepStrictEqual(entries.map(e => e.engine), ['duckdb', 'sqlite', 'postgres']);
  assert.deepStrictEqual(entries.map(e => e.label), ['Duckdb', 'Sqlite', 'Postgres']);
});

test('expandDatabaseEntries shortens the label of a detected database with unreadable payload', () => {
  const entries = expandDatabaseEntries(
    plugin({
      name: 'mystery',
      label: 'Mystery Databases',
      detection: { detected: true, status: 'ONLINE', details: '' },
    })
  );
  assert.strictEqual(entries.length, 1);
  assert.strictEqual(entries[0].label, 'Mystery');
  assert.strictEqual(entries[0].engine, undefined);
});
