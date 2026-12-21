# Windows Nodes

Windows hosts are managed **agentlessly** with PowerShell over a Windows
transport. Nothing is installed on the host: ATC speaks WinRM (or OpenSSH on
Windows) from the daemon, and every mutation is staged as a declarative Ansible
task in the mutation queue.

| Layer | Plugin | Responsibility |
|---|---|---|
| Connection | `connection/winrm` | WinRM dial, authentication, PowerShell execution |
| Services | `system/service` (Windows branch) | Service Control Manager inventory and lifecycle |
| Virtualization | `vm/hyperv` | Hyper-V VM inventory and lifecycle |

## 1. WinRM connection (`connection/winrm`)

The plugin implements the same contracts as `connection/ssh`: it provides a
`plugin.Runner`, a `Dialer`, a settings page, context-menu actions and compiled
Ansible tasks. A node whose active connection is `connection/winrm` resolves
its runner through this plugin.

### Configuration

Datacenter defaults live on the **WinRM Connection Defaults** settings page:

| Field | Key | Default |
|---|---|---|
| WinRM user | `defaultUser` | `Administrator` |
| WinRM port | `defaultPort` | `5985` |
| Use HTTPS | `useHttps` | `false` |
| Authentication | `authMethod` | `ntlm` |
| Connection timeout | `connectTimeoutSeconds` | `15` |
| Verify TLS certificates | `tlsVerify` | `true` |

Per-node overrides are read from the node's override map (node JSON /
*Edit Node*):

| Override | Meaning |
|---|---|
| `user`, `winrm_user` | Windows account |
| `winrm_port`, `port` | WinRM listener port |
| `winrm_https` | `true`/`false`; port `5986` implies HTTPS unless set |
| `winrm_transport`, `authMethod` | `ntlm`, `basic`, `kerberos` or `credssp` |
| `winrm_tls_verify` | `false` sets `InsecureSkipVerify` (self-signed lab certs) |
| `timeout` | Go duration, e.g. `30s` |
| `password` | Literal password override (highest precedence, tests only) |
| `password_env` | Name of an environment variable holding the password |
| `vaultSecretId` | Ansible Vault variable holding the password |
| `krb_realm`, `krb_config`, `krb_spn` | Kerberos realm, `krb5.conf` path, SPN |

### Credentials

The password is resolved in this order: literal `password` override →
`password_env` environment variable → `vaultSecretId` via the Ansible Vault
resolver. If none resolves, the connection fails loudly with the missing
credential named. The password is never logged, serialized or returned: the
read view exposes only the account, port, scheme and authentication method.

### Authentication methods

| Method | Notes |
|---|---|
| `ntlm` | Default; local or domain accounts, no domain controller needed |
| `basic` | Local accounts only; requires `AllowUnencrypted` on HTTP or HTTPS |
| `kerberos` | Domain accounts; requires `krb_realm` and `krb_config` overrides |
| `credssp` | Credential delegation (double-hop); requires CredSSP enabled on the host |

Certificate authentication is not supported by the Go transport and is
rejected with an explicit error rather than silently downgraded.

### Quoting and execution

Every script is UTF-16LE encoded and sent as
`powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand <base64>`.
Operator text (`$variables`, quotes, backticks, newlines) is never spliced into
a command line. stdout, stderr and the exit code are kept separate; a non-zero
exit code is reported as an error with the real output.

### Interactive terminal

A node reached over WinRM (or whose `nodeType` is Windows) gets a real
PowerShell terminal tab instead of an SSH spawn error. The hub starts one
persistent PowerShell host on the WinRM shell as a single encoded
`powershell.exe` invocation: it reads the shell's stdin one character at a
time and runs a line as soon as CR or LF ends it (so the bare CR a browser
terminal sends for Enter works, and DEL edits the pending line), so output
streams while the terminal is still open and a failing line is reported
without ending the session.

A plain `powershell.exe ... -Command -` is deliberately not used. With
`-NoExit`, PowerShell leaves its stdin loop after the first chunk and waits on
a console prompt WinRM does not provide, so later keystrokes are dropped;
without it, an incomplete statement (an open brace, a dangling quote) wedges
the parser waiting for console continuation input. The terminal is therefore
line-oriented: a multi-line block must be entered on one line or pasted, and
full-screen console programs are not supported. WinRM exposes no PTY, so a
terminal resize is an honest no-op (documented, never faked).

The interactive shell's WinRM client uses a one-second `OperationTimeout`
(`InteractiveOperationTimeout`). WinRM serializes operations on one shell and
the Go transport reads output with a long-polling `GetOutput` request: with the
library default of 60 seconds a keystroke queued behind that poll waited for
the HTTP response-header timeout (15 seconds by default), so the terminal
looked dead until stdin closed and flushed everything at once. Releasing the
poll every second keeps input and output flowing.

Closing the tab ends stdin, signals the command and deletes the WinRM shell;
the command context is cancelled exactly once.

There is never a local-shell fallback: if the WinRM shell cannot be opened
(missing credential, unreachable host, missing factory), the terminal shows the
transport error and exits.

### TLS

HTTPS uses the standard WinRM listener port `5986`. Certificate verification is
on by default; set `winrm_tls_verify=false` only for self-signed lab
certificates, and the read view reports the effective setting. A CA bundle can
be supplied by the operator through the system trust store.

### Tailnet routes

WinRM dials the node route through the same transport selection as SSH: a
`100.64.0.0/10` or `*.ts.net` address goes through ATC's own tsnet node when the
controller has no host-level `tailscaled` route; otherwise the host stack is
used.

### The Windows administrator check

There is no POSIX privilege ladder on Windows (`run0 → sudo -n → doas -n →
none` does not apply, and Windows tasks never request Ansible `become`). WinRM
itself authorizes the connection: the account must be a member of the local
**Administrators** group (or be granted access through the WinRM SDDL). The
`connection/winrm` read view evaluates
`WindowsPrincipal.IsInRole(Administrators)` on the target and reports
`isAdmin` plus a warning when it is false, so service and Hyper-V mutations that
will be rejected by Windows are visible before they are staged.

## 2. Windows services (`system/service`)

For a Windows host the plugin:

- probes `(Get-CimInstance Win32_Service | Measure-Object).Count`;
- reads every service from `Win32_Service` (`Name`, `DisplayName`, `State`,
  `StartMode`, `ProcessId`, `StartName`) and maps the Service Control Manager
  state onto the existing view model (`Running` → `active/running`,
  `Stopped` → `inactive/stopped`, pending states → `activating`/`deactivating`);
- compiles lifecycle actions into **native** modules:

| Action | Module | Parameters |
|---|---|---|
| start | `ansible.windows.win_service` | `state: started` |
| stop | `ansible.windows.win_service` | `state: stopped` (+ optional `force_dependent_services`) |
| restart | `ansible.windows.win_service` | `state: restarted` |
| enable | `ansible.windows.win_service` | `start_mode: auto` |
| disable | `ansible.windows.win_service` | `start_mode: disabled` |
| reboot | `ansible.windows.win_reboot` | `msg`, `reboot_timeout` |

systemd-only actions (`daemon-reload`, drop-in installation) are refused on
Windows with an explicit error instead of being approximated.

## 3. Hyper-V (`vm/hyperv`)

The plugin is compatible with Windows hosts only. It:

- probes that the Hyper-V PowerShell module can run `Get-VM`;
- reads `Get-VM` (name, id, state, generation, version, vCPU count, assigned
  memory, uptime) and reports the VMMS service state;
- projects VMs into the same `vms` shape as the coordinator's VM endpoint, so
  `GET /api/nodes/:id/vms` routes Windows hosts here and the existing VM view
  renders them;
- compiles lifecycle actions into the certified
  `microsoft.hyperv.hv_vm_state` module:

| Action | `hv_vm_state` |
|---|---|
| start, resume | `state: running` |
| shutdown | `state: stopped` |
| destroy / poweroff | `state: stopped`, `force: true` |
| reboot / restart | `state: restarted` |
| reset | `state: restarted`, `force: true` |
| suspend / pause | `state: paused` |
| save | `state: saved` |

If the collection is missing, the existing Galaxy collection guard asks the
operator to install it (`POST /api/ansible/collections/install`) before the task
runs.

## 4. Event logs (`logs/wineventlog`)

The plugin is compatible with Windows hosts only and is strictly read-only: it
queries `Get-WinEvent` through the node's Windows transport (WinRM or OpenSSH)
via `pkg/winshell`, so operator text is never spliced into a shell command.

- Read options come from the node's plugin overrides, falling back to the
  datacenter defaults on the **Windows Event Log Defaults** settings page:

| Override | Default | Accepted |
|---|---|---|
| `log` | `System` | `^[A-Za-z][A-Za-z0-9 ._/-]{0,64}$` |
| `level` | all | comma list of `critical`, `error`, `warning`, `information`, `verbose` (max 5) |
| `provider` | all | `^[A-Za-z0-9][A-Za-z0-9 ._/-]{0,120}$` |
| `lines` | `100` | 1-500 |

- Invalid values are rejected before any script reaches the host.
- The payload carries `entries` (newest first, `[]` never `null`), `log`,
  `levels`, `provider`, `count` and `truncated`; messages are capped at 2000
  runes and the list at 500 entries, and `truncated` is set when either cap is
  hit.
- `WindowsEventLogView` renders the entries with a client-side level filter.
  Nothing is written, cleared, started or stopped.

## 5. Queue behaviour for Windows tasks

`ansqueue` emits `ansible_connection: winrm` for WinRM tasks plus:

- `ansible_winrm_transport` when the task connection carries a transport;
- `ansible_winrm_scheme` (`http`/`https`, inferred from port `5986`);
- `ansible_winrm_server_cert_validation: ignore` only when TLS verification was
  explicitly disabled.

It never emits POSIX `become` for a WinRM task, even when the queue task
requests elevation. The queue still runs one task at a time and halts on the
first failure (`ANSIBLE_STDOUT_CALLBACK=json`).

Credentials for queue runs travel through Ansible's own WinRM variables. The
queue runner materialises the coordinator vault variables to an ephemeral file
(`--extra-vars @<file>`), so a vault variable named `ansible_password` (and,
optionally, `ansible_winrm_transport`) is picked up by Ansible. No secret is
written into the task JSON.

## 6. Current limitations

- **Add Node → WinRM** verifies before it saves: the form resolves the
  credential (an existing Ansible Vault variable, or a new one encrypted via
  `ansible-vault encrypt_string`), calls `POST /api/winrm/test`, and only then
  records a `windows` node. The test runs `$env:COMPUTERNAME` and `whoami` over
  the real WinRM transport and shows exactly what the host returned; a failure
  shows the transport error and creates nothing. After the test succeeds the
  form also probes the host's hardware over WinRM and saves the real specs and
  OS description when the host answers. No hardware specs are invented: a
  failed or partial probe still saves the node unmonitored with `Pending probe`.
- **Hardware probe on a saved Windows node** now runs over WinRM: "Probe
  hardware" executes a read-only PowerShell script on the host and fills the
  node's specs with the real OS caption/version, CPU name, logical processors,
  RAM, baseboard, BIOS and Secure Boot state. IPMI, ECC and IOMMU are not probed
  on Windows: the values stay "Unknown"/empty rather than being guessed (a
  Windows host has no cheap, honest read for them). Fields the host does not
  report are left untouched, never synthesized.
- The interactive terminal on Windows is a line-oriented PowerShell session
  over WinRM: each line runs independently (no continuation prompt), and
  WinRM exposes no PTY, so full-screen console programs are not supported and
  terminal resize is a no-op.
- Windows event log collection is available through the read-only
  `logs/wineventlog` plugin page (`Get-WinEvent` over WinRM/OpenSSH); the service
  detail drawer for a Windows node shows the same event log read-only instead of
  linking to the Linux-only systemd log endpoints.
- Live validation on real Windows hardware is a later phase; the unit tests are
  offline with fake runners.

## 7. Verification

```bash
cd backend-go
go test ./plugins/connection/winrm ./plugins/vm/hyperv ./plugins/system/service \
        ./plugins/logs/wineventlog \
        ./pkg/winshell ./pkg/ansqueue ./pkg/plugin ./pkg/readonlyapi ./pkg/nodeapi ./pkg/ssh
```

No Windows host or network access is required: the tests drive fake WinRM
executors and fake PowerShell runners.
