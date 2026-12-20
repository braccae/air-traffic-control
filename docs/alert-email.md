# Alert email delivery

The alert notifier (`backend-go/pkg/alertnotify`) can deliver alert
**transitions** by email in addition to the webhook. Email is configured
entirely from the daemon environment; there is no UI setting for it yet.

It is read-only with respect to hosts: the only side effect is the SMTP
conversation (plus the alert history write, when that store exists).

## Environment variables

Email is enabled when `ATC_ALERT_SMTP_HOST` is set. All variables are read once
at daemon startup.

| Variable                    | Default   | Meaning                                                        |
| --------------------------- | --------- | -------------------------------------------------------------- |
| `ATC_ALERT_SMTP_HOST`        | (empty)   | SMTP server host; empty disables email.                         |
| `ATC_ALERT_SMTP_PORT`        | `587`     | SMTP port, `1`..`65535`.                                        |
| `ATC_ALERT_SMTP_FROM`        | (none)    | Sender address (envelope and `From` header). Required.          |
| `ATC_ALERT_SMTP_TO`          | (none)    | Comma-separated recipient addresses. At least one is required.  |
| `ATC_ALERT_SMTP_USERNAME`    | (empty)   | AUTH PLAIN user; empty skips authentication.                    |
| `ATC_ALERT_SMTP_PASSWORD`    | (empty)   | AUTH PLAIN password.                                           |
| `ATC_ALERT_SMTP_TLS`         | `starttls`| `starttls`, `implicit` or `none`.                               |
| `ATC_ALERT_SMTP_TIMEOUT`     | `10s`     | Timeout for one send (a Go duration); the context deadline wins if earlier. |

`ATC_ALERT_SMTP_FROM` and every `ATC_ALERT_SMTP_TO` entry must parse as a mail
address (`net/mail`) and must not contain line breaks.

## TLS modes

- `starttls` (default): connect in plaintext, require the server to advertise
  `STARTTLS`, then upgrade. A server without `STARTTLS` is an error, never a
  silent plaintext fallback.
- `implicit`: TLS from the first byte (usually port 465).
- `none`: no encryption. Use it only on a trusted network or a loopback relay;
  AUTH over an unencrypted non-localhost connection is refused by Go's SMTP
  client, so the password is never sent in the clear.

Certificate verification uses the host name and the system trust store; there
is no option to disable it from the environment.

## Password handling

The password comes from the environment only. It is never written to a log,
never included in an error message, and never stored by the daemon.

## Delivery semantics

The notifier diffs consecutive alert snapshots and batches the transitions
(active first, then resolved, at most 20 per batch).

- **Webhook configured:** the webhook is the primary channel. It is POSTed
  first; a failure keeps the batch pending for the next tick. After a webhook
  success the same batch is also emailed, best effort: a mail failure is logged
  (rate-limited) but is not retried, because the webhook already delivered it
  and a retry would duplicate the notification.
- **No webhook, email configured:** email is the primary channel. The batch is
  cleared only when the send succeeds; a failure keeps it pending and it is
  retried on the next tick.
- **No webhook, no email:** history-only mode, unchanged: transitions are
  recorded and cleared without delivery.

The email subject summarizes the batch, for example
`[ATC] 2 active, 1 resolved alerts`, and the body has an `Active:` block and a
`Resolved:` block with one `[severity] host kind source: message` line per
alert. The body is capped at 2000 characters, like the webhook text.

## Not in the UI yet

The Alerts view and the alert settings pages show and configure the webhook
history only; SMTP is environment-only for now. A settings page for delivery
channels is a follow-up.
