import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import React from 'react';
import { renderToString } from 'react-dom/server';
import { HostProfilesPage, countProfileResources, type HostProfilesPageState } from './HostProfilesPage.tsx';
import { DatacenterSettingsView } from './DatacenterSettingsView.tsx';
import { findDatacenterSettingPage, formatDatacenterRoute, getDatacenterSettingPages } from '../utils/navigationViewModel.ts';
import {
  EMPTY_PROFILE_FORM, HOST_PROFILES_COMPLIANCE_ENDPOINT, HOST_PROFILES_ENDPOINT, HOST_PROFILES_MAX_BODY_BYTES,
  assignHostToProfile, buildProfileInputFromForm, cleanMountPath, compileProfileTask, createHostProfile, deleteHostProfile,
  describeHostProfilesApiError, emptyComplianceReport, formatMountRules, formatPackageRules, formatServiceRules, formatSysctlRules,
  listHostProfiles, loadProfileCompliance, normalizeProfileInput, parseCompileResult, parseCompileStep, parseCompileTask,
  parseComplianceHost, parseComplianceItem, parseComplianceReport, parseComplianceSummary, parseHostProfile, parseHostProfileList,
  parseHostProfileListResponse, parseHostProfilesError, parseHostProfilesJson, parseMountRules, parsePackageRules, parseProfileAssignment,
  parseServiceRules, parseSysctlRules, profileToForm, unassignHostFromProfile, updateHostProfile, validateHostId, validateIdentifier,
  validateProfileInput, type ComplianceReport, type HostProfile, type HostProfileInput, type HostProfilesFetcher,
} from '../utils/hostProfiles.ts';

const profileA: HostProfile = {
  id: 'prof_1', name: 'web-server', description: 'Public web baseline',
  packages: { nginx: 'present', telnet: 'absent' },
  services: { nginx: { state: 'active', enabled: true }, sshd: { state: 'active' } },
  mounts: [{ target: '/data', fstype: 'ext4' }, { target: '/srv/nfs' }],
  sysctls: { 'net.ipv4.ip_forward': '1', 'vm.swappiness': '10' },
  createdAt: '2026-12-25T10:00:00Z', updatedAt: '2026-12-25T10:00:00Z',
};
const profileB: HostProfile = {
  ...profileA, id: 'prof_2', name: 'db-server', description: 'Database baseline',
  packages: { postgresql: 'present' }, services: { postgresql: { state: 'active', enabled: true } },
  mounts: [{ target: '/var/lib/postgresql', fstype: 'zfs' }], sysctls: { 'vm.swappiness': '1' },
};
const inputA: HostProfileInput = {
  name: 'web-server', description: 'Public web baseline', packages: profileA.packages,
  services: profileA.services, mounts: profileA.mounts, sysctls: profileA.sysctls,
};
const compliance: ComplianceReport = {
  generatedAt: '2026-12-25T10:00:00Z',
  summary: { hosts: 2, compliant: 1, drifted: 1, unknown: 0 },
  hosts: [
    {
      hostId: 'node-150', hostname: 'web-150', group: 'tag:host', profileId: 'prof_1', status: 'drifted',
      driftedCount: 1, matchedCount: 1, unknownCount: 0,
      items: [
        { kind: 'package', name: 'nginx', desired: 'present', actual: 'present', status: 'compliant' },
        { kind: 'service', name: 'nginx', desired: 'active', actual: 'inactive', status: 'drifted', detail: 'unit is inactive' },
      ],
      warnings: ['packages section partial'],
    },
    {
      hostId: 'node-161', hostname: 'db-161', group: 'tag:db', profileId: 'prof_2', status: 'compliant',
      driftedCount: 0, matchedCount: 2, unknownCount: 0,
      items: [{ kind: 'sysctl', name: 'vm.swappiness', desired: '1', actual: '1', status: 'compliant' }],
      warnings: [],
    },
  ],
};

const jsonResponse = (body: unknown, status = 200): Response =>
  ({ ok: status >= 200 && status < 300, status, statusText: status >= 400 ? 'Error' : 'OK', text: async () => JSON.stringify(body), json: async () => body }) as unknown as Response;
const textResponse = (body: string, status = 200): Response =>
  ({ ok: status >= 200 && status < 300, status, statusText: status >= 400 ? 'Error' : 'OK', text: async () => body }) as unknown as Response;

type FetchCall = { url: string; method: string; contentType: string; body: string };
async function withFetch<T>(
  handler: (url: string, init?: RequestInit) => Response | Promise<Response>,
  fn: () => Promise<T>,
): Promise<{ result: T; calls: FetchCall[] }> {
  const original = globalThis.fetch, calls: FetchCall[] = [];
  globalThis.fetch = (async (input: any, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : String(input?.url ?? input);
    const headers = (init?.headers ?? {}) as Record<string, string>;
    calls.push({ url, method: (init?.method || 'GET').toUpperCase(), contentType: headers['Content-Type'] || headers['content-type'] || '', body: typeof init?.body === 'string' ? init.body : '' });
    return handler(url, init);
  }) as typeof fetch;
  try { return { result: await fn(), calls }; } finally { globalThis.fetch = original; }
}

const plain = (html: string): string => html.replace(/<!--.*?-->/g, '');
const renderPage = (initialState?: Partial<HostProfilesPageState>, fetcher?: HostProfilesFetcher): string =>
  plain(renderToString(<HostProfilesPage initialState={initialState} fetcher={fetcher} />));
const tagFor = (html: string, testId: string): string => (html.match(new RegExp(`<[^>]*data-testid="${testId}"[^>]*>`)) || [''])[0];
const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);
const assertHasAll = (html: string, needles: string[]): void => { for (const n of needles) assert.ok(html.includes(n), `missing ${n}`); };

test('parsers decode valid payloads and tolerate malformed shapes', () => {
  const profile = parseHostProfile({
    ...profileA, name: ' web-server ', description: ' desc ',
    packages: { nginx: 'present', bogus: 'maybe', '': 'present', telnet: 'absent' },
    services: { nginx: { state: 'ACTIVE', enabled: true }, bad: { state: 'running' }, empty: null },
    mounts: [{ target: ' /data ', fstype: 'EXT4' }, { target: '' }, null, { target: '/srv' }],
    sysctls: { ' vm.swappiness ': ' 10 ', blank: '   ', num: 5 },
  });
  assert.ok(profile);
  assert.equal(profile.id, 'prof_1');
  assert.equal(profile.name, 'web-server');
  assert.equal(profile.description, 'desc');
  assert.deepEqual(profile.packages, { nginx: 'present', telnet: 'absent' });
  assert.deepEqual(profile.services.nginx, { state: 'active', enabled: true });
  assert.deepEqual(profile.services.bad, {});
  assert.deepEqual(profile.mounts, [{ target: '/data', fstype: 'ext4' }, { target: '/srv' }]);
  assert.deepEqual(profile.sysctls, { 'vm.swappiness': '10' });
  assert.equal(parseHostProfile({ ...profileA, packages: 'nope', services: 'nope', mounts: 'nope', sysctls: 'nope' })?.mounts.length, 0);
  for (const bad of [null, undefined, [], 'text', 42, { id: 'x' }, { name: 'x' }]) assert.equal(parseHostProfile(bad), null);

  assert.equal(parseHostProfileList({ profiles: [profileA, null, { id: 'x' }, profileB] }).length, 2);
  assert.equal(parseHostProfileList([profileA]).length, 1);
  assert.deepEqual(parseHostProfileList({ profiles: 'nope' }), []);
  assert.deepEqual(parseHostProfileList(null), []);
  assert.equal(parseHostProfileListResponse({ profiles: [profileA] }).count, 1);
  assert.equal(parseHostProfileListResponse({ profiles: [profileA], count: 5 }).count, 5);
  assert.deepEqual(parseHostProfileListResponse('bad'), { profiles: [], count: 0 });

  assert.deepEqual(parseProfileAssignment({ profileId: ' prof_1 ', hostId: ' node-150 ', assignedAt: '2026-12-25T10:00:00Z' }), { profileId: 'prof_1', hostId: 'node-150', assignedAt: '2026-12-25T10:00:00Z' });
  assert.deepEqual(parseProfileAssignment({ profileId: 'p', hostId: 'h' }), { profileId: 'p', hostId: 'h' });
  for (const bad of [null, {}, { profileId: 'p' }, { hostId: 'h' }]) assert.equal(parseProfileAssignment(bad), null);

  assert.deepEqual(parseComplianceItem({ kind: ' package ', name: ' nginx ', desired: ' present ', actual: 'absent', status: 'MATCHED', detail: ' ok ' }), { kind: 'package', name: 'nginx', desired: 'present', actual: 'absent', status: 'compliant', detail: 'ok' });
  assert.equal(parseComplianceItem({ kind: 'package', name: 'nginx', status: 'weird' })?.status, 'unknown');
  assert.equal(parseComplianceItem({ kind: 'package' }), null);
  assert.equal(parseComplianceItem(null), null);
  const host = parseComplianceHost({
    hostId: ' node-1 ', hostname: ' h1 ', group: ' g ', profileId: ' prof_1 ', status: 'DRIFTED',
    items: [null, { kind: 'package', name: 'nginx', status: 'drifted' }, { kind: 'service', name: 'sshd', status: 'compliant' }],
    warnings: [7, ' ', ' cached section missing ', { bad: true }],
  });
  assert.ok(host);
  assert.deepEqual([host.hostId, host.hostname, host.status, host.driftedCount, host.matchedCount, host.unknownCount], ['node-1', 'h1', 'drifted', 1, 1, 0]);
  assert.deepEqual(host.warnings, ['cached section missing']);
  assert.equal(parseComplianceHost({ hostname: 'only-name' })?.hostId, 'only-name');
  assert.equal(parseComplianceHost({}), null);
  assert.equal(parseComplianceHost('bad'), null);

  const oddReport = parseComplianceReport({ generatedAt: 5, hosts: [null, {}, compliance.hosts[0]], summary: { hosts: -1, compliant: 9 } });
  assert.deepEqual([oddReport.generatedAt, oddReport.hosts.length, oddReport.summary.hosts, oddReport.summary.drifted, oddReport.summary.compliant, oddReport.summary.unknown], ['', 1, 1, 1, 9, 0]);
  assert.deepEqual(parseComplianceSummary(null), { hosts: 0, compliant: 0, drifted: 0, unknown: 0 });
  for (const bad of [null, undefined, [], 'text', 7]) assert.deepEqual(parseComplianceReport(bad), emptyComplianceReport());
  const fresh = emptyComplianceReport(); fresh.hosts.push(compliance.hosts[0]);
  assert.equal(emptyComplianceReport().hosts.length, 0);

  assert.deepEqual(parseCompileStep({ name: ' past ', module: ' ansible.builtin.package ', params: { name: 'nginx', state: 'present' } }), { name: 'past', module: 'ansible.builtin.package', params: { name: 'nginx', state: 'present' } });
  assert.deepEqual(parseCompileStep({ name: 'no params', module: 'ansible.builtin.service' }), { name: 'no params', module: 'ansible.builtin.service', params: {} });
  assert.equal(parseCompileStep({ name: 'missing module' }), null);
  assert.equal(parseCompileStep('bad'), null);
  assert.deepEqual(parseCompileTask({ name: ' task ', steps: [null, { name: 'a', module: 'm' }] }), { name: 'task', steps: [{ name: 'a', module: 'm', params: {} }] });
  assert.equal(parseCompileTask({ name: '' }), null);
  assert.equal(parseCompileTask(null), null);
  assert.deepEqual(parseCompileTask({ name: 'empty' }), { name: 'empty', steps: [] });
  assert.deepEqual(parseCompileResult({ profileId: 'prof_1', hostId: 'node-1', task: { name: 'apply', steps: [] } }), { profileId: 'prof_1', hostId: 'node-1', task: { name: 'apply', steps: [] } });
  assert.equal(parseCompileResult({ profileId: 'prof_1', hostId: 'node-1' }), null);
  assert.equal(parseCompileResult(null), null);

  assert.equal(parseHostProfilesError({ error: ' bad ' }), 'bad');
  assert.equal(parseHostProfilesError({ message: 'msg' }), 'msg');
  assert.equal(parseHostProfilesError({ success: true }), '');
  assert.equal(parseHostProfilesError(null), '');
  assert.equal(parseHostProfilesJson('{'), undefined);
  assert.deepEqual(parseHostProfilesJson('{"ok":true}'), { ok: true });
});

test('rule-text helpers convert, validate and never echo rejected input', () => {
  const secret = 'SECRET_SHOULD_NOT_ECHO';
  assert.deepEqual(parsePackageRules('# comment\n nginx: present\ncurl=absent\n'), { ok: true, value: { nginx: 'present', curl: 'absent' } });
  assert.deepEqual(parsePackageRules(''), { ok: true, value: {} });
  for (const [line, pattern] of [
    ['nginx', /expected "name: present"/], ['nginx:', /expected "name: present"/],
    [`${secret} no: present`, /invalid package name/], [`nginx: ${secret}`, /state must be present or absent/],
  ] as Array<[string, RegExp]>) {
    const res = parsePackageRules(line);
    assert.equal(res.ok, false);
    if (!res.ok) { assert.match(res.error, pattern); assert.equal(res.error.includes(secret), false); }
  }
  assert.equal(parsePackageRules('bad\nnginx: present').ok, false);

  assert.deepEqual(parseServiceRules('nginx: active enabled=true\nsshd: inactive enabled=false\ncron: active\n'), {
    ok: true, value: { nginx: { state: 'active', enabled: true }, sshd: { state: 'inactive', enabled: false }, cron: { state: 'active' } },
  });
  for (const bad of ['nginx', 'nginx:', 'nginx: running', 'nginx: active enabled=yes', `-${secret}: active`, 'nginx: active junk']) {
    const res = parseServiceRules(bad);
    assert.equal(res.ok, false);
    if (!res.ok) assert.equal(res.error.includes(secret), false);
  }

  assert.deepEqual(parseMountRules('/data//sub\n/srv/./nfs ext4'), { ok: true, value: [{ target: '/data/sub' }, { target: '/srv/nfs', fstype: 'ext4' }] });
  assert.deepEqual(parseMountRules('/var/log/ ext4'), { ok: true, value: [{ target: '/var/log', fstype: 'ext4' }] });
  assert.deepEqual([cleanMountPath('/var//log/./'), cleanMountPath('/a/b/../c'), cleanMountPath('/')], ['/var/log', '/a/c', '/']);
  for (const [line, pattern] of [
    ['relative/path', /absolute path/], ['/../../etc', /must not contain "\.\."/],
    ['/data ext4 extra', /expected "\/path \[fstype\]"/], ['/data bad$fstype', /invalid fstype/], [`/${'a'.repeat(4097)}`, /absolute path/],
  ] as Array<[string, RegExp]>) {
    const res = parseMountRules(line);
    assert.equal(res.ok, false);
    if (!res.ok) assert.match(res.error, pattern);
  }

  assert.deepEqual(parseSysctlRules(' net.ipv4.ip_forward = 1 \nvm.swappiness=10\nkernel.domainname=a=b'), { ok: true, value: { 'net.ipv4.ip_forward': '1', 'vm.swappiness': '10', 'kernel.domainname': 'a=b' } });
  for (const [line, pattern] of [
    ['noequals', /expected "key=value"/], ['=value', /expected "key=value"/], ['-bad.key=1', /invalid sysctl key/],
    ['kernel.pid_max=', /value must be/], [`kernel.pid_max=${'9'.repeat(129)}`, /value must be/], ['kernel.pid_max=1\u0001', /value must be/],
  ] as Array<[string, RegExp]>) {
    const res = parseSysctlRules(line);
    assert.equal(res.ok, false);
    if (!res.ok) assert.match(res.error, pattern);
  }

  assert.equal(formatPackageRules({ z: 'present', a: 'absent' }), 'a: absent\nz: present');
  assert.equal(formatServiceRules({ b: { state: 'inactive' }, a: { state: 'active', enabled: true } }), 'a: active enabled=true\nb: inactive');
  assert.equal(formatMountRules([{ target: '/data', fstype: 'ext4' }, { target: '/srv' }]), '/data ext4\n/srv');
  assert.equal(formatSysctlRules({ b: '2', a: '1' }), 'a=1\nb=2');
  assert.deepEqual(profileToForm(profileA), {
    name: 'web-server', description: 'Public web baseline', packages: 'nginx: present\ntelnet: absent',
    services: 'nginx: active enabled=true\nsshd: active', mounts: '/data ext4\n/srv/nfs', sysctls: 'net.ipv4.ip_forward=1\nvm.swappiness=10',
  });

  assert.equal(validateProfileInput(inputA), null);
  assert.equal(validateProfileInput({ name: 'a', description: '', packages: {}, services: {}, mounts: [], sysctls: {} }), null);
  for (const [patch, pattern] of [
    [{ name: '' }, /Profile name/], [{ name: `${secret}${'x'.repeat(130)}` }, /Profile name/], [{ name: '-leading' }, /Profile name/],
    [{ description: 'x'.repeat(1025) }, /description/], [{ description: `${secret}\u0001` }, /control characters/],
    [{ packages: { nginx: 'maybe' } }, /Package rules/], [{ packages: 'nope' }, /Package rules/],
    [{ services: { nginx: { state: 'running' } } }, /Service rules/], [{ services: { nginx: { state: 'active', enabled: 'yes' } } }, /enabled flag/],
    [{ mounts: [{ target: 'relative' }] }, /Mount target/], [{ mounts: [{ target: '/a/../b' }] }, /Mount target/],
    [{ mounts: [{ target: '/data', fstype: 'bad type' }] }, /fstype/],
    [{ sysctls: { 'bad key': '1' } }, /Sysctl keys/], [{ sysctls: { 'vm.swappiness': '' } }, /Sysctl values/],
  ] as Array<[Record<string, unknown>, RegExp]>) {
    const err = validateProfileInput({ ...inputA, ...patch }) ?? '';
    assert.match(err, pattern);
    assert.equal(err.includes(secret), false);
  }

  assert.equal(buildProfileInputFromForm({ ...EMPTY_PROFILE_FORM, name: 'web', packages: 'nginx: present', services: 'nginx: active enabled=false', mounts: '/data ext4', sysctls: 'vm.swappiness=10' }).ok, true);
  const badForm = buildProfileInputFromForm({ ...EMPTY_PROFILE_FORM, name: secret, packages: `${secret}: maybe` });
  assert.equal(badForm.ok, false);
  if (!badForm.ok) { assert.match(badForm.error, /state must be present or absent/); assert.equal(badForm.error.includes(secret), false); }
  assert.equal(buildProfileInputFromForm({ ...EMPTY_PROFILE_FORM, name: 'web', description: secret, packages: `${secret}: maybe` }).ok, false);
  assert.equal(buildProfileInputFromForm({ ...EMPTY_PROFILE_FORM, name: 'web', sysctls: 'bad' }).ok, false);

  assert.equal(validateHostId('node-150.lan'), null);
  assert.equal(validateHostId('node@dc:1'), null);
  assert.equal(validateIdentifier('project-1'), null);
  for (const [val, pattern] of [['-project', /must match/], ['', /required/], ['-node', /must match/], ['node/path', /must match/], [`${secret} ${'x'.repeat(130)}`, /must match/]] as Array<[string, RegExp]>) {
    assert.match(validateHostId(val) ?? '', pattern);
  }
  assert.equal(normalizeProfileInput({ ...inputA, name: ' web ', mounts: [{ target: '/a//b/', fstype: 'EXT4' }] }).mounts[0].target, '/a/b');
});

test('API callers use exact /api/profiles* paths, methods, headers and payloads', async () => {
  const list = await withFetch(() => jsonResponse({ profiles: [profileA], count: 1 }), () => listHostProfiles());
  assert.equal(list.result.ok && list.result.data.count, 1);
  assert.deepEqual(list.calls.map(c => [c.method, c.url, c.body]), [['GET', '/api/profiles', '']]);
  assert.equal((await withFetch(() => jsonResponse({ profiles: [], count: 0 }), () => listHostProfiles())).result.ok, true);
  const arr = await withFetch(() => jsonResponse([profileA]), () => listHostProfiles());
  assert.equal(arr.result.ok && arr.result.data.profiles[0].id, 'prof_1');

  const created = await withFetch(() => jsonResponse({ ...profileA, id: 'prof_9' }, 201), () => createHostProfile(inputA));
  assert.equal(created.result.ok && created.result.data.id, 'prof_9');
  assert.deepEqual([created.calls[0].method, created.calls[0].url, created.calls[0].contentType], ['POST', '/api/profiles', 'application/json']);
  assert.deepEqual(JSON.parse(created.calls[0].body), inputA);

  const updated = await withFetch(() => jsonResponse({ ...profileA, name: 'renamed' }), () => updateHostProfile('prof_1', { ...inputA, name: 'renamed' }));
  assert.equal(updated.result.ok, true);
  assert.deepEqual([updated.calls[0].method, updated.calls[0].url, updated.calls[0].contentType], ['PUT', '/api/profiles/prof_1', 'application/json']);
  assert.equal(JSON.parse(updated.calls[0].body).name, 'renamed');

  const deleted = await withFetch(() => jsonResponse({ success: true }), () => deleteHostProfile('prof_1'));
  assert.equal(deleted.result.ok && deleted.result.data, null);
  assert.deepEqual(deleted.calls.map(c => [c.method, c.url]), [['DELETE', '/api/profiles/prof_1']]);

  const assigned = await withFetch(() => jsonResponse({ profileId: 'prof_1', hostId: 'node-150', assignedAt: '2026-12-25T10:00:00Z' }, 201), () => assignHostToProfile('prof_1', ' node-150 '));
  assert.equal(assigned.result.ok && assigned.result.data.hostId, 'node-150');
  assert.deepEqual([assigned.calls[0].method, assigned.calls[0].url, assigned.calls[0].contentType], ['POST', '/api/profiles/prof_1/hosts/node-150', 'application/json']);

  const unassigned = await withFetch(() => jsonResponse({ success: true }), () => unassignHostFromProfile('prof_1', 'node-150'));
  assert.equal(unassigned.result.ok, true);
  assert.deepEqual(unassigned.calls.map(c => [c.method, c.url]), [['DELETE', '/api/profiles/prof_1/hosts/node-150']]);

  const rep = await withFetch(() => jsonResponse(compliance), () => loadProfileCompliance());
  assert.equal(rep.result.ok && rep.result.data.hosts.length, 2);
  assert.deepEqual(rep.calls.map(c => [c.method, c.url]), [['GET', HOST_PROFILES_COMPLIANCE_ENDPOINT]]);

  const compiled = await withFetch(
    () => jsonResponse({ profileId: 'prof_1', hostId: 'node-150', task: { name: 'apply host profile web-server to node-150', steps: [{ name: 'ensure package nginx present', module: 'ansible.builtin.package', params: { name: 'nginx', state: 'present' } }] } }),
    () => compileProfileTask('prof_1', 'node-150'),
  );
  assert.equal(compiled.result.ok && compiled.result.data.task.steps.length, 1);
  assert.deepEqual([compiled.calls[0].method, compiled.calls[0].url, compiled.calls[0].contentType], ['POST', '/api/profiles/prof_1/compile/node-150', 'application/json']);

  const allUrls = [list, created, updated, deleted, assigned, unassigned, rep, compiled].flatMap(r => r.calls.map(c => c.url));
  assert.ok(allUrls.every(url => url.startsWith(HOST_PROFILES_ENDPOINT)));
  assert.equal(allUrls.some(url => url.toLowerCase().includes('execute') || url.includes('/queue')), false);

  let badFetches = 0;
  const countFetch: HostProfilesFetcher = async () => { badFetches += 1; return jsonResponse({}); };
  const badAssign = await assignHostToProfile('prof_1', '-bad', countFetch);
  assert.equal(!badAssign.ok && /Host ID/.test(badAssign.error), true);
  assert.equal((await compileProfileTask('prof_1', 'bad/path', countFetch)).ok, false);
  assert.equal((await createHostProfile({ ...inputA, name: '' }, countFetch)).ok, false);
  assert.equal(badFetches, 0);
});

test('API errors map 400/404/409/413/503/500/network with non-echoing messages', async () => {
  const secret = 'SECRET_PROFILE_TOKEN';
  const cases: Array<[number, string, string, string]> = [
    [400, 'invalid profile name or description', 'Invalid host profile request', 'HTTP 400'],
    [404, 'host profile not found', 'Host profile not found', 'HTTP 404'],
    [409, 'host profile already exists or host is already assigned', 'Host profile name or assignment already exists', 'HTTP 409'],
    [413, 'request body too large', 'Host profile request too large', 'HTTP 413'],
    [503, 'profile service unavailable', 'Host profile service unavailable', 'HTTP 503'],
    [500, 'internal server error', 'Host profile operation failed', 'HTTP 500'],
  ];
  for (const [status, serverError, expected, code] of cases) {
    const { result, calls } = await withFetch(() => jsonResponse({ success: false, error: serverError }, status), () => createHostProfile({ ...inputA, name: secret }));
    assert.equal(result.ok, false);
    if (!result.ok) {
      assert.equal(result.status, status);
      assert.ok(result.error.includes(expected) && result.error.includes(code) && result.error.includes(serverError));
      assert.equal(result.error.includes(secret), false);
    }
    assert.equal(calls[0].url, '/api/profiles');
  }

  const dup = await withFetch(() => jsonResponse({ success: false, error: 'host profile already exists or host is already assigned' }, 409), () => assignHostToProfile('prof_1', 'node-150'));
  assert.equal(!dup.result.ok && dup.result.status === 409 && dup.result.error.startsWith('Host profile name or assignment already exists (HTTP 409)'), true);
  assert.equal((await withFetch(() => jsonResponse({ success: false, error: 'host profile not found' }, 404), () => deleteHostProfile('prof_missing'))).result.ok, false);
  assert.equal((await withFetch(() => jsonResponse({ success: false, error: 'host profile not found' }, 404), () => unassignHostFromProfile('prof_1', 'node-150'))).result.ok, false);
  assert.equal((await withFetch(() => jsonResponse({ success: false, error: 'host profile not found' }, 404), () => compileProfileTask('prof_1', 'node-150'))).result.ok, false);

  const net = await withFetch(() => { throw new Error('socket hang up'); }, () => listHostProfiles());
  assert.deepEqual(net.result, { ok: false, status: 0, error: 'socket hang up' });
  const noMsg = await withFetch(() => jsonResponse({ success: false }, 400), () => listHostProfiles());
  assert.deepEqual(noMsg.result, { ok: false, status: 400, error: 'Invalid host profile request (HTTP 400)' });
  const badHtml = await withFetch(() => textResponse('<!doctype html>', 200), () => listHostProfiles());
  assert.deepEqual(badHtml.result, { ok: false, status: 200, error: 'Malformed host profile list response' });
  assert.equal((await withFetch(() => jsonResponse('text'), () => loadProfileCompliance())).result.ok, false);
  const failedEnv = await withFetch(() => jsonResponse({ success: false, error: 'nope' }), () => listHostProfiles());
  assert.deepEqual(failedEnv.result, { ok: false, status: 200, error: 'nope (HTTP 200)' });

  assert.equal(describeHostProfilesApiError(0), 'Network error communicating with the daemon');
  assert.equal(describeHostProfilesApiError(0, 'offline'), 'offline');
  assert.ok(describeHostProfilesApiError(413).includes(String(HOST_PROFILES_MAX_BODY_BYTES)));
  assert.equal(describeHostProfilesApiError(503), 'Host profile service unavailable (HTTP 503)');
  assert.equal(describeHostProfilesApiError(599, 'odd error'), 'odd error (HTTP 599)');
  assert.equal(describeHostProfilesApiError(409, 'dup'), 'Host profile name or assignment already exists (HTTP 409): dup');
});

test('SSR loading shell is safe without browser globals and does not fetch during render', () => {
  assert.equal(typeof (globalThis as any).window, 'undefined');
  assert.equal(typeof (globalThis as any).document, 'undefined');
  let fetched = 0;
  const html = renderPage({}, async () => { fetched += 1; throw new Error('must not fetch during render'); });
  assert.equal(fetched, 0);
  assertHasAll(html, ['data-testid="host-profiles-page"', 'data-testid="host-profiles-loading"', 'Loading host profiles…', 'data-testid="compliance-loading"', 'compliance']);
  assert.ok(isDisabled(tagFor(html, 'host-profiles-refresh-button')) && isDisabled(tagFor(html, 'new-profile-button')));
  assert.ok(!html.includes('data-testid="host-profiles-empty"') && !html.includes('data-testid="host-profile-list"'));
});

test('SSR renders empty, error, feedback, editor, delete confirmation and busy states', () => {
  const empty = renderPage({ profiles: [], loading: false, compliance: emptyComplianceReport(), complianceLoading: false });
  assertHasAll(empty, ['data-testid="host-profiles-empty"', 'No host profiles yet.', 'data-testid="compliance-empty"']);
  assert.ok(!empty.includes('data-testid="host-profiles-loading"'));

  const errored = renderPage({ profiles: [], loading: false, error: 'Host profile service unavailable (HTTP 503): profile service unavailable' });
  assertHasAll(errored, ['data-testid="host-profiles-error"', 'Host profile service unavailable (HTTP 503)', 'data-testid="host-profiles-retry"', 'data-testid="host-profiles-error-clear"']);
  assert.ok(!errored.includes('data-testid="host-profiles-empty"'));

  const fb = renderPage({ profiles: [profileA], loading: false, compliance, complianceLoading: false, feedback: { type: 'error', message: 'Host profile name or assignment already exists (HTTP 409): host profile already exists or host is already assigned' } });
  assertHasAll(fb, ['data-testid="host-profiles-feedback"', 'data-type="error"', 'Host profile name or assignment already exists (HTTP 409)']);

  const creating = renderPage({ profiles: [], loading: false, showForm: true });
  assertHasAll(creating, [
    'Create host profile', 'POST /api/profiles', 'name: present|absent', 'name: active|inactive [enabled=true|false]', '/path [fstype]', 'key=value',
    ...['profile-name-input', 'profile-description-input', 'profile-packages-input', 'profile-services-input', 'profile-mounts-input', 'profile-sysctls-input', 'save-profile-button', 'cancel-profile-button'].map(id => `data-testid="${id}"`),
  ]);

  const editing = renderPage({ profiles: [profileA], loading: false, compliance, complianceLoading: false, showForm: true, editingId: 'prof_1', form: profileToForm(profileA) });
  assertHasAll(editing, ['Edit host profile', 'PUT /api/profiles/prof_1', 'value="web-server"', 'Save changes', 'nginx: present']);

  const badVal = renderPage({ profiles: [profileA], loading: false, showForm: true, form: { ...EMPTY_PROFILE_FORM, name: 'web' }, formError: 'Packages line 1: state must be present or absent' });
  assertHasAll(badVal, ['data-testid="profile-form-error"', 'Packages line 1: state must be present or absent']);

  for (const busy of ['save', 'delete', 'assign', 'unassign', 'compile'] as const) {
    const html = renderPage({ profiles: [profileA], loading: false, showForm: true, busy, compliance, complianceLoading: false });
    for (const id of ['new-profile-button', 'host-profiles-refresh-button', 'save-profile-button', 'cancel-profile-button', 'edit-profile-prof_1', 'delete-profile-prof_1', 'assign-host-button', 'unassign-host-node-150', 'compile-preview-button', 'compliance-refresh-button']) {
      assert.ok(isDisabled(tagFor(html, id)), `${id} disabled while ${busy}`);
    }
  }
  assert.ok(renderPage({ profiles: [profileA], loading: false, showForm: true, busy: 'save' }).includes('Saving…'));
  assert.ok(renderPage({ profiles: [profileA], loading: false, busy: 'compile', compliance, complianceLoading: false }).includes('Compiling…'));
  assert.ok(renderPage({ profiles: [profileA], loading: false, busy: 'assign', compliance, complianceLoading: false }).includes('Assigning…'));

  const confirming = renderPage({ profiles: [profileA], loading: false, confirmDeleteId: 'prof_1' });
  assertHasAll(confirming, ['data-testid="confirm-delete-profile-prof_1"', 'data-testid="cancel-delete-profile-prof_1"', 'Confirm delete']);
  assert.ok(!confirming.includes('data-testid="delete-profile-prof_1"'));
  assert.ok(!isDisabled(tagFor(confirming, 'confirm-delete-profile-prof_1')));
  assert.ok(!isDisabled(tagFor(confirming, 'cancel-delete-profile-prof_1')));

  const deleteBusy = renderPage({ profiles: [profileA], loading: false, confirmDeleteId: 'prof_1', busy: 'delete' });
  assert.ok(deleteBusy.includes('Deleting…'));
  assert.ok(isDisabled(tagFor(deleteBusy, 'confirm-delete-profile-prof_1')));
  assert.ok(isDisabled(tagFor(deleteBusy, 'cancel-delete-profile-prof_1')));
});

test('SSR renders profile list, selected assignments and compliance dashboard', () => {
  const html = renderPage({ profiles: [profileA, profileB], loading: false, selectedId: 'prof_1', compliance, complianceLoading: false });
  assert.equal(countProfileResources(profileA), '2 packages · 2 services · 2 mounts · 2 sysctls');
  assertHasAll(html, [
    'data-testid="host-profile-list"', 'data-testid="host-profile-prof_1"', 'data-testid="host-profile-prof_2"', 'data-selected="true"', 'Selected profile:',
    'web-server', 'Public web baseline', '2 packages · 2 services · 2 mounts · 2 sysctls',
    'db-server', 'Database baseline', '1 packages · 1 services · 1 mounts · 1 sysctls', 'Profiles (2)', '2 profiles',
    'data-testid="host-profile-assignments"', 'data-testid="assigned-host-node-150"', 'web-150', 'data-testid="unassign-host-node-150"',
    'Assign host', 'data-testid="assign-host-input"', 'data-testid="assign-host-button"',
    'data-testid="compliance-dashboard"', 'data-testid="compliance-host-node-150"', 'data-testid="compliance-host-node-161"',
    'node-150', 'tag:host', 'prof_1', 'drifted', 'db-161', 'node-161', 'tag:db', 'prof_2', 'compliant',
    '1 compliant', 'unit is inactive', 'packages section partial', 'Warnings (1)',
    'data-testid="compliance-item-service-nginx"', 'data-testid="compliance-item-sysctl-vm.swappiness"', 'Desired', 'present', 'inactive',
    'data-testid="compliance-warnings-prof_1-node-150"',
  ]);
  assert.ok(!html.includes('data-testid="assigned-host-node-161"') && !html.includes('data-testid="assignments-empty"'));
  assert.ok(!html.includes('data-testid="compliance-warnings-prof_2-node-161"'));
  for (const [key, value] of [['hosts', 2], ['compliant', 1], ['drifted', 1], ['unknown', 0]] as Array<[string, number]>) {
    assert.ok(tagFor(html, `compliance-summary-${key}`).length > 0 && html.includes(`>${value}<`));
  }

  const other = renderPage({ profiles: [profileA, profileB], loading: false, selectedId: 'prof_2', compliance, complianceLoading: false });
  assert.ok(other.includes('data-testid="assigned-host-node-161"') && !other.includes('data-testid="assigned-host-node-150"'));

  const compErr = renderPage({ profiles: [profileA], loading: false, compliance: null, complianceLoading: false, complianceError: 'Host profile service unavailable (HTTP 503): profile service unavailable' });
  assertHasAll(compErr, ['data-testid="compliance-error"', 'Host profile service unavailable (HTTP 503)', 'data-testid="compliance-retry"']);
});

test('SSR renders compiled task preview steps as escaped text and never executes or stages', () => {
  const html = renderPage({
    profiles: [profileA], loading: false, compliance, complianceLoading: false, compileHostId: 'node-150',
    compileResult: {
      profileId: 'prof_1', hostId: 'node-150',
      task: {
        name: 'apply host profile web-server to node-150',
        steps: [
          { name: 'ensure package nginx present', module: 'ansible.builtin.package', params: { name: 'nginx', state: 'present' } },
          { name: 'set sysctl vm.swappiness', module: 'ansible.posix.sysctl', params: { name: 'vm.swappiness', value: '10', state: 'present', sysctl_set: true } },
        ],
      },
    },
  });
  assertHasAll(html, [
    'data-testid="compile-preview-panel"', 'Preview only — does not execute or stage a task.', 'preview only',
    'data-testid="compile-preview-button"', 'Preview compiled task', 'value="node-150"',
    'data-testid="compile-result"', 'data-testid="compile-task-name"', 'apply host profile web-server to node-150',
    'data-testid="compile-step-0"', 'data-testid="compile-step-1"', 'data-testid="compile-step-module-0"',
    'ansible.builtin.package', 'ansible.posix.sysctl', 'data-testid="compile-step-params-0"', '&quot;state&quot;: &quot;present&quot;',
  ]);

  const hostile = renderPage({
    profiles: [profileA], loading: false, compliance, complianceLoading: false,
    compileResult: { profileId: 'prof_1', hostId: 'node-150', task: { name: 'task <b>x</b>', steps: [{ name: 'step <i>1</i>', module: 'm', params: { value: '<script>alert(1)</script>' } }] } },
  });
  assert.ok(!hostile.includes('<script>') && !hostile.includes('<b>x</b>') && !hostile.includes('<i>1</i>'));
  assertHasAll(hostile, ['&lt;script&gt;alert(1)&lt;/script&gt;', '&lt;b&gt;x&lt;/b&gt;', '&lt;i&gt;1&lt;/i&gt;']);

  assertHasAll(renderPage({ profiles: [profileA], loading: false, compliance, complianceLoading: false, compileError: 'Invalid host profile request (HTTP 400): invalid host ID' }), ['data-testid="compile-error"', 'Invalid host profile request (HTTP 400)']);
  assertHasAll(renderPage({ profiles: [profileA], loading: false, compliance, complianceLoading: false, assignError: 'Host profile name or assignment already exists (HTTP 409): host profile already exists or host is already assigned' }), ['data-testid="assign-error"', 'Host profile name or assignment already exists (HTTP 409)']);
  assertHasAll(renderPage({ profiles: [profileA], loading: false, selectedId: 'prof_1', compliance: emptyComplianceReport(), complianceLoading: false }), ['data-testid="assignments-empty"', 'data-testid="compliance-empty"']);
});

test('datacenter settings registers Host Profiles and renders the page', () => {
  const page = findDatacenterSettingPage('host-profiles');
  assert.ok(page);
  assert.deepEqual([page.id, page.slug, page.title, page.category], ['host-profiles', 'host-profiles', 'Host Profiles', 'automation']);
  for (const re of [/role baselines/i, /assign hosts/i, /compliance/i, /compiled/i]) assert.match(page.description, re);
  assert.ok(getDatacenterSettingPages().some(entry => entry.id === 'host-profiles'));
  assert.equal(formatDatacenterRoute({ kind: 'setting', setting: 'host-profiles' }), '#/datacenter/settings/automation/host-profiles');
  for (const id of ['config-drift', 'vm-templates', 'playbook-library'] as const) assert.equal(findDatacenterSettingPage(id)?.id, id);

  const html = plain(renderToString(<DatacenterSettingsView page="host-profiles" />));
  assertHasAll(html, ['data-setting-id="host-profiles"', '#/datacenter/settings/automation/host-profiles', 'Host Profiles', 'data-testid="host-profiles-page"', 'data-testid="host-profiles-loading"']);
  assert.ok(!html.includes('data-testid="host-profile-form"'));
});

test('Host Profiles UI stays preview-only and enforces edge-case guards', () => {
  const pageSource = readFileSync(new URL('./HostProfilesPage.tsx', import.meta.url), 'utf8');
  const helperSource = readFileSync(new URL('../utils/hostProfiles.ts', import.meta.url), 'utf8');
  const executeNeedle = ['/api', 'queue', 'execute'].join('/');
  for (const source of [pageSource, helperSource]) {
    for (const forbidden of ['dangerouslySetInnerHTML', 'localStorage', executeNeedle, '/api/profiles/execute', 'window.', 'document.']) {
      assert.equal(source.includes(forbidden), false, `forbidden: ${forbidden}`);
    }
  }
  assertHasAll(helperSource, ["'/api/profiles'", "'/api/profiles/compliance'", '/hosts/', '/compile/']);
  assertHasAll(pageSource, [
    'useEffect', 'profileSeq.current', 'complianceSeq.current', 'actionSeq.current',
    'if (seq !== actionSeq.current) return;', 'if (seq !== profileSeq.current) return;', 'if (seq !== complianceSeq.current) return;',
    'if (editingId === profile.id) closeForm();', "busy === 'delete' ? 'Deleting…' : 'Confirm delete'",
  ]);
});
