#!/usr/bin/env bash
# Builds the Hangar RPM from a linux binary (deploy/packaging/nfpm.yaml).
#
#   deploy/packaging/build-rpm.sh VERSION ARCH BINARY OUTDIR
#   deploy/packaging/build-rpm.sh v0.14.0 amd64 dist/hangar-linux-amd64 dist
#
# VERSION may carry the leading v; ARCH is a Go architecture (amd64, arm64).
# Needs nfpm (go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2) on
# PATH or in NFPM. Prints the path of the package.
set -euo pipefail

if [[ $# -ne 4 ]]; then
  sed -n '2,9p' "$0" >&2
  exit 2
fi
version=${1#v} arch=$2 binary=$3 out=$4
root=$(cd "$(dirname "$0")/../.." && pwd)
nfpm=${NFPM:-nfpm}

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
# The unit is deploy/systemd/hangar.service with the packaged binary path.
sed 's#/usr/local/bin/hangar#/usr/bin/hangar#g' "$root/deploy/systemd/hangar.service" >"$stage/hangar.service"
grep -q '^ExecStart=/usr/bin/hangar serve$' "$stage/hangar.service"

case $arch in
  amd64) rpm_arch=x86_64 ;;
  arm64) rpm_arch=aarch64 ;;
  *) echo "unsupported architecture $arch" >&2; exit 2 ;;
esac
mkdir -p "$out"
# The file keeps the release's version (hangar-0.14.0-rc.1-1.x86_64.rpm); in
# the package a pre-release is 0.14.0~rc.1, which rpm sorts before 0.14.0.
package=$(cd "$out" && pwd)/hangar-$version-1.$rpm_arch.rpm
binary=$(cd "$(dirname "$binary")" && pwd)/$(basename "$binary")
cd "$root"
HANGAR_PKG_VERSION=$version HANGAR_PKG_ARCH=$arch HANGAR_PKG_BINARY=$binary HANGAR_PKG_STAGE=$stage \
  "$nfpm" package --config deploy/packaging/nfpm.yaml --packager rpm --target "$package" >&2
echo "$package"
