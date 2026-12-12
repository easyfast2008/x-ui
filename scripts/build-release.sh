#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
arch=$(go env GOARCH)
if [ "$#" -ge 1 ]; then
    arch=$1
fi
output="$root/dist"
if [ "$#" -ge 2 ]; then
    mkdir -p "$2"
    output=$(cd "$2" && pwd)
fi
case "$arch" in
    amd64) cc=gcc ;;
    arm64) cc=aarch64-linux-gnu-gcc ;;
    s390x) cc=s390x-linux-gnu-gcc ;;
    *) printf 'Unsupported release architecture: %s\n' "$arch" >&2; exit 1 ;;
esac
if [ "$(go env GOARCH)" = "$arch" ]; then
    cc=gcc
fi
if [ -n "$(printenv CC || true)" ]; then
    cc=$CC
fi

revision=0fdf9016d8eec6df8f8b17966a517ae298ef5347
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
core="$stage/xray"
bundle="$stage/x-ui"
mkdir -p "$core" "$bundle/bin" "$output"
if [ -n "$(printenv XUI_CORE_CHECKOUT || true)" ]; then
    git -C "$XUI_CORE_CHECKOUT" archive "$revision" | tar -xf - -C "$core"
    git -C "$core" init -q
else
    git -C "$core" init -q
    git -C "$core" fetch -q --depth=1 https://github.com/hossinasaadi/Xray-core.git "$revision"
    git -C "$core" checkout -q --detach FETCH_HEAD
    test "$(git -C "$core" rev-parse HEAD)" = "$revision"
fi
git -C "$core" apply "$root/xray/managed-core.patch"
mkdir -p "$core/app/xuifeatures"
cp "$root/internal/xuifeatures/"*.go "$core/app/xuifeatures/"

cd "$core"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -buildvcs=false -trimpath -ldflags '-s -w' \
    -o "$bundle/bin/xray-linux-$arch" ./main
cd "$root"
CC="$cc" CGO_ENABLED=1 GOOS=linux GOARCH="$arch" go build -buildvcs=false -trimpath -tags netgo,osusergo,sqlite_omit_load_extension \
    -ldflags '-s -w -linkmode external -extldflags -static' -o "$bundle/x-ui" .
cp bin/geoip.dat bin/geosite.dat "$bundle/bin/"
cp x-ui.service x-ui.sh "$bundle/"
cp scripts/install-test.sh "$bundle/install-test.sh"
chmod 0755 "$bundle/x-ui.sh" "$bundle/install-test.sh"

name="x-ui-linux-$arch.tar.gz"
tar -czf "$stage/$name" -C "$stage" x-ui
mv "$stage/$name" "$output/$name"
(cd "$output" && sha256sum "$name" > "$name.sha256")
printf '%s\n' "$output/$name"
