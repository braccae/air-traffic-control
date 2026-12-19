import test from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import {
  SNMPDeviceView,
  SNMPDevicePanel,
  SNMPDeviceSummary,
  SNMPPortTable,
  SNMPNeighbourTable,
  SNMPVlanList,
  SNMPAddressTables,
  SNMPWarnings,
  parseSNMPReadPayload,
  parseSNMPDevice,
  parseSNMPInterface,
  parseSNMPNeighbour,
  portStateTone,
} from './SNMPDeviceView.tsx';
import type { NodeItem } from '../types/index.ts';

/** Decodes the handful of entities React emits so text assertions read naturally. */
function textOf(html: string): string {
  return html
    .replace(/<[^>]+>/g, ' ')
    .replace(/&amp;/g, '&')
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/\s+/g, ' ')
    .trim();
}

const makeNode = (overrides: Partial<NodeItem> = {}): NodeItem => ({
  id: 'switch-1',
  name: 'edge-sw-1',
  shortName: 'edge-sw-1',
  group: 'tag:host',
  datacenter: 'homelab',
  nodeType: 'router_switch',
  ip: '192.168.1.2',
  port: 161,
  tailscaleIp: '',
  tailscaleHost: '',
  osDescription: 'EdgeOS',
  status: 'online',
  uptime: '14d',
  hasGlances: false,
  hasCockpit: false,
  hasPodman: false,
  hasRestic: false,
  specs: {
    cpu: '',
    vcpus: 1,
    ramGiB: 1,
    motherboard: '',
    bios: '',
    ipmi: '',
    ecc: '',
    secureBoot: '',
    iommu: '',
  },
  ...overrides,
});

const FIXTURE = {
  device: {
    sysDescr: 'Edge Switch 48',
    sysName: 'edge-sw-1',
    sysObjectId: '1.3.6.1.4.1.9999.1',
    sysContact: 'ops@example.net',
    sysLocation: 'rack 4',
    uptimeSeconds: 1234567,
    uptime: '14d 6h 56m',
    host: '192.168.1.2',
    port: 161,
    version: '2c',
    config: {
      host: '192.168.1.2',
      port: 161,
      version: '2c',
      community: '•••••••• (vault: switch_community)',
      timeout: '3s',
      retries: 1,
    },
  },
  interfaces: [
    {
      index: 1,
      descr: '1/1/1',
      name: 'eth1',
      alias: 'uplink',
      type: 6,
      typeName: 'ethernetCsmacd',
      adminStatus: 'up',
      operStatus: 'up',
      speedBps: 1000000000,
      speed: '1 Gbps',
      mac: '00:11:22:33:44:01',
      mtu: 1500,
      pvid: 10,
      inOctets: 2048,
      outOctets: 4096,
      inErrors: 3,
      outErrors: 4,
      inDiscards: 5,
    },
    {
      index: 2,
      descr: '1/1/2',
      name: 'eth2',
      alias: '',
      type: 6,
      typeName: 'ethernetCsmacd',
      adminStatus: 'up',
      operStatus: 'down',
      speedBps: 0,
      speed: '',
      mac: '',
      mtu: 1500,
      pvid: 20,
      inOctets: 0,
      outOctets: 0,
      inErrors: 0,
      outErrors: 0,
      inDiscards: 0,
    },
  ],
  neighbours: [
    {
      localPortIndex: 1,
      localPort: 'eth1',
      remoteIndex: 1,
      chassisId: '00:11:22:33:44:99',
      portId: 'Gi0/7',
      portDesc: 'GigabitEthernet0/7',
      sysName: 'core-sw',
      sysDesc: 'Core Switch',
      managementAddress: '192.168.1.1',
      capabilities: ['bridge', 'router'],
    },
  ],
  vlans: [
    { id: 10, name: 'office', source: 'q-bridge' },
    { id: 20, name: 'mgmt', source: 'q-bridge' },
  ],
  arp: [{ ifIndex: 1, ifName: 'eth1', ip: '10.0.0.7', mac: '00:11:22:33:44:07', type: 'dynamic' }],
  mac: [{ mac: '00:11:22:33:44:55', bridgePort: 1, ifIndex: 1, ifName: 'eth1', status: 'learned' }],
  warnings: ['lldpRemSysDesc (1.0.8802.1.1.2.1.4.1.1.10): request timeout'],
  collectedAt: '2026-12-19T00:00:00Z',
  durationMs: 42,
  readOnly: true,
};

test('parseSNMPReadPayload normalizes the full fixture', () => {
  const payload = parseSNMPReadPayload(FIXTURE);
  assert.equal(payload.device.sysName, 'edge-sw-1');
  assert.equal(payload.device.port, 161);
  assert.equal(payload.interfaces.length, 2);
  assert.equal(payload.interfaces[0].speed, '1 Gbps');
  assert.equal(payload.neighbours[0].sysName, 'core-sw');
  assert.deepEqual(payload.neighbours[0].capabilities, ['bridge', 'router']);
  assert.equal(payload.vlans[0].name, 'office');
  assert.equal(payload.arp[0].ip, '10.0.0.7');
  assert.equal(payload.mac[0].mac, '00:11:22:33:44:55');
  assert.equal(payload.warnings.length, 1);
  assert.equal(payload.readOnly, true);
});

test('parseSNMPReadPayload never throws on malformed input', () => {
  for (const raw of [null, undefined, 'nope', 42, {}, { interfaces: 'nope', device: 7 }]) {
    const payload = parseSNMPReadPayload(raw);
    assert.deepEqual(payload.interfaces, []);
    assert.deepEqual(payload.neighbours, []);
    assert.deepEqual(payload.warnings, []);
    assert.equal(payload.device.sysName, '');
    // Absent readOnly defaults to the read-only contract.
    assert.equal(payload.readOnly, true);
  }
  assert.equal(parseSNMPReadPayload({ readOnly: false }).readOnly, false);
});

test('individual parsers coerce wire values', () => {
  const device = parseSNMPDevice({ port: '161', uptimeSeconds: '99', config: null });
  assert.equal(device.port, 161);
  assert.equal(device.uptimeSeconds, 99);
  assert.deepEqual(device.config, {});

  const iface = parseSNMPInterface({ index: '3', mtu: '9000', operStatus: 1 });
  assert.equal(iface.index, 3);
  assert.equal(iface.mtu, 9000);
  assert.equal(iface.operStatus, '1');

  const neighbour = parseSNMPNeighbour({ capabilities: ['bridge', 7, null] });
  assert.deepEqual(neighbour.capabilities, ['bridge', '7']);
});

test('portStateTone distinguishes up, down and unknown', () => {
  assert.match(portStateTone('up'), /8cd6cb/);
  assert.match(portStateTone('down'), /ffb4ab/);
  assert.match(portStateTone('lowerLayerDown'), /ffb4ab/);
  assert.match(portStateTone('dormant'), /e8c78c/);
  assert.match(portStateTone(''), /8d909b/);
});

test('SNMPDeviceView without a node renders the empty state', () => {
  const html = textOf(renderToStaticMarkup(React.createElement(SNMPDeviceView, { node: null })));
  assert.match(html, /No node selected/);
});

test('SNMPDeviceView with a node renders the header and loading state', () => {
  const html = textOf(renderToStaticMarkup(React.createElement(SNMPDeviceView, { node: makeNode() })));
  assert.match(html, /network\/snmp/);
  assert.match(html, /read-only/);
  assert.match(html, /Polling the device over SNMP/);
});

test('SNMPDevicePanel renders every section from the fixture', () => {
  const payload = parseSNMPReadPayload(FIXTURE);
  const html = textOf(renderToStaticMarkup(React.createElement(SNMPDevicePanel, { payload })));

  assert.match(html, /Edge Switch 48/);
  assert.match(html, /14d 6h 56m/);
  assert.match(html, /192\.168\.1\.2:161/);
  assert.match(html, /switch_community/);
  assert.match(html, /eth1/);
  assert.match(html, /1 Gbps/);
  assert.match(html, /core-sw/);
  assert.match(html, /192\.168\.1\.1/);
  assert.match(html, /office/);
  assert.match(html, /10\.0\.0\.7/);
  assert.match(html, /00:11:22:33:44:55/);
  assert.match(html, /request timeout/);
});

test('v3 summary shows the security parameters and only masked secrets', () => {
  const device = parseSNMPDevice({
    sysName: 'ap-1',
    version: '3',
    uptime: '1h 2m',
    config: {
      timeout: '3s',
      retries: 1,
      v3: {
        user: 'monitor',
        securityLevel: 'authPriv',
        authProtocol: 'SHA256',
        privProtocol: 'AES256',
        authSecret: '•••••••• (vault: snmp_auth)',
        privSecret: '•••••••• (env: ATC_SNMP_V3_PRIV_PASSPHRASE)',
      },
    },
  });
  const html = textOf(renderToStaticMarkup(React.createElement(SNMPDeviceSummary, { device })));
  assert.match(html, /monitor/);
  assert.match(html, /authPriv/);
  assert.match(html, /SHA256/);
  assert.match(html, /AES256/);
  assert.match(html, /snmp_auth/);
  assert.match(html, /ATC_SNMP_V3_PRIV_PASSPHRASE/);
  assert.doesNotMatch(html, /super-secret/);
});

test('empty tables render honest empty states', () => {
  const html = textOf(
    renderToStaticMarkup(
      React.createElement(
        'div',
        null,
        React.createElement(SNMPPortTable, { interfaces: [] }),
        React.createElement(SNMPNeighbourTable, { neighbours: [] }),
        React.createElement(SNMPVlanList, { vlans: [] }),
        React.createElement(SNMPAddressTables, { arp: [], mac: [] })
      )
    )
  );
  assert.match(html, /no interfaces/i);
  assert.match(html, /No LLDP neighbours reported/);
  assert.match(html, /No VLAN table exposed/);
  assert.match(html, /No ARP entries reported/);
  assert.match(html, /No forwarding-database entries reported/);
});

test('SNMPWarnings renders nothing when there are no warnings', () => {
  assert.equal(renderToStaticMarkup(React.createElement(SNMPWarnings, { warnings: [] })), '');
  const html = textOf(renderToStaticMarkup(React.createElement(SNMPWarnings, { warnings: ['a timeout'] })));
  assert.match(html, /a timeout/);
});
