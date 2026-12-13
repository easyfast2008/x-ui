# Managed test build

The test package includes this panel and a patched Xray **1.6.6** built from the revision used on the existing deployment. Use the paired binaries from the same package.

## Install on a fresh Linux systemd server

On a fresh Linux x86_64 test server, run as root or as a user with sudo access.

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/easyfast2008/x-ui/refs/heads/codex/ip-limits-abuse-audit/install.sh)
```

The installer downloads the pinned prerelease archive and verifies its SHA-256 checksum. For offline installation or another Linux architecture, use a local archive instead.

Use the Linux archive and checksum supplied for the test build, or build the archive locally with the commands below. Where GitHub Actions is enabled, a successful packaging run provides the same archive format. A `v` tag prepares a draft release.

```bash
sha256sum -c x-ui-linux-amd64.tar.gz.sha256
tar -xzf x-ui-linux-amd64.tar.gz x-ui/install-test.sh
sudo bash x-ui/install-test.sh "$PWD/x-ui-linux-amd64.tar.gz"
```

The installer prompts for a port and generates an admin password. Keep the test panel on a trusted network or use an SSH tunnel to reach it. It requires `systemd`, GNU tar and OpenSSL.

## Test a restored copy

Use a fresh host with inbound traffic restricted to administrative SSH before installation. The installer starts the blank panel immediately. Stop it before restoring anything. Transfer a consistent, offline SQLite backup over a private channel. Never copy a live main file alone when SQLite has pending journal or WAL state. Keep a separate original and record its SHA-256 digest. These files contain reusable credentials.

From the same source revision, use Python 3 and the following commands in a private directory. The first command checks without editing. The second requires a new output name and prompts for a new lab password.

```bash
umask 077
python3 scripts/prepare-copy.py original.db
python3 scripts/prepare-copy.py original.db --lab --output isolated.db
```

The check compares each named VMess and VLESS credential with its traffic row. Only an empty-string expiry with a unique matching numeric zero is converted to zero. A nonzero expiry, mismatched quota, duplicate label, missing traffic row or invalid UUID needs review. Other protocols still need manual verification. Without `--lab`, `--output` creates a normalized copy with original settings and credentials.

Lab mode requires one panel owner. It keeps IDs, counters and client credentials. It sets the panel and inbound listeners to IPv4 loopback, uses the default Xray template, disables Telegram, clears panel TLS paths and rotates the panel session secret. Use `lab-admin` on port 54321 via a local SSH tunnel. The built-in API uses 62789. Supply test certificates for TLS inbounds and check every path, external dependency and forwarding rule before starting. Avoid sending real customer traffic to the copy. Treat even this isolated database as confidential.

## Rehearse cutover and rollback

1. Rehearse the full process on a disposable copy. The fresh installer refuses an existing installation. For a future maintenance window, inventory systemd units, environment overrides, core version, data and audit directories, geo files, TLS paths and ownership. Freeze application writes, schedulers and direct panel edits.
2. Stop the service and verify both processes have exited. Save the original installation, full SQLite state, service files and certificates as one protected set. Verify restoration on another isolated host. Compare counts, IDs, traffic and quota totals before and after preparation.
3. Stage the verified panel and paired core together in a separate directory. Preserve local settings and use a normalized database copy. Keep the existing installation and original data available for rollback. Update the service working directory and executable together, reload systemd if changed and start behind restricted access.
4. Verify startup logs, process version, clients, session controls, TLS, IP limits, traffic collection, audit storage and client API revision before reopening writes. Check a test renewal, replay, suspension and later reactivation. Each structural change can interrupt existing connections.
5. On mismatch, freeze writes and traffic, stop both processes and preserve the failed state and any intervening receipts. Restore the matching original binaries, service definition, credentials, database and settings together. Reconcile all intervening changes and billing before resuming. Older cores ignore managed suspensions and archives. Keep access closed until they are explicitly enforced on the restored version.

## Client management

Read the [v1 client API guide](docs/CLIENT-API.md), import the [OpenAPI specification](docs/client-api.openapi.json) or use the [.NET 8 example](examples/dotnet/XuiClientApi.cs). The managed core handles suspension, reactivation and IP-limit changes for an existing account without a routine core restart. Creating a client changes the authentication configuration and can restart Xray. See the guide for pending writes and recovery.

## IP limits

Set **IP Limit** on each VMess or VLESS client. `0` gives unlimited IPs. Each limit applies to a credential on an inbound on one node. Connections from the same IPv4 or IPv6 address share a slot. The first address admitted holds the slot until its last session closes. A rival address is declined while all slots are occupied.

On WebSocket, the core sends a Ping every 20 seconds to limited sessions. A matching Pong or client traffic renews the 60-second lease. On other transports, the slot follows the core's normal connection lifetime and idle policy. After an Xray restart, reconnecting clients acquire new slots in admission order. The **Active IPs** field refreshes on focus.

By default the limiter uses the transport peer IP. If a reverse proxy supplies `X-Forwarded-For`, set `XUI_TRUSTED_PROXIES` on the `x-ui` service to the comma-separated CIDRs of your actual proxy hops. Have those proxies replace or properly append the forwarding header. Test this path before enabling limits for clients behind the proxy.

## Abuse attribution

Authenticated VMess and VLESS flow metadata is stored in `/etc/x-ui/abuse-audit` as hourly UTC gzip segments. The directory uses mode `0700`. Segments expire after 30 days when their last hour ages out. The audit writer runs retention at startup and once a minute while the core runs. The panel's legacy access log is disabled for this build.

```bash
sudo /usr/local/x-ui/x-ui audit \
  -from 2026-12-12T12:00:00Z -until 2026-12-12T12:05:00Z \
  -destination 198.51.100.27 -port 22
```

Add `-client` to filter by email or client reference, or `-local-port` to filter by a recorded socket's source port. A `route` record shows the requested destination and selected outbound. A `dial` record with `result=connected` shows socket addresses observed by the node. A SOCKS hop, shared outbound mux, or NAT can move the public egress tuple outside this node's view. Use records from the actual exit for those cases. A shared account can produce records for several people.

The writer keeps a bounded queue so a storage problem doesn't stall proxy traffic. Check the x-ui journal for audit write or drop messages.

## Build and verify

Use Go 1.19.13 to build the pinned Xray source. Run `bash scripts/build-release.sh amd64`, then `python3 scripts/smoke-test.py dist/x-ui-linux-amd64.tar.gz --liveness` on Linux. For arm64 or s390x cross-builds, install the corresponding GNU C cross-compiler.
