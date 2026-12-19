import { describe, it, beforeEach, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import {
  getBridgeScriptPath,
  getVenvPythonBinary,
  parsePlaybookYaml,
  registerPlaybookYamlRoutes,
  type PlaybookYamlBridgeOptions,
} from './playbookYaml.ts';
import { getAnsibleVenvPath } from './ansibleVenvManager.ts';

const ROUTE = '/api/playbooks/parse';
const originalEnv = { ...process.env };

describe('playbookYaml', () => {
  let tempDir: string;
  let fileCounter = 0;

  beforeEach(() => {
    tempDir = fs.mkdtempSync(path.join(os.tmpdir(), 'playbook-yaml-test-'));
    process.env = { ...originalEnv };
    delete process.env.PLAYBOOK_YAML_BRIDGE;
    delete process.env.ANSIBLE_VENV_PATH;
    fileCounter = 0;
  });

  afterEach(() => {
    process.env = { ...originalEnv };
    fs.rmSync(tempDir, { recursive: true, force: true });
  });

  /** Writes an executable shell script that drains stdin and prints `payload`. */
  function writeFakeInterpreter(payload: string): string {
    fileCounter += 1;
    const payloadPath = path.join(tempDir, `payload-${fileCounter}.json`);
    fs.writeFileSync(payloadPath, payload);
    const scriptPath = path.join(tempDir, `fake-python-${fileCounter}`);
    fs.writeFileSync(scriptPath, `#!/bin/sh\ncat > /dev/null\ncat "${payloadPath}"\n`, { mode: 0o755 });
    fs.chmodSync(scriptPath, 0o755);
    return scriptPath;
  }

  function writeBridgeScript(name = 'playbook_yaml_bridge.py'): string {
    const bridgePath = path.join(tempDir, name);
    fs.writeFileSync(bridgePath, '# fake bridge script\n');
    return bridgePath;
  }

  function captureRoute(options?: PlaybookYamlBridgeOptions): (req: any, res: any) => void {
    const handlers: Record<string, (req: any, res: any) => void> = {};
    const app = {
      post: (routePath: string, handler: (req: any, res: any) => void) => {
        handlers[routePath] = handler;
      },
    };
    registerPlaybookYamlRoutes(app, options);
    return handlers[ROUTE];
  }

  function invoke(handler: (req: any, res: any) => void, req: any) {
    const res = {
      statusCode: undefined as number | undefined,
      body: undefined as any,
      status(code: number) {
        res.statusCode = code;
        return res;
      },
      json(data: any) {
        res.body = data;
        return res;
      },
    };
    handler(req, res);
    return res;
  }

  describe('getBridgeScriptPath', () => {
    it('returns PLAYBOOK_YAML_BRIDGE when it is set', () => {
      process.env.PLAYBOOK_YAML_BRIDGE = '/opt/custom/playbook_yaml_bridge.py';
      assert.equal(getBridgeScriptPath(), '/opt/custom/playbook_yaml_bridge.py');
    });

    it('falls back to <cwd>/scripts/playbook_yaml_bridge.py when unset', () => {
      assert.equal(
        getBridgeScriptPath(),
        path.resolve(process.cwd(), 'scripts', 'playbook_yaml_bridge.py')
      );
    });
  });

  describe('getVenvPythonBinary', () => {
    it('returns python inside the Ansible virtualenv', () => {
      const binary = getVenvPythonBinary();
      assert.ok(binary.startsWith(getAnsibleVenvPath()), `${binary} should be inside ${getAnsibleVenvPath()}`);
      assert.ok(binary.endsWith(path.join('bin', 'python')), `${binary} should end with bin/python`);
    });
  });

  describe('parsePlaybookYaml', () => {
    it('throws when the Ansible virtualenv python is missing', () => {
      assert.throws(
        () =>
          parsePlaybookYaml('x', {
            pythonBinary: path.join(tempDir, 'missing', 'python'),
            bridgeScriptPath: writeBridgeScript(),
          }),
        /Ansible virtualenv Python not found at/
      );
    });

    it('throws when the bridge script is missing', () => {
      const pythonBinary = writeFakeInterpreter('{"success":true,"document":{}}');
      assert.throws(
        () =>
          parsePlaybookYaml('x', {
            pythonBinary,
            bridgeScriptPath: path.join(tempDir, 'missing-bridge.py'),
          }),
        /Playbook YAML bridge script not found at/
      );
    });

    it('maps a successful bridge payload', () => {
      const pythonBinary = writeFakeInterpreter(
        JSON.stringify({ success: true, document: { plays: [{ name: 'site' }] } })
      );
      const result = parsePlaybookYaml('- hosts: all', {
        pythonBinary,
        bridgeScriptPath: writeBridgeScript(),
        timeoutMs: 5000,
      });
      assert.deepEqual(result, { success: true, document: { plays: [{ name: 'site' }] } });
    });

    it('maps every error field from the bridge', () => {
      const pythonBinary = writeFakeInterpreter(
        JSON.stringify({
          success: false,
          error: 'yaml parse failed',
          line: 3,
          column: 7,
          problem: 'expected block end',
          context: '- name: demo',
        })
      );
      const result = parsePlaybookYaml('bad: [', { pythonBinary, bridgeScriptPath: writeBridgeScript() });
      assert.deepEqual(result, {
        success: false,
        error: 'yaml parse failed',
        line: 3,
        column: 7,
        problem: 'expected block end',
        context: '- name: demo',
      });
    });

    it('drops non-numeric line/column and missing problem/context with a default error', () => {
      const pythonBinary = writeFakeInterpreter(JSON.stringify({ success: false, line: '3', column: null }));
      const result = parsePlaybookYaml('bad', { pythonBinary, bridgeScriptPath: writeBridgeScript() });
      assert.equal(result.success, false);
      assert.equal((result as any).error, 'Unable to parse playbook YAML');
      assert.equal((result as any).line, undefined);
      assert.equal((result as any).column, undefined);
      assert.equal((result as any).problem, undefined);
      assert.equal((result as any).context, undefined);
    });

    it('treats blank stdout as an empty object', () => {
      const pythonBinary = writeFakeInterpreter('  \n');
      const result = parsePlaybookYaml('x', { pythonBinary, bridgeScriptPath: writeBridgeScript() });
      assert.equal(result.success, false);
      assert.equal((result as any).error, 'Unable to parse playbook YAML');
    });

    it('resolves the bridge, venv python and timeout from the environment when no options are given', () => {
      const venvDir = path.join(tempDir, 'ansible-venv');
      const venvBin = path.join(venvDir, 'bin');
      fs.mkdirSync(venvBin, { recursive: true });
      const fakePython = writeFakeInterpreter('{"success":true,"document":[]}');
      fs.copyFileSync(fakePython, path.join(venvBin, 'python'));
      fs.chmodSync(path.join(venvBin, 'python'), 0o755);

      process.env.ANSIBLE_VENV_PATH = venvDir;
      process.env.PLAYBOOK_YAML_BRIDGE = writeBridgeScript('env-bridge.py');

      const result = parsePlaybookYaml('[]');
      assert.deepEqual(result, { success: true, document: [] });
    });
  });

  describe('registerPlaybookYamlRoutes', () => {
    it('registers a POST handler for /api/playbooks/parse', () => {
      assert.equal(typeof captureRoute(), 'function');
    });

    it('rejects a non-string body', () => {
      const res = invoke(captureRoute(), { body: { content: 42 } });
      assert.equal(res.statusCode, 400);
      assert.deepEqual(res.body, { success: false, error: 'Playbook content must be a string' });
    });

    it('rejects a missing body', () => {
      const res = invoke(captureRoute(), {});
      assert.equal(res.statusCode, 400);
      assert.deepEqual(res.body, { success: false, error: 'Playbook content must be a string' });
    });

    it('returns 400 with the parse result when the YAML is invalid', () => {
      const options = {
        pythonBinary: writeFakeInterpreter(JSON.stringify({ success: false, error: 'bad yaml', line: 1 })),
        bridgeScriptPath: writeBridgeScript(),
      };
      const res = invoke(captureRoute(options), { body: { content: 'bad: [' } });
      assert.equal(res.statusCode, 400);
      assert.equal(res.body.success, false);
      assert.equal(res.body.error, 'bad yaml');
      assert.equal(res.body.line, 1);
    });

    it('returns 200 with the parsed document on success', () => {
      const options = {
        pythonBinary: writeFakeInterpreter(JSON.stringify({ success: true, document: { plays: [] } })),
        bridgeScriptPath: writeBridgeScript(),
      };
      const res = invoke(captureRoute(options), { body: { content: '- hosts: all' } });
      assert.equal(res.statusCode, undefined);
      assert.deepEqual(res.body, { success: true, document: { plays: [] } });
    });

    it('returns 503 when the bridge cannot run', () => {
      const options = {
        pythonBinary: path.join(tempDir, 'missing-python'),
        bridgeScriptPath: writeBridgeScript(),
      };
      const res = invoke(captureRoute(options), { body: { content: 'x' } });
      assert.equal(res.statusCode, 503);
      assert.equal(res.body.success, false);
      assert.match(res.body.error, /Ansible virtualenv Python not found at/);
    });

    it('falls back to a generic message when the thrown value has no message', () => {
      const options = {
        get bridgeScriptPath(): string {
          throw 'bridge exploded';
        },
      };
      const res = invoke(captureRoute(options), { body: { content: 'x' } });
      assert.equal(res.statusCode, 503);
      assert.deepEqual(res.body, { success: false, error: 'Playbook YAML bridge unavailable' });
    });

    it('falls back to a generic message when the bridge throws null', () => {
      const options = {
        get pythonBinary(): string {
          throw null;
        },
      };
      const res = invoke(captureRoute(options), { body: { content: 'x' } });
      assert.equal(res.statusCode, 503);
      assert.deepEqual(res.body, { success: false, error: 'Playbook YAML bridge unavailable' });
    });
  });
});
