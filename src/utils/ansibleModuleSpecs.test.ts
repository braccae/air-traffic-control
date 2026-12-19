import test, { afterEach } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';
import childProcess from 'node:child_process';
import { syncBuiltinESMExports } from 'node:module';
import {
  clearAnsibleModuleCaches,
  getAnsibleDocBinary,
  getAnsibleModuleSpec,
  isSafeModuleName,
  listAnsibleModules,
  normalizeModuleDoc,
  parseModuleCatalog,
  registerAnsibleModuleRoutes,
} from './ansibleModuleSpecs.ts';
import { getAnsibleVenvPath } from './ansibleVenvManager.ts';
import { registerPlaybookYamlRoutes } from './playbookYaml.ts';

const ANSIBLE_DOC = getAnsibleDocBinary();
const hasAnsibleDoc = fs.existsSync(ANSIBLE_DOC);

const FAKE_DOC = '/fake/ansible-venv/bin/ansible-doc';
const originalAnsibleDocPath = process.env.ANSIBLE_DOC_PATH;

function setAnsibleDocPath(value: string | undefined): void {
  if (value === undefined) delete process.env.ANSIBLE_DOC_PATH;
  else process.env.ANSIBLE_DOC_PATH = value;
}

afterEach(() => {
  setAnsibleDocPath(originalAnsibleDocPath);
  clearAnsibleModuleCaches();
});

type RouteHandler = (req: any, res: any) => any;

function captureAnsibleModuleRoutes(): Map<string, RouteHandler> {
  const routes = new Map<string, RouteHandler>();
  const app = {
    get: (routePath: string, handler: RouteHandler) => routes.set(routePath, handler),
  };
  registerAnsibleModuleRoutes(app);
  return routes;
}

function makeResponse() {
  const res: any = { statusCode: 200, body: undefined };
  res.status = (code: number) => {
    res.statusCode = code;
    return res;
  };
  res.json = (data: any) => {
    res.body = data;
    return res;
  };
  return res;
}

/**
 * Patches child_process.execFileSync and re-syncs the ESM named exports of the
 * builtin so the module under test observes the patch. The mock is restored
 * (and the real binding re-synced) when the test finishes.
 */
function mockExecFileSync(t: any, impl: (...args: any[]) => any) {
  const execMock = t.mock.method(childProcess, 'execFileSync', impl as any);
  syncBuiltinESMExports();
  t.after(() => {
    execMock.mock.restore();
    syncBuiltinESMExports();
  });
  return execMock;
}

test('isSafeModuleName only accepts real ansible module identifiers', () => {
  assert.equal(isSafeModuleName('ansible.builtin.service'), true);
  assert.equal(isSafeModuleName('service'), true);
  assert.equal(isSafeModuleName('community.general.ufw'), true);
  assert.equal(isSafeModuleName('../etc/passwd'), false);
  assert.equal(isSafeModuleName('ansible.builtin.ser vice'), false);
  assert.equal(isSafeModuleName('; rm -rf /'), false);
  assert.equal(isSafeModuleName(''), false);
  assert.equal(isSafeModuleName(42), false);
});

test('parseModuleCatalog reads real ansible-doc -l output', () => {
  const stdout = [
    'ansible.builtin.apt                                Manages apt-packages',
    'ansible.builtin.service                            Manage services',
    'community.general.ufw                              Manage firewall rules with ufw',
    '',
    'garbage line without padding',
  ].join('\n');

  const entries = parseModuleCatalog(stdout);
  assert.deepEqual(entries, [
    { name: 'ansible.builtin.apt', description: 'Manages apt-packages' },
    { name: 'ansible.builtin.service', description: 'Manage services' },
    { name: 'community.general.ufw', description: 'Manage firewall rules with ufw' },
  ]);
});

test('the module catalogue and specs come from the Ansible virtualenv', async t => {
  if (!hasAnsibleDoc) {
    t.skip(`ansible-doc not found at ${ANSIBLE_DOC}`);
    return;
  }

  clearAnsibleModuleCaches();
  const modules = listAnsibleModules();
  assert.ok(modules.length > 0, 'ansible-doc should list modules');

  const service = getAnsibleModuleSpec('ansible.builtin.service');
  assert.equal(service.name, 'ansible.builtin.service');
  assert.match(service.shortDescription, /service/i);

  const nameOption = service.options.find(option => option.name === 'name');
  assert.ok(nameOption, 'service has a name option');
  assert.equal(nameOption?.required, true);

  const stateOption = service.options.find(option => option.name === 'state');
  assert.ok(stateOption?.choices?.includes('restarted'), 'state exposes its real choices');

  const enabledOption = service.options.find(option => option.name === 'enabled');
  assert.equal(enabledOption?.type, 'bool');
});

test('unknown modules fail loudly instead of returning an invented spec', async t => {
  if (!hasAnsibleDoc) {
    t.skip(`ansible-doc not found at ${ANSIBLE_DOC}`);
    return;
  }
  assert.throws(() => getAnsibleModuleSpec('ansible.builtin.definitely_not_a_module'));
});

test('module metadata and YAML parse endpoints serve real data', async t => {
  if (!hasAnsibleDoc) {
    t.skip(`ansible-doc not found at ${ANSIBLE_DOC}`);
    return;
  }

  const routes: Array<{ method: string; path: string; handler: Function }> = [];
  const app = {
    get: (p: string, h: Function) => routes.push({ method: 'GET', path: p, handler: h }),
    post: (p: string, h: Function) => routes.push({ method: 'POST', path: p, handler: h }),
    put: (p: string, h: Function) => routes.push({ method: 'PUT', path: p, handler: h }),
    delete: (p: string, h: Function) => routes.push({ method: 'DELETE', path: p, handler: h }),
  };
  registerAnsibleModuleRoutes(app);
  registerPlaybookYamlRoutes(app);

  const server = http.createServer((req, res) => {
    const parsedUrl = new URL(req.url || '/', 'http://127.0.0.1');
    const pathname = parsedUrl.pathname;
    const method = req.method || 'GET';

    let body = '';
    req.on('data', chunk => { body += chunk; });
    req.on('end', async () => {
      let parsedBody = {};
      if (body) {
        try { parsedBody = JSON.parse(body); } catch {}
      }

      for (const r of routes) {
        if (r.method !== method) continue;
        const rParts = r.path.split('/');
        const uParts = pathname.split('/');
        if (rParts.length !== uParts.length) continue;

        const params: Record<string, string> = {};
        let match = true;
        for (let i = 0; i < rParts.length; i++) {
          if (rParts[i].startsWith(':')) {
            params[rParts[i].slice(1)] = decodeURIComponent(uParts[i]);
          } else if (rParts[i] !== uParts[i]) {
            match = false;
            break;
          }
        }

        if (match) {
          const reqMock = { params, body: parsedBody, query: Object.fromEntries(parsedUrl.searchParams) };
          const resMock = {
            status(code: number) {
              res.statusCode = code;
              return resMock;
            },
            json(data: any) {
              res.setHeader('Content-Type', 'application/json');
              res.end(JSON.stringify(data));
              return resMock;
            },
          };
          await r.handler(reqMock, resMock);
          return;
        }
      }

      res.statusCode = 404;
      res.end(JSON.stringify({ error: 'Not found' }));
    });
  });

  server.listen(0, '127.0.0.1');
  await new Promise<void>(resolve => server.once('listening', () => resolve()));
  const address = server.address();
  assert.ok(address && typeof address === 'object');
  const baseUrl = `http://127.0.0.1:${address.port}`;

  try {
    const listRes = await fetch(`${baseUrl}/api/ansible/modules`);
    assert.equal(listRes.status, 200);
    const listBody = await listRes.json();
    assert.equal(listBody.success, true);
    assert.ok(listBody.total > 0);
    assert.ok(
      listBody.modules.some((entry: any) => entry.name === 'ansible.builtin.service'),
      'the catalogue should include ansible.builtin.service'
    );

    const filtered = await (await fetch(`${baseUrl}/api/ansible/modules?q=service`)).json();
    assert.ok(filtered.modules.every((entry: any) => /service/i.test(entry.name + entry.description)));

    const specRes = await fetch(`${baseUrl}/api/ansible/modules/ansible.builtin.service/spec`);
    assert.equal(specRes.status, 200);
    const specBody = await specRes.json();
    assert.equal(specBody.success, true);
    assert.equal(specBody.spec.name, 'ansible.builtin.service');
    assert.ok(specBody.spec.options.some((option: any) => option.name === 'name' && option.required));

    const missingRes = await fetch(`${baseUrl}/api/ansible/modules/ansible.builtin.definitely_not_a_module/spec`);
    assert.equal(missingRes.status, 404);

    const invalidRes = await fetch(`${baseUrl}/api/ansible/modules/not-a-module!/spec`);
    assert.equal(invalidRes.status, 400);

    const parseRes = await fetch(`${baseUrl}/api/playbooks/parse`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        content: '---\n- name: Play\n  hosts: all\n  tasks:\n    - name: Ping\n      ping:\n',
      }),
    });
    assert.equal(parseRes.status, 200);
    const parseBody = await parseRes.json();
    assert.equal(parseBody.success, true);
    assert.deepEqual(parseBody.document, [
      { name: 'Play', hosts: 'all', tasks: [{ name: 'Ping', ping: null }] },
    ]);

    const brokenRes = await fetch(`${baseUrl}/api/playbooks/parse`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ content: '- [unclosed\n' }),
    });
    assert.equal(brokenRes.status, 400);
    const brokenBody = await brokenRes.json();
    assert.equal(brokenBody.success, false);
    assert.ok(brokenBody.error);

    const badRequest = await fetch(`${baseUrl}/api/playbooks/parse`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ content: 42 }),
    });
    assert.equal(badRequest.status, 400);
  } finally {
    await new Promise<void>(resolve => server.close(() => resolve()));
  }
});

test('isSafeModuleName rejects traversal, leading punctuation and spaces', () => {
  assert.equal(isSafeModuleName('ansible.builtin.apt'), true);
  assert.equal(isSafeModuleName('apt'), true);
  assert.equal(isSafeModuleName('_x.y'), true);
  assert.equal(isSafeModuleName('..'), false);
  assert.equal(isSafeModuleName('a..b'), false);
  assert.equal(isSafeModuleName('-x'), false);
  assert.equal(isSafeModuleName('/x'), false);
  assert.equal(isSafeModuleName('a b'), false);
  assert.equal(isSafeModuleName(null), false);
  assert.equal(isSafeModuleName(undefined), false);
});

test('getAnsibleDocBinary honours the env override and falls back to the venv', () => {
  setAnsibleDocPath('/opt/ansible/bin/ansible-doc');
  assert.equal(getAnsibleDocBinary(), '/opt/ansible/bin/ansible-doc');

  setAnsibleDocPath(undefined);
  assert.equal(getAnsibleDocBinary(), path.join(getAnsibleVenvPath(), 'bin', 'ansible-doc'));
});

test('parseModuleCatalog skips blank, unpadded and unsafe lines and trims descriptions', () => {
  const stdout = [
    '',
    '   ',
    'ansible.builtin.apt  Manages apt packages   ',
    'one space only',
    '../evil  Traversal attempt',
    '-dash  Leading dash',
    'community.general.ufw      Firewall rules',
  ].join('\n');

  assert.deepEqual(parseModuleCatalog(stdout), [
    { name: 'ansible.builtin.apt', description: 'Manages apt packages' },
    { name: 'community.general.ufw', description: 'Firewall rules' },
  ]);
});

test('normalizeModuleDoc throws when the payload has no documentation', () => {
  assert.throws(() => normalizeModuleDoc('missing.module', {}), /no documentation for missing\.module/);
  assert.throws(() => normalizeModuleDoc('null.module', null), /no documentation for null\.module/);
});

test('normalizeModuleDoc normalises options, descriptions and metadata', () => {
  const spec = normalizeModuleDoc('demo.module', {
    'demo.module': {
      doc: {
        collection: 'demo.collection',
        short_description: 'Short desc',
        description: ['line one', 'line two', 3],
        options: {
          name: {
            type: 'str',
            required: true,
            description: 'the name',
            choices: ['a', 1, 'b'],
            aliases: ['n', 2],
          },
          enabled: { required: false },
          count: { type: 42, default: 0 },
          flag: { default: false },
          empty_default: { default: undefined },
          no_default: {},
          null_option: null,
          only_bad_choices: { choices: [1, 2], aliases: ['x'] },
          empty_choices: { choices: [], aliases: [] },
          string_choices: { choices: 'a', aliases: 'b' },
        },
      },
    },
  });

  assert.equal(spec.name, 'demo.module');
  assert.equal(spec.requestedName, 'demo.module');
  assert.equal(spec.collection, 'demo.collection');
  assert.equal(spec.shortDescription, 'Short desc');
  assert.equal(spec.description, 'line one\nline two\n3');

  const byName = Object.fromEntries(spec.options.map(option => [option.name, option]));
  assert.deepEqual(byName.name, {
    name: 'name',
    type: 'str',
    required: true,
    choices: ['a', 'b'],
    aliases: ['n'],
    description: 'the name',
  });
  assert.deepEqual(byName.enabled, { name: 'enabled', type: 'str', required: false });
  assert.deepEqual(byName.count, { name: 'count', type: 'str', required: false, default: 0 });
  assert.deepEqual(byName.flag, { name: 'flag', type: 'str', required: false, default: false });
  assert.deepEqual(byName.empty_default, { name: 'empty_default', type: 'str', required: false });
  assert.deepEqual(byName.no_default, { name: 'no_default', type: 'str', required: false });
  assert.deepEqual(byName.null_option, { name: 'null_option', type: 'str', required: false });
  assert.deepEqual(byName.only_bad_choices, {
    name: 'only_bad_choices',
    type: 'str',
    required: false,
    aliases: ['x'],
  });
  assert.deepEqual(byName.empty_choices, { name: 'empty_choices', type: 'str', required: false });
  assert.deepEqual(byName.string_choices, { name: 'string_choices', type: 'str', required: false });
});

test('normalizeModuleDoc keeps string descriptions and tolerates missing metadata', () => {
  const bare = normalizeModuleDoc('bare', { bare: {} });
  assert.equal(bare.name, 'bare');
  assert.equal(bare.collection, undefined);
  assert.equal(bare.shortDescription, '');
  assert.equal(bare.description, '');
  assert.deepEqual(bare.options, []);

  const missingEntry = normalizeModuleDoc('undefined.entry', { 'undefined.entry': undefined });
  assert.equal(missingEntry.name, 'undefined.entry');

  const stringDoc = normalizeModuleDoc('strdoc', {
    strdoc: { doc: { description: 'plain text', collection: 7, short_description: 9 } },
  });
  assert.equal(stringDoc.description, 'plain text');
  assert.equal(stringDoc.collection, undefined);
  assert.equal(stringDoc.shortDescription, '');
});

test('listAnsibleModules reports a missing ansible-doc binary', t => {
  setAnsibleDocPath(FAKE_DOC);
  t.mock.method(fs, 'existsSync', () => false);
  assert.throws(() => listAnsibleModules(), /ansible-doc not found at/);
});

test('listAnsibleModules caches results, honours force and rejects an empty catalogue', t => {
  setAnsibleDocPath(FAKE_DOC);
  t.mock.method(fs, 'existsSync', () => true);
  const exec = mockExecFileSync(t, () => 'ansible.builtin.apt  Manages apt\n');

  const first = listAnsibleModules();
  const second = listAnsibleModules();
  assert.strictEqual(second, first);
  assert.equal(exec.mock.callCount(), 1);

  const forced = listAnsibleModules({ force: true });
  assert.notStrictEqual(forced, first);
  assert.equal(exec.mock.callCount(), 2);

  exec.mock.mockImplementation((() => '   \n\n') as any);
  assert.throws(() => listAnsibleModules({ force: true }), /returned no modules/);
});

test('listAnsibleModules refreshes an expired catalogue', t => {
  setAnsibleDocPath(FAKE_DOC);
  t.mock.method(fs, 'existsSync', () => true);
  mockExecFileSync(t, () => 'a.b  first\n');

  const realNow = Date.now();
  const first = listAnsibleModules();

  const clock = t.mock.method(Date, 'now', () => realNow + 10 * 60 * 1000 + 1);
  try {
    const second = listAnsibleModules();
    assert.notStrictEqual(second, first);
  } finally {
    clock.mock.restore();
  }
});

test('getAnsibleModuleSpec rejects unsafe names before touching the filesystem', t => {
  const exists = t.mock.method(fs, 'existsSync', () => {
    throw new Error('filesystem should not be read');
  });
  assert.throws(() => getAnsibleModuleSpec('../etc/passwd'), /Invalid module name/);
  assert.equal(exists.mock.callCount(), 0);
});

test('getAnsibleModuleSpec reports a missing ansible-doc binary', t => {
  setAnsibleDocPath(FAKE_DOC);
  t.mock.method(fs, 'existsSync', () => false);
  assert.throws(() => getAnsibleModuleSpec('demo.one'), /ansible-doc not found at/);
});

test('getAnsibleModuleSpec caches successful specs and force refetches', t => {
  setAnsibleDocPath(FAKE_DOC);
  t.mock.method(fs, 'existsSync', () => true);
  const exec = mockExecFileSync(t, (_binary: string, args: string[]) =>
    JSON.stringify({ [args[1]]: { doc: { short_description: 'A module' } } })
  );

  const first = getAnsibleModuleSpec('demo.one');
  const second = getAnsibleModuleSpec('demo.one');
  assert.strictEqual(second, first);
  assert.equal(first.name, 'demo.one');
  assert.equal(exec.mock.callCount(), 1);

  const forced = getAnsibleModuleSpec('demo.one', { force: true });
  assert.notStrictEqual(forced, first);
  assert.equal(exec.mock.callCount(), 2);
});

test('getAnsibleModuleSpec refreshes an expired cached spec', t => {
  setAnsibleDocPath(FAKE_DOC);
  t.mock.method(fs, 'existsSync', () => true);
  let version = 0;
  mockExecFileSync(t, () =>
    JSON.stringify({ 'demo.exp': { doc: { short_description: `v${++version}` } } })
  );

  const realNow = Date.now();
  const first = getAnsibleModuleSpec('demo.exp');

  const clock = t.mock.method(Date, 'now', () => realNow + 60 * 60 * 1000 + 1);
  try {
    const second = getAnsibleModuleSpec('demo.exp');
    assert.notStrictEqual(second, first);
    assert.equal(second.shortDescription, 'v2');
  } finally {
    clock.mock.restore();
  }
});

test('getAnsibleModuleSpec surfaces stderr, then err.message, then a fallback', t => {
  setAnsibleDocPath(FAKE_DOC);
  t.mock.method(fs, 'existsSync', () => true);
  const exec = mockExecFileSync(t, () => {
    throw Object.assign(new Error('spawn failed'), { stderr: '  module not found  \n' });
  });

  assert.throws(() => getAnsibleModuleSpec('missing.one'), { message: 'module not found' });

  exec.mock.mockImplementation((() => {
    throw new Error('boom message');
  }) as any);
  assert.throws(() => getAnsibleModuleSpec('broken.one'), /boom message/);

  exec.mock.mockImplementation((() => {
    throw {};
  }) as any);
  assert.throws(() => getAnsibleModuleSpec('empty.one'), /ansible-doc failed for empty\.one/);
});

test('module catalogue route filters by name and description and caps at 500', t => {
  setAnsibleDocPath(FAKE_DOC);
  t.mock.method(fs, 'existsSync', () => true);
  const lines =
    Array.from({ length: 600 }, (_, index) => `mod.${String(index).padStart(3, '0')}  Description ${index}`).join('\n') +
    '\nzzz.match  unrelated\nother.mod  has matchword inside\n';
  mockExecFileSync(t, () => lines);

  const handler = captureAnsibleModuleRoutes().get('/api/ansible/modules')!;

  const all = makeResponse();
  handler({ query: {} }, all);
  assert.equal(all.statusCode, 200);
  assert.equal(all.body.success, true);
  assert.equal(all.body.total, 602);
  assert.equal(all.body.modules.length, 500);

  const byNameOrDescription = makeResponse();
  handler({ query: { q: 'MATCH' } }, byNameOrDescription);
  assert.deepEqual(
    byNameOrDescription.body.modules.map((entry: any) => entry.name),
    ['zzz.match', 'other.mod']
  );

  const byDescription = makeResponse();
  handler({ query: { q: 'description 599' } }, byDescription);
  assert.deepEqual(
    byDescription.body.modules.map((entry: any) => entry.name),
    ['mod.599']
  );
});

test('module catalogue route returns 503 with the error message or a default', t => {
  setAnsibleDocPath(FAKE_DOC);
  t.mock.method(fs, 'existsSync', () => true);
  const exec = mockExecFileSync(t, () => {
    throw new Error('catalogue exploded');
  });
  const handler = captureAnsibleModuleRoutes().get('/api/ansible/modules')!;

  const withMessage = makeResponse();
  handler({ query: {} }, withMessage);
  assert.equal(withMessage.statusCode, 503);
  assert.equal(withMessage.body.error, 'catalogue exploded');

  exec.mock.mockImplementation((() => {
    throw {};
  }) as any);
  const fallback = makeResponse();
  handler({ query: {} }, fallback);
  assert.equal(fallback.statusCode, 503);
  assert.equal(fallback.body.error, 'ansible-doc unavailable');
});

test('module spec route rejects invalid names with 400', () => {
  const handler = captureAnsibleModuleRoutes().get('/api/ansible/modules/:name/spec')!;
  const res = makeResponse();
  handler({ params: { name: '../etc/passwd' } }, res);
  assert.equal(res.statusCode, 400);
  assert.match(res.body.error, /Invalid module name/);
});

test('module spec route serves a spec with 200', t => {
  setAnsibleDocPath(FAKE_DOC);
  t.mock.method(fs, 'existsSync', () => true);
  mockExecFileSync(t, () =>
    JSON.stringify({ 'demo.one': { doc: { short_description: 'Demo' } } })
  );

  const handler = captureAnsibleModuleRoutes().get('/api/ansible/modules/:name/spec')!;
  const res = makeResponse();
  handler({ params: { name: 'demo.one' } }, res);
  assert.equal(res.statusCode, 200);
  assert.equal(res.body.success, true);
  assert.equal(res.body.spec.name, 'demo.one');
});

test('module spec route maps missing documentation to 404 and other failures to 503', t => {
  setAnsibleDocPath(FAKE_DOC);
  t.mock.method(fs, 'existsSync', () => true);
  const exec = mockExecFileSync(t, () => {
    throw new Error('x');
  });
  const handler = captureAnsibleModuleRoutes().get('/api/ansible/modules/:name/spec')!;

  for (const message of ['module not found', 'unable to find module', 'no documentation for it']) {
    exec.mock.mockImplementation((() => {
      throw new Error(message);
    }) as any);
    const res = makeResponse();
    handler({ params: { name: `m.${message.replace(/\s/g, '_')}` } }, res);
    assert.equal(res.statusCode, 404, message);
    assert.equal(res.body.error, message);
  }

  exec.mock.mockImplementation((() => JSON.stringify({})) as any);
  const undocumented = makeResponse();
  handler({ params: { name: 'empty.doc' } }, undocumented);
  assert.equal(undocumented.statusCode, 404);
  assert.match(undocumented.body.error, /no documentation/);

  exec.mock.mockImplementation((() => {
    throw new Error('boom failure');
  }) as any);
  const broken = makeResponse();
  handler({ params: { name: 'broken.mod' } }, broken);
  assert.equal(broken.statusCode, 503);
  assert.equal(broken.body.error, 'boom failure');

  // A response failure without a message exercises the route's default error text.
  exec.mock.mockImplementation((() => JSON.stringify({ 'ok.mod': { doc: {} } })) as any);
  const flaky = makeResponse();
  const realJson = flaky.json;
  let jsonCalls = 0;
  flaky.json = (data: any) => {
    if (jsonCalls++ === 0) throw {};
    return realJson(data);
  };
  handler({ params: { name: 'ok.mod' } }, flaky);
  assert.equal(flaky.statusCode, 503);
  assert.equal(flaky.body.error, 'Failed to read module spec');
});
