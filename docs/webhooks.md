# Webhook Subscriptions (`/api/webhooks`)

Named, revocable webhook subscriptions let an external integration receive alert
transitions from Air Traffic Control. Each subscription has a URL, an optional
event filter and its own HMAC signing secret, so a receiver can verify that a
delivery really came from this daemon. Subscriptions are managed over the admin
API; there is deliberately no UI for them (external integrations are API
clients).

The subscription table lives in the shared `data/hosts-cache.sqlite` database
next to the auth tables. Delivery reuses the alert notifier's snapshot: the same
read-only evaluation that feeds the single `ATC_ALERT_WEBHOOK_URL` webhook and
email also fans out to every enabled subscription.

## Subscription model

| Field | Meaning |
| :--- | :--- |
| `id` | 16 random hex bytes (32 characters), never reused. |
| `name` | 1–64 characters, trimmed. |
| `url` | Absolute `http` or `https` URL, at most 2048 characters, no userinfo, host required. |
| `events` | Subset of `alert.fired`, `alert.resolved`. Empty/omitted means every event. |
| `enabled` | Always `true` for new subscriptions. |
| `secret` | `whsec_` + 32 random hex bytes. Returned **only** by the create response. |
| `createdAt` | RFC3339 creation time. |

`alert.fired` carries alerts that became active (new or changed severity);
`alert.resolved` carries alerts that disappeared from the snapshot.

## Routes

Subscription management is **admin-only for every method** (the same policy as
`/api/auth/tokens`). Use an admin session cookie or an admin API token.

| Endpoint | Access | Purpose |
| :--- | :--- | :--- |
| `GET /api/webhooks` | admin | List subscriptions. Secrets are never included. |
| `POST /api/webhooks` | admin | Create one subscription; the response includes its secret once. |
| `DELETE /api/webhooks/{id}` | admin | Revoke one subscription (`204`; unknown id is `404`). |

```bash
# List current subscriptions.
curl -s http://localhost:18090/api/webhooks \
  -H "Authorization: Bearer $ATC_ADMIN_TOKEN"

# Create one. The response contains "secret": "whsec_..." exactly once,
# so copy it into the integration's configuration now.
curl -s -X POST http://localhost:18090/api/webhooks \
  -H "Authorization: Bearer $ATC_ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"on-call relay","url":"https://example.com/atc","events":["alert.fired","alert.resolved"]}'

# Revoke it.
curl -s -o /dev/null -w '%{http_code}\n' -X DELETE \
  http://localhost:18090/api/webhooks/<id> \
  -H "Authorization: Bearer $ATC_ADMIN_TOKEN"
```

`POST` validates the name, URL and event list. Invalid input is `400` with a
specific message (`name must be 1-64 characters`, `url must use http or https`,
`url must not include credentials`, `unknown event "..."`, ...), malformed JSON
or a body over 4 KiB is `400`, wrong methods are `405`, and store failures are
`500`.

## Delivery

Each event produces one JSON envelope per target subscription:

```json
{
  "event": "alert.fired",
  "delivery": "9f1c2e...",
  "timestamp": 1700000000,
  "data": [
    {
      "hostId": "node-1",
      "hostname": "node-1",
      "severity": "critical",
      "kind": "disk_usage",
      "source": "/var",
      "message": "disk usage 96%"
    }
  ]
}
```

`delivery` is a random id for this envelope (it is also the `X-ATC-Delivery`
header) and `timestamp` is the Unix time used in the signature. `data` is the
list of alerts behind the event.

Every request is a `POST` with `Content-Type: application/json` and:

| Header | Value |
| :--- | :--- |
| `X-ATC-Event` | `alert.fired` or `alert.resolved`. |
| `X-ATC-Delivery` | The envelope's `delivery` id. |
| `X-ATC-Timestamp` | The envelope's `timestamp`, as decimal seconds. |
| `X-ATC-Signature` | `sha256=` + hex HMAC-SHA256 of `"<timestamp>.<body>"`, keyed by the subscription secret. |

### Verifying the signature

Use the raw request body, not a re-serialized JSON value.

```python
import hashlib, hmac

def verify(secret: str, timestamp: str, body: bytes, signature: str) -> bool:
    expected = "sha256=" + hmac.new(
        secret.encode(), timestamp.encode() + b"." + body, hashlib.sha256
    ).hexdigest()
    return hmac.compare_digest(expected, signature)
```

```go
func verify(secret, timestamp string, body []byte, signature string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%s.", timestamp)
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(signature))
}
```

Reject old timestamps (for example older than five minutes) to bound replay of
a captured delivery.

### Retries and failures

- Up to 3 attempts per subscription on transport errors, `5xx` and `429`.
  Backoff is 1 s before the first retry and 5 s before the second (capped).
- Any `2xx` is delivered. Other `4xx` responses are final failures and are not
  retried.
- The response body is drained and closed with a 4 KiB cap; one attempt times
  out after 10 s by default.
- Deliveries are queued (128 by default). If the queue is full the **oldest**
  pending delivery is dropped so the notifier never blocks; drops are counted
  and logged at most once per 5 minutes.

## Secret at rest

The signing secret is stored as plaintext in the `webhook_subscriptions` table
of `data/hosts-cache.sqlite` because the daemon must present it on every
delivery. That database is a `0600` operator-only file, and the API never
returns the secret after creation. Treat a copy of the database as a copy of
the secrets, and rotate by deleting the subscription and creating a new one.

## SSRF note

The subscription URL is operator-supplied, so the daemon will make outbound
requests to whatever host it names. Only absolute `http(s)` URLs are accepted
and URLs with embedded userinfo are rejected, but there is no address
allowlist: an admin who can create a subscription can point it at internal
services reachable from the daemon host. Keep the admin role trusted, and treat
subscription management as equivalent to granting outbound network access from
the daemon.
