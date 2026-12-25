#!/usr/bin/env bash
# Builds libghostty-vt.so for Android into android/app/src/main/jniLibs/<abi>/ (gitignored).
# Ported from T3 Code (MIT): apps/mobile/modules/t3-terminal/scripts/build-libghostty-android.sh.
# Headers are vendored and committed under mobile/native/libghostty-vt (same revision); this
# script never writes them. Needs ANDROID_NDK_HOME; uses `zig` on PATH when it is 0.17.0.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MOBILE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
VENDOR_DIR="${MOBILE_DIR}/native/libghostty-vt"
PATCH_DIR="${SCRIPT_DIR}/libghostty-android-patches"
JNI_DIR="${MOBILE_DIR}/android/app/src/main/jniLibs"

GHOSTTY_REVISION="${GHOSTTY_REVISION:-573c4a21e02311ae87844af26b6a7a179f82858e}"
GHOSTTY_SOURCE_DIR="${GHOSTTY_SOURCE_DIR:-${HOME}/.cache/paperboat/ghostty-${GHOSTTY_REVISION:0:8}}"
GHOSTTY_ZIG_VERSION="${GHOSTTY_ZIG_VERSION:-0.17.0}"
GHOSTTY_ZIG="${GHOSTTY_ZIG:-}"
ANDROID_NDK_HOME="${ANDROID_NDK_HOME:-}"

log() { printf '[libghostty-vt-android] %s\n' "$*"; }
die() { printf '[libghostty-vt-android] error: %s\n' "$*" >&2; exit 1; }
require_cmd() { command -v "$1" >/dev/null 2>&1 || die "missing required command: $1"; }

ensure_zig() {
  if [[ -n "${GHOSTTY_ZIG}" ]]; then
    [[ -x "${GHOSTTY_ZIG}" ]] || die "GHOSTTY_ZIG is not executable: ${GHOSTTY_ZIG}"
    return
  fi
  if command -v zig >/dev/null 2>&1 && [[ "$(zig version)" == "${GHOSTTY_ZIG_VERSION}" ]]; then
    GHOSTTY_ZIG="$(command -v zig)"
    return
  fi
  local host_os host_arch cache_dir
  host_os="$(uname -s | tr '[:upper:]' '[:lower:]')"
  host_arch="$(uname -m)"
  case "${host_os}" in
    darwin) host_os="macos" ;;
    linux) ;;
    *) die "unsupported host OS for Zig download: ${host_os}" ;;
  esac
  case "${host_arch}" in
    arm64) host_arch="aarch64" ;;
    aarch64 | x86_64) ;;
    *) die "unsupported host architecture for Zig download: ${host_arch}" ;;
  esac
  cache_dir="${HOME}/.cache/paperboat/zig-${GHOSTTY_ZIG_VERSION}"
  GHOSTTY_ZIG="${cache_dir}/zig"
  [[ -x "${GHOSTTY_ZIG}" ]] && return
  require_cmd curl
  require_cmd tar
  mkdir -p "${cache_dir}"
  log "downloading Zig ${GHOSTTY_ZIG_VERSION}"
  curl -fsSL \
    "https://ziglang.org/download/${GHOSTTY_ZIG_VERSION}/zig-${host_arch}-${host_os}-${GHOSTTY_ZIG_VERSION}.tar.xz" \
    | tar -xJ --strip-components=1 -C "${cache_dir}"
}

ensure_ghostty_source() {
  if [[ ! -d "${GHOSTTY_SOURCE_DIR}/.git" ]]; then
    require_cmd git
    log "cloning Ghostty ${GHOSTTY_REVISION}"
    git clone --filter=blob:none --no-checkout https://github.com/ghostty-org/ghostty.git \
      "${GHOSTTY_SOURCE_DIR}"
    git -C "${GHOSTTY_SOURCE_DIR}" fetch --depth=1 origin "${GHOSTTY_REVISION}"
    git -C "${GHOSTTY_SOURCE_DIR}" checkout --detach "${GHOSTTY_REVISION}"
  fi
  local actual_revision
  actual_revision="$(git -C "${GHOSTTY_SOURCE_DIR}" rev-parse HEAD)"
  [[ "${actual_revision}" == "${GHOSTTY_REVISION}" ]] || \
    die "expected Ghostty ${GHOSTTY_REVISION}, found ${actual_revision}"
}

apply_ghostty_patches() {
  local patch_file patch_name
  for patch_file in "${PATCH_DIR}"/*.patch; do
    [[ -e "${patch_file}" ]] || die "no patches in ${PATCH_DIR}"
    patch_name="$(basename "${patch_file}")"
    if git -C "${GHOSTTY_SOURCE_DIR}" apply --reverse --check "${patch_file}" >/dev/null 2>&1; then
      log "patch already applied: ${patch_name}"
      continue
    fi
    log "applying patch: ${patch_name}"
    git -C "${GHOSTTY_SOURCE_DIR}" apply --check "${patch_file}"
    git -C "${GHOSTTY_SOURCE_DIR}" apply "${patch_file}"
  done
}

[[ -n "${ANDROID_NDK_HOME}" ]] || die "ANDROID_NDK_HOME must point to an installed Android NDK"
[[ -d "${ANDROID_NDK_HOME}" ]] || die "Android NDK not found: ${ANDROID_NDK_HOME}"
[[ "$(cat "${VENDOR_DIR}/VERSION")" == "${GHOSTTY_REVISION}" ]] || \
  die "vendored headers (${VENDOR_DIR}/VERSION) are not for Ghostty ${GHOSTTY_REVISION}"

ensure_zig
ensure_ghostty_source
apply_ghostty_patches

strip_tool="$(find "${ANDROID_NDK_HOME}/toolchains/llvm/prebuilt" -path '*/bin/llvm-strip' -print -quit)"
[[ -x "${strip_tool}" ]] || die "llvm-strip not found under ${ANDROID_NDK_HOME}"

# 16 KiB page alignment comes from patch 0002; x86_64 is the emulator ABI.
targets=(
  "arm64-v8a:aarch64-linux-android"
  "x86_64:x86_64-linux-android"
)

build_root="$(mktemp -d)"
trap 'rm -rf "${build_root}"' EXIT

for entry in "${targets[@]}"; do
  abi="${entry%%:*}"
  target="${entry#*:}"
  prefix="${build_root}/${abi}"
  log "building ${abi} (${target})"
  (
    cd "${GHOSTTY_SOURCE_DIR}"
    ANDROID_NDK_HOME="${ANDROID_NDK_HOME}" "${GHOSTTY_ZIG}" build \
      -Demit-lib-vt \
      -Dtarget="${target}" \
      -Doptimize=ReleaseFast \
      -Dstrip=true \
      -Dsimd=false \
      -p "${prefix}"
  )
  mkdir -p "${JNI_DIR}/${abi}"
  cp -L "${prefix}/lib/libghostty-vt.so" "${JNI_DIR}/${abi}/libghostty-vt.so"
  "${strip_tool}" --strip-unneeded "${JNI_DIR}/${abi}/libghostty-vt.so"
done

# For any CPU of this kind: CI keeps the library for runners with another one. The Android targets name their CPU kind, which means baseline.
log "building for this host (tool/test-terminal-resize.sh)"
(cd "${GHOSTTY_SOURCE_DIR}" && "${GHOSTTY_ZIG}" build -Demit-lib-vt -Dcpu=baseline -Doptimize=ReleaseFast -Dstrip=true -Dsimd=false -p "${build_root}/host")
mkdir -p "${VENDOR_DIR}/host"
cp -L "${build_root}/host/lib/libghostty-vt.so" "${VENDOR_DIR}/host/libghostty-vt.so.1"
log "done"
