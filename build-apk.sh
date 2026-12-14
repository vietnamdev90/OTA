#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
ROOT=$PWD

: "${ANDROID_JAR:?Đặt ANDROID_JAR tới platforms/android-35/android.jar}"
: "${ANDROID_BUILD_TOOLS:?Đặt ANDROID_BUILD_TOOLS tới Android SDK Build Tools 35}"
: "${EXT4_TOOLS:?Đặt EXT4_TOOLS tới thư mục công cụ ARM64 từ build-ext4-tools.sh}"

JAVAC=${JAVAC:-javac}
GO=${GO:-go}
ARM64_CC=${ARM64_CC:-aarch64-buildroot-linux-musl-gcc}
ARM64_CXX=${ARM64_CXX:-aarch64-buildroot-linux-musl-g++}
OUT=${OUT:-"$PWD/build"}
mkdir -p "$OUT"
OUT=$(realpath "$OUT")
STAGE="$OUT/staging"
XZ_BUILD="$OUT/xz-arm64"
rm -rf "$STAGE"
mkdir -p "$STAGE"/{generated,classes,dex,lib/arm64-v8a}
AAPT="$ANDROID_BUILD_TOOLS/aapt2"
MANIFEST="android/AndroidManifest.xml"

"$AAPT" compile --dir android/res -o "$STAGE/resources.zip"
"$AAPT" link -I "$ANDROID_JAR" --manifest "$MANIFEST" --java "$STAGE/generated" \
    --min-sdk-version 26 --target-sdk-version 34 -o "$STAGE/unsigned.apk" "$STAGE/resources.zip"

mapfile -t java_files < <(find android/src "$STAGE/generated" -name '*.java' -type f)
"$JAVAC" -encoding UTF-8 -Xlint:-options -source 8 -target 8 -classpath "$ANDROID_JAR" -d "$STAGE/classes" "${java_files[@]}"
mapfile -t class_files < <(find "$STAGE/classes" -name '*.class' -type f)
"$ANDROID_BUILD_TOOLS/d8" --release --min-api 26 --lib "$ANDROID_JAR" --output "$STAGE/dex" "${class_files[@]}"
mv "$STAGE/dex/classes.dex" "$STAGE/classes.dex"

CC="$ARM64_CC" XZ_BUILD="$XZ_BUILD" ./build-xz.sh
(
    cd worker
    CGO_ENABLED=1 GOOS=linux GOARCH=arm64 CC="$ARM64_CC" CXX="$ARM64_CXX" \
        CGO_CFLAGS="-O2 -I$XZ_BUILD/xz-5.8.1/src/liblzma/api" CGO_LDFLAGS="$XZ_BUILD/obj/src/liblzma/.libs/liblzma.a" \
        "$GO" build -tags=fastxz -buildvcs=false -trimpath \
        -ldflags="-s -w -linkmode=external -extldflags '-static -Wl,-z,max-page-size=16384,-z,common-page-size=16384'" \
        -o "$STAGE/lib/arm64-v8a/libotaworker.so" .
)
install -m 755 "$EXT4_TOOLS/mke2fs" "$STAGE/lib/arm64-v8a/libmke2fs.so"
install -m 755 "$EXT4_TOOLS/e2fsck" "$STAGE/lib/arm64-v8a/libe2fsck.so"
install -m 755 "$EXT4_TOOLS/selinuxlabel" "$STAGE/lib/arm64-v8a/libselinuxlabel.so"
(
    cd "$STAGE"
    zip -q -0 unsigned.apk classes.dex lib/arm64-v8a/*.so
    mkdir -p assets/legal
    cp "$ROOT"/third_party/notices/*.txt assets/legal/
    zip -q unsigned.apk assets/legal/*.txt
)
"$ANDROID_BUILD_TOOLS/zipalign" -P 16 -f 4 "$STAGE/unsigned.apk" "$STAGE/aligned.apk"

KEYSTORE=${KEYSTORE:-"$OUT/ota-slot.debug.jks"}
if [[ ! -f "$KEYSTORE" ]]; then
    keytool -genkeypair -keystore "$KEYSTORE" -storepass android -keypass android \
        -alias ota-slot-debug -keyalg RSA -keysize 2048 -validity 10000 -dname "CN=OTA Slot Debug" >/dev/null
fi
"$ANDROID_BUILD_TOOLS/apksigner" sign --ks "$KEYSTORE" --ks-pass pass:android --ks-key-alias ota-slot-debug \
    --out "$OUT/OTA-Slot.apk" "$STAGE/aligned.apk"
"$ANDROID_BUILD_TOOLS/apksigner" verify --verbose "$OUT/OTA-Slot.apk"
"$ANDROID_BUILD_TOOLS/zipalign" -c -P 16 4 "$OUT/OTA-Slot.apk"
