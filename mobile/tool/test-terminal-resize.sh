#!/usr/bin/env bash
# Replays recorded ConPTY output through the app's emulator library and its resize code (native/test/conpty_resize_test.cpp).
# Needs the host library tool/build-libghostty-android.sh makes, and g++.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
lib="$PWD/native/libghostty-vt/host"
out="$(mktemp -d)"
trap 'rm -rf "$out"' EXIT
g++ -std=c++20 -Wall -Werror -Inative/libghostty-vt/include -Iandroid/app/src/main/cpp native/test/conpty_resize_test.cpp \
  -o "$out/test" "$lib/libghostty-vt.so.1" -Wl,-rpath,"$lib"
"$out/test" ../cli/internal/hostruntime/session/testdata/conpty
