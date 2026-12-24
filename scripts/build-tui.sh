#!/usr/bin/env bash
# Build the standalone terminal client for each supported platform.
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ $# -gt 1 || ($# -eq 1 && $1 != --sign) ]]; then
  echo "usage: $0 [--sign]" >&2
  exit 2
fi
out=dist/tui
mkdir -p "$out"
stage=$(mktemp -d "$out/stage.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
export COPYFILE_DISABLE=1

# macOS targets link the C libsecp256k1 bundled with fiatjaf.com/nostr, which
# checks event signatures several times faster than the pure-Go fallback. That
# needs cgo and Apple's toolchain, so it applies only when building on macOS:
# Linux targets, and macOS targets built elsewhere or with TUI_PURE_GO=1, stay
# pure Go. The version flag keeps the minimum macOS release at the one pure-Go
# builds get from the Go toolchain; without it clang stamps the build machine's.
macos_min=13.0
tags_for() {
  if [[ $1 == darwin && $(uname -s) == Darwin && -z ${TUI_PURE_GO:-} ]]; then
    echo libsecp256k1
  fi
}

# notices TAGS prints the licenses of everything linked into a build with TAGS.
notices() (
  shopt -s nocaseglob nullglob
  printf 'Go runtime and standard library\n\n'
  cat "$(go env GOROOT)/LICENSE"
  go list -deps -tags "$1" -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/tui |
    LC_ALL=C sort -u | while read -r name version dir; do
      [[ -n "$dir" ]] || continue
      printf '\n---- %s %s ----\n' "$name" "$version"
      for file in "$dir"/LICENSE* "$dir"/COPYING* "$dir"/NOTICE*; do
        [[ -f "$file" ]] || continue
        cat "$file"
        printf '\n'
      done
    done
  if [[ $1 == libsecp256k1 ]]; then
    # The module ships the C sources without their license file.
    printf '\n---- libsecp256k1 (bundled with fiatjaf.com/nostr) ----\n'
    cat scripts/notices/libsecp256k1-COPYING
  fi
)

sign_macos() (
  if [[ -f scripts/desktop/signing.env ]]; then
    source scripts/desktop/signing.env
  fi
  identity="${APPLE_SIGNING_IDENTITY:-${DEVELOPER_ID_APPLICATION:-}}"
  : "${identity:?Missing Developer ID Application identity}" "${APPLE_ID:?}" "${APPLE_TEAM_ID:?}" "${APPLE_APP_SPECIFIC_PASSWORD:?}"
  cd "$stage"
  for binary in darwin-*/ptxttr-tui/ptxttr; do
    codesign --force --options runtime --timestamp --identifier com.ptxttr.tui --sign "$identity" "$binary"
    codesign --verify --strict "$binary"
  done
  # Submit just the two signed executables. A bare Mach-O cannot be stapled.
  zip -q macos.zip darwin-*/ptxttr-tui/ptxttr
  xcrun notarytool submit macos.zip --apple-id "$APPLE_ID" --team-id "$APPLE_TEAM_ID" \
    --password "$APPLE_APP_SPECIFIC_PASSWORD" --wait --timeout 15m --no-progress | tee notarization.log
  grep -q 'status: Accepted' notarization.log
)

for os in darwin linux; do
  for arch in arm64 amd64; do
    tags=$(tags_for "$os")
    echo "Building $os/$arch${tags:+ with $tags}"
    dir="$stage/$os-$arch/ptxttr-tui"
    mkdir -p "$dir/docs/screenshots"
    cp LICENSE README.md "$dir/"
    cp docs/tui.md docs/desktop.md "$dir/docs/"
    cp docs/screenshots/tui-*.png "$dir/docs/screenshots/"
    (
      export GOOS="$os" GOARCH="$arch" CGO_ENABLED=0
      if [[ -n $tags ]]; then
        export CGO_ENABLED=1
        export CGO_CFLAGS="${CGO_CFLAGS:--O2 -g} -mmacosx-version-min=$macos_min"
        export CGO_LDFLAGS="${CGO_LDFLAGS:--O2 -g} -mmacosx-version-min=$macos_min"
      fi
      go build -trimpath -tags "$tags" -ldflags="-s -w" -o "$dir/ptxttr" ./cmd/tui
      notices "$tags" > "$dir/THIRD_PARTY_NOTICES.txt"
    )
  done
done

if [[ $# -eq 1 ]]; then
  sign_macos
fi

# Keep local user names and macOS metadata out of public archives.
if tar --version | grep -q bsdtar; then
  owner=(--uid 0 --gid 0 --uname root --gname root --no-xattrs)
else
  owner=(--owner=0 --group=0 --numeric-owner)
fi
(
  cd "$stage"
  for target in {darwin,linux}-{arm64,amd64}; do
    tar -czf "ptxttr-$target.tar.gz" "${owner[@]}" -C "$target" ptxttr-tui
  done
  shasum -a 256 ptxttr-*.tar.gz > SHA256SUMS
)
mv "$stage"/ptxttr-*.tar.gz "$stage/SHA256SUMS" "$out/"
