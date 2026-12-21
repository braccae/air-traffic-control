import { describe, it, beforeEach, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import {
  REQUIRED_VENV_PACKAGES,
  getAnsibleVenvPath,
  findOrBootstrapUv,
  ensureAnsibleVenv,
  getAnsibleExecutionEnv,
} from './ansibleVenvManager.ts';

function writeExecutable(filePath: string, contents: string): void {
  fs.mkdirSync(path.dirname(filePath), { recursive: true });
  fs.writeFileSync(filePath, contents, { mode: 0o755 });
}

describe('ansibleVenvManager', () => {
  let tempDir: string;
  const originalEnv = { ...process.env };

  beforeEach(() => {
    tempDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ansible-venv-test-'));
    process.env = { ...originalEnv };
  });

  afterEach(() => {
    process.env = { ...originalEnv };
    try {
      fs.rmSync(tempDir, { recursive: true, force: true });
    } catch {
      // ignore cleanup error
    }
  });

  describe('REQUIRED_VENV_PACKAGES', () => {
    it('contains the expected core and WinRM packages', () => {
      assert.deepEqual(REQUIRED_VENV_PACKAGES, [
        'ansible-core',
        'pywinrm',
        'requests',
        'jmespath',
        'cryptography',
        'netaddr',
      ]);
    });
  });

  describe('getAnsibleVenvPath', () => {
    it('returns process.env.ANSIBLE_VENV_PATH if set', () => {
      process.env.ANSIBLE_VENV_PATH = '/custom/path/ansible-venv';
      assert.equal(getAnsibleVenvPath(), '/custom/path/ansible-venv');
    });

    it('defaults to <cwd>/data/ansible-venv when ANSIBLE_VENV_PATH is not set', () => {
      delete process.env.ANSIBLE_VENV_PATH;
      const expected = path.resolve(process.cwd(), 'data', 'ansible-venv');
      assert.equal(getAnsibleVenvPath(), expected);
    });
  });

  describe('findOrBootstrapUv', () => {
    it('returns uv from customDataDir if it already exists there', async () => {
      const binDir = path.join(tempDir, 'bin');
      fs.mkdirSync(binDir, { recursive: true });
      const fakeUvPath = path.join(binDir, 'uv');
      fs.writeFileSync(fakeUvPath, '#!/bin/sh\necho "uv 0.5.0"', { mode: 0o755 });

      const uv = await findOrBootstrapUv({ customDataDir: tempDir, downloadIfMissing: false });
      assert.equal(uv, fakeUvPath);
    });

    it('returns system uv if present and no local binary exists', async () => {
      // Hermetic: put a fake uv on PATH instead of depending on the host
      // having one installed (CI runners do not).
      const systemBin = path.join(tempDir, 'system-bin');
      const systemUv = path.join(systemBin, 'uv');
      writeExecutable(systemUv, '#!/bin/sh\n');
      const originalPath = process.env.PATH;
      process.env.PATH = `${systemBin}${path.delimiter}${originalPath || ''}`;
      try {
        const uv = await findOrBootstrapUv({ customDataDir: tempDir, downloadIfMissing: false });
        assert.equal(uv, systemUv);
        assert.equal(fs.existsSync(uv), true);
      } finally {
        process.env.PATH = originalPath;
      }
    });

    it('throws error if missing and downloadIfMissing is false', async () => {
      process.env.PATH = path.join(tempDir, 'empty-bin');
      process.env.HOME = path.join(tempDir, 'fake-home');
      fs.mkdirSync(process.env.PATH, { recursive: true });

      await assert.rejects(
        async () => {
          await findOrBootstrapUv({ customDataDir: tempDir, downloadIfMissing: false });
        },
        /uv binary not found/i
      );
    });

    it('returns a uv found in the standard HOME fallback paths when which fails', async () => {
      const fakeHome = path.join(tempDir, 'fake-home');
      const fallbackUv = path.join(fakeHome, '.local', 'bin', 'uv');
      writeExecutable(fallbackUv, '#!/bin/sh\n');
      const emptyBin = path.join(tempDir, 'empty-bin');
      fs.mkdirSync(emptyBin, { recursive: true });

      process.env.HOME = fakeHome;
      // Include an empty PATH segment to exercise the `dir.trim()` guard.
      process.env.PATH = `${emptyBin}::${path.join(tempDir, 'another-empty-bin')}`;

      const uv = await findOrBootstrapUv({ customDataDir: tempDir, downloadIfMissing: false });
      assert.equal(uv, fallbackUv);
    });

    it('returns the uv reported by which when it exists', async () => {
      const fakeBin = path.join(tempDir, 'fake-bin');
      const fakeUv = path.join(fakeBin, 'uv');
      writeExecutable(fakeUv, '#!/bin/sh\n');

      process.env.HOME = path.join(tempDir, 'fake-home');
      process.env.PATH = `${fakeBin}${path.delimiter}${originalEnv.PATH ?? ''}`;

      const uv = await findOrBootstrapUv({ customDataDir: tempDir, downloadIfMissing: false });
      assert.equal(uv, fakeUv);
    });

    it('continues past which when it prints nothing', async () => {
      const fakeBin = path.join(tempDir, 'fake-bin');
      writeExecutable(path.join(fakeBin, 'which'), '#!/bin/sh\nexit 0\n');
      const fakeHome = path.join(tempDir, 'fake-home');
      const fallbackUv = path.join(fakeHome, '.cargo', 'bin', 'uv');
      writeExecutable(fallbackUv, '#!/bin/sh\n');

      process.env.HOME = fakeHome;
      process.env.PATH = fakeBin;

      const uv = await findOrBootstrapUv({ customDataDir: tempDir, downloadIfMissing: false });
      assert.equal(uv, fallbackUv);
    });

    it('continues past which when the reported path does not exist', async () => {
      const fakeBin = path.join(tempDir, 'fake-bin');
      const missingUv = path.join(tempDir, 'missing', 'uv');
      writeExecutable(path.join(fakeBin, 'which'), `#!/bin/sh\necho "${missingUv}"\n`);
      const fakeHome = path.join(tempDir, 'fake-home');
      const fallbackUv = path.join(fakeHome, '.local', 'bin', 'uv');
      writeExecutable(fallbackUv, '#!/bin/sh\n');

      process.env.HOME = fakeHome;
      process.env.PATH = fakeBin;

      const uv = await findOrBootstrapUv({ customDataDir: tempDir, downloadIfMissing: false });
      assert.equal(uv, fallbackUv);
    });

    it('throws when PATH is empty and no uv candidate exists', async () => {
      process.env.HOME = path.join(tempDir, 'fake-home');
      process.env.PATH = '';

      await assert.rejects(
        () => findOrBootstrapUv({ customDataDir: tempDir, downloadIfMissing: false }),
        /uv binary not found/i
      );
    });

    it('wraps installer failures in an informative error', async () => {
      const fakeBin = path.join(tempDir, 'fake-bin');
      writeExecutable(path.join(fakeBin, 'curl'), '#!/bin/sh\necho "#!/bin/sh"\n');
      writeExecutable(path.join(fakeBin, 'sh'), '#!/bin/sh\nexit 1\n');

      process.env.HOME = path.join(tempDir, 'fake-home');
      process.env.PATH = fakeBin;

      await assert.rejects(
        () => findOrBootstrapUv({ customDataDir: tempDir, downloadIfMissing: true }),
        /Failed to bootstrap uv standalone binary/
      );
    });

    it('throws when the installer succeeds but the uv binary is missing', async () => {
      const fakeBin = path.join(tempDir, 'fake-bin');
      writeExecutable(path.join(fakeBin, 'curl'), '#!/bin/sh\necho "#!/bin/sh"\n');
      writeExecutable(path.join(fakeBin, 'sh'), '#!/bin/sh\nexit 0\n');

      process.env.HOME = path.join(tempDir, 'fake-home');
      process.env.PATH = fakeBin;

      await assert.rejects(
        () => findOrBootstrapUv({ customDataDir: tempDir, downloadIfMissing: true }),
        /uv installation completed but binary not found/
      );
    });

    it('returns the downloaded uv even when chmod fails', async (t) => {
      const fakeBin = path.join(tempDir, 'fake-bin');
      writeExecutable(
        path.join(fakeBin, 'curl'),
        `#!/bin/sh
cat <<'INSTALL'
mkdir -p "$UV_INSTALL_DIR"
printf '#!/bin/sh\\necho uv\\n' > "$UV_INSTALL_DIR/uv"
INSTALL
`
      );

      process.env.HOME = path.join(tempDir, 'fake-home');
      process.env.PATH = fakeBin;

      t.mock.method(fs, 'chmodSync', () => {
        throw new Error('EACCES: permission denied');
      });

      const downloadedUv = await findOrBootstrapUv({
        customDataDir: tempDir,
        downloadIfMissing: true,
      });

      assert.equal(downloadedUv, path.join(tempDir, 'bin', 'uv'));
      assert.equal(fs.existsSync(downloadedUv), true);
    });

    it('downloads standalone uv to customDataDir/bin/uv when missing and download enabled', async () => {
      const fakeBin = path.join(tempDir, 'fake-bin');
      writeExecutable(
        path.join(fakeBin, 'curl'),
        `#!/bin/sh
cat <<'INSTALL'
mkdir -p "$UV_INSTALL_DIR"
printf '#!/bin/sh\\necho uv\\n' > "$UV_INSTALL_DIR/uv"
INSTALL
`
      );

      process.env.HOME = path.join(tempDir, 'fake-home');
      process.env.PATH = fakeBin;

      const downloadedUv = await findOrBootstrapUv({
        customDataDir: tempDir,
        downloadIfMissing: true,
      });

      assert.equal(downloadedUv, path.join(tempDir, 'bin', 'uv'));
      assert.equal(fs.existsSync(downloadedUv), true);
      const stat = fs.statSync(downloadedUv);
      assert.ok((stat.mode & 0o111) > 0, 'Downloaded uv binary must be executable');
    });
  });

  describe('getAnsibleExecutionEnv', () => {
    it('prepends venv bin directory to PATH and sets VIRTUAL_ENV', () => {
      const venvPath = path.resolve(process.cwd(), 'data', 'ansible-venv');
      const venvBin = path.join(venvPath, 'bin');

      const baseEnv = { PATH: '/usr/bin:/bin', FOO: 'bar' };
      const env = getAnsibleExecutionEnv(baseEnv);

      assert.equal(env.VIRTUAL_ENV, venvPath);
      assert.equal(env.PATH, `${venvBin}:/usr/bin:/bin`);
      assert.equal(env.FOO, 'bar');
    });

    it('handles empty or undefined PATH in baseEnv', () => {
      const venvPath = path.resolve(process.cwd(), 'data', 'ansible-venv');
      const venvBin = path.join(venvPath, 'bin');

      const env = getAnsibleExecutionEnv({});
      assert.equal(env.VIRTUAL_ENV, venvPath);
      assert.equal(env.PATH, venvBin);
    });
  });

  describe('ensureAnsibleVenv', () => {
    it('creates venv and installs packages if ansible is missing', async () => {
      const fakeVenvDir = path.join(tempDir, 'fake-venv');
      const binDir = path.join(fakeVenvDir, 'bin');
      fs.mkdirSync(binDir, { recursive: true });

      const fakeUv = path.join(tempDir, 'mock-uv');
      fs.writeFileSync(
        fakeUv,
        `#!/bin/sh
cmd="$1"
if [ "$cmd" = "venv" ]; then
  mkdir -p "$2/bin"
  touch "$2/bin/python"
  touch "$2/bin/ansible"
  touch "$2/bin/ansible-playbook"
  touch "$2/bin/ansible-vault"
  chmod +x "$2/bin/"*
elif [ "$cmd" = "pip" ]; then
  exit 0
fi
`,
        { mode: 0o755 }
      );

      const info = await ensureAnsibleVenv({
        uvPath: fakeUv,
        venvPath: fakeVenvDir,
      });

      assert.equal(info.venvPath, fakeVenvDir);
      assert.equal(info.binDir, binDir);
      assert.equal(info.ansibleBinary, path.join(binDir, 'ansible'));
      assert.equal(info.ansiblePlaybookBinary, path.join(binDir, 'ansible-playbook'));
      assert.equal(info.ansibleVaultBinary, path.join(binDir, 'ansible-vault'));
      assert.equal(info.pythonBinary, path.join(binDir, 'python'));
      assert.deepEqual(info.installedPackages, REQUIRED_VENV_PACKAGES);
    });

    it('skips installation if ansible binary already exists in venv', async () => {
      const fakeVenvDir = path.join(tempDir, 'existing-venv');
      const binDir = path.join(fakeVenvDir, 'bin');
      fs.mkdirSync(binDir, { recursive: true });
      fs.writeFileSync(path.join(binDir, 'ansible'), '#!/bin/sh\n', { mode: 0o755 });
      fs.writeFileSync(path.join(binDir, 'ansible-playbook'), '#!/bin/sh\n', { mode: 0o755 });
      fs.writeFileSync(path.join(binDir, 'ansible-vault'), '#!/bin/sh\n', { mode: 0o755 });
      fs.writeFileSync(path.join(binDir, 'python'), '#!/bin/sh\n', { mode: 0o755 });

      const info = await ensureAnsibleVenv({
        uvPath: '/non/existent/uv',
        venvPath: fakeVenvDir,
      });

      assert.equal(info.venvPath, fakeVenvDir);
      assert.equal(info.ansibleBinary, path.join(binDir, 'ansible'));
    });

    it('falls back to ANSIBLE_VENV_PATH when no venv path is passed', async () => {
      const existingVenv = path.join(tempDir, 'env-venv');
      const binDir = path.join(existingVenv, 'bin');
      fs.mkdirSync(binDir, { recursive: true });
      fs.writeFileSync(path.join(binDir, 'ansible'), '#!/bin/sh\n', { mode: 0o755 });
      process.env.ANSIBLE_VENV_PATH = existingVenv;

      const info = await ensureAnsibleVenv({ uvPath: '/non/existent/uv' });

      assert.equal(info.venvPath, existingVenv);
      assert.equal(info.binDir, binDir);
    });

    it('rejects when uv venv fails and passes the venv path through', async () => {
      const fakeVenvDir = path.join(tempDir, 'broken-venv');
      const logFile = path.join(tempDir, 'uv-venv.log');
      const fakeUv = path.join(tempDir, 'uv-fail-venv');
      writeExecutable(
        fakeUv,
        `#!/bin/sh
echo "$@" >> "${logFile}"
if [ "$1" = "venv" ]; then
  exit 1
fi
exit 0
`
      );

      await assert.rejects(
        () => ensureAnsibleVenv({ uvPath: fakeUv, venvPath: fakeVenvDir }),
        /Command failed/
      );

      const log = fs.readFileSync(logFile, 'utf-8');
      assert.match(log, /^venv /m);
      assert.ok(log.includes(fakeVenvDir), 'uv venv must receive the requested venv path');
    });

    it('rejects when uv pip install fails and passes the python binary and packages through', async () => {
      const fakeVenvDir = path.join(tempDir, 'pip-fail-venv');
      const binDir = path.join(fakeVenvDir, 'bin');
      const logFile = path.join(tempDir, 'uv-pip.log');
      const fakeUv = path.join(tempDir, 'uv-fail-pip');
      writeExecutable(
        fakeUv,
        `#!/bin/sh
echo "$@" >> "${logFile}"
if [ "$1" = "venv" ]; then
  mkdir -p "$2/bin"
  touch "$2/bin/python"
  exit 0
fi
if [ "$1" = "pip" ]; then
  exit 1
fi
exit 0
`
      );

      await assert.rejects(
        () => ensureAnsibleVenv({ uvPath: fakeUv, venvPath: fakeVenvDir }),
        /Command failed/
      );

      const log = fs.readFileSync(logFile, 'utf-8');
      assert.match(log, /^pip install --python /m);
      assert.ok(log.includes(path.join(binDir, 'python')), 'uv pip must target the venv python');
      for (const pkg of REQUIRED_VENV_PACKAGES) {
        assert.ok(log.includes(pkg), `uv pip must install ${pkg}`);
      }
    });

    it('resolves uv via findOrBootstrapUv when no uv path is passed', async () => {
      const originalCwd = process.cwd();
      const fakeUv = path.join(tempDir, 'data', 'bin', 'uv');
      writeExecutable(
        fakeUv,
        `#!/bin/sh
if [ "$1" = "venv" ]; then
  mkdir -p "$2/bin"
  touch "$2/bin/python"
fi
exit 0
`
      );
      const freshVenv = path.join(tempDir, 'fresh-venv');

      process.chdir(tempDir);
      try {
        const info = await ensureAnsibleVenv({ venvPath: freshVenv });
        assert.equal(info.venvPath, freshVenv);
        assert.equal(info.binDir, path.join(freshVenv, 'bin'));
      } finally {
        process.chdir(originalCwd);
      }
    });
  });
});
