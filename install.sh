#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -gt 1 ]; then
    printf 'Usage: bash install.sh [path/to/x-ui-linux-ARCH.tar.gz]\n' >&2
    exit 1
fi

stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT

if [ "$#" -eq 1 ]; then
    archive=$(realpath -- "$1")
else
    if [ "$(uname -s):$(uname -m)" != 'Linux:x86_64' ]; then
        printf 'The hosted test bundle requires Linux x86_64. Pass a local archive for another architecture.\n' >&2
        exit 1
    fi

    name=x-ui-linux-amd64.tar.gz
    archive="$stage/$name"
    url="https://github.com/easyfast2008/x-ui/releases/download/ip-audit-test-1/$name"
    checksum=0061b08b64cf698876b444f14879d7b0eec83cccfae0882420c366a2423f4f66
    printf 'Downloading the x-ui test bundle for Linux x86_64...\n'
    curl --fail --silent --show-error --location --retry 3 --output "$archive" "$url"
    (cd "$stage" && printf '%s  %s\n' "$checksum" "$name" | sha256sum --check -)
fi

tar -xOzf "$archive" x-ui/install-test.sh > "$stage/install-test.sh"
if [ "$(id -u)" -eq 0 ]; then
    bash "$stage/install-test.sh" "$archive"
else
    sudo bash "$stage/install-test.sh" "$archive"
fi
