#!/usr/bin/env bash
# The Android version code of release YYYY.MM.DD.X: YYMMDD followed by X in three digits, so it rises with every release
# (Android refuses an update whose code is lower) and stays under Android's limit of 2100000000 until 2099.
set -euo pipefail
"$(dirname "${BASH_SOURCE[0]}")/../../tools/release/release-version.sh" validate-format "${1:-}"
IFS=. read -r year month day sequence <<< "$1"
[ "$sequence" -le 999 ] || { echo "version-code: $1 has a sequence over 999, which does not fit the version code" >&2; exit 1; }
echo $((10#${year:2}$month$day * 1000 + sequence))
