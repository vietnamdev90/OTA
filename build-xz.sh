#!/usr/bin/env bash
set -euo pipefail
ROOT=$(cd "$(dirname "$0")" && pwd)
CC=${CC:-aarch64-buildroot-linux-musl-gcc}
DEST=${XZ_BUILD:-"$ROOT/build/xz-arm64"}
mkdir -p "$DEST/obj"
DEST=$(realpath "$DEST")
SOURCE="$DEST/xz-5.8.1"
LIB="$DEST/obj/src/liblzma/.libs/liblzma.a"
if [[ -f "$LIB" ]]; then
    exit 0
fi
tar -xJf "$ROOT/third_party/xz-5.8.1.tar.xz" -C "$DEST"
cd "$DEST/obj"
CC="$CC" "$SOURCE/configure" --host="$("$CC" -dumpmachine)" \
    --disable-shared --enable-static --disable-encoders --disable-threads \
    --disable-xz --disable-xzdec --disable-lzmadec --disable-lzmainfo --disable-scripts --disable-doc --disable-nls
make -C src/liblzma -j"${JOBS:-4}"
