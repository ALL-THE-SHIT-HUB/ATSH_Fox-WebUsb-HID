#!/bin/sh
set -eu
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
if [ "$#" -ne 1 ]; then
    echo "usage: $0 /absolute/path/to/fox-webusb-host" >&2
    exit 2
fi
case "$1" in
    /*) ;;
    *) echo "host binary path must be absolute" >&2; exit 1 ;;
esac
exec python3 "$script_dir/../posix_installer.py" install macos "$1"
