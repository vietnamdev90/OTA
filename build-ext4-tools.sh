#!/usr/bin/env bash
set -euo pipefail
ROOT=$(cd "$(dirname "$0")" && pwd)
CROSS_HOST=${CROSS_HOST:-aarch64-buildroot-linux-musl}
EXT_BUILD=${EXT_BUILD:-"$ROOT/build/ext4-build"}
EXT4_TOOLS=${EXT4_TOOLS:-"$ROOT/build/ext4-arm64"}

mkdir -p "$EXT_BUILD"/{work,headers/linux} "$EXT4_TOOLS"
EXT_BUILD=$(realpath "$EXT_BUILD")
EXT4_TOOLS=$(realpath "$EXT4_TOOLS")
tar -xJf "$ROOT/third_party/e2fsprogs-1.47.3.tar.xz" -C "$EXT_BUILD"
cp "$ROOT/third_party/linux/fsverity.h" "$EXT_BUILD/headers/linux/"

cd "$EXT_BUILD/work"
CPPFLAGS="-I$EXT_BUILD/headers" \
LDFLAGS="-static -Wl,-z,max-page-size=16384,-z,common-page-size=16384" \
"$EXT_BUILD/e2fsprogs-1.47.3/configure" --host="$CROSS_HOST" \
    --disable-nls --disable-uuidd --disable-fsck --disable-defrag --disable-resizer \
    --disable-debugfs --disable-fuse2fs --disable-imager --disable-tls
make -j"${JOBS:-4}"
install -m 755 misc/mke2fs "$EXT4_TOOLS/mke2fs"
install -m 755 e2fsck/e2fsck "$EXT4_TOOLS/e2fsck"
"$CROSS_HOST-gcc" -O2 -Wall -Wextra -Ilib -I"$EXT_BUILD/e2fsprogs-1.47.3/lib" \
    -static -Wl,-z,max-page-size=16384,-z,common-page-size=16384 \
    "$ROOT/native/selinuxlabel.c" lib/ext2fs/libext2fs.a lib/et/libcom_err.a -o "$EXT4_TOOLS/selinuxlabel"
"$CROSS_HOST-strip" "$EXT4_TOOLS/mke2fs" "$EXT4_TOOLS/e2fsck" "$EXT4_TOOLS/selinuxlabel"
