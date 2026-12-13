#!/usr/bin/env bash
set -euo pipefail

if [ "$(id -u)" -ne 0 ] || [ "$#" -ne 1 ]; then
    printf 'Usage: sudo bash install-test.sh /path/to/x-ui-linux-ARCH.tar.gz\n' >&2
    exit 1
fi
if [ -e /usr/local/x-ui ] || [ -e /etc/x-ui/x-ui.db ] || [ -e /etc/systemd/system/x-ui.service ] ||
    [ -e /usr/bin/x-ui ] || systemctl cat x-ui.service >/dev/null 2>&1; then
    printf 'The test installer requires a fresh host with no x-ui installation.\n' >&2
    exit 1
fi
case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64) arch=arm64 ;;
    s390x) arch=s390x ;;
    *) printf 'Unsupported host architecture.\n' >&2; exit 1 ;;
esac
archive=$(realpath -- "$1")
stage=$(mktemp -d /usr/local/xui-test.XXXXXXXX)
trap 'rm -rf -- "$stage"' EXIT
tar -xzf "$archive" -C "$stage" --no-same-owner --no-same-permissions \
    x-ui/x-ui "x-ui/bin/xray-linux-$arch" x-ui/bin/geoip.dat x-ui/bin/geosite.dat x-ui/x-ui.service x-ui/x-ui.sh
"$stage/x-ui/bin/xray-linux-$arch" version | grep -Fxq 'x-ui connection policy and audit v3'
"$stage/x-ui/x-ui" -v >/dev/null

read -r -p 'Panel port [54321]: ' port
if [ -z "$port" ]; then
    port=54321
fi
if ! [[ "$port" =~ ^[1-9][0-9]{0,4}$ ]] || ((port > 65535)); then
    printf 'Invalid panel port.\n' >&2
    exit 1
fi
password=$(openssl rand -hex 18)
install -d -m 0700 /etc/x-ui
mv "$stage/x-ui" /usr/local/x-ui
cd /usr/local/x-ui
./x-ui setting -username admin -password "$password" -port "$port"
install -m 0755 x-ui.sh /usr/bin/x-ui
install -m 0644 x-ui.service /etc/systemd/system/x-ui.service
systemctl daemon-reload
systemctl enable --now x-ui
printf 'Panel port %s\nUsername admin\nPassword %s\n' "$port" "$password"
