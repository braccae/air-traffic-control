import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  SQLManagementView,
  parseTabularOutput,
  resolveSQLEngine,
  buildSQLClientCommand,
  buildSQLDumpCommand,
  buildSQLTableListQuery,
  buildSQLBrowseRowsQuery,
  suggestSQLDumpPath,
  quoteTableName,
  defaultPortForSQLEngine,
  defaultUserForSQLEngine,
  defaultDbForSQLEngine,
} from './SQLManagementView.tsx';
import type { NodeItem } from '../types/index.ts';

const mockNode: NodeItem = {
  id: 'node-sql-test-1',
  name: 'Test Database Node',
  shortName: 'db-node-1',
  group: 'databases',
  datacenter: 'dc1',
  nodeType: 'linux',
  ip: '192.168.1.110',
  port: 22,
  tailscaleIp: '100.64.0.2',
  tailscaleHost: 'db-1.leo-banjo.ts.net',
  osDescription: 'Rocky Linux 9',
  status: 'online',
  uptime: '10 days',
  hasGlances: true,
  hasCockpit: false,
  hasPodman: false,
  hasRestic: false,
  specs: {
    cpu: 'AMD EPYC',
    vcpus: 16,
    ramGiB: 64,
    motherboard: 'Supermicro',
    bios: 'v2.0',
    ipmi: 'none',
    ecc: 'yes',
    secureBoot: 'disabled',
    iommu: 'enabled',
  },
};

test('SQLManagementView removes duplicate header and engine switcher tabs while keeping Refresh and Dump Database', () => {
  const html = renderToString(
    React.createElement(SQLManagementView, {
      node: mockNode,
      pluginId: 'database/sql:postgres',
    })
  );

  // Red-crossed elements must be absent
  assert.equal(html.includes('SQL Database Management'), false, 'Crossed-out header title must be removed');
  assert.equal(
    html.includes('Manage PostgreSQL, MariaDB/MySQL, and MSSQL instances, users, and schemas'),
    false,
    'Crossed-out header subtitle must be removed'
  );
  assert.equal(html.includes('MariaDB / MySQL'), false, 'Duplicate in-view engine switcher tabs must be removed');

  // Top action bar buttons must be present
  assert.ok(html.includes('Refresh'), 'Must render Refresh button');
  assert.ok(html.includes('sql-dump-database-btn'), 'Must render Dump Database button testid');
  assert.ok(html.includes('Dump Database'), 'Must render Dump Database button label');
});

test('SQLManagementView syncs active engine from pluginId and falls back to first detected engine', () => {
  assert.equal(resolveSQLEngine('database/sql:postgres'), 'postgres');
  assert.equal(resolveSQLEngine('database/sql:mariadb'), 'mariadb');
  assert.equal(resolveSQLEngine('database/sql:mysql'), 'mariadb');
  assert.equal(resolveSQLEngine('database/sql:mssql'), 'mssql');
  assert.equal(
    resolveSQLEngine('database/sql', [{ engine: 'mariadb', status: 'active' }]),
    'mariadb'
  );
  assert.equal(resolveSQLEngine('database/sql', []), 'postgres');

  const mariaHtml = renderToString(
    React.createElement(SQLManagementView, {
      node: mockNode,
      pluginId: 'database/sql:mariadb',
    })
  );
  assert.ok(mariaHtml.includes('Connection Config (MARIADB):'), 'Must select MariaDB when pluginId=database/sql:mariadb');
  // The default view is the Browse Data tab, which carries the engine name.
  assert.ok(mariaHtml.includes('SQL Data Browser (MARIADB)'), 'Data browser must reflect MariaDB');
  // Tabs replace the old stacked panels.
  assert.ok(mariaHtml.includes('sql-view-tabs'), 'Must render the top-level view tabs');
});

test('SQLManagementView renders expanded Connection Config (username, password, default database, port, socket)', () => {
  const html = renderToString(
    React.createElement(SQLManagementView, {
      node: {
        ...mockNode,
        pluginOverrides: {
          postgres_user: 'pgadmin',
          postgres_database: 'analytics_db',
          postgres_port: '5433',
          postgres_socket: '/run/postgresql/.s.PGSQL.5433',
        },
      },
      pluginId: 'database/sql:postgres',
    })
  );

  assert.ok(html.includes('sql-connection-config'), 'Must render connection config bar');
  assert.ok(html.includes('Username:'), 'Must render Username input');
  assert.ok(html.includes('Password:'), 'Must render Password input');
  assert.ok(html.includes('Default Database:'), 'Must render Default Database input');
  assert.ok(html.includes('TCP Port:'), 'Must render TCP Port input');
  assert.ok(html.includes('Unix Socket (optional):'), 'Must render Unix Socket input');
  assert.ok(html.includes('analytics_db'), 'Must populate default database override');
});

test('SQLManagementView renders Dump Database modal and SQL Data Browser panel', () => {
  const html = renderToString(
    React.createElement(SQLManagementView, {
      node: mockNode,
      pluginId: 'database/sql:postgres',
      initialDumpModalOpen: true,
      initialData: {
        engines: [
          {
            engine: 'postgres',
            status: 'active',
            version: 'PostgreSQL 16.2',
            databases: ['postgres', 'analytics_db', 'app_prod'],
            users: [
              { username: 'postgres', roles: ['superuser', 'createdb'] },
              { username: 'app_user', roles: ['createdb'] },
            ],
            metrics: { active_connections: 8 },
          },
        ],
        count: 1,
      },
    })
  );

  // Dump modal checks
  assert.ok(html.includes('sql-dump-modal'), 'Must render Dump Database modal when open');
  assert.ok(html.includes('Target Database'), 'Must render Target Database field');
  assert.ok(html.includes('Dump Format'), 'Must render Dump Format field');
  assert.ok(html.includes('Plain SQL (.sql)'), 'Must render Postgres plain dump format');
  assert.ok(html.includes('Custom Archive (-Fc)'), 'Must render Postgres custom dump format');
  assert.ok(html.includes('Dump Scope'), 'Must render Dump Scope field');
  assert.ok(html.includes('Include DROP statements before CREATE'), 'Must render clean option');
  assert.ok(html.includes('Compress output with gzip (.gz)'), 'Must render compress option');
  assert.ok(html.includes('Run Dump to Host File'), 'Must render Run Dump to Host File action');
  assert.ok(html.includes('Stage Dump Task to Ansible Queue'), 'Must render Stage Dump Task action');

  // Data Browser checks
  assert.ok(html.includes('sql-data-browser'), 'Must render SQL Data Browser panel');
  assert.ok(html.includes('SQL Data Browser (POSTGRES)'), 'Must render SQL Data Browser title');
  assert.ok(html.includes('Load Tables'), 'Must render Load Tables button');
  assert.ok(html.includes('Select a table to browse rows'), 'Must render table rows viewer');
});

test('buildSQLClientCommand and buildSQLDumpCommand respect user, password, database, port, and socket overrides', () => {
  const pgCmd = buildSQLClientCommand(
    'postgres',
    'SELECT * FROM users;',
    'app_db',
    {
      postgres_user: 'admin',
      postgres_password: 'secret',
      postgres_port: '5433',
      postgres_socket: '/run/postgresql/.s.PGSQL.5433',
    },
    true
  );
  assert.ok(pgCmd.startsWith("PGPASSWORD='secret' psql "), 'Postgres command must prefix PGPASSWORD');
  assert.ok(pgCmd.includes("-h '/run/postgresql'"), 'Postgres command must pass socket dir to -h');
  assert.ok(pgCmd.includes('-p 5433'), 'Postgres command must include port');
  assert.ok(pgCmd.includes("-U 'admin'"), 'Postgres command must include username');
  assert.ok(pgCmd.includes("-d 'app_db'"), 'Postgres command must include database');

  const mariaCmd = buildSQLClientCommand(
    'mariadb',
    'SHOW TABLES;',
    'shop',
    {
      mariadb_user: 'root',
      mariadb_password: 'pw',
      mariadb_port: '3307',
      mariadb_socket: '/run/mysqld/mysqld.sock',
    },
    false
  );
  assert.ok(mariaCmd.includes("-S '/run/mysqld/mysqld.sock'"), 'MariaDB command must include socket');
  assert.ok(mariaCmd.includes("-u 'root'"), 'MariaDB command must include user');
  assert.ok(mariaCmd.includes("-p'pw'"), 'MariaDB command must include password');
  assert.ok(mariaCmd.includes("-D 'shop'"), 'MariaDB command must include database');

  const dumpCmd = buildSQLDumpCommand({
    engine: 'postgres',
    database: 'app_db',
    format: 'custom',
    scope: 'schema_only',
    clean: true,
    compress: false,
    outputPath: '/tmp/app_db.dump',
    overrides: {
      postgres_user: 'postgres',
      postgres_password: 'pw',
      postgres_port: '5432',
    },
  });
  assert.ok(dumpCmd.includes('pg_dump'), 'Must use pg_dump');
  assert.ok(dumpCmd.includes('-Fc'), 'Must pass -Fc for custom archive');
  assert.ok(dumpCmd.includes('--schema-only'), 'Must pass --schema-only');
  assert.ok(dumpCmd.includes('--clean'), 'Must pass --clean');
  assert.ok(dumpCmd.includes("-f '/tmp/app_db.dump'"), 'Must write to output file');

  assert.equal(suggestSQLDumpPath('postgres', 'mydb', 'plain', true), '/tmp/mydb_dump.sql.gz');
  assert.ok(buildSQLTableListQuery('postgres').includes('information_schema.tables'));
  assert.equal(buildSQLTableListQuery('mariadb'), 'SHOW TABLES;');
  assert.ok(buildSQLBrowseRowsQuery('postgres', 'public.users', 25, 50).includes('LIMIT 25 OFFSET 50'));
});

test('parseTabularOutput parses MySQL ascii borders and PostgreSQL pipe format', () => {
  const mysqlOutput = `
+----+----------+-------------------+
| id | username | email             |
+----+----------+-------------------+
| 1  | alice    | alice@example.com |
| 2  | bob      | NULL              |
+----+----------+-------------------+
2 rows in set (0.00 sec)
`;
  const result = parseTabularOutput(mysqlOutput);
  assert.equal(result.isTabular, true);
  assert.deepEqual(result.columns, ['id', 'username', 'email']);
  assert.equal(result.rowCount, 2);
  assert.deepEqual(result.rows[0], ['1', 'alice', 'alice@example.com']);
  assert.deepEqual(result.rows[1], ['2', 'bob', null]);

  const psqlOutput = `
 id | datname  | encoding 
----+----------+----------
  1 | postgres | UTF8
  2 | app_db   | UTF8
(2 rows)
`;
  const pgResult = parseTabularOutput(psqlOutput);
  assert.equal(pgResult.isTabular, true);
  assert.deepEqual(pgResult.columns, ['id', 'datname', 'encoding']);
  assert.equal(pgResult.rowCount, 2);
});

// ---------------------------------------------------------------------------
// Exported helper arms (offline, no DOM)
// ---------------------------------------------------------------------------

test('suggestSQLDumpPath covers mssql, postgres archive formats, compression and empty database fallbacks', () => {
  // mssql always uses a .bak file.
  assert.equal(suggestSQLDumpPath('mssql', 'master', 'bak', false), '/tmp/master_dump.bak');
  // Empty database falls back to the engine default (master for mssql).
  assert.equal(suggestSQLDumpPath('mssql', '', 'bak', false), '/tmp/master_dump.bak');
  // Unsafe characters are sanitised to underscores.
  assert.equal(suggestSQLDumpPath('mssql', 'my db;drop', 'bak', false), '/tmp/my_db_drop_dump.bak');

  // Postgres archive formats each get their own suffix.
  assert.equal(suggestSQLDumpPath('postgres', 'mydb', 'custom', false), '/tmp/mydb_dump.dump');
  assert.equal(suggestSQLDumpPath('postgres', 'mydb', 'directory', false), '/tmp/mydb_dump_dir');
  assert.equal(suggestSQLDumpPath('postgres', 'mydb', 'tar', false), '/tmp/mydb_dump.tar');
  assert.equal(suggestSQLDumpPath('postgres', 'mydb', 'plain', false), '/tmp/mydb_dump.sql');

  // .gz suffix is appended for non-archive formats when compress is true.
  assert.equal(suggestSQLDumpPath('postgres', 'mydb', 'plain', true), '/tmp/mydb_dump.sql.gz');
  assert.equal(suggestSQLDumpPath('mariadb', 'shop', 'sql', true), '/tmp/shop_dump.sql.gz');

  // Empty database for non-mssql engines uses that engine's default database.
  assert.equal(suggestSQLDumpPath('postgres', '', 'plain', false), '/tmp/postgres_dump.sql');
  assert.equal(suggestSQLDumpPath('mariadb', '', 'sql', false), '/tmp/mysql_dump.sql');
});

test('parseTabularOutput handles empty and non-tabular output', () => {
  assert.deepEqual(parseTabularOutput(''), {
    columns: [],
    rows: [],
    rowCount: 0,
    rawText: '',
    isTabular: false,
  });

  const plain = parseTabularOutput('Query OK, 0 rows affected');
  assert.equal(plain.isTabular, false);
  assert.equal(plain.rowCount, 0);
  assert.equal(plain.rawText, 'Query OK, 0 rows affected');
});

test('default engine helpers return engine-specific defaults', () => {
  assert.equal(defaultPortForSQLEngine('mariadb'), '3306');
  assert.equal(defaultPortForSQLEngine('mysql'), '3306');
  assert.equal(defaultPortForSQLEngine('mssql'), '1433');
  assert.equal(defaultPortForSQLEngine('postgres'), '5432');
  assert.equal(defaultUserForSQLEngine('mariadb'), 'root');
  assert.equal(defaultUserForSQLEngine('mssql'), 'sa');
  assert.equal(defaultUserForSQLEngine('postgres'), 'postgres');
  assert.equal(defaultDbForSQLEngine('mysql'), 'mysql');
  assert.equal(defaultDbForSQLEngine('mssql'), 'master');
  assert.equal(defaultDbForSQLEngine('postgres'), 'postgres');
});

test('buildSQLClientCommand covers postgres flags, socket directories and database fallbacks', () => {
  assert.equal(
    buildSQLClientCommand('postgres', 'SELECT 1;', 'app_db', {
      postgres_host: 'db.local',
      postgres_port: '5433',
      postgres_user: 'admin',
      postgres_password: 'secret',
    }),
    "PGPASSWORD='secret' psql -h 'db.local' -p 5433 -U 'admin' -d 'app_db' -P null='NULL' -c 'SELECT 1;'"
  );

  // A socket ending in .s.PGSQL.<port> is reduced to its directory.
  assert.equal(
    buildSQLClientCommand('postgres', 'SELECT 1;', 'app_db', {
      postgres_socket: '/run/postgresql/.s.PGSQL.5432',
    }),
    "psql -h '/run/postgresql' -d 'app_db' -P null='NULL' -c 'SELECT 1;'"
  );

  // Any other socket path is passed through unchanged.
  assert.equal(
    buildSQLClientCommand('postgres', 'SELECT 1;', 'app_db', { postgres_socket: '/var/run/postgresql' }),
    "psql -h '/var/run/postgresql' -d 'app_db' -P null='NULL' -c 'SELECT 1;'"
  );

  // Non-tabular output uses -t -A.
  assert.equal(
    buildSQLClientCommand('postgres', 'SELECT 1;', 'app_db', {}, false),
    "psql -d 'app_db' -t -A -c 'SELECT 1;'"
  );

  // Empty target database falls back to the engine override, then the engine default.
  assert.equal(
    buildSQLClientCommand('postgres', 'SELECT 1;', '', { postgres_database: 'analytics' }),
    "psql -d 'analytics' -P null='NULL' -c 'SELECT 1;'"
  );
  assert.equal(
    buildSQLClientCommand('postgres', 'SELECT 1;', ''),
    "psql -d 'postgres' -P null='NULL' -c 'SELECT 1;'"
  );
});

test('buildSQLClientCommand covers mariadb mysql_* overrides and sockets', () => {
  assert.equal(
    buildSQLClientCommand('mariadb', 'SELECT 1;', 'shop', {
      mysql_host: 'mysql.local',
      mysql_port: '3307',
      mysql_user: 'root',
      mysql_password: 'pw',
    }),
    "mysql -h 'mysql.local' -P 3307 -u 'root' -p'pw' -D 'shop' -t -e 'SELECT 1;'"
  );

  assert.equal(
    buildSQLClientCommand('mariadb', 'SELECT 1;', 'shop', { mariadb_socket: '/run/mysqld/mysqld.sock' }),
    "mysql -S '/run/mysqld/mysqld.sock' -D 'shop' -t -e 'SELECT 1;'"
  );

  // Non-tabular output uses -s -N.
  assert.equal(
    buildSQLClientCommand('mariadb', 'SELECT 1;', 'shop', {}, false),
    "mysql -D 'shop' -s -N -e 'SELECT 1;'"
  );

  // Empty target database falls back to mariadb_database, then mysql_database.
  assert.equal(
    buildSQLClientCommand('mariadb', 'SELECT 1;', '', { mariadb_database: 'maria_db' }),
    "mysql -D 'maria_db' -t -e 'SELECT 1;'"
  );
  assert.equal(
    buildSQLClientCommand('mariadb', 'SELECT 1;', '', { mysql_database: 'legacy_db' }),
    "mysql -D 'legacy_db' -t -e 'SELECT 1;'"
  );
});

test('buildSQLClientCommand covers every mssql server resolution arm', () => {
  assert.equal(
    buildSQLClientCommand('mssql', 'SELECT 1;', 'master'),
    "sqlcmd -S 'localhost' -d 'master' -W -Q 'SELECT 1;'"
  );
  assert.equal(
    buildSQLClientCommand('mssql', 'SELECT 1;', 'master', { mssql_socket: '/var/opt/mssql/mssql.sock' }),
    "sqlcmd -S '/var/opt/mssql/mssql.sock' -d 'master' -W -Q 'SELECT 1;'"
  );
  assert.equal(
    buildSQLClientCommand('mssql', 'SELECT 1;', 'master', { mssql_host: 'sql.local' }),
    "sqlcmd -S 'sql.local' -d 'master' -W -Q 'SELECT 1;'"
  );
  assert.equal(
    buildSQLClientCommand('mssql', 'SELECT 1;', 'master', { mssql_host: 'sql.local', mssql_port: '1444' }),
    "sqlcmd -S 'sql.local,1444' -d 'master' -W -Q 'SELECT 1;'"
  );
  // A non-default port alone is appended to localhost.
  assert.equal(
    buildSQLClientCommand('mssql', 'SELECT 1;', 'master', { mssql_port: '1444' }),
    "sqlcmd -S 'localhost,1444' -d 'master' -W -Q 'SELECT 1;'"
  );
  // The default port alone leaves the server as plain localhost.
  assert.equal(
    buildSQLClientCommand('mssql', 'SELECT 1;', 'master', { mssql_port: '1433' }),
    "sqlcmd -S 'localhost' -d 'master' -W -Q 'SELECT 1;'"
  );
  // Credentials and non-tabular output.
  assert.equal(
    buildSQLClientCommand(
      'mssql',
      'SELECT 1;',
      'master',
      { mssql_user: 'sa', mssql_password: 'pw' },
      false
    ),
    "sqlcmd -S 'localhost' -U 'sa' -P 'pw' -d 'master' -h -1 -W -Q 'SELECT 1;'"
  );
  assert.equal(buildSQLClientCommand('oracle', 'SELECT 1;', 'x'), '');
});

test('buildSQLDumpCommand covers postgres flags, formats, scope, preview and gzip', () => {
  assert.equal(
    buildSQLDumpCommand({
      engine: 'postgres',
      database: 'app_db',
      format: 'custom',
      scope: 'full',
      clean: false,
      compress: false,
      outputPath: '/tmp/app.dump',
      overrides: {
        postgres_socket: '/run/postgresql/.s.PGSQL.5432',
        postgres_port: '5432',
        postgres_user: 'postgres',
        postgres_password: 'pw',
      },
    }),
    "PGPASSWORD='pw' pg_dump -h '/run/postgresql' -p 5432 -U 'postgres' -Fc -f '/tmp/app.dump' 'app_db'"
  );

  // Host flag instead of a socket.
  assert.equal(
    buildSQLDumpCommand({
      engine: 'postgres',
      database: 'app_db',
      format: 'plain',
      scope: 'full',
      clean: false,
      compress: false,
      outputPath: '/tmp/app.sql',
      overrides: { postgres_host: 'db.local' },
    }),
    "pg_dump -h 'db.local' -Fp -f '/tmp/app.sql' 'app_db'"
  );

  // Directory and tar formats.
  assert.equal(
    buildSQLDumpCommand({
      engine: 'postgres',
      database: 'app_db',
      format: 'directory',
      scope: 'full',
      clean: false,
      compress: false,
      outputPath: '/tmp/app_dir',
    }),
    "pg_dump -Fd -f '/tmp/app_dir' 'app_db'"
  );
  assert.equal(
    buildSQLDumpCommand({
      engine: 'postgres',
      database: 'app_db',
      format: 'tar',
      scope: 'full',
      clean: false,
      compress: false,
      outputPath: '/tmp/app.tar',
    }),
    "pg_dump -Ft -f '/tmp/app.tar' 'app_db'"
  );

  // Data-only scope.
  assert.equal(
    buildSQLDumpCommand({
      engine: 'postgres',
      database: 'app_db',
      format: 'plain',
      scope: 'data_only',
      clean: false,
      compress: false,
      outputPath: '/tmp/app.sql',
    }),
    "pg_dump -Fp --data-only -f '/tmp/app.sql' 'app_db'"
  );

  // Preview omits the output file.
  assert.equal(
    buildSQLDumpCommand({
      engine: 'postgres',
      database: 'app_db',
      format: 'plain',
      scope: 'full',
      clean: false,
      compress: false,
      preview: true,
    }),
    "pg_dump -Fp 'app_db'"
  );

  // Compression with plain format pipes through gzip to the suggested path.
  assert.equal(
    buildSQLDumpCommand({
      engine: 'postgres',
      database: 'app_db',
      format: 'plain',
      scope: 'full',
      clean: false,
      compress: true,
    }),
    "pg_dump -Fp 'app_db' | gzip > '/tmp/app_db_dump.sql.gz'"
  );
});

test('buildSQLDumpCommand covers the mariadb branch', () => {
  assert.equal(
    buildSQLDumpCommand({
      engine: 'mariadb',
      database: 'shop',
      format: 'sql',
      scope: 'full',
      clean: false,
      compress: false,
      outputPath: '/tmp/shop.sql',
      overrides: {
        mariadb_host: 'mysql.local',
        mariadb_port: '3307',
        mariadb_user: 'root',
        mariadb_password: 'pw',
      },
    }),
    "(mariadb-dump -h 'mysql.local' -P 3307 -u 'root' -p'pw' 'shop' || mysqldump -h 'mysql.local' -P 3307 -u 'root' -p'pw' 'shop') > '/tmp/shop.sql'"
  );

  // Socket instead of host.
  assert.equal(
    buildSQLDumpCommand({
      engine: 'mariadb',
      database: 'shop',
      format: 'sql',
      scope: 'full',
      clean: false,
      compress: false,
      outputPath: '/tmp/shop.sql',
      overrides: { mariadb_socket: '/run/mysqld/mysqld.sock' },
    }),
    "(mariadb-dump -S '/run/mysqld/mysqld.sock' 'shop' || mysqldump -S '/run/mysqld/mysqld.sock' 'shop') > '/tmp/shop.sql'"
  );

  // Single transaction, schema-only and clean flags.
  assert.equal(
    buildSQLDumpCommand({
      engine: 'mariadb',
      database: 'shop',
      format: 'single-transaction',
      scope: 'schema_only',
      clean: true,
      compress: false,
      outputPath: '/tmp/shop.sql',
    }),
    "(mariadb-dump --single-transaction --no-data --add-drop-table 'shop' || mysqldump --single-transaction --no-data --add-drop-table 'shop') > '/tmp/shop.sql'"
  );

  // Data-only scope.
  assert.equal(
    buildSQLDumpCommand({
      engine: 'mariadb',
      database: 'shop',
      format: 'sql',
      scope: 'data_only',
      clean: false,
      compress: false,
      outputPath: '/tmp/shop.sql',
    }),
    "(mariadb-dump --no-create-info 'shop' || mysqldump --no-create-info 'shop') > '/tmp/shop.sql'"
  );

  // Preview has no output redirect.
  assert.equal(
    buildSQLDumpCommand({
      engine: 'mariadb',
      database: 'shop',
      format: 'sql',
      scope: 'full',
      clean: false,
      compress: false,
      preview: true,
    }),
    "(mariadb-dump 'shop' || mysqldump 'shop')"
  );

  // Compression pipes through gzip.
  assert.equal(
    buildSQLDumpCommand({
      engine: 'mariadb',
      database: 'shop',
      format: 'sql',
      scope: 'full',
      clean: false,
      compress: true,
      outputPath: '/tmp/shop.sql.gz',
    }),
    "(mariadb-dump 'shop' || mysqldump 'shop') | gzip > '/tmp/shop.sql.gz'"
  );

  // Empty database falls back to the mariadb default database.
  assert.equal(
    buildSQLDumpCommand({
      engine: 'mariadb',
      database: '',
      format: 'sql',
      scope: 'full',
      clean: false,
      compress: false,
      preview: true,
    }),
    "(mariadb-dump 'mysql' || mysqldump 'mysql')"
  );
});

test('buildSQLDumpCommand delegates mssql to the sqlcmd backup command and rejects unknown engines', () => {
  const sh = (s: string) => `'${s.replace(/'/g, "'\\''")}'`;
  const backupSql = "BACKUP DATABASE [master] TO DISK = N'/tmp/master_dump.bak' WITH FORMAT, INIT;";
  assert.equal(
    buildSQLDumpCommand({
      engine: 'mssql',
      database: 'master',
      format: 'bak',
      scope: 'full',
      clean: false,
      compress: false,
      outputPath: '/tmp/master_dump.bak',
    }),
    `sqlcmd -S 'localhost' -d 'master' -h -1 -W -Q ${sh(backupSql)}`
  );

  assert.equal(
    buildSQLDumpCommand({
      engine: 'oracle',
      database: 'x',
      format: 'plain',
      scope: 'full',
      clean: false,
      compress: false,
    }),
    ''
  );
});

test('buildSQLTableListQuery returns the mssql catalogue query', () => {
  assert.equal(
    buildSQLTableListQuery('mssql'),
    "SELECT TABLE_SCHEMA + '.' + TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_TYPE = 'BASE TABLE' ORDER BY TABLE_SCHEMA, TABLE_NAME;"
  );
});

test('quoteTableName escapes each engine dialect and keeps schema qualification', () => {
  assert.equal(quoteTableName('mariadb', 'my`table'), '`my``table`');
  assert.equal(quoteTableName('mysql', 'my`table'), '`my``table`');
  assert.equal(quoteTableName('mssql', 'my]table'), '[my]]table]');
  assert.equal(quoteTableName('postgres', 'my"table'), '"my""table"');
  assert.equal(quoteTableName('postgres', 'public.AppSyncProfiles'), '"public"."AppSyncProfiles"');
});

test('buildSQLBrowseRowsQuery uses OFFSET/FETCH for mssql and LIMIT/OFFSET elsewhere', () => {
  assert.equal(
    buildSQLBrowseRowsQuery('mssql', 'dbo.Users', 25, 10),
    'SELECT * FROM [dbo].[Users] ORDER BY (SELECT NULL) OFFSET 10 ROWS FETCH NEXT 25 ROWS ONLY;'
  );
  assert.equal(
    buildSQLBrowseRowsQuery('postgres', 'public.users', 25, 50),
    'SELECT * FROM "public"."users" LIMIT 25 OFFSET 50;'
  );
  assert.equal(
    buildSQLBrowseRowsQuery('mariadb', 'shop.orders', 5, 0),
    'SELECT * FROM `shop`.`orders` LIMIT 5 OFFSET 0;'
  );
});

// ---------------------------------------------------------------------------
// Prop-driven render arms (SSR markup only)
// ---------------------------------------------------------------------------

const twoEngineData = {
  engines: [
    {
      engine: 'postgres',
      status: 'active',
      version: 'PostgreSQL 16.2',
      databases: ['postgres', 'analytics_db'],
      users: [{ username: 'postgres', roles: ['superuser', 'createdb'] }],
      metrics: { active_connections: 8, port: 5432 },
    },
    {
      engine: 'mariadb',
      status: 'inactive',
      databases: ['mysql'],
      users: [{ username: 'root' }],
      metrics: {},
    },
  ],
  count: 2,
};

test('SQLManagementView renders database and user counts for an active postgres engine', () => {
  const html = renderToString(
    React.createElement(SQLManagementView, {
      node: mockNode,
      pluginId: 'database/sql:postgres',
      initialData: twoEngineData,
    })
  );

  assert.ok(html.includes('Connection Config (POSTGRES):'));
  assert.ok(html.includes('SQL Data Browser (POSTGRES)'));
  assert.ok(html.includes('Databases (2)'));
  assert.ok(html.includes('Users (1)'));
  assert.ok(html.includes('>analytics_db</option>'));
  assert.ok(html.includes('/run/postgresql/.s.PGSQL.5432'));
  assert.ok(html.includes('Load Tables'));
});

test('SQLManagementView renders the mariadb engine and its dump format options', () => {
  const html = renderToString(
    React.createElement(SQLManagementView, {
      node: mockNode,
      pluginId: 'database/sql:mariadb',
      initialData: twoEngineData,
      initialDumpModalOpen: true,
    })
  );

  assert.ok(html.includes('Connection Config (MARIADB):'));
  assert.ok(html.includes('SQL Data Browser (MARIADB)'));
  assert.ok(html.includes('Databases (1)'));
  assert.ok(html.includes('Users (1)'));
  assert.ok(html.includes('/run/mysqld/mysqld.sock'));
  assert.ok(html.includes('sql-dump-modal'));
  assert.ok(html.includes('Standard SQL (.sql)'));
  assert.ok(html.includes('Consistent InnoDB (--single-transaction)'));
  assert.ok(html.includes('Preview SQL Dump'));
});

test('SQLManagementView renders the mssql engine, its socket hint and backup format', () => {
  const html = renderToString(
    React.createElement(SQLManagementView, {
      node: mockNode,
      pluginId: 'database/sql:mssql',
      initialData: twoEngineData,
      initialDumpModalOpen: true,
    })
  );

  assert.ok(html.includes('Connection Config (MSSQL):'));
  assert.ok(html.includes('SQL Data Browser (MSSQL)'));
  assert.ok(html.includes('Databases (0)'));
  assert.ok(html.includes('Users (0)'));
  assert.ok(html.includes('/var/opt/mssql/.system/mssql.sock'));
  assert.ok(html.includes('sql-dump-modal'));
  assert.ok(html.includes('Full Backup (.bak)'));
  // The preview action is hidden for mssql.
  assert.equal(html.includes('Preview SQL Dump'), false);
});

test('SQLManagementView marks the refresh action as loading when initialLoading is true', () => {
  const html = renderToString(
    React.createElement(SQLManagementView, {
      node: mockNode,
      pluginId: 'database/sql:postgres',
      initialLoading: true,
    })
  );

  assert.ok(html.includes('Refresh'));
  assert.ok(html.includes('animate-spin'));
});

test('SQLManagementView opens the dump modal with postgres format options by default', () => {
  const html = renderToString(
    React.createElement(SQLManagementView, {
      node: mockNode,
      pluginId: 'database/sql:postgres',
      initialDumpModalOpen: true,
    })
  );

  assert.ok(html.includes('sql-dump-modal'));
  assert.ok(html.includes('Plain SQL (.sql)'));
  assert.ok(html.includes('Directory (-Fd)'));
  assert.ok(html.includes('Tar Archive (-Ft)'));
  assert.ok(html.includes('Preview SQL Dump'));
});

test('SQLManagementView seeds the query database from <engine>_database overrides', () => {
  const html = renderToString(
    React.createElement(SQLManagementView, {
      node: { ...mockNode, pluginOverrides: { postgres_database: 'analytics_db' } },
      pluginId: 'database/sql:postgres',
    })
  );

  // The Browse tab's empty table list falls back to the selected query database.
  assert.ok(html.includes('analytics_db'));
});

test('SQLManagementView renders with a mysql_database override present', () => {
  const html = renderToString(
    React.createElement(SQLManagementView, {
      node: { ...mockNode, pluginOverrides: { mysql_database: 'legacy_db' } },
      pluginId: 'database/sql:mariadb',
      initialData: { engines: [{ engine: 'mariadb', status: 'active', databases: ['mysql'] }] },
    })
  );

  assert.ok(html.includes('Connection Config (MARIADB):'));
  assert.ok(html.includes('SQL Data Browser (MARIADB)'));
  assert.ok(html.includes('Databases (1)'));
});
