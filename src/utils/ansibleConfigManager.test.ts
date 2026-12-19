import { describe, it, beforeEach, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import {
  parseAnsibleCfg,
  serializeAnsibleCfg,
  loadAnsibleConfig,
  saveAnsibleConfig,
  validateVaultPasswordFile,
  type AnsibleConfigSettings,
  DEFAULT_ANSIBLE_CONFIG,
} from './ansibleConfigManager.ts';

const expect = (actual: any) => ({
  toBe: (expected: any) => assert.equal(actual, expected),
  toEqual: (expected: any) => assert.deepEqual(actual, expected),
  toContain: (expected: any) => assert.ok(actual.includes(expected)),
});

describe('ansibleConfigManager', () => {
  const sampleIni = `
[defaults]
stdout_callback = json
forks = 15
timeout = 45
host_key_checking = False
pipelining = True

[privilege_escalation]
become_method = run0
`;

  it('parses INI content into typed AnsibleConfigSettings', () => {
    const settings = parseAnsibleCfg(sampleIni);
    expect(settings.stdoutCallback).toBe('json');
    expect(settings.forks).toBe(15);
    expect(settings.timeout).toBe(45);
    expect(settings.hostKeyChecking).toBe(false);
    expect(settings.pipelining).toBe(true);
    expect(settings.becomeMethod).toBe('run0');
  });

  it('parses empty or missing keys into defaults', () => {
    const emptySettings = parseAnsibleCfg('');
    expect(emptySettings.stdoutCallback).toBe('json');
    expect(emptySettings.forks).toBe(10);
    expect(emptySettings.timeout).toBe(30);
    expect(emptySettings.hostKeyChecking).toBe(false);
    expect(emptySettings.pipelining).toBe(true);
    expect(emptySettings.becomeMethod).toBe('run0');
  });

  it('strips inline comments from INI values', () => {
    const iniWithComments = `
[defaults]
stdout_callback = json # structured output for frontend
forks = 25 ; parallel workers
timeout = 90 # ssh timeout seconds
host_key_checking = False # do not prompt
pipelining = True ; fast ssh
[privilege_escalation]
become_method = run0 # systemd polkit
`;
    const settings = parseAnsibleCfg(iniWithComments);
    expect(settings.stdoutCallback).toBe('json');
    expect(settings.forks).toBe(25);
    expect(settings.timeout).toBe(90);
    expect(settings.hostKeyChecking).toBe(false);
    expect(settings.pipelining).toBe(true);
    expect(settings.becomeMethod).toBe('run0');
  });

  describe('vaultPasswordFile sanitization', () => {
    it('validates safe paths and rejects injection attempts', () => {
      expect(validateVaultPasswordFile('/home/user/.vault_pass')).toBe(true);
      expect(validateVaultPasswordFile(undefined)).toBe(true);
      expect(validateVaultPasswordFile('/path\ninjected = true')).toBe(false);
      expect(validateVaultPasswordFile('/path\rinjected = true')).toBe(false);
      expect(validateVaultPasswordFile('/path\x00evil')).toBe(false);
    });

    it('throws error when serializing with newline in vaultPasswordFile', () => {
      const malicious: AnsibleConfigSettings = {
        ...DEFAULT_ANSIBLE_CONFIG,
        vaultPasswordFile: '/path/to/pass\n[injected]\nevil = true',
      };
      assert.throws(() => {
        serializeAnsibleCfg(malicious);
      }, /INI injection/);
    });
  });

  it('serializes updated settings back into compliant ansible.cfg INI format', () => {
    const updated: AnsibleConfigSettings = {
      stdoutCallback: 'json',
      forks: 20,
      timeout: 60,
      hostKeyChecking: false,
      pipelining: true,
      becomeMethod: 'sudo',
    };
    const out = serializeAnsibleCfg(updated, sampleIni);
    expect(out).toContain('stdout_callback = json');
    expect(out).toContain('forks = 20');
    expect(out).toContain('become_method = sudo');
  });

  it('serializes default settings when base content is omitted', () => {
    const out = serializeAnsibleCfg(DEFAULT_ANSIBLE_CONFIG);
    expect(out).toContain('[defaults]');
    expect(out).toContain('stdout_callback = json');
    expect(out).toContain('forks = 10');
    expect(out).toContain('timeout = 30');
    expect(out).toContain('host_key_checking = False');
    expect(out).toContain('pipelining = True');
    expect(out).toContain('[privilege_escalation]');
    expect(out).toContain('become_method = run0');
  });

  describe('file operations', () => {
    let tmpDir: string;
    let tmpCfgPath: string;

    beforeEach(() => {
      tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ansible-cfg-test-'));
      tmpCfgPath = path.join(tmpDir, 'ansible.cfg');
    });

    afterEach(() => {
      if (fs.existsSync(tmpDir)) {
        fs.rmSync(tmpDir, { recursive: true, force: true });
      }
    });

    it('generates default ansible.cfg if file does not exist when loading', async () => {
      expect(fs.existsSync(tmpCfgPath)).toBe(false);
      const loaded = await loadAnsibleConfig(tmpCfgPath);
      expect(fs.existsSync(tmpCfgPath)).toBe(true);
      expect(loaded.stdoutCallback).toBe('json');
      expect(loaded.forks).toBe(10);
      expect(loaded.becomeMethod).toBe('run0');
    });

    it('saves updated config and reloads correctly', async () => {
      const customSettings: AnsibleConfigSettings = {
        stdoutCallback: 'yaml',
        forks: 25,
        timeout: 90,
        hostKeyChecking: true,
        pipelining: false,
        becomeMethod: 'doas',
      };

      const saved = await saveAnsibleConfig(customSettings, tmpCfgPath);
      expect(saved).toBe(true);

      const loaded = await loadAnsibleConfig(tmpCfgPath);
      expect(loaded.stdoutCallback).toBe('yaml');
      expect(loaded.forks).toBe(25);
      expect(loaded.timeout).toBe(90);
      expect(loaded.hostKeyChecking).toBe(true);
      expect(loaded.pipelining).toBe(false);
      expect(loaded.becomeMethod).toBe('doas');
    });
  });

  it('parses boolean aliases and falls back for unknown values', () => {
    const truthy = parseAnsibleCfg('[defaults]\nhost_key_checking = yes\npipelining = on\n');
    expect(truthy.hostKeyChecking).toBe(true);
    expect(truthy.pipelining).toBe(true);

    const numeric = parseAnsibleCfg('[defaults]\nhost_key_checking = 1\npipelining = 0\n');
    expect(numeric.hostKeyChecking).toBe(true);
    expect(numeric.pipelining).toBe(false);

    const falsy = parseAnsibleCfg('[defaults]\nhost_key_checking = no\npipelining = off\n');
    expect(falsy.hostKeyChecking).toBe(false);
    expect(falsy.pipelining).toBe(false);

    const garbage = parseAnsibleCfg('[defaults]\nhost_key_checking = perhaps\npipelining = maybe\n');
    expect(garbage.hostKeyChecking).toBe(false);
    expect(garbage.pipelining).toBe(true);
  });

  it('clamps integer settings and falls back for non-numeric values', () => {
    const low = parseAnsibleCfg('[defaults]\nforks = 0\ntimeout = 1\n');
    expect(low.forks).toBe(1);
    expect(low.timeout).toBe(5);

    const high = parseAnsibleCfg('[defaults]\nforks = 9999\ntimeout = 9999\n');
    expect(high.forks).toBe(500);
    expect(high.timeout).toBe(600);

    const invalid = parseAnsibleCfg('[defaults]\nforks = many\ntimeout = soon\n');
    expect(invalid.forks).toBe(10);
    expect(invalid.timeout).toBe(30);
  });

  it('normalizes stdout_callback and become_method aliases', () => {
    expect(parseAnsibleCfg('[defaults]\nstdout_callback = YAML\n').stdoutCallback).toBe('yaml');
    expect(parseAnsibleCfg('[defaults]\nstdout_callback = default\n').stdoutCallback).toBe('default');
    expect(parseAnsibleCfg('[defaults]\nstdout_callback = minimal\n').stdoutCallback).toBe('json');

    const methods: Array<[string, string]> = [
      ['run0', 'run0'],
      ['community.general.run0', 'run0'],
      ['sudo', 'sudo'],
      ['ansible.builtin.sudo', 'sudo'],
      ['doas', 'doas'],
      ['community.general.doas', 'doas'],
      ['mystery', 'run0'],
    ];
    for (const [raw, expected] of methods) {
      expect(parseAnsibleCfg(`[privilege_escalation]\nbecome_method = ${raw}\n`).becomeMethod).toBe(expected);
    }
  });

  it('handles padded section headers, keyless lines and non-string input', () => {
    const settings = parseAnsibleCfg('  [ DeFaUlTs ]  \n  forks = 7  \nnot a key line\n');
    expect(settings.forks).toBe(7);

    const nonString = parseAnsibleCfg(123 as unknown as string);
    expect(nonString).toEqual(DEFAULT_ANSIBLE_CONFIG);
  });

  it('parses vault_password_file and rejects control characters', () => {
    const valid = parseAnsibleCfg('[defaults]\nvault_password_file = /tmp/vault-pass\n');
    expect(valid.vaultPasswordFile).toBe('/tmp/vault-pass');

    const withTab = parseAnsibleCfg('[defaults]\nvault_password_file = /tmp/vault\tpass\n');
    expect(withTab.vaultPasswordFile).toBe(undefined);

    const withCarriageReturn = parseAnsibleCfg('[defaults]\nvault_password_file = /tmp/vault\rpass\n');
    expect(withCarriageReturn.vaultPasswordFile).toBe(undefined);
  });

  it('treats null, empty and non-string vault paths as safe or invalid appropriately', () => {
    expect(validateVaultPasswordFile('')).toBe(true);
    expect(validateVaultPasswordFile(null as unknown as string)).toBe(true);
    expect(validateVaultPasswordFile(123 as unknown as string)).toBe(false);
  });

  it('serializes vault_password_file in the default output', () => {
    const out = serializeAnsibleCfg({ ...DEFAULT_ANSIBLE_CONFIG, vaultPasswordFile: '/tmp/v' });
    expect(out).toContain('pipelining = True\nvault_password_file = /tmp/v\n\n[privilege_escalation]');
  });

  it('treats whitespace-only or non-string base content as empty', () => {
    const whitespace = serializeAnsibleCfg(DEFAULT_ANSIBLE_CONFIG, '   \n\t');
    expect(whitespace).toContain('[defaults]');
    expect(whitespace).toContain('become_method = run0');

    const nonString = serializeAnsibleCfg(DEFAULT_ANSIBLE_CONFIG, 123 as unknown as string);
    expect(nonString).toContain('[defaults]');
  });

  describe('serialization merge edge cases', () => {
    it('flushes missing defaults and privilege keys when leaving their sections', () => {
      const base = [
        '[defaults]',
        'stdout_callback = yaml',
        '[privilege_escalation]',
        '[other]',
        'foo = bar',
      ].join('\n');
      const out = serializeAnsibleCfg({ ...DEFAULT_ANSIBLE_CONFIG, becomeMethod: 'doas' }, base);
      const lines = out.split('\n');
      const privilegeIdx = lines.indexOf('[privilege_escalation]');
      const otherIdx = lines.indexOf('[other]');

      assert.ok(privilegeIdx > 0 && otherIdx > privilegeIdx);
      assert.ok(lines.slice(0, privilegeIdx).includes('forks = 10'));
      assert.equal(lines[otherIdx - 1], 'become_method = doas');
      expect(out).toContain('foo = bar');
    });

    it('replaces or removes an existing vault_password_file line', () => {
      const base = '[defaults]\nvault_password_file = /old\n[privilege_escalation]\nbecome_method = run0\n';

      const replaced = serializeAnsibleCfg({ ...DEFAULT_ANSIBLE_CONFIG, vaultPasswordFile: '/new' }, base);
      expect(replaced).toContain('vault_password_file = /new');
      assert.ok(!replaced.includes('/old'));

      const dropped = serializeAnsibleCfg({ ...DEFAULT_ANSIBLE_CONFIG }, base);
      assert.ok(!dropped.includes('vault_password_file'));
    });

    it('preserves unknown lines and flushes a trailing defaults section', () => {
      const base = '[defaults]\nfoo = bar\nplain text without equals';
      const out = serializeAnsibleCfg({ ...DEFAULT_ANSIBLE_CONFIG, vaultPasswordFile: '/tmp/v' }, base);

      expect(out).toContain('foo = bar');
      expect(out).toContain('plain text without equals');
      expect(out).toContain('stdout_callback = json');
      expect(out).toContain('forks = 10');
      expect(out).toContain('timeout = 30');
      expect(out).toContain('host_key_checking = False');
      expect(out).toContain('pipelining = True');
      expect(out).toContain('vault_password_file = /tmp/v');
    });

    it('appends both sections when the base has neither', () => {
      const out = serializeAnsibleCfg(DEFAULT_ANSIBLE_CONFIG, '[other]\nfoo = bar');

      expect(out).toContain('[defaults]');
      expect(out).toContain('[privilege_escalation]');
      expect(out).toContain('stdout_callback = json');
      expect(out).toContain('become_method = run0');
    });
  });

  describe('filesystem error arms', () => {
    it('returns defaults when loading from a path that is a directory', async (t) => {
      const dir = await fs.promises.mkdtemp(path.join(os.tmpdir(), 'ansible-cfg-load-err-'));
      t.after(() => fs.rmSync(dir, { recursive: true, force: true }));

      const loaded = await loadAnsibleConfig(dir);
      expect(loaded).toEqual(DEFAULT_ANSIBLE_CONFIG);
    });

    it('uses the default ansible/ansible.cfg path relative to the current directory', async (t) => {
      const dir = await fs.promises.mkdtemp(path.join(os.tmpdir(), 'ansible-cfg-cwd-'));
      const oldCwd = process.cwd();
      t.after(() => {
        process.chdir(oldCwd);
        fs.rmSync(dir, { recursive: true, force: true });
      });

      process.chdir(dir);
      const loaded = await loadAnsibleConfig();
      expect(loaded).toEqual(DEFAULT_ANSIBLE_CONFIG);

      const defaultPath = path.join(dir, 'ansible', 'ansible.cfg');
      expect(fs.existsSync(defaultPath)).toBe(true);

      expect(await saveAnsibleConfig({ ...DEFAULT_ANSIBLE_CONFIG, forks: 12 })).toBe(true);
      expect(fs.readFileSync(defaultPath, 'utf-8')).toContain('forks = 12');
    });

    it('returns false when the target cannot be written', async (t) => {
      const dir = await fs.promises.mkdtemp(path.join(os.tmpdir(), 'ansible-cfg-save-err-'));
      t.after(() => fs.rmSync(dir, { recursive: true, force: true }));

      const fileAsDir = path.join(dir, 'blocker');
      fs.writeFileSync(fileAsDir, 'x');
      expect(await saveAnsibleConfig(DEFAULT_ANSIBLE_CONFIG, path.join(fileAsDir, 'ansible.cfg'))).toBe(false);

      const targetDir = path.join(dir, 'target-dir');
      fs.mkdirSync(targetDir);
      expect(await saveAnsibleConfig(DEFAULT_ANSIBLE_CONFIG, targetDir)).toBe(false);
    });

    it('saves to a fresh file and returns false for an invalid vault password path', async (t) => {
      const dir = await fs.promises.mkdtemp(path.join(os.tmpdir(), 'ansible-cfg-save-'));
      t.after(() => fs.rmSync(dir, { recursive: true, force: true }));

      const fresh = path.join(dir, 'fresh.cfg');
      expect(await saveAnsibleConfig(DEFAULT_ANSIBLE_CONFIG, fresh)).toBe(true);
      expect(fs.readFileSync(fresh, 'utf-8')).toContain('[defaults]');

      const invalid: AnsibleConfigSettings = {
        ...DEFAULT_ANSIBLE_CONFIG,
        vaultPasswordFile: 'bad\nvalue',
      };
      expect(await saveAnsibleConfig(invalid, path.join(dir, 'invalid.cfg'))).toBe(false);
      expect(fs.existsSync(path.join(dir, 'invalid.cfg'))).toBe(false);
    });
  });
});
