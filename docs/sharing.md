# Temporary downloads

**ADR 002 · Accepted · 2026-12-30.** Let an operator share one pinned export with a recipient who has only a browser. There are no user accounts in this mode. Anyone with both secrets can claim the export. This does not establish a person's identity or provide independent authentication factors.

## One operator command

```sh
safe share gitlab@latest --all --ttl 1h
```

Use `--path` to select a UTF-8 path instead of `--all`. Both `share` and `download` reject invalid UTF-8 in a selector before sending a request.

[The fleet example](../examples/fleet/safe.yaml) places this optional policy in the root file.

```yaml
share:
  url: https://download.example.org
  ttl: 1h
  sources: [gitlab]
```

| Input | What the command uses |
| --- | --- |
| `share.url` | Required dedicated public HTTPS origin. Reject credentials, paths, query strings and fragments. Never infer the origin from request headers. |
| `share.ttl` | Required default and maximum lifetime. Positive whole minutes or hours, at most 24 hours. A shorter CLI duration is allowed. Refuse a longer one. |
| `share.sources` | Required nonempty allowlist of distinct existing source names. Omission of the whole block disables sharing. |
| `sources.gitlab.to` | Resolves `archive` in `stores`. Source name scopes the history. |
| `stores.archive.s3` | Resolves the profile, bucket and optional prefix on the private worker. |
| `stores.archive.repository` | Uses deduplication scope to find the repository and the identity reference to open its key envelope. The repository handles decoding existing data. |
| `@latest`, `@91c8f0a94e21` | Resolve a [snapshot selector](configuration.md#snapshot-selectors) once. Display its full ID, capture time, age and size before confirmation. |

The local CLI talks to the worker over a permissions-restricted Unix socket. The worker's loaded configuration is authoritative. No public issue, list or revoke routes. Recheck policy inside the engine for embedded callers too. Fail closed on an unknown source, stale repository identity, incomplete snapshot or inaccessible data. Never fall back to a different backup.

Sharing does not contact the original server or bucket, run hooks, evaluate schedules or trigger a backup. Current file filters do not redact historical data. An older backup may contain files that are excluded today.

## Issue and revoke

1. Use `safe share gitlab@latest --path /srv/gitlab/logs --ttl 15m` for a subtree. A request for the entire snapshot requires an interactive warning and confirmation or explicit `--all` in automation. Assume full trees include secrets. Inspect the selected paths before sharing. Never follow symlinks or hard links outside a selected subtree. Reject traversal and unsafe archive entries. Omit special files from browser exports and report omissions.
2. Pin the exact snapshot for the grant lifetime. Build a deterministic, uncompressed tar stream on demand. Compute length from manifest metadata. Support single HTTP ranges by regenerating headers and skipping preceding extents. Never write the export to local disk. S3 exports contain opaque payload IDs and a key catalog. A failed preparation issues no link. Cancel reads on disconnect, expiry or revocation. Release the pin after all streams terminate.
3. Generate a 256-bit link token and an independent 128-bit copyable secret with Go's `crypto/rand`. Store only their verifiers. Start the TTL when the export is ready. Show the grant ID, expiry, link and secret once in the issuing terminal. Send the secret through a different channel. Keep secrets out of arguments, shell history, logs and audit records.
4. `safe shares` lists grant IDs, scope, state and expiry locally. `safe revoke ID` invalidates the claim and session, aborts active streams and releases its snapshot pin. A lost secret requires a fresh grant. Revocation cannot erase bytes already delivered.

## Browser and service boundaries

Run `safe gateway` in a separate container behind TLS on a dedicated origin. It serves one bundled page with no analytics or third-party assets. It has no repository, host, SSH, S3 or administrative access. A narrow private socket allows redemption and range reads only. The private worker enforces scope, expiry, rate limits, session state and revocation on every read. The public process is still trusted with active downloads and submitted secrets.

- A link has the form `https://download.example.org/#TOKEN`. A [fragment](https://developer.mozilla.org/en-US/docs/Web/URI/Reference/Fragment) stays out of the initial HTTP request. Read it into memory, remove it from browser history, then submit it with the separate secret only on explicit form submission. GET and link previews never consume the grant.
- Check the exact origin and restrict requests to the same origin. Return uniform failures and use constant-time verifier comparisons. Atomically exchange a valid pair for one random server-side session. No second redemption. Session verifiers expire no later than the original grant.
- Limit attempts per grant and failures per client IP to 3 per second with a burst of 12. The gateway uses its direct peer IP and ignores incoming forwarding headers. Clients behind the same TLS proxy share a failure budget. A separate worker limit covers all 128 grants at their combined rate. The private [metrics endpoint](operations.md#metrics) counts throttled requests in `safe_share_claim_rate_limited_total`.
- Send a [host-only cookie](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Set-Cookie) with the `__Host-` prefix, `Secure`, `HttpOnly`, `SameSite=Strict` and `Path=/`. Use a strict CSP, frame denial, `no-store` and attachment disposition. Keep `Referrer-Policy: same-origin` on the form page so the browser sends its origin on submission. Other responses use `no-referrer`. Preserve these headers at the TLS proxy. Disable proxy caching, response buffering and sensitive request logging. Never redirect to a raw S3 URL.
- Follow the claim response’s 303 redirect to `/file/{grant-ID}`. Each grant has its own `__Host-safe-{grant-ID}` cookie and strong ETag. Resume on this URL using HTTP Range until expiry. A mismatched `If-Range` requests a full download (200). Discard the partial file in that case. Only one stream per grant at a time. Expiry limits socket writes on both the worker and gateway. Revocation interrupts the worker even when a browser stops reading. The gateway limits each downstream write to 15 seconds. Budget enough TTL for a large archive. This limits redemption to one session. It cannot prevent a recipient from copying the resulting file.
- Keep grant state in the worker. For v1, invalidate outstanding grants on worker restart and release expired pins before accepting new requests. Record issue, redemption, failure, expiry and revocation by opaque ID. Removing a source from policy revokes its grants.

Test simultaneous claims, link scanners, invalid codes, range requests after expiry, cancellation during transfer, worker restart, archive traversal, wrong source IDs and changes to `latest` after issue. Production use depends on these tests. If named-recipient identity is needed later, require verified authentication before redemption and bind the grant to that identity.
