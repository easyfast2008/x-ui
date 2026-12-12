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
