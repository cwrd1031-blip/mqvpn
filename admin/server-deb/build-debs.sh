#!/usr/bin/env bash
# Packs the mqvpn debs of a finished Release build as <version>+<REVISION>,
# so dpkg ranks them above the upstream debs of the same version and below the
# next upstream release. Usage: build-debs.sh <build dir>; prints the version.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
base=$(sed -n 's/^project(mqvpn VERSION \([0-9.][0-9.]*\).*/\1/p' "$root/CMakeLists.txt")
rev=$(tr -d '[:space:]' < "$here/REVISION")
ver="$base+$rev"
arch=$(dpkg --print-architecture)
cd "$1"
# The program is in the mqvpn deb: mqvpn-server must not accept upstream's.
depends=$(sed -n 's/^set(CPACK_DEBIAN_SERVER_PACKAGE_DEPENDS "\(.*\)")$/\1/p' CPackConfig.cmake)
new_depends=${depends/"mqvpn (>= $base)"/"mqvpn (>= $ver)"}
[ -n "$depends" ] && [ "$new_depends" != "$depends" ] || { echo "mqvpn-server's dependency on mqvpn not found" >&2; exit 1; }
rm -f ./*.deb
cpack -G DEB \
    -D CPACK_PACKAGE_VERSION="$ver" \
    -D CPACK_COMPONENTS_ALL="runtime;server" \
    -D CPACK_DEBIAN_RUNTIME_FILE_NAME="mqvpn_${ver}_$arch.deb" \
    -D CPACK_DEBIAN_SERVER_FILE_NAME="mqvpn-server_${ver}_$arch.deb" \
    -D CPACK_DEBIAN_SERVER_PACKAGE_DEPENDS="$new_depends" >&2
for p in mqvpn mqvpn-server; do
    [ "$(dpkg-deb -f "${p}_${ver}_$arch.deb" Version)" = "$ver" ] || { echo "$p: wrong version" >&2; exit 1; }
done
dpkg-deb -f "mqvpn-server_${ver}_$arch.deb" Depends | grep -qF "mqvpn (>= $ver)" || { echo "mqvpn-server: wrong Depends" >&2; exit 1; }
echo "$ver"
