#!/usr/bin/env bash
# Replays recorded ConPTY output through the app's emulator library and its resize code (native/test/conpty_resize_test.cpp),
# and runs its selection and search code on that library (native/test/selection_test.cpp, search_test.cpp).
# Needs the host library tools/build-libghostty-android.sh makes, and g++.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
lib="$PWD/native/libghostty-vt/host"
out="$(mktemp -d)"
trap 'rm -rf "$out"' EXIT
build() {
  g++ -std=c++20 -Wall -Werror -Inative/libghostty-vt/include -Iandroid/app/src/main/cpp "native/test/$1.cpp" \
    -o "$out/$1" "$lib/libghostty-vt.so.1" -Wl,-rpath,"$lib"
}
build conpty_resize_test
build selection_test
build search_test
status=0
"$out/conpty_resize_test" ../cli/internal/hostruntime/session/testdata/conpty || status=1
"$out/selection_test" || status=1
"$out/search_test" || status=1
exit "$status"
