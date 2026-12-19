import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  NoSQLView,
  resolveNoSQLEngine,
  buildNoSQLClientCommand,
  defaultPortForNoSQLEngine,
  defaultDbForNoSQLEngine,
} from './NoSQLView.tsx';
import type { NodeItem } from '../types/index.ts';

const mockNode: NodeItem = {
  id: 'node-test-1',
  name: 'Test Node',
  shortName: 'test-1',
  group: 'servers',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.100',
  port: 22,
  tailscaleIp: '100.64.0.1',
  tailscaleHost: 'test-1.leo-banjo.ts.net',
  osDescription: 'Fedora 40',
  status: 'online',
  uptime: '2 days',
  hasGlances: true,
  hasCockpit: false,
  hasPodman: true,
  hasRestic: true,
  specs: {
    cpu: 'AMD Ryzen',
    vcpus: 8,
    ramGiB: 32,
    motherboard: 'ASRock',
    bios: 'v1.0',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'enabled',
  },
};

test('NoSQLView removes duplicate engine switcher tabs and syncs engine from pluginId', () => {
  assert.equal(resolveNoSQLEngine('database/nosql:redis'), 'redis');
  assert.equal(resolveNoSQLEngine('database/nosql:valkey'), 'redis');
  assert.equal(resolveNoSQLEngine('database/nosql:mongodb'), 'mongodb');
  assert.equal(resolveNoSQLEngine('database/nosql:couchdb'), 'couchdb');
  assert.equal(resolveNoSQLEngine('database/nosql:rocksdb'), 'rocksdb');

  const html = renderToString(
    React.createElement(NoSQLView, {
      node: mockNode,
      pluginId: 'database/nosql:mongodb',
      initialData: {
        engines: [
          {
            engine: 'mongodb',
            status: 'active',
            version: '7.0.5',
            databases: ['admin', 'events'],
            users: [{ username: 'admin', roles: ['root'] }],
            metrics: { port: '27017' },
            dataFormat: 'document',
          },
        ],
        count: 1,
      },
    })
  );

  assert.ok(html.includes('NoSQL Database Management'), 'Must render NoSQL Database Management header');
  assert.equal(html.includes('Redis / Valkey'), false, 'Duplicate in-view engine switcher tabs must be removed');
  assert.ok(html.includes('Connection Config (MONGODB):'), 'Must sync engine to MONGODB from pluginId');
  assert.ok(html.includes('NoSQL Data Browser (MONGODB)'), 'Must render MongoDB Data Browser');
  assert.ok(html.includes('Load Collections'), 'Must render Load Collections button for MongoDB');
});

test('NoSQLView renders expanded Connection Config for all engines including RocksDB', () => {
  const redisHtml = renderToString(
    React.createElement(NoSQLView, {
      node: mockNode,
      pluginId: 'database/nosql:redis',
      initialData: {
        engines: [
          {
            engine: 'redis',
            status: 'active',
            version: '7.2.4',
            databases: ['db0', 'db1'],
            users: [{ username: 'default', roles: ['on', '~*', '+@all'] }],
            metrics: { used_memory_human: '14M' },
            dataFormat: 'keyvalue',
          },
        ],
        count: 1,
      },
    })
  );

  assert.ok(redisHtml.includes('nosql-connection-config'), 'Must render Connection Config bar');
  assert.ok(redisHtml.includes('Host:'), 'Must render Host field');
  assert.ok(redisHtml.includes('Username:'), 'Must render Username field');
  assert.ok(redisHtml.includes('Password:'), 'Must render Password field');
  assert.ok(redisHtml.includes('Default DB / Keyspace:'), 'Must render Default DB / Keyspace field');
  assert.ok(redisHtml.includes('TCP Port:'), 'Must render TCP Port field');
  assert.ok(redisHtml.includes('Unix Socket (optional):'), 'Must render Unix Socket field');
  assert.ok(redisHtml.includes('nosql-data-browser'), 'Must render NoSQL Data Browser');
  assert.ok(redisHtml.includes('Browse Keys'), 'Must render Browse Keys button for Redis');

  const rocksHtml = renderToString(
    React.createElement(NoSQLView, {
      node: mockNode,
      pluginId: 'database/nosql:rocksdb',
      initialData: {
        engines: [
          {
            engine: 'rocksdb',
            status: 'active',
            version: 'embedded',
            databases: ['/var/lib/rocksdb'],
            users: [],
            metrics: { path: '/var/lib/rocksdb' },
            dataFormat: 'text',
          },
        ],
        count: 1,
      },
    })
  );

  assert.ok(rocksHtml.includes('Connection Config (ROCKSDB):'), 'Must render Connection Config for RocksDB');
  assert.ok(rocksHtml.includes('DB Path:'), 'Must render DB Path field for RocksDB');
  assert.ok(rocksHtml.includes('Scan Keys'), 'Must render Scan Keys button for RocksDB Data Browser');
});

test('buildNoSQLClientCommand respects host, user, password, database/path, port, and socket', () => {
  const redisCmd = buildNoSQLClientCommand('redis', 'GET mykey', 'db2', {
    redis_host: '10.0.0.5',
    redis_port: '6380',
    redis_user: 'acluser',
    redis_password: 'secret',
  });
  assert.ok(redisCmd.includes("-h '10.0.0.5'"), 'Redis command must include host');
  assert.ok(redisCmd.includes('-p 6380'), 'Redis command must include port');
  assert.ok(redisCmd.includes("--user 'acluser'"), 'Redis command must include ACL user');
  assert.ok(redisCmd.includes("-a 'secret'"), 'Redis command must include password');
  assert.ok(redisCmd.includes('-n 2'), 'Redis command must map db2 to -n 2');

  const mongoCmd = buildNoSQLClientCommand('mongodb', 'db.stats()', 'analytics', {
    mongodb_host: '127.0.0.1',
    mongodb_port: '27018',
    mongodb_user: 'admin',
    mongodb_password: 'pw',
  });
  assert.ok(mongoCmd.includes("--host '127.0.0.1'"), 'Mongo command must include host');
  assert.ok(mongoCmd.includes('--port 27018'), 'Mongo command must include port');
  assert.ok(mongoCmd.includes("-u 'admin'"), 'Mongo command must include user');
  assert.ok(mongoCmd.includes("-p 'pw'"), 'Mongo command must include password');
  assert.ok(mongoCmd.includes("'analytics'"), 'Mongo command must include target database');

  const couchCmd = buildNoSQLClientCommand('couchdb', '/_all_dbs', '_users', {
    couchdb_host: '127.0.0.1',
    couchdb_port: '5984',
    couchdb_user: 'admin',
    couchdb_password: 'pw',
  });
  assert.ok(couchCmd.includes("-u 'admin:pw'"), 'CouchDB command must include basic auth');
  assert.ok(couchCmd.includes('http://127.0.0.1:5984/_all_dbs'), 'CouchDB command must target endpoint');

  const rocksCmd = buildNoSQLClientCommand('rocksdb', 'scan --max_keys=50', '/data/rocks', {});
  assert.ok(rocksCmd.includes("ldb --db='/data/rocks' scan --max_keys=50"), 'RocksDB command must use ldb with --db');
});

// ---------------------------------------------------------------------------
// Exported helper arms (offline, no DOM)
// ---------------------------------------------------------------------------

test('resolveNoSQLEngine falls back to the first active engine, normalizes valkey, and passes engines through', () => {
  // No pluginId: an earlier inactive engine loses to a later active one.
  assert.equal(
    resolveNoSQLEngine(undefined, [
      { engine: 'mongodb', status: 'inactive', dataFormat: 'document' },
      { engine: 'couchdb', status: 'active', dataFormat: 'document' },
    ]),
    'couchdb'
  );

  // A valkey engine is normalized to redis.
  assert.equal(
    resolveNoSQLEngine(undefined, [{ engine: 'valkey', status: 'active', dataFormat: 'keyvalue' }]),
    'redis'
  );

  // Any other engine name is passed through unchanged.
  assert.equal(
    resolveNoSQLEngine(undefined, [{ engine: 'rocksdb', status: 'active', dataFormat: 'text' }]),
    'rocksdb'
  );

  // With no active entry the first engine is used.
  assert.equal(
    resolveNoSQLEngine(undefined, [{ engine: 'mongodb', status: 'inactive', dataFormat: 'document' }]),
    'mongodb'
  );

  // An empty engine name falls through to the redis default.
  assert.equal(
    resolveNoSQLEngine(undefined, [{ engine: '', status: 'active', dataFormat: 'document' }]),
    'redis'
  );

  // No pluginId and no engines defaults to redis.
  assert.equal(resolveNoSQLEngine(), 'redis');
  assert.equal(resolveNoSQLEngine(undefined, []), 'redis');

  // An unrecognized pluginId suffix falls through to the engine list.
  assert.equal(
    resolveNoSQLEngine('database/nosql:unknown', [
      { engine: 'couchdb', status: 'active', dataFormat: 'document' },
    ]),
    'couchdb'
  );
});

test('resolveNoSQLEngine maps mongo/valkey aliases case-insensitively and ignores pluginIds without a suffix', () => {
  assert.equal(resolveNoSQLEngine('database/nosql:mongo'), 'mongodb');
  assert.equal(resolveNoSQLEngine('database/nosql:MONGO'), 'mongodb');
  assert.equal(resolveNoSQLEngine('database/nosql:valkey'), 'redis');
  assert.equal(resolveNoSQLEngine('database/nosql: Valkey '), 'redis');
  // No ":" separator means the pluginId is ignored entirely.
  assert.equal(resolveNoSQLEngine('database/nosql'), 'redis');
});

test('defaultPortForNoSQLEngine and defaultDbForNoSQLEngine return engine-specific defaults', () => {
  assert.equal(defaultPortForNoSQLEngine('mongodb'), '27017');
  assert.equal(defaultPortForNoSQLEngine('couchdb'), '5984');
  assert.equal(defaultPortForNoSQLEngine('rocksdb'), '');
  assert.equal(defaultPortForNoSQLEngine('redis'), '6379');
  assert.equal(defaultPortForNoSQLEngine('valkey'), '6379');

  assert.equal(defaultDbForNoSQLEngine('mongodb'), 'admin');
  assert.equal(defaultDbForNoSQLEngine('couchdb'), '_users');
  assert.equal(defaultDbForNoSQLEngine('rocksdb'), '/var/lib/rocksdb');
  assert.equal(defaultDbForNoSQLEngine('redis'), 'db0');
});

test('buildNoSQLClientCommand resolves the redis database fallback chain', () => {
  // Empty target database falls back to redis_database.
  assert.equal(
    buildNoSQLClientCommand('redis', 'GET mykey', '', {
      redis_host: 'cache.local',
      redis_database: 'db4',
    }),
    "redis-cli -h 'cache.local' -n 4 GET mykey"
  );

  // ...then valkey_database.
  assert.equal(
    buildNoSQLClientCommand('redis', 'GET mykey', '', {
      valkey_host: 'valkey.local',
      valkey_database: 'db7',
    }),
    "redis-cli -h 'valkey.local' -n 7 GET mykey"
  );

  // An explicit target database wins over both overrides.
  assert.equal(
    buildNoSQLClientCommand('redis', 'GET mykey', 'db2', {
      redis_database: 'db4',
      valkey_database: 'db7',
    }),
    'redis-cli -n 2 GET mykey'
  );

  // redis_* wins over valkey_* when both are set.
  assert.equal(
    buildNoSQLClientCommand('redis', 'PING', 'db0', { redis_host: 'r.local', valkey_host: 'v.local' }),
    "redis-cli -h 'r.local' -n 0 PING"
  );

  // A non-numeric database name is not passed as -n.
  assert.equal(buildNoSQLClientCommand('redis', 'PING', 'main'), 'redis-cli PING');
});

test('buildNoSQLClientCommand uses valkey_* overrides and sockets through the redis branch', () => {
  assert.equal(
    buildNoSQLClientCommand('redis', 'PING', '', {
      valkey_host: 'valkey.local',
      valkey_port: '6390',
      valkey_user: 'vuser',
      valkey_password: 'vpass',
      valkey_database: 'db3',
    }),
    "redis-cli -h 'valkey.local' -p 6390 --user 'vuser' -a 'vpass' -n 3 PING"
  );

  // A socket replaces host and port.
  assert.equal(
    buildNoSQLClientCommand('redis', 'PING', '', { valkey_socket: '/run/valkey/valkey.sock' }),
    "redis-cli -s '/run/valkey/valkey.sock' PING"
  );

  // The valkey engine name enters the same redis-cli branch.
  assert.equal(
    buildNoSQLClientCommand('valkey', 'INFO', 'db1', { valkey_host: 'valkey.local' }),
    "redis-cli -h 'valkey.local' -n 1 INFO"
  );
});

test('buildNoSQLClientCommand falls back to mongodb_database and prefers mongodb_socket', () => {
  // Empty target database without a mongodb_database override uses admin.
  assert.equal(
    buildNoSQLClientCommand('mongodb', 'db.stats()', '', { mongodb_host: 'mongo.local' }),
    "mongosh --quiet --host 'mongo.local' 'admin' --eval 'db.stats()'"
  );

  // mongodb_database is used when the target database is empty.
  assert.equal(
    buildNoSQLClientCommand('mongodb', 'db.stats()', '', { mongodb_database: 'analytics' }),
    "mongosh --quiet 'analytics' --eval 'db.stats()'"
  );

  // A socket becomes --host and suppresses host/port flags.
  assert.equal(
    buildNoSQLClientCommand('mongodb', 'db.version()', 'app', {
      mongodb_socket: '/tmp/mongodb-27017.sock',
      mongodb_host: 'ignored.local',
      mongodb_port: '27018',
    }),
    "mongosh --quiet --host '/tmp/mongodb-27017.sock' 'app' --eval 'db.version()'"
  );
});

test('buildNoSQLClientCommand resolves the rocksdb path fallback chain', () => {
  assert.equal(
    buildNoSQLClientCommand('rocksdb', 'scan --max_keys=10', '', { rocksdb_path: '/srv/rocks' }),
    "ldb --db='/srv/rocks' scan --max_keys=10"
  );

  assert.equal(
    buildNoSQLClientCommand('rocksdb', 'scan --max_keys=10', '', { rocksdb_database: '/srv/rocks-db' }),
    "ldb --db='/srv/rocks-db' scan --max_keys=10"
  );

  // rocksdb_path wins over rocksdb_database.
  assert.equal(
    buildNoSQLClientCommand('rocksdb', 'scan', '', { rocksdb_path: '/a', rocksdb_database: '/b' }),
    "ldb --db='/a' scan"
  );

  // An explicit target path wins over the overrides.
  assert.equal(
    buildNoSQLClientCommand('rocksdb', 'scan', '/data/rocks', { rocksdb_path: '/srv/rocks' }),
    "ldb --db='/data/rocks' scan"
  );

  // The final fallback is the packaged default path.
  assert.equal(buildNoSQLClientCommand('rocksdb', 'scan', ''), "ldb --db='/var/lib/rocksdb' scan");
});

test('buildNoSQLClientCommand normalizes couchdb paths and defaults host/port', () => {
  // Absolute paths are used verbatim.
  assert.equal(
    buildNoSQLClientCommand('couchdb', '/_all_dbs', '', {}),
    'curl -s -m 5 http://127.0.0.1:5984/_all_dbs'
  );

  // Relative paths get a leading slash.
  assert.equal(
    buildNoSQLClientCommand('couchdb', '_users/_all_docs?limit=5', '', {}),
    'curl -s -m 5 http://127.0.0.1:5984/_users/_all_docs?limit=5'
  );

  // Socket, credentials, host and port overrides.
  assert.equal(
    buildNoSQLClientCommand('couchdb', '/_all_dbs', '', {
      couchdb_host: 'couch.local',
      couchdb_port: '6984',
      couchdb_socket: '/run/couchdb/couchdb.sock',
      couchdb_user: 'admin',
      couchdb_password: 'pw',
    }),
    "curl -s -m 5 --unix-socket '/run/couchdb/couchdb.sock' -u 'admin:pw' http://couch.local:6984/_all_dbs"
  );
});

test('buildNoSQLClientCommand returns an empty command for unknown engines', () => {
  assert.equal(buildNoSQLClientCommand('cassandra', 'SELECT 1', 'ks', { cassandra_host: 'h' }), '');
});

// ---------------------------------------------------------------------------
// Prop-driven render arms (SSR markup only)
// ---------------------------------------------------------------------------

type EngineFixture = {
  engine: string;
  status: string;
  version?: string;
  databases?: string[];
  users?: Array<{ username: string; roles?: string[]; database?: string }>;
  metrics?: Record<string, any>;
  dataFormat: 'keyvalue' | 'document' | 'text';
};

const redisEngine: EngineFixture = {
  engine: 'redis',
  status: 'active',
  version: '7.2.4',
  databases: ['db0', 'db1'],
  users: [{ username: 'default', roles: ['on', '~*', '+@all'] }],
  metrics: { used_memory_human: '14M', port: '6379' },
  dataFormat: 'keyvalue',
};

const valkeyEngine: EngineFixture = {
  engine: 'valkey',
  status: 'inactive',
  version: '8.0.1',
  databases: ['db0'],
  users: [],
  metrics: { socket: '/run/valkey/valkey.sock' },
  dataFormat: 'keyvalue',
};

const mongodbEngine: EngineFixture = {
  engine: 'mongodb',
  status: 'active',
  version: '7.0.5',
  databases: ['admin', 'events'],
  users: [{ username: 'admin', roles: ['root'] }],
  metrics: { port: '27017' },
  dataFormat: 'document',
};

const couchdbEngine: EngineFixture = {
  engine: 'couchdb',
  status: 'active',
  version: '3.3.3',
  databases: ['_users'],
  users: [{ username: 'admin', roles: ['_admin'] }],
  metrics: { port: '5984' },
  dataFormat: 'document',
};

const rocksdbEngine: EngineFixture = {
  engine: 'rocksdb',
  status: 'active',
  version: 'embedded',
  databases: ['/var/lib/rocksdb'],
  users: [],
  metrics: { path: '/var/lib/rocksdb' },
  dataFormat: 'text',
};

const allEnginesData = {
  engines: [redisEngine, valkeyEngine, mongodbEngine, couchdbEngine, rocksdbEngine],
  count: 5,
};

const renderNoSQLView = (props: React.ComponentProps<typeof NoSQLView>): string =>
  renderToString(React.createElement(NoSQLView, props));

// React SSR inserts <!-- --> markers between adjacent text and expression nodes.
const plainText = (html: string): string => html.replace(/<!-- -->/g, '');

test('NoSQLView renders the five-engine read model with redis active', () => {
  const html = renderNoSQLView({ node: mockNode, initialData: allEnginesData });

  assert.ok(html.includes('NoSQL Database Management'));
  assert.ok(html.includes('Test Node'));
  assert.ok(html.includes('test-1.leo-banjo.ts.net'));
  assert.ok(html.includes('Connection Config (REDIS):'));
  assert.ok(html.includes('Default DB / Keyspace:'));
  assert.ok(html.includes('TCP Port:'));
  assert.ok(html.includes('Unix Socket (optional):'));
  assert.ok(html.includes('Databases (2)'), 'Active redis databases are counted in the tab');
  assert.ok(html.includes('Users (1)'), 'Active redis users are counted in the tab');
  assert.ok(html.includes('NoSQL Data Browser (REDIS)'));
  assert.ok(html.includes('Pattern:'));
  assert.ok(html.includes('Browse Keys'));
  assert.ok(plainText(html).includes('Keys (0)'));
  assert.ok(plainText(html).includes('to scan keys in db0.'));
});

test('NoSQLView renders every pluginId engine variant against the five-engine model', () => {
  const cases: Array<[string, string]> = [
    ['database/nosql:redis', 'REDIS'],
    ['database/nosql:valkey', 'REDIS'],
    ['database/nosql:mongodb', 'MONGODB'],
    ['database/nosql:couchdb', 'COUCHDB'],
    ['database/nosql:rocksdb', 'ROCKSDB'],
  ];

  for (const [pluginId, label] of cases) {
    const html = renderNoSQLView({ node: mockNode, pluginId, initialData: allEnginesData });
    assert.ok(html.includes(`Connection Config (${label}):`), `${pluginId} must select ${label}`);
    assert.ok(
      html.includes(`NoSQL Data Browser (${label})`),
      `${pluginId} must render the ${label} browser`
    );
  }
});

test('NoSQLView matches a valkey entry for the redis engine when valkey is listed first', () => {
  const html = renderNoSQLView({
    node: mockNode,
    pluginId: 'database/nosql:valkey',
    initialData: { engines: [valkeyEngine, redisEngine], count: 2 },
  });

  assert.ok(html.includes('Connection Config (REDIS):'));
  assert.ok(html.includes('Databases (1)'), 'currentEngineData must resolve to the valkey entry');
  assert.ok(html.includes('Users (0)'));
});

test('NoSQLView renders the CouchDB browse panel and document controls', () => {
  const html = renderNoSQLView({
    node: mockNode,
    pluginId: 'database/nosql:couchdb',
    initialData: allEnginesData,
  });

  assert.ok(html.includes('Browse CouchDB databases'));
  assert.ok(html.includes('document revisions'));
  assert.ok(html.includes('Browse Documents'));
  assert.ok(html.includes('to inspect CouchDB documents.'));
});

test('NoSQLView renders RocksDB path config without port or socket fields', () => {
  const html = renderNoSQLView({
    node: mockNode,
    pluginId: 'database/nosql:rocksdb',
    initialData: allEnginesData,
  });

  assert.ok(html.includes('Connection Config (ROCKSDB):'));
  assert.ok(html.includes('DB Path:'));
  assert.equal(html.includes('TCP Port:'), false);
  assert.equal(html.includes('Unix Socket (optional):'), false);
  assert.ok(html.includes('Path:'));
  assert.ok(html.includes('Prefix:'));
  assert.ok(html.includes('Scan Keys'));
});

test('NoSQLView shows the probing state and spinning refresh icon when initialLoading is true', () => {
  const html = renderNoSQLView({ node: mockNode, initialLoading: true });

  assert.ok(html.includes('Probing NoSQL engines...'));
  assert.ok(html.includes('animate-spin'));
  assert.equal(html.includes('nosql-data-browser'), false);
});

test('NoSQLView synthesises an inactive engine entry when no data matches the active engine', () => {
  const redisHtml = renderNoSQLView({ node: mockNode, initialLoading: false });
  assert.ok(redisHtml.includes('Connection Config (REDIS):'));
  assert.ok(redisHtml.includes('NoSQL Data Browser (REDIS)'));
  assert.ok(plainText(redisHtml).includes('Keys (0)'));

  const mongoHtml = renderNoSQLView({
    node: mockNode,
    pluginId: 'database/nosql:mongodb',
    initialLoading: false,
  });
  assert.ok(mongoHtml.includes('Connection Config (MONGODB):'));
  assert.ok(mongoHtml.includes('Load Collections'));

  const rocksHtml = renderNoSQLView({
    node: mockNode,
    pluginId: 'database/nosql:rocksdb',
    initialLoading: false,
  });
  assert.ok(rocksHtml.includes('Connection Config (ROCKSDB):'));
  assert.ok(rocksHtml.includes('Scan Keys'));
});

const nodeWithOverrides: NodeItem = {
  ...mockNode,
  pluginOverrides: {
    redis_host: '10.0.0.9',
    redis_port: '6381',
    redis_socket: '/run/redis/redis.sock',
    redis_user: 'acl-user',
    valkey_host: '10.0.0.10',
    valkey_port: '6382',
    valkey_socket: '/run/valkey/valkey.sock',
    valkey_user: 'valkey-user',
    mongodb_database: 'analytics',
    rocksdb_path: '/srv/rocksdb',
  },
};

test('NoSQLView renders with redis/valkey, mongodb and rocksdb pluginOverrides present', () => {
  const cases: Array<[string, string]> = [
    ['database/nosql:redis', 'REDIS'],
    ['database/nosql:mongodb', 'MONGODB'],
    ['database/nosql:rocksdb', 'ROCKSDB'],
  ];

  for (const [pluginId, label] of cases) {
    const html = renderNoSQLView({
      node: nodeWithOverrides,
      pluginId,
      initialData: allEnginesData,
    });
    assert.ok(html.includes(`Connection Config (${label}):`));
    assert.ok(html.includes(`NoSQL Data Browser (${label})`));
  }

  // The connection config inputs are seeded by a useEffect, which never runs
  // under SSR, so override values cannot leak into server-rendered markup.
  const redisHtml = renderNoSQLView({
    node: nodeWithOverrides,
    pluginId: 'database/nosql:redis',
    initialData: allEnginesData,
  });
  assert.equal(redisHtml.includes('10.0.0.9'), false);
  assert.ok(redisHtml.includes('aria-label="Host"'));
  assert.ok(redisHtml.includes('value=""'));
});

test('NoSQLView falls back from tailscaleHost to ip and local in the header', () => {
  const ipHtml = renderNoSQLView({
    node: { ...mockNode, tailscaleHost: '' },
    initialLoading: true,
  });
  assert.ok(ipHtml.includes('192.168.1.100'));

  const localHtml = renderNoSQLView({
    node: { ...mockNode, tailscaleHost: '', ip: '' },
    initialLoading: true,
  });
  assert.ok(localHtml.includes('local'));
});
