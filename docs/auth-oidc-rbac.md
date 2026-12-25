# Authentication & RBAC (OIDC + local fallback)

Air Traffic Control can require authentication and enforce role-based access
control. The feature is **opt-in**: while nothing is configured the daemon keeps
its historical open behaviour (every request runs as a local admin principal).
As soon as OIDC is enabled or a local account exists, every `/api` and `/ws`
request must be authenticated.

Implementation: `backend-go/pkg/auth` (backend) and `src/utils/authModel.ts`,
`src/hooks/useAuth.tsx`, `src/components/LoginPage.tsx` (UI).

---

## 1. Roles

Three roles are ordered from least to most privileged:

| Role | Rank | Can do |
| :--- | :--- | :--- |
| `viewer` | 1 | Read every page and API `GET`. Cannot mutate anything and cannot open a terminal. |
| `operator` | 2 | Everything a viewer can, plus host mutations (packages, services, containers, queue execution, playbooks) and interactive terminals. |
| `admin` | 3 | Everything, including settings pages, the vault, authentication configuration and local user management. |

Unknown or missing roles are treated as **no role** and fail every check. The
UI mirrors the policy (hides or disables controls) but the daemon is
authoritative: a request is always re-checked server-side.

### Route policy (server-side)

`Middleware` (`pkg/auth/http.go`) and `RequiredRole(method, path)` /
`IsPublicRoute(method, path)` (`pkg/auth/policy.go`) canonicalize every request
path with `path.Clean("/" + raw)` before route classification and policy
evaluation so trailing slashes, duplicate slashes, and dot-segments (such as
`POST /api/nodes/`, `GET //api/vault/variables`, `/api/./vault/decrypt`, or
`//ws`) cannot bypass authorization checks:

| Rule | Minimum role |
| :--- | :--- |
| `/api/health`, login/logout/session/OIDC callback endpoints | public |
| Any other `GET`/`HEAD`/`OPTIONS` (including `GET /api/agent/status`, `GET /api/agent/ca`, `GET /api/assistant/config`, `GET /api/alerts/settings`) | `viewer` |
| Any other mutation | `operator` |
| `/api/settings*`, `/api/vault*`, `/api/webhooks*`, `/api/ansible/config*`, `/api/ansible/collections*` | `admin` |
| `/api/auth/users*`, `/api/auth/tokens*` | `admin` |
| `/api/sshca*`, `/api/tlsca*`, `/api/agent/enrollment-tokens*`, `/api/agent/revoke*` | `admin` |
| Mutations (`PUT`/`POST`/`PATCH`/`DELETE`) to `/api/assistant/config*`, `/api/alerts/settings*` | `admin` |
| `POST /api/nodes`, `PUT|PATCH|DELETE /api/nodes/:id` | `admin` |
| `/api/nodes/:id/<capability>/...` mutations | `operator` |

WebSocket frames are checked separately: opening `/ws` needs any session, and
terminal frames (`terminal_start`, `terminal_input`, ...) require `operator`.
A viewer receives a `terminal_data` refusal and a `terminal_exit` frame with
code 1 instead of a PTY.

---

## 2. OIDC single sign-on

Configure **Datacenter → Settings → Security & Access → Authentication & RBAC**
(or `PUT /api/settings/pages/auth/oidc`). The flow is authorization code with
PKCE (S256), `state` and `nonce`; the ID token is validated through the
provider's JWKS (signature, issuer, audience, expiry, nonce).

| Setting | Meaning |
| :--- | :--- |
| `oidcEnabled` | Offer "Sign in with SSO". |
| `issuerURL` | Issuer base URL; discovery is read from `/.well-known/openid-configuration`. |
| `clientID` | Registered client identifier. |
| `clientSecretVaultVar` | **Name** of an Ansible Vault variable holding the client secret. Never enter the secret itself. |
| `scopes` | Space-separated scopes; `openid` is always requested. Default `openid profile email`. |
| `roleClaim` | Claim carrying groups/roles. Default `groups`. |
| `adminGroups` / `operatorGroups` / `viewerGroups` | Comma-separated group names. Shell wildcards (`platform-*`) are supported; matching is case-insensitive. |
| `defaultRole` | Role for users matching no group. Default `viewer`. |
| `sessionTTLHours` | Session lifetime, 1–720 hours (default 12). |
| `localLoginEnabled` | Keep the password fallback available. Default `true`. |
| `redirectURL` | Optional explicit callback URL (required behind some reverse proxies). Default: `<scheme>://<host>/api/auth/oidc/callback`. |

The callback URL to register with the provider is
`<daemon-url>/api/auth/oidc/callback`.

### Role mapping

1. The value of `roleClaim` is flattened: a string (`"a b c"`) or an array
   (`["a","b"]`) both work.
2. Each value is matched against admin patterns first, then operator, then
   viewer. The most privileged match wins.
3. No match → `defaultRole`.

### Client secret

Resolved at login time, in order:

1. `ATC_OIDC_CLIENT_SECRET` (environment).
2. The vault variable named by `clientSecretVaultVar` (decrypted through
   `pkg/secrets`, i.e. ansible-vault).

If neither is set the client is treated as a public client using PKCE. Secrets
are never written to SQLite, logs or API responses.

### Environment overrides

| Variable | Effect |
| :--- | :--- |
| `ATC_OIDC_ISSUER` | Overrides `issuerURL`. |
| `ATC_OIDC_CLIENT_ID` | Overrides `clientID`. |
| `ATC_OIDC_CLIENT_SECRET` | Client secret (highest priority). |
| `ATC_TRUST_PROXY=1` | Believe `X-Forwarded-Proto`/`X-Forwarded-Host` for cookie `Secure` and callback URL. Only enable behind a trusted reverse proxy. |

---

## 3. Local login fallback

The local password login is the "never lock the owner out" path. It stays
available while `localLoginEnabled` is true and at least one local account
exists, even when the identity provider is down.

### First-run setup

When no local account exists, the login screen offers **first-run
administrator setup** to requests arriving over **loopback** only. Remote
first-run setup is refused; use one of these instead:

- `ATC_ADMIN_PASSWORD` (or `ATC_ADMIN_PASSWORD_FILE`) on the daemon: on
  startup, if no local user exists, the `admin` account is created with that
  password (bcrypt-hashed, never logged, never stored in plaintext).
- Configure OIDC and sign in through the provider.

Passwords must be 12–72 characters. Only bcrypt hashes are stored
(`auth_local_users.password_hash` in `data/hosts-cache.sqlite`).

### Emergency override

`ATC_AUTH_DISABLED=1` turns enforcement off (open mode) and is logged loudly.
Use it only to recover a locked-out daemon, then fix the configuration.

---

## 4. Sessions

- Server-side sessions in `auth_sessions` (same SQLite database): the cookie
  carries a random 256-bit token; only its SHA-256 hash is stored.
- Cookie `atc_session`: `HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure` when the
  request is HTTPS (directly or via a trusted proxy).
- Expired sessions are deleted on access and hourly by a cleanup loop.
- Logout (`POST /api/auth/logout`) deletes the row; deleting a user or changing
  a password revokes that user's sessions.
- Cross-site mutations are rejected (`Origin` must match the daemon host when
  present).

---

## 5. API tokens

API tokens are named, revocable, role-scoped credentials for external
integrations (scripts, monitoring, CI, the owner's own tools) that cannot reuse
a browser login. A token authenticates with `Authorization: Bearer atc_...` and
is checked **only when authentication is required**: in open mode the daemon
still runs as the local admin principal and tokens are irrelevant.

- The plaintext token (`atc_` + 32 random bytes, url-safe base64) is returned
  **once**, in the `POST` response. Only its SHA-256 hash is stored
  (`api_tokens.token_hash` in `data/hosts-cache.sqlite`), so a database leak
  does not leak usable credentials.
- The role is fixed when the token is created (`viewer`, `operator` or
  `admin`) and is re-checked on every request exactly like a session role.
- `expiresAt` is optional; without it the token never expires. An expired token
  is rejected and removed on use, and the hourly cleanup loop removes the rest.
- `lastUsedAt` records the last successful use (zero means never used).
- Revocation is immediate: deleting the row makes the token fail on its next
  request.

Token management is admin-only for every method.

### Routes

| Endpoint | Access | Purpose |
| :--- | :--- | :--- |
| `GET /api/auth/tokens` | admin | List token metadata (never the hash or plaintext). |
| `POST /api/auth/tokens` | admin | Create a token and return its plaintext once. |
| `DELETE /api/auth/tokens/{id}` | admin | Revoke a token (`204`; unknown id is `404`). |

```bash
# List tokens (using an admin session cookie or an admin token).
curl -s http://localhost:18090/api/auth/tokens \
  -H "Authorization: Bearer $ATC_ADMIN_TOKEN"

# Create an operator token that expires in a day. The response contains
# "token": "atc_..." exactly once - store it in a secret manager.
curl -s -X POST http://localhost:18090/api/auth/tokens \
  -H "Authorization: Bearer $ATC_ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"ci-deploy","role":"operator","expiresAt":"2026-12-31T00:00:00Z"}'

# Use it like any other credential.
curl -s http://localhost:18090/api/nodes \
  -H "Authorization: Bearer atc_..."

# Revoke it.
curl -s -o /dev/null -w '%{http_code}\n' -X DELETE \
  http://localhost:18090/api/auth/tokens/<id> \
  -H "Authorization: Bearer $ATC_ADMIN_TOKEN"
```

`POST` validates: `name` trimmed to 1–64 characters, `role` one of the three
roles (empty defaults to `viewer`), `expiresAt` an RFC3339 timestamp in the
future. Invalid input is `400`, other methods `405`, store failures `500`.

A token is accepted only from the `Authorization` header. A browser session
cookie is never treated as an API token, and a token placed in the session
cookie is not accepted.

---

## 6. API surface

| Endpoint | Access | Purpose |
| :--- | :--- | :--- |
| `GET /api/auth/config` | public | Login methods available. |
| `GET /api/auth/session` | public | Current session (or `authenticated: false`). |
| `POST /api/auth/local/login` | public | Username/password login (rate limited: 8 failures / 5 min / address). |
| `POST /api/auth/local/bootstrap` | public, loopback, no users | Create the first admin. |
| `POST /api/auth/logout` | public | Revoke the session. |
| `GET /api/auth/oidc/login` | public | Start the SSO flow (`?redirect=/path` for return). |
| `GET /api/auth/oidc/callback` | public | Authorization-code callback. |
| `GET|POST /api/auth/users` | admin | List/create local accounts. |
| `PUT|DELETE /api/auth/users/:username` | admin | Update/delete an account. The last local admin cannot be deleted or demoted. |
| `GET|POST /api/auth/tokens` | admin | List/create API tokens (plaintext returned once on create). |
| `DELETE /api/auth/tokens/:id` | admin | Revoke an API token. |
| `POST /api/auth/password` | session | Change the signed-in local account's password. |

---

## 7. Testing

Offline coverage lives in `backend-go/pkg/auth/*_test.go` and
`src/utils/authModel.test.ts` / `src/components/LoginPage.test.tsx`:

- a fake OIDC provider over `httptest` that signs real RS256 tokens, serves
  discovery + JWKS and validates PKCE;
- token-validation edge cases: expired, wrong audience, wrong issuer, bad
  signature, nonce mismatch, unsigned (`alg: none`) token, replayed/expired
  state, open-redirect attempts;
- the middleware route matrix for anonymous/viewer/operator/admin, expired
  sessions, bearer tokens, WebSocket gating and cross-origin mutation rejection;
- role mapping and claim-shape normalization;
- local login, rate limiting, bootstrap restrictions, last-admin protection and
  password changes.

Run them with `cd backend-go && go test ./pkg/auth/` and `npm test`.
