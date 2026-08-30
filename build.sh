#!/usr/bin/env bash
# Builds the Synology package "GitHub Backup" as dist/GitHubBackup-<version>.spk
#
# The SPK is a plain tar archive containing INFO, package.tgz, the lifecycle
# scripts and the package-centre icons. One package covers every DiskStation:
# a binary is built for each CPU family and start-stop-status picks the right
# one at runtime.
#
# Usage: ./build.sh [version]

set -euo pipefail

VERSION="${1:-1.0.0-0001}"
PORT="8477"
MAINTAINER="${GHB_MAINTAINER:-Marvin Gerstner}"

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BUILD="${ROOT}/build"
STAGE="${BUILD}/stage"          # becomes package.tgz (the target directory)
SPK="${BUILD}/spk"              # becomes the .spk tar
DIST="${ROOT}/dist"

# DSM asks for the icon at each of these edge lengths.
ICON_SIZES=(16 24 32 48 64 72 90 120 256)

info()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
fail()  { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

# tar_ustar writes an archive in the plain ustar format DSM expects.
#
# The default on macOS is pax, which prefixes every member with a
# "PaxHeader/..." extended-header entry. Package Center reads the first member
# of an SPK and rejects the whole file when it finds one of those instead of
# INFO. COPYFILE_DISABLE keeps macOS from adding ._ AppleDouble files on top.
#
# Usage: tar_ustar <output> <gzip|none> <directory> <member>...
tar_ustar() {
    local out="$1" compress="$2" dir="$3"
    shift 3

    local flags=(--format=ustar -cf "${out}" -C "${dir}")
    [ "${compress}" = "gzip" ] && flags=(--format=ustar -czf "${out}" -C "${dir}")
    # Available on macOS bsdtar; GNU tar does not have it and does not need it.
    if tar --help 2>&1 | grep -q -- '--no-mac-metadata'; then
        flags+=(--no-mac-metadata)
    fi

    COPYFILE_DISABLE=1 tar "${flags[@]}" "$@"
}

# verify_spk fails the build rather than handing over a package that DSM would
# reject at upload time.
verify_spk() {
    local spk="$1"
    local first
    first="$(tar -tf "${spk}" | head -1)"
    [ "${first}" = "INFO" ] || fail "INFO must be the first entry, found '${first}'"

    if tar -tf "${spk}" | grep -q 'PaxHeader\|^\./'; then
        fail "the archive contains pax headers or ./-prefixed paths"
    fi
    for required in INFO package.tgz conf/privilege scripts/start-stop-status; do
        tar -tf "${spk}" | grep -qx "${required}" || fail "missing ${required}"
    done

    # DSM 7 refuses to install an unsigned package that asks for root, so a
    # stray "run-as": "root" would only surface at upload time on the NAS.
    if tar -xOf "${spk}" conf/privilege | grep -q '"root"'; then
        fail "conf/privilege requests root - DSM 7 rejects unsigned packages that do"
    fi
    info "verified: INFO first, plain ustar, no root privileges, all members present"
}

command -v go >/dev/null || fail "Go is not installed"

rm -rf "${BUILD}"
mkdir -p "${STAGE}/bin" "${STAGE}/ui/images" "${SPK}" "${DIST}"

# --- 1. binaries ------------------------------------------------------
# CGO is off so the result is a static binary with no libc dependency, which
# matters on the older DSM images.
build_binary() {
    local goarch="$1" goarm="${2:-}" out="${STAGE}/bin/githubbackup-$1"
    info "building linux/${goarch}${goarm:+v${goarm}}"
    CGO_ENABLED=0 GOOS=linux GOARCH="${goarch}" GOARM="${goarm}" \
        go build -trimpath \
        -ldflags "-s -w -X main.version=${VERSION}" \
        -o "${out}" ./cmd/githubbackup
    chmod 755 "${out}"
}

build_binary amd64
build_binary arm64
build_binary arm 7

# --- 2. icons ---------------------------------------------------------
# The source is a vector so every size stays crisp. rsvg-convert is preferred;
# macOS ships sips, which handles SVG on recent versions.
render_icon() {
    local size="$1" out="$2"
    if command -v rsvg-convert >/dev/null; then
        rsvg-convert -w "${size}" -h "${size}" "${ROOT}/assets/package-icon.svg" -o "${out}"
    elif command -v sips >/dev/null; then
        sips -s format png -Z "${size}" "${ROOT}/assets/package-icon.svg" --out "${out}" >/dev/null
    else
        fail "no SVG renderer found - install librsvg (rsvg-convert)"
    fi
    [ -s "${out}" ] || fail "rendering the ${size}px icon produced an empty file"
}

info "rendering icons"
for size in "${ICON_SIZES[@]}"; do
    render_icon "${size}" "${STAGE}/ui/images/icon_${size}.png"
done
# Package Centre reads these two from the top level of the SPK.
cp "${STAGE}/ui/images/icon_72.png"  "${SPK}/PACKAGE_ICON.PNG"
cp "${STAGE}/ui/images/icon_256.png" "${SPK}/PACKAGE_ICON_256.PNG"

# --- 3. DSM desktop entry --------------------------------------------
sed "s|@PORT@|${PORT}|g" "${ROOT}/spk/ui/config" > "${STAGE}/ui/config"

# --- 4. package.tgz ---------------------------------------------------
# Ownership is forced to root:root so the archive does not carry the build
# machine's uid, which DSM would otherwise preserve.
info "packing package.tgz"
tar_ustar "${SPK}/package.tgz" gzip "${STAGE}" bin ui

# --- 5. scripts and configuration ------------------------------------
cp -R "${ROOT}/spk/scripts" "${SPK}/scripts"
cp -R "${ROOT}/spk/conf"    "${SPK}/conf"
chmod 755 "${SPK}/scripts/"*
cp "${ROOT}/LICENSE" "${SPK}/LICENSE" 2>/dev/null || true

# --- 6. INFO ----------------------------------------------------------
# extractsize is what Package Centre uses for its free-space check, in KB.
EXTRACT_KB=$(du -sk "${STAGE}" | cut -f1)
sed -e "s|@VERSION@|${VERSION}|g" \
    -e "s|@PORT@|${PORT}|g" \
    -e "s|@MAINTAINER@|${MAINTAINER}|g" \
    -e "s|@EXTRACTSIZE@|${EXTRACT_KB}|g" \
    "${ROOT}/spk/INFO.in" > "${SPK}/INFO"

# --- 7. the SPK itself ------------------------------------------------
# The outer container is an uncompressed tar; package.tgz inside is already
# compressed.
OUT="${DIST}/GitHubBackup-${VERSION}.spk"
info "assembling ${OUT}"
rm -f "${OUT}"

# INFO must be the very first member of the archive: Package Center reads it
# straight off the front of the stream and reports "invalid file format" if
# anything else comes first.
SPK_MEMBERS=(INFO package.tgz conf scripts PACKAGE_ICON.PNG PACKAGE_ICON_256.PNG)
[ -f "${SPK}/LICENSE" ] && SPK_MEMBERS+=(LICENSE)
tar_ustar "${OUT}" none "${SPK}" "${SPK_MEMBERS[@]}"

verify_spk "${OUT}"

info "done"
ls -lh "${OUT}" | awk '{print "    " $9 "  " $5}'
echo
echo "  Install it through Package Center -> Manual Install."
echo "  Unsigned packages need Package Center -> Settings -> Trust Level"
echo "  set to \"Any publisher\"."
