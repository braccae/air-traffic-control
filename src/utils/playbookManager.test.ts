import { describe, it, beforeEach, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import http from 'node:http';
import os from 'node:os';
import type { AddressInfo } from 'node:net';
import {
  validatePlaybookName,
  normalizePlaybookName,
  getStarterPlaybookTemplate,
  isProtectedPlaybook,
  listPlaybooks,
  readPlaybook,
  createPlaybook,
  updatePlaybook,
  deletePlaybook,
  registerPlaybookRoutes,
} from './playbookManager.ts';

type RouteHandler = (req: any, res: any) => void | Promise<void>;

interface PlaybookTestServer {
  server: http.Server;
  baseUrl: string;
}

/**
 * Starts the real Express-style routes registered by registerPlaybookRoutes
 * behind a tiny localhost HTTP server, so tests exercise the handlers over
 * actual requests without needing Express.
 */
async function startPlaybookServer(
  playbooksDir: string,
  options?: { inventoryScriptPath?: string }
): Promise<PlaybookTestServer> {
  const routes: Array<{ method: string; path: string; handler: RouteHandler }> = [];
  const app = {
    get: (p: string, h: RouteHandler) => routes.push({ method: 'GET', path: p, handler: h }),
    post: (p: string, h: RouteHandler) => routes.push({ method: 'POST', path: p, handler: h }),
    put: (p: string, h: RouteHandler) => routes.push({ method: 'PUT', path: p, handler: h }),
    delete: (p: string, h: RouteHandler) => routes.push({ method: 'DELETE', path: p, handler: h }),
  };
  registerPlaybookRoutes(app, playbooksDir, options);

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

      // Match routes
      for (const r of routes) {
        if (r.method !== method) continue;
        // Handle param matching (e.g. /api/playbooks/:name)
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

  await new Promise<void>((resolve) => {
    server.listen(0, '127.0.0.1', () => resolve());
  });
  const addr = server.address() as AddressInfo;
  return { server, baseUrl: `http://127.0.0.1:${addr.port}` };
}

async function closeServer(server?: http.Server): Promise<void> {
  if (server?.listening) {
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
}

/**
 * Writes an executable fake `ansible-playbook` into a fresh temp dir so the
 * syntax-check route can be exercised hermetically. The script records its
 * arguments next to itself in args.txt.
 */
function writeFakeAnsiblePlaybook(dir: string, body: string): string {
  const binDir = fs.mkdtempSync(path.join(dir, 'fake-ansible-'));
  const scriptPath = path.join(binDir, 'ansible-playbook');
  fs.writeFileSync(
    scriptPath,
    `#!/bin/sh\nprintf '%s\\n' "$@" > "$(dirname "$0")/args.txt"\n${body}\n`,
    'utf-8'
  );
  fs.chmodSync(scriptPath, 0o755);
  return binDir;
}

/** Prepends a directory to PATH and returns a restore function. */
function prependToPath(binDir: string): () => void {
  const originalPath = process.env.PATH;
  process.env.PATH = `${binDir}${path.delimiter}${originalPath || ''}`;
  return () => {
    process.env.PATH = originalPath;
  };
}

function tempSyntaxFiles(dir: string): string[] {
  return fs.readdirSync(dir).filter(f => f.startsWith('.tmp_syntax_'));
}

describe('Ansible Playbook Manager & Validation', () => {
  describe('validatePlaybookName', () => {
    it('accepts valid playbook names with .yml and .yaml extensions', () => {
      const validNames = [
        'site.yml',
        'security-hardening.yml',
        'tailscale-status.yaml',
        'backup_job_01.yml',
        'update-all.yml',
      ];
      for (const name of validNames) {
        const res = validatePlaybookName(name);
        assert.equal(res.valid, true, `Expected ${name} to be valid`);
        assert.equal(res.name, name);
      }
    });

    it('rejects empty, non-string, or whitespace-only names', () => {
      const invalid = ['', '   ', null as any, undefined as any];
      for (const val of invalid) {
        const res = validatePlaybookName(val);
        assert.equal(res.valid, false);
        assert.ok(res.error);
      }
    });

    it('rejects directory traversal and slashes', () => {
      const traversalNames = [
        '../secret.yml',
        '../../etc/shadow.yml',
        'subdir/play.yml',
        'subdir\\play.yml',
        '..\\secret.yml',
        'foo/../bar.yml',
      ];
      for (const name of traversalNames) {
        const res = validatePlaybookName(name);
        assert.equal(res.valid, false, `Expected traversal attempt ${name} to be rejected`);
        assert.ok(res.error?.includes('traversal') || res.error?.includes('path'));
      }
    });

    it('rejects names without .yml or .yaml extension', () => {
      const nonYaml = ['script.sh', 'site.json', 'playbook.txt', 'site', '.yml'];
      for (const name of nonYaml) {
        const res = validatePlaybookName(name);
        assert.equal(res.valid, false, `Expected non-yaml name ${name} to be rejected`);
        assert.ok(res.error?.includes('extension') || res.error?.includes('.yml'));
      }
    });

    it('rejects names containing dangerous shell or filesystem characters', () => {
      const dangerous = ['play;rm -rf.yml', 'play|cat.yml', 'play`id`.yml', 'play$HOME.yml', 'play\0.yml'];
      for (const name of dangerous) {
        const res = validatePlaybookName(name);
        assert.equal(res.valid, false, `Expected dangerous character in ${name} to be rejected`);
      }
    });
  });

  describe('normalizePlaybookName', () => {
    it('appends .yml if extension is omitted', () => {
      assert.equal(normalizePlaybookName('wireguard-restart'), 'wireguard-restart.yml');
      assert.equal(normalizePlaybookName('backup_db'), 'backup_db.yml');
    });

    it('preserves existing .yml or .yaml extension', () => {
      assert.equal(normalizePlaybookName('wireguard-restart.yml'), 'wireguard-restart.yml');
      assert.equal(normalizePlaybookName('status.yaml'), 'status.yaml');
    });
  });

  describe('getStarterPlaybookTemplate', () => {
    it('generates valid starter playbook YAML with custom or default name', () => {
      const template1 = getStarterPlaybookTemplate('wireguard-restart.yml');
      assert.ok(template1.includes('---'));
      assert.ok(template1.includes('name: Wireguard Restart'));
      assert.ok(template1.includes('hosts:'));
      assert.ok(template1.includes('tasks:'));

      const templateDefault = getStarterPlaybookTemplate();
      assert.ok(templateDefault.includes('---'));
      assert.ok(templateDefault.includes('hosts:'));
      assert.ok(templateDefault.includes('tasks:'));
    });

    it('title-cases names with mixed separators and drops empty words', () => {
      assert.ok(getStarterPlaybookTemplate('foo-bar_baz.yml').includes('name: Foo Bar Baz'));
      assert.ok(getStarterPlaybookTemplate('--foo--bar--.yml').includes('name: Foo Bar'));
      assert.ok(getStarterPlaybookTemplate('_under_score_.yaml').includes('name: Under Score'));
      assert.ok(getStarterPlaybookTemplate('already MixedCase.yml').includes('name: Already MixedCase'));
    });

    it('falls back to New Playbook when separators leave no words', () => {
      assert.ok(getStarterPlaybookTemplate('--.yml').includes('name: New Playbook'));
      assert.ok(getStarterPlaybookTemplate('_.yaml').includes('name: New Playbook'));
      assert.ok(getStarterPlaybookTemplate('.yml').includes('name: New Playbook'));
    });
  });

  describe('isProtectedPlaybook', () => {
    it('identifies baseline cluster playbooks as protected from deletion', () => {
      assert.equal(isProtectedPlaybook('site.yml'), true);
      assert.equal(isProtectedPlaybook('site.yaml'), true);
      assert.equal(isProtectedPlaybook('custom.yml'), false);
      assert.equal(isProtectedPlaybook('wireguard-restart.yml'), false);
    });
  });

  describe('CRUD File Operations', () => {
    let tempDir: string;

    beforeEach(() => {
      tempDir = fs.mkdtempSync(path.join(os.tmpdir(), 'atc-playbooks-test-'));
    });

    afterEach(() => {
      if (fs.existsSync(tempDir)) {
        fs.rmSync(tempDir, { recursive: true, force: true });
      }
    });

    it('lists playbooks in directory and ignores non-yaml files', () => {
      fs.writeFileSync(path.join(tempDir, 'site.yml'), '---');
      fs.writeFileSync(path.join(tempDir, 'deploy.yaml'), '---');
      fs.writeFileSync(path.join(tempDir, 'notes.txt'), 'ignore me');
      fs.writeFileSync(path.join(tempDir, '.hidden.yml'), '---');
      fs.writeFileSync(path.join(tempDir, '.hidden.yaml'), '---');
      fs.writeFileSync(path.join(tempDir, 'README.md'), 'ignore me too');
      fs.writeFileSync(path.join(tempDir, 'archive.yml.bak'), 'ignore me three');
      fs.writeFileSync(path.join(tempDir, 'no-extension'), 'ignore me four');

      const list = listPlaybooks(tempDir);
      assert.deepEqual(list, ['site.yml', 'deploy.yaml']);
    });

    it('sorts site.yml before site.yaml and the rest alphabetically', () => {
      // Seed in a deliberately scrambled order.
      fs.writeFileSync(path.join(tempDir, 'zeta.yaml'), '---');
      fs.writeFileSync(path.join(tempDir, 'site.yaml'), '---');
      fs.writeFileSync(path.join(tempDir, 'alpha.yml'), '---');
      fs.writeFileSync(path.join(tempDir, 'site.yml'), '---');

      assert.deepEqual(listPlaybooks(tempDir), ['site.yml', 'alpha.yml', 'site.yaml', 'zeta.yaml']);
    });

    it('keeps site.yml first when readdir yields it before other entries', (t) => {
      // Force the comparator arm where site.yml is the second argument.
      t.mock.method(fs, 'readdirSync', () => ['site.yml', 'aaa.yml']);
      assert.deepEqual(listPlaybooks(tempDir), ['site.yml', 'aaa.yml']);
    });

    it('handles non-existent directory gracefully in listPlaybooks', () => {
      const list = listPlaybooks(path.join(tempDir, 'does-not-exist'));
      assert.deepEqual(list, []);
    });

    it('creates a playbook with default starter template if content is omitted', () => {
      const res = createPlaybook(tempDir, 'test-new.yml');
      assert.equal(res.name, 'test-new.yml');
      assert.ok(res.content.includes('---'));
      assert.ok(res.content.includes('tasks:'));

      const onDisk = fs.readFileSync(path.join(tempDir, 'test-new.yml'), 'utf-8');
      assert.equal(onDisk, res.content);
    });

    it('creates a playbook with provided content', () => {
      const customContent = '---\n- name: Custom\n  hosts: all\n';
      const res = createPlaybook(tempDir, 'custom.yml', customContent);
      assert.equal(res.name, 'custom.yml');
      assert.equal(res.content, customContent);
      assert.equal(fs.readFileSync(path.join(tempDir, 'custom.yml'), 'utf-8'), customContent);
    });

    it('creates the playbooks directory when it does not exist yet', () => {
      const nestedDir = path.join(tempDir, 'nested', 'playbooks');
      const res = createPlaybook(nestedDir, 'first.yml', '---\n- name: First\n');
      assert.equal(res.name, 'first.yml');
      assert.equal(fs.existsSync(path.join(nestedDir, 'first.yml')), true);
    });

    it('falls back to the starter template for whitespace-only content', () => {
      const res = createPlaybook(tempDir, 'blank.yml', '   \n\t  ');
      assert.ok(res.content.includes('name: Blank'));
      assert.equal(fs.readFileSync(path.join(tempDir, 'blank.yml'), 'utf-8'), res.content);
    });

    it('falls back to the starter template for non-string content', () => {
      const res = createPlaybook(tempDir, 'numeric.yml', 42 as any);
      assert.ok(res.content.includes('name: Numeric'));
    });

    it('throws error when creating a playbook that already exists', () => {
      createPlaybook(tempDir, 'exists.yml', 'first');
      assert.throws(() => {
        createPlaybook(tempDir, 'exists.yml', 'second');
      }, /already exists/i);
    });

    it('throws error when creating a playbook with path traversal', () => {
      assert.throws(() => {
        createPlaybook(tempDir, '../escaped.yml', 'hack');
      }, /traversal|invalid/i);
    });

    it('reads existing playbook content', () => {
      const content = '---\n- name: Read Test\n';
      fs.writeFileSync(path.join(tempDir, 'read-test.yml'), content);

      const res = readPlaybook(tempDir, 'read-test.yml');
      assert.equal(res.name, 'read-test.yml');
      assert.equal(res.content, content);
    });

    it('throws 404-like error when reading a non-existent playbook', () => {
      assert.throws(() => {
        readPlaybook(tempDir, 'ghost.yml');
      }, /not found/i);
    });

    it('rejects a resolved path that escapes the playbooks root', () => {
      // The filesystem root is the one directory where resolvedDir + path.sep
      // yields a double separator, so even a valid name fails the prefix guard.
      // This is the defensive branch behind the traversal validation.
      assert.throws(() => readPlaybook('/', 'site.yml'), /Path traversal detected/);
    });

    it('updates playbook content', () => {
      fs.writeFileSync(path.join(tempDir, 'update.yml'), 'old content');
      const updated = updatePlaybook(tempDir, 'update.yml', 'new content');
      assert.equal(updated.name, 'update.yml');
      assert.equal(updated.content, 'new content');

      const onDisk = fs.readFileSync(path.join(tempDir, 'update.yml'), 'utf-8');
      assert.equal(onDisk, 'new content');
    });

    it('throws when updating with non-string content', () => {
      assert.throws(() => {
        updatePlaybook(tempDir, 'any.yml', 123 as any);
      }, /content must be a string/i);
    });

    it('throws when updating a non-existent playbook', () => {
      assert.throws(() => {
        updatePlaybook(tempDir, 'ghost.yml', 'content');
      }, /not found/i);
    });

    it('deletes an existing non-protected playbook', () => {
      fs.writeFileSync(path.join(tempDir, 'deleteme.yml'), 'bye');
      const res = deletePlaybook(tempDir, 'deleteme.yml');
      assert.equal(res.name, 'deleteme.yml');
      assert.equal(fs.existsSync(path.join(tempDir, 'deleteme.yml')), false);
    });

    it('prevents deleting protected baseline playbooks', () => {
      fs.writeFileSync(path.join(tempDir, 'site.yml'), '---');
      assert.throws(() => {
        deletePlaybook(tempDir, 'site.yml');
      }, /cannot delete protected/i);
      assert.equal(fs.existsSync(path.join(tempDir, 'site.yml')), true);
    });

    it('throws when deleting a non-existent playbook', () => {
      assert.throws(() => {
        deletePlaybook(tempDir, 'ghost.yml');
      }, /not found/i);
    });
  });

  describe('Playbook Express HTTP API Endpoints', () => {
    let tempDir: string;
    let server: http.Server;
    let baseUrl: string;
    const extraServers: http.Server[] = [];

    async function startExtraServer(
      playbooksDir: string,
      options?: { inventoryScriptPath?: string }
    ): Promise<PlaybookTestServer> {
      const started = await startPlaybookServer(playbooksDir, options);
      extraServers.push(started.server);
      return started;
    }

    beforeEach(async () => {
      tempDir = fs.mkdtempSync(path.join(os.tmpdir(), 'atc-api-test-'));
      // Seed site.yml
      fs.writeFileSync(path.join(tempDir, 'site.yml'), '---\n- name: Baseline Site\n');

      ({ server, baseUrl } = await startPlaybookServer(tempDir, {
        inventoryScriptPath: path.join(tempDir, 'tailscale_inventory.py'),
      }));
    });

    afterEach(async () => {
      await closeServer(server);
      for (const extra of extraServers.splice(0)) {
        await closeServer(extra);
      }
      if (fs.existsSync(tempDir)) {
        fs.rmSync(tempDir, { recursive: true, force: true });
      }
    });

    it('GET /api/playbooks returns list of playbooks', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks`);
      assert.equal(res.status, 200);
      const data = await res.json();
      assert.deepEqual(data.playbooks, ['site.yml']);
    });

    it('GET /api/playbooks returns 500 when the directory cannot be read', async () => {
      const notADirectory = path.join(tempDir, 'not-a-directory');
      fs.writeFileSync(notADirectory, 'plain file, not a directory');
      const extra = await startExtraServer(notADirectory);

      const res = await fetch(`${extra.baseUrl}/api/playbooks`);
      assert.equal(res.status, 500);
      const data = await res.json();
      assert.ok(data.error);
    });

    it('GET /api/playbooks/:name returns playbook content', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks/site.yml`);
      assert.equal(res.status, 200);
      const data = await res.json();
      assert.equal(data.success, true);
      assert.equal(data.name, 'site.yml');
      assert.ok(data.content.includes('Baseline Site'));
    });

    it('GET /api/playbooks/:name rejects directory traversal with 400', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks/..%2fsecrets.yml`);
      assert.equal(res.status, 400);
      const data = await res.json();
      assert.ok(data.error);
    });

    it('GET /api/playbooks/:name returns 404 for missing playbook', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks/missing.yml`);
      assert.equal(res.status, 404);
    });

    it('GET /api/playbooks/:name returns 500 for non-not-found read errors', async () => {
      // A directory named like a playbook passes validation but fails readFileSync.
      fs.mkdirSync(path.join(tempDir, 'directory.yml'));
      const res = await fetch(`${baseUrl}/api/playbooks/directory.yml`);
      assert.equal(res.status, 500);
      const data = await res.json();
      assert.ok(data.error);
    });

    it('POST /api/playbooks creates a new playbook with starter template', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: 'wireguard-restart' }),
      });
      assert.equal(res.status, 201);
      const data = await res.json();
      assert.equal(data.success, true);
      assert.equal(data.name, 'wireguard-restart.yml');
      assert.ok(data.content.includes('Wireguard Restart'));
      assert.equal(fs.existsSync(path.join(tempDir, 'wireguard-restart.yml')), true);
    });

    it('POST /api/playbooks returns 400 when name is missing or not a string', async () => {
      for (const body of [null, {}, { name: '' }, { name: 123 }, { name: null }]) {
        const res = await fetch(`${baseUrl}/api/playbooks`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body),
        });
        assert.equal(res.status, 400, `Expected 400 for ${JSON.stringify(body)}`);
        const data = await res.json();
        assert.equal(data.error, 'Playbook name is required');
      }
    });

    it('POST /api/playbooks returns 400 when the normalized name is invalid', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: '../escaped' }),
      });
      assert.equal(res.status, 400);
      const data = await res.json();
      assert.ok(data.error);
    });

    it('POST /api/playbooks returns 409 if playbook already exists', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: 'site.yml' }),
      });
      assert.equal(res.status, 409);
    });

    it('POST /api/playbooks returns 500 when creation fails unexpectedly', async (t) => {
      t.mock.method(fs, 'writeFileSync', () => {
        throw new Error('disk full');
      });

      const res = await fetch(`${baseUrl}/api/playbooks`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: 'explodes.yml' }),
      });
      assert.equal(res.status, 500);
      const data = await res.json();
      assert.match(data.error, /disk full/);
    });

    it('PUT /api/playbooks/:name updates existing playbook content', async () => {
      const updatedContent = '---\n- name: Updated Site\n  hosts: all\n';
      const res = await fetch(`${baseUrl}/api/playbooks/site.yml`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ content: updatedContent }),
      });
      assert.equal(res.status, 200);
      const data = await res.json();
      assert.equal(data.success, true);
      assert.equal(data.name, 'site.yml');
      const diskContent = fs.readFileSync(path.join(tempDir, 'site.yml'), 'utf-8');
      assert.equal(diskContent, updatedContent);
    });

    it('PUT /api/playbooks/:name returns 400 for an invalid name', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks/..%2fescaped.yml`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ content: 'x' }),
      });
      assert.equal(res.status, 400);
      const data = await res.json();
      assert.ok(data.error);
    });

    it('PUT /api/playbooks/:name returns 400 when content is not a string', async () => {
      for (const content of [undefined, null, 42, { nested: true }]) {
        const res = await fetch(`${baseUrl}/api/playbooks/site.yml`, {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ content }),
        });
        assert.equal(res.status, 400, `Expected 400 for content ${JSON.stringify(content)}`);
        const data = await res.json();
        assert.equal(data.error, 'Playbook content must be a string');
      }

      // A JSON `null` body exercises the `req.body || {}` fallback.
      const nullBodyRes = await fetch(`${baseUrl}/api/playbooks/site.yml`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: 'null',
      });
      assert.equal(nullBodyRes.status, 400);
    });

    it('PUT /api/playbooks/:name returns 404 if playbook does not exist', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks/nonexistent.yml`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ content: 'new content' }),
      });
      assert.equal(res.status, 404);
    });

    it('PUT /api/playbooks/:name returns 500 when the write fails', async (t) => {
      t.mock.method(fs, 'writeFileSync', () => {
        throw new Error('read-only filesystem');
      });

      const res = await fetch(`${baseUrl}/api/playbooks/site.yml`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ content: 'new content' }),
      });
      assert.equal(res.status, 500);
      const data = await res.json();
      assert.match(data.error, /read-only filesystem/);
    });

    it('DELETE /api/playbooks/:name prevents deleting protected site.yml (403)', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks/site.yml`, {
        method: 'DELETE',
      });
      assert.equal(res.status, 403);
      assert.equal(fs.existsSync(path.join(tempDir, 'site.yml')), true);
    });

    it('DELETE /api/playbooks/:name returns 400 for an invalid name', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks/..%2fescaped.yml`, {
        method: 'DELETE',
      });
      assert.equal(res.status, 400);
      const data = await res.json();
      assert.ok(data.error);
    });

    it('DELETE /api/playbooks/:name returns 404 for a missing playbook', async () => {
      const res = await fetch(`${baseUrl}/api/playbooks/missing.yml`, {
        method: 'DELETE',
      });
      assert.equal(res.status, 404);
    });

    it('DELETE /api/playbooks/:name deletes non-protected playbook (200)', async () => {
      fs.writeFileSync(path.join(tempDir, 'custom.yml'), 'custom');
      const res = await fetch(`${baseUrl}/api/playbooks/custom.yml`, {
        method: 'DELETE',
      });
      assert.equal(res.status, 200);
      assert.equal(fs.existsSync(path.join(tempDir, 'custom.yml')), false);
    });

    it('DELETE /api/playbooks/:name returns 500 when deletion fails unexpectedly', async (t) => {
      fs.writeFileSync(path.join(tempDir, 'locked.yml'), 'locked');
      t.mock.method(fs, 'unlinkSync', () => {
        throw new Error('permission denied');
      });

      const res = await fetch(`${baseUrl}/api/playbooks/locked.yml`, {
        method: 'DELETE',
      });
      assert.equal(res.status, 500);
      const data = await res.json();
      assert.match(data.error, /permission denied/);
    });

    it('falls back to generic error messages when handlers throw non-Error values', async (t) => {
      fs.writeFileSync(path.join(tempDir, 'other.yml'), 'other');
      t.mock.method(fs, 'readdirSync', () => { throw 'readdir-fail'; });
      t.mock.method(fs, 'readFileSync', () => { throw 'read-fail'; });
      t.mock.method(fs, 'writeFileSync', () => { throw 'write-fail'; });
      t.mock.method(fs, 'unlinkSync', () => { throw 'unlink-fail'; });

      const jsonHeaders = { 'Content-Type': 'application/json' };

      const listRes = await fetch(`${baseUrl}/api/playbooks`);
      assert.equal(listRes.status, 500);
      assert.equal((await listRes.json()).error, 'Failed to list playbooks');

      const readRes = await fetch(`${baseUrl}/api/playbooks/site.yml`);
      assert.equal(readRes.status, 500);
      assert.equal((await readRes.json()).error, 'Failed to read playbook');

      const createRes = await fetch(`${baseUrl}/api/playbooks`, {
        method: 'POST',
        headers: jsonHeaders,
        body: JSON.stringify({ name: 'explodes.yml' }),
      });
      assert.equal(createRes.status, 500);
      assert.equal((await createRes.json()).error, 'Failed to create playbook');

      const updateRes = await fetch(`${baseUrl}/api/playbooks/site.yml`, {
        method: 'PUT',
        headers: jsonHeaders,
        body: JSON.stringify({ content: 'x' }),
      });
      assert.equal(updateRes.status, 500);
      assert.equal((await updateRes.json()).error, 'Failed to update playbook');

      const deleteRes = await fetch(`${baseUrl}/api/playbooks/other.yml`, { method: 'DELETE' });
      assert.equal(deleteRes.status, 500);
      assert.equal((await deleteRes.json()).error, 'Failed to delete playbook');
    });

    describe('POST /api/playbook/syntax-check', () => {
      it('returns 400 with success:false for an invalid playbook name', async () => {
        const res = await fetch(`${baseUrl}/api/playbook/syntax-check`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ playbook: '../escaped.yml' }),
        });
        assert.equal(res.status, 400);
        const data = await res.json();
        assert.equal(data.success, false);
        assert.equal(data.playbook, '../escaped.yml');
        assert.ok(data.error);
      });

      it('returns 400 when ansible-playbook is unavailable (no content)', async (t) => {
        const emptyBin = fs.mkdtempSync(path.join(tempDir, 'empty-bin-'));
        t.after(prependToPath(emptyBin));

        const res = await fetch(`${baseUrl}/api/playbook/syntax-check`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ playbook: 'site.yml' }),
        });
        assert.equal(res.status, 400);
        const data = await res.json();
        assert.equal(data.success, false);
        assert.equal(data.playbook, 'site.yml');
        assert.equal(typeof data.error, 'string');
        assert.ok(data.error.length > 0);
      });

      it('writes, uses, and removes the temp file on failure', async (t) => {
        // A failing ansible-playbook on PATH is deterministic; relying on the
        // binary being absent breaks on hosts that have Ansible installed.
        const binDir = writeFakeAnsiblePlaybook(tempDir, 'echo fake-ansible-error >&2\nexit 2');
        t.after(prependToPath(binDir));

        const res = await fetch(`${baseUrl}/api/playbook/syntax-check`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ playbook: 'site.yml', content: '---\n- hosts: all\n' }),
        });
        assert.equal(res.status, 400);
        const data = await res.json();
        assert.equal(data.success, false);
        assert.deepEqual(tempSyntaxFiles(tempDir), []);
      });

      it('returns 200 with output on success and cleans up the temp file', async (t) => {
        const binDir = writeFakeAnsiblePlaybook(tempDir, 'echo fake-ansible-ok\nexit 0');
        t.after(prependToPath(binDir));

        const res = await fetch(`${baseUrl}/api/playbook/syntax-check`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ playbook: 'site.yml', content: '---\n- hosts: all\n' }),
        });
        assert.equal(res.status, 200);
        const data = await res.json();
        assert.equal(data.success, true);
        assert.equal(data.playbook, 'site.yml');
        assert.equal(data.output, 'fake-ansible-ok');
        assert.deepEqual(tempSyntaxFiles(tempDir), []);

        // The temp file was the target passed to ansible-playbook.
        const args = fs.readFileSync(path.join(binDir, 'args.txt'), 'utf-8').trim().split('\n');
        assert.ok(args.includes('--syntax-check'));
        assert.ok(args.includes('-i'));
        assert.ok(args.includes(path.join(tempDir, 'tailscale_inventory.py')));
        const target = args[args.length - 2];
        assert.match(target, /\.tmp_syntax_\d+_[a-z0-9]+\.yml$/);
        assert.equal(fs.existsSync(target), false);
      });

      it('uses the default inventory and site.yml when no options or body are given', async (t) => {
        const binDir = writeFakeAnsiblePlaybook(tempDir, 'echo default-inventory-ok\nexit 0');
        t.after(prependToPath(binDir));
        const extra = await startExtraServer(tempDir);

        const res = await fetch(`${extra.baseUrl}/api/playbook/syntax-check`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: 'null',
        });
        assert.equal(res.status, 200);
        const data = await res.json();
        assert.equal(data.success, true);
        assert.equal(data.playbook, 'site.yml');
        assert.equal(data.output, 'default-inventory-ok');

        const args = fs.readFileSync(path.join(binDir, 'args.txt'), 'utf-8').trim().split('\n');
        assert.ok(args.includes(path.resolve(process.cwd(), 'inventory/tailscale_inventory.py')));
        assert.ok(args.includes(path.join(tempDir, 'site.yml')));
      });

      it('returns the stdout of a failing ansible-playbook as the error', async (t) => {
        const binDir = writeFakeAnsiblePlaybook(tempDir, 'echo "stdout failure detail"\nexit 1');
        t.after(prependToPath(binDir));

        const res = await fetch(`${baseUrl}/api/playbook/syntax-check`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ playbook: 'site.yml' }),
        });
        assert.equal(res.status, 400);
        const data = await res.json();
        assert.equal(data.success, false);
        assert.match(data.error, /stdout failure detail/);
      });

      it('returns the stderr of a failing ansible-playbook as the error', async (t) => {
        const binDir = writeFakeAnsiblePlaybook(tempDir, 'echo "stderr failure detail" >&2\nexit 1');
        t.after(prependToPath(binDir));

        const res = await fetch(`${baseUrl}/api/playbook/syntax-check`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ playbook: 'site.yml' }),
        });
        assert.equal(res.status, 400);
        const data = await res.json();
        assert.equal(data.success, false);
        assert.match(data.error, /stderr failure detail/);
      });

      it('falls back to the exec error message when ansible-playbook fails silently', async (t) => {
        const binDir = writeFakeAnsiblePlaybook(tempDir, 'exit 1');
        t.after(prependToPath(binDir));

        const res = await fetch(`${baseUrl}/api/playbook/syntax-check`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ playbook: 'site.yml' }),
        });
        assert.equal(res.status, 400);
        const data = await res.json();
        assert.equal(data.success, false);
        assert.match(data.error, /Command failed/i);
      });

      it('returns 500 when the temp file cannot be written', async (t) => {
        t.mock.method(fs, 'writeFileSync', () => {
          throw new Error('disk full');
        });

        const res = await fetch(`${baseUrl}/api/playbook/syntax-check`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ playbook: 'site.yml', content: '---\n- hosts: all\n' }),
        });
        assert.equal(res.status, 500);
        const data = await res.json();
        assert.equal(data.success, false);
        assert.match(data.error, /Failed to prepare syntax check: disk full/);
      });

      it('swallows cleanup failures in the finally block', async (t) => {
        const binDir = writeFakeAnsiblePlaybook(tempDir, 'echo ok\nexit 0');
        t.after(prependToPath(binDir));
        t.mock.method(fs, 'unlinkSync', () => {
          throw new Error('file busy');
        });

        const res = await fetch(`${baseUrl}/api/playbook/syntax-check`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ playbook: 'site.yml', content: '---\n- hosts: all\n' }),
        });
        // The response is already sent; the cleanup error must not surface.
        assert.equal(res.status, 200);
        const data = await res.json();
        assert.equal(data.success, true);
      });
    });
  });
});
