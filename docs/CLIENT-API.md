# Single-client API v1

The [OpenAPI document](client-api.openapi.json) describes the wire format. The [standalone .NET 8 client](../examples/dotnet/XuiClientApi.cs) uses the base class library. This version supports named VMess and VLESS clients with standard UUIDs on one panel at a time.

## Establish a session

1. Configure the panel URL, including any base path and a trailing slash. Use HTTPS or a trusted loopback tunnel. Keep one cookie jar per panel and operator. Disable automatic redirects.
2. Send form fields `username` and `password` to `POST login`. Check the JSON `success` field even on HTTP 200. Retain the session cookie. Signing in again is necessary after moving from the old cookie format.
3. Call `GET xui/API/v1/capabilities` with that cookie. Require `success`, `obj.version == 1`, `obj.revision == 3` and the actions you need in `obj.clientActions`. A 404 can indicate an older panel or a wrong base path. Treat a redirect, HTML or login failure as a configuration or authentication problem.

Use paths relative to that base URL. For example, a panel at `https://panel.example.invalid/admin/` receives requests at `/admin/xui/API/v1/...`. Keep the account UUID in the JSON body and out of logs. The login grants panel permissions. Keep credentials in a secret store and restrict access to the management interface.

## Routes

`GET xui/API/v1/system/health` returns `obj.running`, `obj.coreVersion` and `obj.pending` for the process and restart queue. Check individual policies through lookup.

Send `POST xui/API/v1/inbounds/{inboundId}/clients/{action}` with `Content-Type: application/json`. All actions require the exact case-sensitive `email` label and a hyphenated `id` UUID. The inbound must belong to the authenticated operator. The body limit is 8 KiB. Use the specified casing, omit unused fields, and avoid nulls, duplicate fields and numeric strings.

| Action | Additional fields | Effect |
| --- | --- | --- |
| `lookup` | None | Reads one account, its counters, eligibility, runtime state and current version |
| `sessions` | None | Reads sampled IPs in `activeIps`. Treat a missing array as empty and check runtime for availability |
| `history` | None | Returns the newest 50 retained successful client writes under `history`. An empty list may be omitted. This excludes legacy edits |
| `disconnect` | `requestId`, `expectedVersion` | Closes this credential’s sessions. An eligible account may immediately reconnect |
| `delete` | `requestId`, `expectedVersion` | Archives and suspends the credential indefinitely. Its label, UUID, plan and usage remain reserved |
| `restore` | `requestId`, `expectedVersion` | Restores an archive in suspended state. Review the plan before a separate enable |
| `create` | `requestId`, `totalGB`, `expiryTime`, `limitIp` | Appends a unique credential with default protocol settings and a new traffic row. VMess uses alterId 0. A structural core reload is scheduled |
| `update` | `requestId`, `expectedVersion` and at least one of `totalGB`, `expiryTime`, `limitIp` | Edits only supplied fields. A blocked client stays blocked. An unusable new plan disables access |
| `renew` | `requestId`, `expectedVersion`, `totalGB`, `expiryTime`, `limitIp`, `resetTraffic` | Applies a complete plan and enables an eligible account in one SQLite transaction. Refuses manual suspension. `resetTraffic` must be a boolean |
| `disable` | `requestId`, `expectedVersion` | Persists a manual suspension and asks the managed core to revoke the target's sessions. Preserves counters and plan |
| `enable` | `requestId`, `expectedVersion` | Lifts suspension only if quota, expiry and inbound permit access. Never resets counters |
| `reset-traffic` | `requestId`, `expectedVersion` | Sets this client's upload and download to zero. A disabled client requires a separate enable |
| `operation` | `requestId` | Retrieves the original committed receipt for this account, even after a later edit |

**Units matter.** `totalGB` is an absolute byte count. One GiB equals 1,073,741,824 bytes. `expiryTime` is an absolute UTC Unix timestamp in milliseconds, up to 253402300799999. Use signed 64-bit integers. For create and update, zero means unlimited for quota, expiry or IP count. Renewal requires a positive quota that exceeds usage after the optional reset and an expiry in the future. `limitIp` ranges from 0 to 65535. Negative and relative expiries are unsupported.

## Example renewal

Read one client with `POST xui/API/v1/inbounds/7/clients/lookup`.

```json
{
  "email": "example-42",
  "id": "c70dfe13-9740-4b13-acbb-58c4471e7174"
}
```

Check the quote against the returned traffic row. Use its `obj.version` for the write. Generate a new UUID once for this business operation and durably store it and the exact proposed values before sending. This example renews to 100 GiB, keeps usage, and allows two IP addresses. Replace the illustrative version and timestamp with actual values.

```http
POST xui/API/v1/inbounds/7/clients/renew
Content-Type: application/json

{
  "email": "example-42",
  "id": "c70dfe13-9740-4b13-acbb-58c4471e7174",
  "requestId": "97ce5090-c0e5-4ba7-94cb-7a8a84626a94",
  "expectedVersion": "ba8841fed012fa00ba8841fed012fa00ba8841fed012fa00ba8841fed012fa00",
  "totalGB": 107374182400,
  "expiryTime": 1893456000000,
  "limitIp": 2,
  "resetTraffic": false
}
```

A successful response has this shape.

```json
{
  "success": true,
  "msg": "",
  "obj": {
    "operation": "renew",
    "requestId": "97ce5090-c0e5-4ba7-94cb-7a8a84626a94",
    "at": 1797120000000,
    "version": "4fc21974cee104004fc21974cee104004fc21974cee104004fc21974cee10400",
    "replayed": false,
    "runtime": "applied",
    "inboundEnabled": true,
    "limitIp": 2,
    "traffic": {
      "id": 32, "inboundId": 7, "email": "example-42",
      "enable": true, "suspended": false, "archived": false,
      "up": 1024, "down": 2048, "total": 107374182400,
      "expiryTime": 1893456000000
    },
    "reason": "active"
  }
}
```

`traffic.id` identifies the SQLite traffic row. The proxy credential is never echoed. A lookup omits `requestId`. Versions are opaque and specific to the client and effective plan state. Ordinary usage does not invalidate a version until it changes eligibility. A successful write, including a reset, advances the version.

## Confirm a write or resolve a failed renewal

- A successful write means SQLite committed. Runtime synchronization follows that commit. Check `runtime` and do a fresh lookup before declaring service restored. Require the expected plan, client identity, version, `reason == "active"`, `traffic.enable == true`, `inboundEnabled == true` and `runtime == "applied"`.
- On a timeout, lost response or unexpected server error, send `operation` with the original email, id and requestId. If necessary, retry the same action with the same request ID and identical fields. A second request with different content and the same ID returns a conflict. An in-flight request may still commit after an initial missing receipt. Avoid issuing a fresh write or falling back to an old bulk route.
- The panel saves each successful mutation and its receipt together. The key is unique per operator per panel. The same request returns a historical result with `replayed: true`, including after a restart. Replaying a reset leaves newly accrued traffic intact. Receipts expire after 30 days, with cleanup on panel startup and hourly. Preserve a longer-lived payment ledger separately. Reconcile manually outside this window.
- A receipt proves a panel change. It cannot prove a separate billing database committed. Match its action, account, version and plan to the stored request. Reconcile that payment once. If a reviewed suspension is necessary, re-read the account, check that a newer change has not intervened, then call `disable` with the matching version and a new request ID. Confirm `reason == "suspended"`, `traffic.suspended == true` and `runtime == "applied"`.
- To correct a suspended account, use `update` for the plan, explicitly reset traffic only if authorized, then use the latest version for `enable`. Every step gets its own request ID. An account with a corrected plan can still be suspended.

## Runtime and errors

| Runtime | Meaning |
| --- | --- |
| `applied` | The running paired core has the requested client policy. This is separate from network reachability |
| `pending` | The stored policy awaits synchronization. Poll lookup with bounded backoff and escalate if it stays pending |
| `offline` | The core is down. Check its status and verify again after recovery |
| `historical` | A receipt reflects a past commit. Use lookup for current state |

Reasons are `active`, `archived`, `suspended`, `disabled`, `expired`, `quota` or `inbound_disabled`. Expiry and quota checks run periodically. The traffic collector samples every 10 seconds, so a later lookup can show new bytes immediately after a reset. Reset requests drain running-core counters first. The ordinary eligibility job runs every 30 seconds.

Policy-only changes use a private inherited connection to the bundled Xray process. Suspension or changing the IP limit closes that account's sessions. An unchanged limit and an eligible quota or expiry edit preserve sessions. A structural change, including creation, or recovery from a failed control channel can restart Xray and interrupt all clients. Use the paired core and panel together. Disabled credentials remain in the private generated configuration and the managed core enforces their admission status. A stock core launched on that file would not enforce this policy.

A v1 failure looks like `{"success":false,"msg":"stale_version","code":"stale_version","obj":null}`.

| HTTP status | Codes and handling |
| --- | --- |
| 400, 413, 415 | `invalid_request`, `invalid_inbound`, `body_too_large`, `json_required`. Correct the request |
| 401 | `login_required`. Renew the session, retaining the original request ID |
| 404 | `client_not_found` or `operation_not_found`. Recheck panel, owner, inbound, identity and receipt age |
| 409 | `stale_version`, `request_id_conflict`, `client_exists`, `inconsistent_client`, `suspended`, `archived`, `not_archived`, `ineligible`, `inbound_disabled`. Re-read and resolve the conflict before retrying |
| 422 | `unsupported_protocol`. Only VMess and VLESS support these actions |
| 500, 503 | `transaction_failed`, `snapshot_unavailable` or `traffic_unavailable`. Reconcile the original operation and check panel health |

## .NET integration

The [C# 12 example client](../examples/dotnet/XuiClientApi.cs) accepts an HTTPS panel URL or an HTTP loopback address. It uses a dedicated cookie jar and throws `PanelException` with the machine-readable code on a rejected JSON response. A timeout or invalid reply after a write requires reconciliation.

```csharp
using var panel = new XuiClientApi(panelBaseUri);
await panel.LoginAsync(username, password, token);
if (!await panel.SupportsClientsAsync(token))
    throw new InvalidOperationException("Check the configured API version.");
var read = new XuiClientApi.Command { Id = clientGuid, Email = exactEmail };
var before = await panel.SendAsync(inboundId, "lookup", read, token);
// Validate the quote and persist the full command with the order before sending.
var command = new XuiClientApi.Command {
    Id = clientGuid, Email = exactEmail, RequestId = persistedOperationId,
    ExpectedVersion = before.Version, TotalGB = totalBytes,
    ExpiryTime = expiresAt.ToUnixTimeMilliseconds(), LimitIp = limitIp,
    ResetTraffic = resetTraffic
};
var receipt = await panel.SendAsync(inboundId, "renew", command, token);
var current = await panel.SendAsync(inboundId, "lookup", read, token);
// Check current state and reconcile the billing record exactly once.
```

## Revision 3 legacy compatibility

Existing full-inbound writers need changes. Read `GET xui/API/inbounds/get/{id}` and keep its top-level inbound `obj.version` distinct from the version returned by a client lookup. A full `POST xui/API/inbounds/update/{id}` requires that version and every field in `protocol, port, enable, remark, total, expiryTime, listen, settings, streamSettings, sniffing`. Use JSON or URL-encoded form fields. Keep nested configuration as JSON strings. The form-only `resetCounters=true` explicitly resets inbound totals for upload and download. Ordinary updates preserve them.

Replacing an inbound cannot remove or rename existing managed clients. Archive an individual client with v1. A full deletion at `POST xui/API/inbounds/del/{id}` requires both `version` and a matching numeric `confirmId`. The legacy button at `POST xui/inbound/resetClientTraffic/{email}` also requires the inbound version. Prefer v1 for a client reset with counter collection and a receipt. A stale version returns 409. Stop, reload and review. Never copy a fresh version onto an old payload.

The panel retains a sensitive pre-change snapshot for accepted whole-inbound replacements and deletions in SQLite for 30 days. Keep independent backups. Read the [copy and rollback procedure](../TESTING.md) before migration.
