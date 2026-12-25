import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import React from 'react';
import { renderToString } from 'react-dom/server';
import {
  DEFAULT_CLOUD_INIT_FORM,
  DEFAULT_TEMPLATE_FORM,
  VmTemplatesPage,
  type VmTemplatesPageState,
} from './VmTemplatesPage.tsx';
import { DatacenterSettingsView } from './DatacenterSettingsView.tsx';
import {
  findDatacenterSettingPage,
  formatDatacenterRoute,
  getDatacenterSettingPages,
} from '../utils/navigationViewModel.ts';
import {
  VM_TEMPLATES_ENDPOINT,
  VM_TEMPLATES_MAX_BODY_BYTES,
  buildCloudInitRequest,
  buildProvisionRequest,
  buildTemplateInput,
  compileProvision,
  createVmTemplate,
  deleteVmTemplate,
  describeVmTemplatesApiError,
  listVmTemplates,
  normalizeTemplateInput,
  parseCloudInitResult,
  parseIntegerField,
  parseProvisionStep,
  parseProvisionTaskSpec,
  parseTagList,
  parseVmTemplate,
  parseVmTemplateList,
  parseVmTemplateListResponse,
  parseVmTemplatesError,
  parseVmTemplatesJson,
  renderCloudInit,
  updateVmTemplate,
  validateCloudInitRequest,
  validateProvisionRequest,
  validateTemplateInput,
  type CloudInitRequest,
  type ProvisionTaskSpec,
  type VmTemplate,
  type VmTemplateInput,
  type VmTemplatesFetcher,
} from '../utils/vmTemplates.ts';

const sampleTemplate: VmTemplate = {
  id: 'vmt_1', name: 'ubuntu-2404', osFamily: 'ubuntu', hypervisor: 'libvirt',
  imageRef: '/var/lib/libvirt/images/ubuntu-24.04.qcow2', sha256: 'a'.repeat(64),
  defaultVCPUs: 2, defaultRAMMiB: 2048, defaultDiskGiB: 20, defaultUser: 'ubuntu',
  tags: ['base', 'linux'], createdAt: '2026-12-25T10:00:00Z', updatedAt: '2026-12-25T10:00:00Z',
};
const proxmoxTemplate: VmTemplate = {
  ...sampleTemplate, id: 'vmt_2', name: 'debian-12', hypervisor: 'proxmox', osFamily: 'debian',
  defaultUser: 'debian', tags: ['pve'],
};
const validInput: VmTemplateInput = {
  name: 'ubuntu-2404', osFamily: 'ubuntu', hypervisor: 'libvirt',
  imageRef: '/var/lib/libvirt/images/ubuntu-24.04.qcow2',
  defaultVCPUs: 2, defaultRAMMiB: 2048, defaultDiskGiB: 20, defaultUser: 'ubuntu', tags: ['base'],
};
const validCloudInit: CloudInitRequest = {
  hostname: 'web-01', username: 'ubuntu', sshAuthorizedKeys: ['ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA'],
  packages: ['curl'], network: { mode: 'dhcp' },
};
const sampleSpec: ProvisionTaskSpec = {
  name: 'Provision libvirt VM web-01 from template ubuntu-2404',
  steps: [
    { name: 'Create cloud-init seed directory', module: 'ansible.builtin.file', params: { path: '/var/lib/libvirt/cloud-init/web-01', state: 'directory' } },
    { name: 'Provision VM with virt-install', module: 'ansible.builtin.command', params: { argv: ['virt-install', '--name', 'web-01'] } },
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
  const original = globalThis.fetch;
  const calls: FetchCall[] = [];
  globalThis.fetch = (async (input: any, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : String(input?.url ?? input);
    const headers = (init?.headers ?? {}) as Record<string, string>;
    calls.push({
      url, method: (init?.method || 'GET').toUpperCase(),
      contentType: headers['Content-Type'] || headers['content-type'] || '',
      body: typeof init?.body === 'string' ? init.body : '',
    });
    return handler(url, init);
  }) as typeof fetch;
  try { return { result: await fn(), calls }; } finally { globalThis.fetch = original; }
}

const plain = (html: string): string => html.replace(/<!--.*?-->/g, '');
const renderPage = (initialState?: Partial<VmTemplatesPageState>, fetcher?: VmTemplatesFetcher): string =>
  plain(renderToString(<VmTemplatesPage initialState={initialState} fetcher={fetcher} />));
const tagFor = (html: string, testId: string): string => (html.match(new RegExp(`<[^>]*data-testid="${testId}"[^>]*>`)) || [''])[0];
const isDisabled = (tag: string): boolean => /\sdisabled(=|\s|>)/.test(tag);

test('parsers decode valid payloads and tolerate malformed shapes', () => {
  const parsed = parseVmTemplate({ ...sampleTemplate, sha256: 'ABCDEF'.padEnd(64, '0'), tags: [' base ', 7, 'linux', ''] });
  assert.ok(parsed);
  assert.equal(parsed.id, 'vmt_1');
  assert.equal(parsed.sha256, 'abcdef'.padEnd(64, '0'));
  assert.deepEqual(parsed.tags, ['base', 'linux']);
  assert.equal(parseVmTemplate({ ...sampleTemplate, defaultVCPUs: 'bad', defaultRAMMiB: undefined })?.defaultVCPUs, 2);
  assert.equal(parseVmTemplate({ ...sampleTemplate, defaultUser: '' })?.defaultUser, 'ubuntu');
  for (const bad of [null, undefined, [], 'text', 42, { id: 'x' }, { name: 'x' }]) assert.equal(parseVmTemplate(bad), null);

  assert.equal(parseVmTemplateList({ templates: [sampleTemplate, null, { id: 'x' }, proxmoxTemplate] }).length, 2);
  assert.equal(parseVmTemplateList([sampleTemplate]).length, 1);
  assert.deepEqual(parseVmTemplateList({ templates: 'nope' }), []);
  assert.deepEqual(parseVmTemplateList(null), []);
  assert.deepEqual(parseVmTemplateListResponse({ templates: [sampleTemplate] }), { templates: [sampleTemplate], count: 1 });
  assert.deepEqual(parseVmTemplateListResponse({ templates: [sampleTemplate], count: 5 }).count, 5);
  assert.deepEqual(parseVmTemplateListResponse('bad'), { templates: [], count: 0 });

  assert.deepEqual(parseCloudInitResult({ userData: '#cloud-config\n', networkConfig: 'version: 2\n' }), { userData: '#cloud-config\n', networkConfig: 'version: 2\n' });
  assert.deepEqual(parseCloudInitResult({ userData: 'x', networkConfig: 'y', extra: true }), { userData: 'x', networkConfig: 'y' });
  for (const bad of [null, {}, { userData: 1, networkConfig: 'y' }, { userData: '', networkConfig: '  ' }]) assert.equal(parseCloudInitResult(bad), null);

  assert.deepEqual(parseProvisionStep({ name: ' step ', module: ' ansible.builtin.file ', params: { path: '/x' } }), { name: 'step', module: 'ansible.builtin.file', params: { path: '/x' } });
  assert.deepEqual(parseProvisionStep({ name: 'no params', module: 'ansible.builtin.command' }), { name: 'no params', module: 'ansible.builtin.command', params: {} });
  assert.equal(parseProvisionStep({ name: 'missing module' }), null);
  assert.equal(parseProvisionStep('bad'), null);
  assert.deepEqual(parseProvisionTaskSpec({ name: ' task ', steps: [null, { name: 'a', module: 'm' }] }), { name: 'task', steps: [{ name: 'a', module: 'm', params: {} }] });
  assert.equal(parseProvisionTaskSpec({ name: '' }), null);
  assert.equal(parseProvisionTaskSpec(null), null);
  assert.deepEqual(parseProvisionTaskSpec({ name: 'empty' }), { name: 'empty', steps: [] });

  assert.equal(parseVmTemplatesError({ error: ' bad ' }), 'bad');
  assert.equal(parseVmTemplatesError({ message: 'msg' }), 'msg');
  assert.equal(parseVmTemplatesError({ success: true }), '');
  assert.equal(parseVmTemplatesJson('{'), undefined);
  assert.deepEqual(parseVmTemplatesJson('{"ok":true}'), { ok: true });
  assert.equal(parseIntegerField(' 42 '), 42);
  assert.equal(parseIntegerField('4.2'), null);
  assert.equal(parseIntegerField(-1), -1);
  assert.deepEqual(parseTagList('a, b\nc'), ['a', 'b', 'c']);
  assert.equal(normalizeTemplateInput({ ...validInput, defaultVCPUs: '8', sha256: 'A'.repeat(64) }).defaultVCPUs, 8);
  normalizeTemplateInput({ ...validInput, sha256: '' });
  assert.equal('sha256' in normalizeTemplateInput({ ...validInput, sha256: '' }), false);
});

test('client validation enforces backend bounds with field-only non-echoing errors', () => {
  const secret = 'SECRET_SHOULD_NOT_ECHO';
  assert.equal(validateTemplateInput(validInput), null);
  assert.match(validateTemplateInput({ ...validInput, name: '' }) ?? '', /Template name/);
  assert.match(validateTemplateInput({ ...validInput, name: `${secret}${'x'.repeat(130)}` }) ?? '', /Template name/);
  assert.match(validateTemplateInput({ ...validInput, name: `${secret}\u0001` }) ?? '', /Template name/);
  assert.match(validateTemplateInput({ ...validInput, osFamily: `${secret} no` }) ?? '', /OS family/);
  assert.match(validateTemplateInput({ ...validInput, hypervisor: secret as any }) ?? '', /Hypervisor/);
  assert.match(validateTemplateInput({ ...validInput, imageRef: `-${secret}` }) ?? '', /Image reference/);
  assert.match(validateTemplateInput({ ...validInput, sha256: `${secret}` }) ?? '', /SHA-256/);
  for (const bad of [0, 129, -1, '1.5']) {
    assert.match(validateTemplateInput({ ...validInput, defaultVCPUs: bad }) ?? '', /Default vCPUs/);
  }
  for (const bad of [255, 1048577, '256.5']) {
    assert.match(validateTemplateInput({ ...validInput, defaultRAMMiB: bad }) ?? '', /Default RAM MiB/);
  }
  for (const bad of [0, 16385]) {
    assert.match(validateTemplateInput({ ...validInput, defaultDiskGiB: bad }) ?? '', /Default disk GiB/);
  }
  assert.match(validateTemplateInput({ ...validInput, defaultUser: `${secret}` }) ?? '', /Default user/);
  const templateError = validateTemplateInput({ ...validInput, name: secret, imageRef: secret, defaultUser: secret }) ?? '';
  assert.equal(templateError.includes(secret), false);

  assert.equal(validateCloudInitRequest(validCloudInit), null);
  assert.equal(validateCloudInitRequest({ ...validCloudInit, packages: 'curl, qemu-guest-agent' }), null);
  assert.match(validateCloudInitRequest({ ...validCloudInit, hostname: `${secret}_HOST` }) ?? '', /Hostname/);
  assert.match(validateCloudInitRequest({ ...validCloudInit, username: 'BadUser' }) ?? '', /Username/);
  assert.match(validateCloudInitRequest({ ...validCloudInit, sshAuthorizedKeys: [] }) ?? '', /SSH public keys/);
  assert.match(validateCloudInitRequest({ ...validCloudInit, sshAuthorizedKeys: Array.from({ length: 33 }, () => 'ssh-ed25519 AAAA') }) ?? '', /SSH public keys/);
  assert.match(validateCloudInitRequest({ ...validCloudInit, packages: 'Bad Pkg' }) ?? '', /Package names/);
  assert.match(validateCloudInitRequest({ ...validCloudInit, network: { mode: 'other' as any } }) ?? '', /Network mode/);
  assert.match(validateCloudInitRequest({ ...validCloudInit, network: { mode: 'dhcp', cidr: '10.0.0.2/24' } }) ?? '', /DHCP network/);
  assert.match(validateCloudInitRequest({ ...validCloudInit, network: { mode: 'static' } }) ?? '', /IPv4 CIDR/);
  assert.match(validateCloudInitRequest({ ...validCloudInit, network: { mode: 'static', cidr: '10.0.0.2/24' } }) ?? '', /gateway/);
  assert.match(validateCloudInitRequest({ ...validCloudInit, network: { mode: 'static', cidr: '10.0.0.2/24', gateway: '10.0.0.1' } }) ?? '', /DNS/);
  assert.match(validateCloudInitRequest({ ...validCloudInit, network: { mode: 'static', cidr: '10.0.0.2/33', gateway: '10.0.0.1', dns: ['1.1.1.1'] } }) ?? '', /CIDR/);
  assert.match(validateCloudInitRequest({ ...validCloudInit, network: { mode: 'static', cidr: '10.0.0.2/24', gateway: '10.0.0.1', dns: ['999.1.1.1'] } }) ?? '', /DNS/);
  const staticValid: CloudInitRequest = { ...validCloudInit, network: { mode: 'static', cidr: '10.0.0.2/24', gateway: '10.0.0.1', dns: ['1.1.1.1', '9.9.9.9'] } };
  assert.equal(validateCloudInitRequest(staticValid), null);
  const ciError = validateCloudInitRequest({ ...validCloudInit, hostname: secret, username: secret }) ?? '';
  assert.equal(ciError.includes(secret), false);

  assert.equal(validateProvisionRequest({ vmName: 'web-01', vmID: 101, templateVMID: 100, cloudInit: validCloudInit }, 'libvirt'), null);
  assert.equal(validateProvisionRequest({ vmName: 'web-01', vmID: 101, templateVMID: 100 }, 'proxmox'), null);
  assert.match(validateProvisionRequest({ vmName: `${secret}_VM`, vmID: 101, templateVMID: 100 }, 'proxmox') ?? '', /VM name/);
  for (const [vmID, templateVMID] of [[99, 100], [100, 100], [1000000000, 100], [101, 99]] as Array<[number, number]>) {
    assert.match(validateProvisionRequest({ vmName: 'web-01', vmID, templateVMID }, 'proxmox') ?? '', /vmID and templateVMID/);
  }
  assert.match(validateProvisionRequest({ vmName: 'web-01', vmID: 101, templateVMID: 100 }, 'libvirt') ?? '', /Cloud-init settings are required/);
  assert.match(validateProvisionRequest({ vmName: 'web-01', vmID: 101, templateVMID: 100, cloudInit: { ...validCloudInit, hostname: secret } }, 'proxmox') ?? '', /Hostname/);
  assert.match(validateProvisionRequest({ vmName: 'web-01', vmID: 101, templateVMID: 100, vcpus: 129 }, 'proxmox') ?? '', /vcpus/);
  assert.match(validateProvisionRequest({ vmName: 'web-01', vmID: 101, templateVMID: 100, ramMiB: 255 }, 'proxmox') ?? '', /ramMiB/);
  assert.match(validateProvisionRequest({ vmName: 'web-01', vmID: 101, templateVMID: 100, diskGiB: 16385 }, 'proxmox') ?? '', /diskGiB/);
  const provError = validateProvisionRequest({ vmName: secret, vmID: 101, templateVMID: 100 }, 'proxmox') ?? '';
  assert.equal(provError.includes(secret), false);

  const builtTemplate = buildTemplateInput({ ...validInput, tags: ' base, linux\nedge ', sha256: '' });
  assert.equal(builtTemplate.ok, true);
  if (builtTemplate.ok) {
    assert.deepEqual(builtTemplate.value.tags, ['base', 'linux', 'edge']);
    assert.equal(builtTemplate.value.sha256, undefined);
  }
  const builtDhcp = buildCloudInitRequest({ ...validCloudInit, packages: 'curl, jq', network: { mode: 'dhcp' } });
  assert.equal(builtDhcp.ok, true);
  if (builtDhcp.ok) {
    assert.deepEqual(builtDhcp.value.packages, ['curl', 'jq']);
    assert.deepEqual(builtDhcp.value.network, { mode: 'dhcp' });
  }
  const builtStatic = buildCloudInitRequest(staticValid);
  assert.equal(builtStatic.ok, true);
  if (builtStatic.ok) assert.deepEqual(builtStatic.value.network, { mode: 'static', cidr: '10.0.0.2/24', gateway: '10.0.0.1', dns: ['1.1.1.1', '9.9.9.9'] });
  const builtProvision = buildProvisionRequest({ vmName: 'web-01', vmID: '101', templateVMID: '100', vcpus: '4', ramMiB: '', cloudInit: validCloudInit }, 'libvirt');
  assert.equal(builtProvision.ok, true);
  if (builtProvision.ok) {
    assert.equal(builtProvision.value.vcpus, 4);
    assert.equal('ramMiB' in builtProvision.value, false);
    assert.equal(builtProvision.value.cloudInit?.hostname, 'web-01');
  }
  assert.equal(buildTemplateInput({ ...validInput, defaultVCPUs: 0 }).ok, false);
});

test('API callers use exact /api/vm-templates paths, methods, headers and payloads', async () => {
  const { result: list, calls: listCalls } = await withFetch(
    () => jsonResponse({ templates: [sampleTemplate], count: 1 }),
    () => listVmTemplates(),
  );
  assert.equal(list.ok, true);
  if (list.ok) assert.equal(list.data.length, 1);
  assert.deepEqual(listCalls.map(c => [c.method, c.url, c.body]), [['GET', '/api/vm-templates', '']]);

  const { result: emptyList } = await withFetch(() => jsonResponse({ templates: [], count: 0 }), () => listVmTemplates());
  assert.equal(emptyList.ok, true);
  if (emptyList.ok) assert.deepEqual(emptyList.data, []);
  const { result: arrayList } = await withFetch(() => jsonResponse([sampleTemplate]), () => listVmTemplates());
  assert.equal(arrayList.ok, true);
  if (arrayList.ok) assert.equal(arrayList.data[0].id, 'vmt_1');

  const { result: created, calls: createCalls } = await withFetch(
    () => jsonResponse({ ...sampleTemplate, id: 'vmt_9' }, 201),
    () => createVmTemplate(validInput),
  );
  assert.equal(created.ok, true);
  if (created.ok) assert.equal(created.status, 201);
  assert.equal(createCalls[0].method, 'POST');
  assert.equal(createCalls[0].url, '/api/vm-templates');
  assert.equal(createCalls[0].contentType, 'application/json');
  assert.deepEqual(JSON.parse(createCalls[0].body), validInput);

  const { result: updated, calls: updateCalls } = await withFetch(
    () => jsonResponse({ ...sampleTemplate, name: 'renamed' }),
    () => updateVmTemplate('vmt_1', { ...validInput, name: 'renamed' }),
  );
  assert.equal(updated.ok, true);
  assert.equal(updateCalls[0].method, 'PUT');
  assert.equal(updateCalls[0].url, '/api/vm-templates/vmt_1');
  assert.equal(updateCalls[0].contentType, 'application/json');
  assert.equal(JSON.parse(updateCalls[0].body).name, 'renamed');

  const { result: deleted, calls: deleteCalls } = await withFetch(
    () => new Response(null, { status: 204 }) as Response,
    () => deleteVmTemplate('vmt_1'),
  );
  assert.equal(deleted.ok, true);
  if (deleted.ok) { assert.equal(deleted.status, 204); assert.equal(deleted.data, null); }
  assert.deepEqual(deleteCalls.map(c => [c.method, c.url]), [['DELETE', '/api/vm-templates/vmt_1']]);

  const { result: rendered, calls: renderCalls } = await withFetch(
    () => jsonResponse({ userData: '#cloud-config\nhostname: web-01\n', networkConfig: 'version: 2\n' }),
    () => renderCloudInit('vmt_1', validCloudInit),
  );
  assert.equal(rendered.ok, true);
  if (rendered.ok) assert.equal(rendered.data.userData, '#cloud-config\nhostname: web-01\n');
  assert.equal(renderCalls[0].method, 'POST');
  assert.equal(renderCalls[0].url, '/api/vm-templates/vmt_1/render-cloudinit');
  assert.equal(renderCalls[0].contentType, 'application/json');
  assert.deepEqual(JSON.parse(renderCalls[0].body), validCloudInit);

  const { result: compiled, calls: compileCalls } = await withFetch(
    () => jsonResponse(sampleSpec),
    () => compileProvision('vmt_1', { vmName: 'web-01', vmID: 101, templateVMID: 100, cloudInit: validCloudInit }),
  );
  assert.equal(compiled.ok, true);
  if (compiled.ok) assert.equal(compiled.data.steps.length, 2);
  assert.equal(compileCalls[0].method, 'POST');
  assert.equal(compileCalls[0].url, '/api/vm-templates/vmt_1/compile-provision');
  assert.equal(compileCalls[0].contentType, 'application/json');
  assert.equal(JSON.parse(compileCalls[0].body).vmID, 101);
  const allUrls = [...listCalls, ...createCalls, ...updateCalls, ...deleteCalls, ...renderCalls, ...compileCalls].map(c => c.url);
  assert.ok(allUrls.every(url => url.startsWith(VM_TEMPLATES_ENDPOINT)));
  assert.equal(allUrls.some(url => url.toLowerCase().includes('execute') || url.includes('/queue')), false);
});

test('API errors map 400/404/409/413/503/500/network with non-echoing messages', async () => {
  const secret = 'SECRET_TEMPLATE_TOKEN';
  const cases: Array<[number, string, string, string]> = [
    [400, 'template fields are invalid or out of range', 'Invalid VM template request', 'HTTP 400'],
    [404, 'vm template not found', 'VM template not found', 'HTTP 404'],
    [409, 'vm template name already exists', 'VM template name already exists', 'HTTP 409'],
    [413, 'request body too large', 'VM template request too large', 'HTTP 413'],
    [503, 'vm template store unavailable', 'VM template store unavailable', 'HTTP 503'],
    [500, 'internal server error', 'VM template operation failed', 'HTTP 500'],
  ];
  for (const [status, serverError, expected, code] of cases) {
    const { result, calls } = await withFetch(
      () => jsonResponse({ success: false, error: serverError }, status),
      () => createVmTemplate({ ...validInput, name: secret }),
    );
    assert.equal(result.ok, false, `status ${status} must fail`);
    if (!result.ok) {
      assert.equal(result.status, status);
      assert.ok(result.error.includes(expected), `${status}: ${result.error}`);
      assert.ok(result.error.includes(code), `${status}: ${result.error}`);
      assert.ok(result.error.includes(serverError), `${status}: ${result.error}`);
      assert.equal(result.error.includes(secret), false);
    }
    assert.equal(calls.length, 1);
    assert.equal(calls[0].url, '/api/vm-templates');
  }

  const duplicate = await withFetch(
    () => jsonResponse({ success: false, error: 'vm template name already exists' }, 409),
    () => updateVmTemplate('vmt_1', validInput),
  );
  assert.equal(duplicate.result.ok, false);
  if (!duplicate.result.ok) {
    assert.equal(duplicate.result.status, 409);
    assert.equal(duplicate.result.error, 'VM template name already exists (HTTP 409): vm template name already exists');
  }
  const notFoundDelete = await withFetch(
    () => jsonResponse({ success: false, error: 'vm template not found' }, 404),
    () => deleteVmTemplate('vmt_missing'),
  );
  assert.equal(notFoundDelete.result.ok, false);
  if (!notFoundDelete.result.ok) assert.ok(notFoundDelete.result.error.includes('HTTP 404'));

  const network = await withFetch(() => { throw new Error('socket hang up'); }, () => listVmTemplates());
  assert.equal(network.result.ok, false);
  if (!network.result.ok) { assert.equal(network.result.status, 0); assert.equal(network.result.error, 'socket hang up'); }
  const noMessage = await withFetch(() => jsonResponse({ success: false }, 400), () => listVmTemplates());
  assert.equal(noMessage.result.ok, false);
  if (!noMessage.result.ok) assert.equal(noMessage.result.error, 'Invalid VM template request (HTTP 400)');
  const malformed = await withFetch(() => textResponse('<!doctype html>', 200), () => listVmTemplates());
  assert.equal(malformed.result.ok, false);
  if (!malformed.result.ok) assert.equal(malformed.result.error, 'Malformed VM template list response');
  const weirdShape = await withFetch(() => jsonResponse('text'), () => listVmTemplates());
  assert.equal(weirdShape.result.ok, false);

  assert.equal(describeVmTemplatesApiError(0), 'Network error communicating with the daemon');
  assert.ok(describeVmTemplatesApiError(413).includes(String(VM_TEMPLATES_MAX_BODY_BYTES)));
  assert.equal(describeVmTemplatesApiError(503), 'VM template store unavailable (HTTP 503)');
  assert.equal(describeVmTemplatesApiError(599, 'odd error'), 'odd error (HTTP 599)');
  assert.equal(describeVmTemplatesApiError(409, 'dup'), 'VM template name already exists (HTTP 409): dup');
});

test('SSR loading shell is safe without browser globals and does not fetch during render', () => {
  assert.equal(typeof (globalThis as any).window, 'undefined');
  assert.equal(typeof (globalThis as any).document, 'undefined');
  let fetched = 0;
  const fetcher: VmTemplatesFetcher = async () => { fetched += 1; throw new Error('must not fetch during render'); };
  const html = renderPage({}, fetcher);
  assert.equal(fetched, 0);
  assert.ok(html.includes('data-testid="vm-templates-page"'));
  assert.ok(html.includes('data-testid="vm-templates-loading"'));
  assert.ok(html.includes('Loading VM templates…'));
  assert.ok(html.includes('does not execute'));
  assert.ok(isDisabled(tagFor(html, 'vm-templates-refresh-button')));
  assert.ok(isDisabled(tagFor(html, 'new-template-button')));
  assert.ok(!html.includes('data-testid="vm-templates-empty"'));
  assert.ok(!html.includes('data-testid="vm-template-list"'));
});

test('SSR renders empty, error and feedback states plus disabled busy actions', () => {
  const empty = renderPage({ templates: [], loading: false });
  assert.ok(empty.includes('data-testid="vm-templates-empty"'));
  assert.ok(empty.includes('No VM templates yet.'));
  assert.ok(empty.includes('data-testid="selected-template-placeholder"'));
  assert.ok(!empty.includes('data-testid="vm-templates-loading"'));

  const errored = renderPage({ templates: [], loading: false, error: 'VM template store unavailable (HTTP 503): vm template store unavailable' });
  assert.ok(errored.includes('data-testid="vm-templates-error"'));
  assert.ok(errored.includes('VM template store unavailable (HTTP 503)'));
  assert.ok(errored.includes('data-testid="vm-templates-retry"'));
  assert.ok(errored.includes('data-testid="vm-templates-error-clear"'));
  assert.ok(!errored.includes('data-testid="vm-templates-empty"'));

  const feedback = renderPage({ templates: [sampleTemplate], loading: false, feedback: { type: 'error', message: 'VM template name already exists (HTTP 409): vm template name already exists' } });
  assert.ok(feedback.includes('data-testid="vm-templates-feedback"'));
  assert.ok(feedback.includes('data-type="error"'));
  assert.ok(feedback.includes('VM template name already exists (HTTP 409)'));

  for (const [busy, label] of [['save', 'Saving…'], ['render', 'Rendering…'], ['compile', 'Compiling…']] as Array<[NonNullable<VmTemplatesPageState['busy']>, string]>) {
    const html = renderPage({ templates: [sampleTemplate], loading: false, busy, showTemplateForm: true });
    assert.ok(html.includes(label), `busy label ${label}`);
    for (const id of ['new-template-button', 'vm-templates-refresh-button', 'save-template-button', 'preview-cloudinit-button', 'compile-provision-button']) {
      assert.ok(isDisabled(tagFor(html, id)), `${id} disabled while ${busy}`);
    }
  }
  const deleting = renderPage({ templates: [sampleTemplate], loading: false, busy: 'delete' });
  assert.ok(isDisabled(tagFor(deleting, 'delete-template-vmt_1')));
  assert.ok(isDisabled(tagFor(deleting, 'edit-template-vmt_1')));
});

test('SSR renders template list, form, inline delete confirmation and validation errors', () => {
  const html = renderPage({
    templates: [sampleTemplate, proxmoxTemplate], loading: false, selectedId: 'vmt_2',
    showTemplateForm: true, editingTemplateId: 'vmt_1', templateForm: { ...DEFAULT_TEMPLATE_FORM, name: 'ubuntu-2404', imageRef: sampleTemplate.imageRef },
  });
  assert.ok(html.includes('data-testid="vm-template-list"'));
  assert.ok(html.includes('data-testid="vm-template-vmt_1"'));
  assert.ok(html.includes('data-testid="vm-template-vmt_2"'));
  for (const expected of ['ubuntu-2404', 'debian-12', 'libvirt', 'proxmox', 'ubuntu', 'debian', '2 vCPU · 2048 MiB · 20 GiB', sampleTemplate.imageRef, 'base', 'linux', 'pve']) {
    assert.ok(html.includes(expected), `missing ${expected}`);
  }
  assert.ok(html.includes('data-testid="template-form"'));
  assert.ok(html.includes('Edit VM template'));
  assert.ok(html.includes('PUT /api/vm-templates/vmt_1'));
  for (const id of ['template-name-input', 'template-os-family-input', 'template-hypervisor-select', 'template-image-ref-input', 'template-sha256-input', 'template-vcpus-input', 'template-ram-input', 'template-disk-input', 'template-default-user-input', 'template-tags-input', 'save-template-button', 'cancel-template-button']) {
    assert.ok(html.includes(`data-testid="${id}"`), `missing ${id}`);
  }
  assert.ok(html.includes('Selected template:'));

  const creating = renderPage({ templates: [], loading: false, showTemplateForm: true });
  assert.ok(creating.includes('Create VM template'));
  assert.ok(creating.includes('POST /api/vm-templates'));

  const validationError = renderPage({ templates: [sampleTemplate], loading: false, showTemplateForm: true, templateFormError: 'Default vCPUs must be an integer between 1 and 128' });
  assert.ok(validationError.includes('data-testid="template-form-error"'));
  assert.ok(validationError.includes('Default vCPUs must be an integer between 1 and 128'));

  const confirming = renderPage({ templates: [sampleTemplate], loading: false, confirmDeleteId: 'vmt_1' });
  assert.ok(confirming.includes('data-testid="confirm-delete-template-vmt_1"'));
  assert.ok(confirming.includes('data-testid="cancel-delete-template-vmt_1"'));
  assert.ok(confirming.includes('Confirm delete'));
  assert.ok(!confirming.includes('data-testid="delete-template-vmt_1"'));

  const defaultPanel = renderPage({ templates: [sampleTemplate], loading: false });
  assert.ok(defaultPanel.includes('value="web-01"'));
  assert.ok(defaultPanel.includes('value="ubuntu"'));
  assert.ok(defaultPanel.includes('data-testid="cloudinit-network-mode-select"'));
  assert.ok(!defaultPanel.includes('data-testid="cloudinit-cidr-input"'));
  const staticPanel = renderPage({ templates: [sampleTemplate], loading: false, cloudInitForm: { ...DEFAULT_CLOUD_INIT_FORM, username: 'ubuntu', networkMode: 'static' } });
  for (const id of ['cloudinit-cidr-input', 'cloudinit-gateway-input', 'cloudinit-dns-input']) assert.ok(staticPanel.includes(`data-testid="${id}"`), `missing ${id}`);
});

test('SSR renders cloud-init preview and provisioning plan steps as escaped text', () => {
  const userData = '#cloud-config\nhostname: web-01\nusers:\n  - name: ubuntu\n';
  const networkConfig = 'version: 2\nethernets:\n  eth0:\n    dhcp4: true\n';
  const html = renderPage({
    templates: [sampleTemplate], loading: false, selectedId: 'vmt_1',
    cloudInitResult: { userData, networkConfig },
    provisionResult: sampleSpec,
  });
  assert.ok(html.includes('data-testid="cloudinit-panel"'));
  assert.ok(html.includes('data-template-id="vmt_1"'));
  assert.ok(html.includes('POST /api/vm-templates/vmt_1/render-cloudinit'));
  assert.ok(html.includes('data-testid="cloudinit-result"'));
  assert.ok(html.includes('data-testid="cloudinit-userdata"'));
  assert.ok(html.includes('data-testid="cloudinit-networkconfig"'));
  assert.ok(html.includes('#cloud-config'));
  assert.ok(html.includes('hostname: web-01'));
  assert.ok(html.includes('dhcp4: true'));
  assert.ok(html.includes('data-testid="provision-panel"'));
  assert.ok(html.includes('/api/vm-templates/vmt_1/compile-provision'));
  assert.ok(html.includes('does not execute'));
  assert.ok(html.includes('data-testid="provision-result"'));
  assert.ok(html.includes('data-testid="provision-task-name"'));
  assert.ok(html.includes('Provision libvirt VM web-01 from template ubuntu-2404'));
  assert.ok(html.includes('data-testid="provision-step-0"'));
  assert.ok(html.includes('data-testid="provision-step-1"'));
  assert.ok(html.includes('Create cloud-init seed directory'));
  assert.ok(html.includes('ansible.builtin.file'));
  assert.ok(html.includes('ansible.builtin.command'));
  assert.ok(html.includes('/var/lib/libvirt/cloud-init/web-01'));
  assert.ok(html.includes('virt-install'));
  for (const id of ['provision-vm-name-input', 'provision-vm-id-input', 'provision-template-vm-id-input', 'provision-vcpus-input', 'provision-ram-input', 'provision-disk-input', 'compile-provision-button', 'preview-cloudinit-button']) {
    assert.ok(html.includes(`data-testid="${id}"`), `missing ${id}`);
  }

  const proxmoxHtml = renderPage({ templates: [proxmoxTemplate], loading: false });
  assert.ok(proxmoxHtml.includes('Proxmox ignores cloud-init'));

  const hostile = renderPage({
    templates: [sampleTemplate], loading: false,
    cloudInitResult: { userData: 'user <script>alert(1)</script>', networkConfig: 'network <img src=x onerror=alert(1)>' },
    provisionResult: { name: 'task <b>x</b>', steps: [{ name: 'step <i>1</i>', module: 'm', params: { value: '<script>2</script>' } }] },
  });
  assert.equal(hostile.includes('<script>'), false);
  assert.equal(hostile.includes('<img src=x'), false);
  assert.equal(hostile.includes('<b>x</b>'), false);
  assert.ok(hostile.includes('&lt;script&gt;alert(1)&lt;/script&gt;'));
  assert.ok(hostile.includes('&lt;img src=x onerror=alert(1)&gt;'));
  assert.ok(hostile.includes('&lt;b&gt;x&lt;/b&gt;'));
  assert.ok(hostile.includes('&lt;script&gt;2&lt;/script&gt;'));
});

test('datacenter settings registers VM Templates and renders the page', () => {
  const page = findDatacenterSettingPage('vm-templates');
  assert.ok(page);
  assert.equal(page.id, 'vm-templates');
  assert.equal(page.slug, 'vm-templates');
  assert.equal(page.title, 'VM Templates');
  assert.equal(page.category, 'automation');
  assert.match(page.description, /golden/i);
  assert.match(page.description, /cloud-init/i);
  assert.match(page.description, /provisioning/i);
  assert.ok(getDatacenterSettingPages().some(entry => entry.id === 'vm-templates'));
  assert.equal(formatDatacenterRoute({ kind: 'setting', setting: 'vm-templates' }), '#/datacenter/settings/automation/vm-templates');
  assert.equal(findDatacenterSettingPage('config-drift')?.id, 'config-drift');

  const html = plain(renderToString(<DatacenterSettingsView page="vm-templates" />));
  assert.ok(html.includes('data-setting-id="vm-templates"'));
  assert.ok(html.includes('#/datacenter/settings/automation/vm-templates'));
  assert.ok(html.includes('VM Templates'));
  assert.ok(html.includes('data-testid="vm-templates-page"'));
  assert.ok(html.includes('data-testid="vm-templates-loading"'));
  assert.ok(html.includes('data-testid="template-form"') === false);
});

test('VM templates UI stays preview-only and never references execute endpoints or browser storage', () => {
  const pageSource = readFileSync(new URL('./VmTemplatesPage.tsx', import.meta.url), 'utf8');
  const helperSource = readFileSync(new URL('../utils/vmTemplates.ts', import.meta.url), 'utf8');
  const executeNeedle = ['/api', 'queue', 'execute'].join('/');
  for (const source of [pageSource, helperSource]) {
    assert.equal(source.includes('dangerouslySetInnerHTML'), false);
    assert.equal(source.includes('localStorage'), false);
    assert.equal(source.includes(executeNeedle), false);
    assert.equal(source.includes('/api/vm-templates/execute'), false);
    assert.equal(source.includes('window.'), false);
    assert.equal(source.includes('document.'), false);
  }
  assert.equal(helperSource.includes("'/api/vm-templates'"), true);
  assert.equal(helperSource.includes('/render-cloudinit'), true);
  assert.equal(helperSource.includes('/compile-provision'), true);
  assert.equal(pageSource.includes('useEffect'), true);
  assert.equal(pageSource.includes('listSeq.current'), true);
  assert.equal(pageSource.includes('actionSeq.current'), true);
  assert.equal(pageSource.includes("busy !== null"), true);
  assert.equal(pageSource.includes("if (seq !== actionSeq.current) return;"), true);
});
