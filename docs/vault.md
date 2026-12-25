# Ansible Vault Secrets Management

Air Traffic Control stores sensitive playbook variables, SSH credentials, and
service secrets encrypted with `ansible-vault` (AES256) in the coordinator's
SQLite database (`data/hosts-cache.sqlite`, table `vault_variables`). Every
operation is governed by the **write-only Secret Protection Invariant**: stored
values are never returned to the browser, rendered in plaintext, or written to
logs.

For short-lived OpenSSH host and user certificates managed alongside static
vault-backed SSH keys, see [SSH CA](ssh-ca.md).

## UI surfaces

### Full-page Vault manager (`VaultSettingsPage`)

`src/components/VaultSettingsPage.tsx` provides the dedicated Ansible Vault
management view under the Datacenter sidebar's **Vars & Vault Secrets**
(`vars_vault`) section:

- Displays the configured vault password source badge (`vault_password_file`,
  `environment`, `prompt per save`, or `unknown` while loading).
- Lists all stored vault variables by name, masked value, and last-updated
  timestamp (`YYYY-MM-DD HH:MM`, or `—` if unavailable).
- Supports creating, renaming, rotating (replacing the encrypted value), and
  deleting variables with an inline delete confirmation.
- Editing a variable never loads the existing secret: operators enter a
  replacement value or change the variable name to rename the existing
  ciphertext in place.
- Accepts an optional per-request **Vault password** input (required when no
  automated password source is configured); the password is sent only for that
  request and is never persisted or logged.

### Structured & YAML variable editor (`VarsSecretsEditor`)

`src/components/VarsSecretsEditor.tsx` is embedded in host/group variable and
playbook workflows (`DatacenterVarsPage`, `GroupVarsModal`, and
`RunPlaybookModal`):

- Switches between a **Structured UI** table and a **Raw YAML** editor with
  line-numbered gutter and syntax validation.
- Supports `String`, `Number`, `Boolean`, and `Secret / Vault` variable types.
- Detects `$ANSIBLE_VAULT;` ciphertext payloads automatically and labels them
  **Vault Encrypted** while masking secret inputs (`type="password"`).

### Related views

- **SSH Vault Secrets** (`DatacenterSettingsView` `ssh-vault` setting page):
  manages vault variables referenced as SSH host credentials (`vaultSecretId`).
- **Vault Audit tab** (`src/components/VaultAuditPanel.tsx`): displays the
  metadata-only decryption and mutation audit trail from `GET /api/vault/audit`,
  filterable by variable name and target host.

## Write-only masking invariant

Client-side and server-side helpers (`src/utils/vaultMasking.ts` and
`backend-go/pkg/vaultapi/vault.go`) enforce a single display format for vault
variables:

```
•••••••• (vault: <variable_name>)
```

- `maskVaultValue(name)` carries only the variable name, never the underlying
  plaintext or ciphertext.
- `GET /api/vault/variables` emits only `{ name, createdAt, updatedAt, maskedValue }`.
- Variable names must be valid Ansible identifiers matching
  `^[A-Za-z_][A-Za-z0-9_]*$`, validated on both the client
  (`isValidVaultVariableName`) and the Go API (`IsValidVaultVariableName`).
- During playbook execution, `MaterializeVaultVarsFile` writes an ephemeral
  `0600` file containing only `!vault |` AES256 ciphertext blocks and passes it
  as `--extra-vars @vault.yml`, removing the temporary directory when the run
  finishes.

## HTTP API

All `/api/vault/*` routes are mounted by `backend-go/pkg/vaultapi/api.go` and
require the `admin` role (`backend-go/pkg/auth/policy.go`).

| Method and path | Behavior |
| --- | --- |
| `GET /api/vault/status` | Reports password source availability: `{"success": true, "hasPasswordSource": bool, "source": "file" \| "env" \| "ask_password"}`. |
| `GET /api/vault/variables` | Lists stored vault variables as masked metadata only: `{"success": true, "variables": [{"name", "createdAt", "updatedAt", "maskedValue"}], "total": N}`. |
| `POST /api/vault/variables` | Creates and encrypts a new variable from `{"name", "value", "password"?}`. Returns `201` with the masked variable view, `400` on invalid name/empty value/missing password, or `409` if the name already exists. |
| `PUT /api/vault/variables/<name>` | Updates an existing variable from `{"value"?, "newName"?, "password"?}`. Omitting `value` performs a rename-only re-framing of the existing ciphertext; supplying `value` re-encrypts via `ansible-vault`. Returns `200` with the masked view, `404` if missing, or `409` on rename collision. |
| `DELETE /api/vault/variables/<name>` | Deletes a stored variable and returns `{"success": true, "deleted": true, "name": "<name>"}` (`404` if missing). |
| `GET /api/vault/audit` | Returns newest-first metadata-only audit events (`variable`, `host`, and `limit` query parameters supported). |
| `POST /api/vault/encrypt` | Encrypts a plaintext payload with `ansible-vault encrypt_string` and returns `{"success": true, "vaultBlock": "..."}`; persists to `vault_variables` when a variable name is supplied. |
| `POST /api/vault/decrypt` | Decrypts a vault block server-side and records an audit event in `vault_audit_log`. |

If the SQLite store is not configured, variable endpoints fail closed with `503`.

## Password source resolution

`ResolveVaultPasswordSource` (`backend-go/pkg/vaultapi/vault.go`) resolves the
master vault password in strict precedence order:

1. **`file` (`vault_password_file`):** checks an explicit `VaultPasswordFile`
   option or `vault_password_file` in `ansible/ansible.cfg`. Relative paths are
   resolved against the directory containing `ansible.cfg` first, then the
   repository root.
2. **`env` / `file` (environment variables):**
   - `ANSIBLE_VAULT_PASSWORD` — inline password string (`source: "env"`,
     displayed as `environment` in `VaultSettingsPage`).
   - `ANSIBLE_VAULT_PASSWORD_FILE` — path to a password file (`source: "file"`,
     displayed as `vault_password_file` in `VaultSettingsPage`).
3. **`ask_password` (interactive fallback):** when neither a file nor an
   environment variable yields a password, `hasPasswordSource` is `false`
   (displayed as `prompt per save`) and write requests must supply a one-time
   `password` field in the request body.

When shelling out to `ansible-vault`, `GetVaultExecutionEnv` strips conflicting
`ANSIBLE_VAULT_PASSWORD_FILE`, `ANSIBLE_VAULT_IDENTITY_LIST`,
`DEFAULT_VAULT_PASSWORD_FILE`, and `ANSIBLE_CONFIG` variables and passes the
resolved password through a `0600` temporary file that is removed immediately
after the command exits.

## Runtime credential resolution and audit trail

Host SSH connections resolve static keys and passwords stored in the vault
through `backend-go/pkg/secrets` (`vaultSecretId`), caching decrypted values in
memory only (60-second TTL, invalidated immediately when `updated_at` changes)
and recording metadata-only entries in `vault_audit_log` (variable name, actor,
host, action, password source, and timestamp). When a host transitions to
short-lived OpenSSH certificates, see [SSH CA](ssh-ca.md) for certificate
issuance, `known_hosts` trust anchors, and KRL revocation.
