#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 1 ]; then
    printf 'Download a matching test package from https://github.com/easyfast2008/x-ui and pass its local path.\n' >&2
    printf 'Usage: sudo bash install.sh /path/to/x-ui-linux-ARCH.tar.gz\n' >&2
    exit 1
fi
here=$(cd "$(dirname "$0")" && pwd)
if [ ! -r "$here/scripts/install-test.sh" ]; then
    printf 'Run scripts/install-test.sh from this fork checkout, or extract x-ui/install-test.sh from the package.\n' >&2
    exit 1
fi
exec bash "$here/scripts/install-test.sh" "$1"
