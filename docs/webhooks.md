# Webhooks

trace-brain can notify an HTTP endpoint when a note or a fact changes. Webhooks are
outbound notifications; they are not a way to send data into trace-brain.

- [Managing webhooks](#managing-webhooks)
- [Events](#events)
- [Payload](#payload)
- [Verifying the signature](#verifying-the-signature)
- [Delivery](#delivery)
- [URL rules](#url-rules)

## Managing webhooks

```sh
trace-brain webhook add https://hooks.example.com/trace-brain --secret-env WEBHOOK_SECRET
# Or pipe the secret via stdin (avoids exposing it in process arguments):
printf '%s' "$WEBHOOK_SECRET" | trace-brain webhook add https://hooks.example.com/trace-brain --secret-stdin
trace-brain webhook list
trace-brain webhook remove https://hooks.example.com/trace-brain
```

| Command | Meaning |
| --- | --- |
| `webhook add <url> (--secret-env VAR \| --secret-stdin \| --secret SECRET)` | Register a URL. A signing secret is required; prefer `--secret-env` or `--secret-stdin` so secrets stay out of command lines and shell history. |
| `webhook list` | Print the registered webhooks as JSON. The secret is shown as `[redacted]`. |
| `webhook remove <id-or-url>` | Remove a webhook by its ID (`wh-...`) or its URL. |

```json
{"id":"wh-4e74da41bdfe6fcb","url":"http://127.0.0.1:18765/hook","secret":"[redacted]","created_at":1796536601660}
```

A database holds at most 16 webhooks. Webhooks are keyed to the memory database you
select with `--db` and stored outside the repository in your private user
configuration directory (`$XDG_CONFIG_HOME/trace-brain/webhooks.json` when
`XDG_CONFIG_HOME` is set to an absolute path, otherwise `trace-brain/webhooks.json`
under the OS user config directory, mode `0600`) so signing secrets stay out of
project databases.

## Events

| Event | Sent when |
| --- | --- |
| `memory.added` | A note is saved with `remember` or `brain_remember` |
| `memory.updated` | A note is revised with `update` or `brain_update` |
| `memory.forgotten` | A memory is deleted with `forget` or `brain_forget` |
| `fact.asserted` | A claim is recorded with `facts assert` |
| `fact.retracted` | A claim is withdrawn with `facts retract` |
| `fact.forgotten` | A claim is deleted with `facts forget` |
| `consolidation.applied` | A reviewed proposal is applied with `consolidate apply` |
| `consolidation.undone` | An applied proposal is reversed with `consolidate undo` |

Imports from Trace history, document sync and automatically extracted facts do not
send events.

## Payload

The body is a JSON object. `event` and `type` both hold the event name, `timestamp`
is the delivery time in Unix milliseconds, and the event fields appear both at the
top level and under `data`.

```json
{
  "event": "memory.added",
  "type": "memory.added",
  "timestamp": 1796536601916,
  "id": "mem-1e9ff2251d1b45822bfdbefab37e81b8",
  "scope": "project",
  "source": "manual",
  "content": "Webhook test note API_KEY=⟨redacted:api-key:d0100bef⟩",
  "created_at": 1796536601908,
  "data": {
    "id": "mem-1e9ff2251d1b45822bfdbefab37e81b8",
    "scope": "project",
    "source": "manual",
    "content": "Webhook test note API_KEY=⟨redacted:api-key:d0100bef⟩",
    "created_at": 1796536601908
  }
}
```

| Event | Fields |
| --- | --- |
| `memory.added` | `id`, `scope`, `source`, `content`, `created_at` |
| `memory.updated` | `id`, `scope`, `content`, `updated_at` |
| `memory.forgotten` | `id` |
| `fact.asserted` | `fact`: the full claim, as printed by `facts assert` |
| `fact.retracted` | `id`, `at` |
| `fact.forgotten` | `id`, `scope` |
| `consolidation.applied` | `id`, `kind`, `output_id`, `at` |
| `consolidation.undone` | `id`, `kind`, `at` |

Content is redacted before it is sent, exactly as it is stored.

## Verifying the signature

Every delivery carries these headers:

| Header | Value |
| --- | --- |
| `Content-Type` | `application/json` |
| `X-Trace-Event` | The event name |
| `X-Trace-Signature` | `sha256=` followed by the hexadecimal HMAC-SHA256 of the raw body under your secret |
| `X-Hub-Signature-256`, `X-Signature` | The same value, for receivers that expect those header names |

Compute the HMAC over the exact bytes you received and compare it in constant time:

```python
import hashlib
import hmac

def verify(secret: bytes, body: bytes, header: str) -> bool:
    expected = "sha256=" + hmac.new(secret, body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected, header)
```

## Delivery

- Delivery is best effort. Each webhook gets one `POST` per event, with a timeout of
  at most 1.5 seconds; the timeout shrinks when the command or tool that made the
  change is close to its own deadline.
- Webhooks are called one after another, after the change has been stored. The
  response status is ignored. A failed or slow delivery is not retried and is not
  recorded, and it never fails the change that triggered it.
- Redirects are not followed.

Because there are no retries, treat webhooks as a hint to look at the memory, not
as a reliable event log.

## URL rules

- The URL must use `https`. Plain `http` is accepted only for a loopback host such
  as `127.0.0.1`, which is useful for local receivers.
- A URL must not contain embedded credentials (`https://user:password@host/`).
- Private, link-local, multicast and unspecified IP addresses, and the shared
  address range `100.64.0.0/10`, are refused. The check is repeated when the
  connection is made, so a host name cannot be pointed at such an address later.

| Error | Cause |
| --- | --- |
| `webhook URL must use https (or loopback http)` | A non-loopback `http` URL |
| `webhook URL host is not permitted` | A private or otherwise blocked address |
| `webhook URL must not include embedded credentials` | User information in the URL |
| `required flag(s) "secret" not set` | `webhook add` without `--secret` |
| `webhook limit (16) reached` | A seventeenth webhook |
