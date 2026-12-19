# SNMP network devices (`network/snmp` + `connection/snmp`)

Switches, access points and routers are managed over **SNMP**, not SSH. Two
compile-time Go plugins plus a shared client package implement that:

| Piece | Package | Registered as |
| --- | --- | --- |
| SNMP transport | `backend-go/plugins/connection/snmp` | `connection/snmp` |
| Device collector / view | `backend-go/plugins/network/snmp` | `network/snmp` |
| Shared v2c/v3 client | `backend-go/pkg/snmpclient` | (library) |

Both plugins are blank-imported in `backend-go/plugins/all/all.go`. The device
view renders through `src/components/SNMPDeviceView.tsx` via the plugin view
registry (`src/plugins/views/index.tsx`).

---

## 1. Network devices are not server nodes

| Concern | Server node (Linux/Windows) | Network device (switch/AP/router) |
| --- | --- | --- |
| Transport | SSH / WinRM / Tailscale SSH | SNMP over UDP (`connection/snmp`) |
| Shell | Yes: `plugin.Runner.RunCommand` executes | None: the runner refuses every command with an explicit error |
| Mutations | Declarative Ansible tasks in the mutation queue | Not possible: the device cannot run Ansible. SNMP v1 is **read-only** |
| Identity | OS, package manager, elevation plugins | `sysDescr` / `sysName` / `sysObjectID` / `sysUpTime` |
| Inventory type | `linux`, `windows`, `proxmox`, ... | `router_switch` (`OSFamily: "router_switch"`) |
| Credentials | SSH key/password or keyless Tailscale | v2c community or v3 USM user/auth/priv |
| Telemetry | Glances / proc / sysfs | Interface table, VLANs, LLDP, ARP, MAC over SNMP |

The shell runner returned by `connection/snmp` exists only because the plugin
framework always resolves a runner before calling a plugin. It always fails:

```
SNMP device "192.168.1.2" has no shell: command execution is unsupported over
SNMP (requested "ip link show"); read device state in the SNMP device view
```

---

## 2. Adding a switch

1. Add the device as a node with node type `router_switch` and its management IP
   (LAN address or any address the daemon can route to).
2. In **Edit Node → Connection plugin** choose `connection/snmp` for appliances
   without SSH (or leave SSH for appliances that also expose a shell).
3. Fill in the **SNMP polling** section:
   - SNMP version (`2c` or `3`) and port (default `161`).
   - v2c: the *name* of a vault variable holding the community string.
   - v3: USM user, auth protocol, auth vault variable, privacy protocol and
     privacy vault variable.
4. Open the node's **SNMP Network Device** tab in the sub-sidebar.

Credentials are never typed into the node record: the modal stores vault
variable *names*, and the daemon resolves their values at poll time.

---

## 3. Credential resolution

All keys are node `pluginOverrides` (surfaced on `HostFacts.Overrides`).

### v2c

| Order | Source | Key |
| --- | --- | --- |
| 1 | Vault variable | `snmp_community_vault_var` |
| 2 | Node vault secret | the node's `vaultSecretId` |
| 3 | Environment | `ATC_SNMP_COMMUNITY` |

### v3 (USM)

| Field | Override | Vault override | Environment |
| --- | --- | --- | --- |
| User | `snmp_v3_user` | — | — |
| Security level | `snmp_v3_security_level` (`noAuthNoPriv`, `authNoPriv`, `authPriv`) | derived from credentials when unset | — |
| Auth protocol | `snmp_v3_auth_protocol` (`MD5`, `SHA`, `SHA224`, `SHA256`, `SHA384`, `SHA512`; default `SHA`) | — | — |
| Auth passphrase | — | `snmp_v3_auth_vault_var` | `ATC_SNMP_V3_AUTH_PASSPHRASE` |
| Priv protocol | `snmp_v3_priv_protocol` (`DES`, `AES`, `AES192`, `AES256`, `AES192C`, `AES256C`; default `AES`) | — | — |
| Priv passphrase | — | `snmp_v3_priv_vault_var` | `ATC_SNMP_V3_PRIV_PASSPHRASE` |

Other overrides: `snmp_host` (defaults to the node route), `snmp_port`,
`snmp_version`, `snmp_timeout` (Go duration, default `3s`), `snmp_retries`
(default `1`), `snmp_max_repetitions` (default `20`) and `snmp_v3_context`.

### Masking

`snmpclient.Config.MarshalJSON` always emits the masked shape, so a secret
cannot be serialized by accident:

```json
{
  "host": "192.168.1.2",
  "port": 161,
  "version": "3",
  "timeout": "3s",
  "retries": 1,
  "v3": {
    "user": "monitor",
    "securityLevel": "authPriv",
    "authProtocol": "SHA",
    "authSecret": "•••••••• (vault: snmp_v3_auth)",
    "privProtocol": "AES",
    "privSecret": "•••••••• (env: ATC_SNMP_V3_PRIV_PASSPHRASE)"
  }
}
```

The device view shows exactly this masked configuration. Inline plaintext
secrets in overrides are ignored by design.

---

## 4. What is collected

`GET /api/nodes/:id/plugins/network/snmp` returns one snapshot:

| Section | MIB / OIDs | Fatal if unavailable? |
| --- | --- | --- |
| Device identity | SNMPv2-MIB system group (`1.3.6.1.2.1.1`) | Yes |
| Ports | IF-MIB `ifTable` + `ifXTable` (`1.3.6.1.2.1.2.2.1`, `1.3.6.1.2.1.31.1.1.1`) | Yes (`ifDescr`) |
| VLANs | Q-BRIDGE-MIB `dot1qVlanStaticName`, Cisco VTP VLAN table | No |
| LLDP neighbours | LLDP-MIB remote table (`1.0.8802.1.1.2.1.4`) | No |
| ARP | IP-MIB `ipNetToMediaTable` (`1.3.6.1.2.1.4.22`) | No |
| MAC forwarding | BRIDGE-MIB `dot1dTpFdbTable` joined to `dot1dBasePortIfIndex` | No |

Port rows join `ifDescr`, `ifName`, `ifAlias`, `ifType`, `ifOperStatus`,
`ifAdminStatus`, `ifSpeed`/`ifHighSpeed`, `ifPhysAddress`, `ifMtu`,
`ifHCInOctets`/`ifHCOutOctets` (falling back to the 32-bit counters),
`ifInErrors`, `ifOutErrors`, `ifInDiscards`, and the port's `dot1qPvid` when the
bridge exposes it.

Optional tables that the device does not answer are reported in `warnings`
with the real OID and error text, never silently dropped or replaced by
placeholder rows. Every table is capped at 4096 entries and a truncation is
reported in `warnings`.

### Cache TTL

`network/snmp` declares `CollectionSchedule` from
`newapi.DefaultScheduleForKind(plugin.KindNetwork)`: **30 s interval and TTL**,
the AGENTS.md "interfaces & network" tier. Probe detections are cached by
`plugin.ProbeCache` under the same kind TTL. The SNMP read itself is an
on-demand walk; there is no second in-plugin cache to go stale.

---

## 5. Read-only policy (v1)

ATC never issues SNMP SET requests against network devices:

- `snmpclient.Client` has no `Set` method.
- `network/snmp` declares no actions, and `connection/snmp` exposes no
  mutation action.
- Configuration changes belong to the device's own management plane until a
  write design (with audit, rollback and confirmation) is agreed with the
  coordinator. SNMP writes cannot go through the Ansible queue because the
  device cannot run Ansible.

---

## 6. Failure behaviour

| Situation | Result |
| --- | --- |
| No community / USM credentials configured | Probe `UNAVAILABLE` with the missing override and environment variable names |
| Vault variable missing or undecryptable | Probe `UNAVAILABLE` with the vault variable name and the resolver error |
| Device unreachable / wrong community | Probe `UNREACHABLE` with `SNMP get <host>:<port>: <error>` |
| Device answers but interface table fails | `Read` returns the real walk error |
| Device lacks VLAN/LLDP/ARP/MAC tables | Snapshot returned with `warnings` entries for each failed table |

Nothing is fabricated: there are no synthetic ports, gauges or neighbours.

---

## 7. Tests

Offline only, with a fake SNMP transport and scripted PDUs (no device, no
socket):

```bash
cd backend-go && go test ./pkg/snmpclient/ ./plugins/connection/snmp/ ./plugins/network/snmp/
node --import tsx --test src/components/SNMPDeviceView.test.tsx
```

The Go tests cover credential resolution and masking, protocol validation,
PDU/index helpers, probe/read error paths, the full collector joins (ports,
counters, LLDP, VLAN, ARP, MAC), truncation and warning behaviour. The frontend
test covers payload normalization, formatting and SSR rendering of every
section.
