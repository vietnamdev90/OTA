# OTA Slot

Ứng dụng Android để dựng IMG từ OTA đầy đủ hoặc OTA incremental, chọn APK cần gỡ và ghi bộ ảnh có trong payload vào slot còn lại.

## Dùng trên điện thoại

1. Cài APK trên máy Android 8.0 trở lên, kiến trúc ARM64, có hai slot A/B và quyền root qua `su`. Ghi phân vùng yêu cầu bootloader đã mở khóa.
2. Chọn ZIP OTA dành cho thiết bị, có `payload.bin` ở thư mục gốc. Với OTA incremental, app đọc dữ liệu gốc từ slot đang chạy nếu thao tác bản vá cần. ROM đang chạy phải có dữ liệu phân vùng gốc mà gói OTA yêu cầu. App kiểm tra SHA‑256 của ảnh dựng lại rồi quét các ảnh EXT4 và EROFS xuất hiện trong payload.
3. Đánh dấu từng tệp APK cần gỡ trong `app`, `priv-app` và `del-app`. Mặc định mọi APK được giữ. Bấm **Thêm APK**, chọn thư mục đích có sẵn trong ảnh rồi chọn một APK độc lập có chữ ký. App đưa tệp vào `<thư mục đích>/<tên gói>/<tên gói>.apk` khi tạo EXT4. Có thể thêm nhiều tệp lần lượt hoặc bấm **Bỏ** để rút một APK khỏi danh sách đã thêm. Gói trùng với APK gốc còn được giữ sẽ được báo khi tạo ảnh.
4. Chọn **Tiếp tục đến XML** để quét `etc/config` và `etc/extension` trong các ảnh được xử lý, kể cả các thư mục con. Nhấn vào một tệp để chỉnh nội dung, rồi chọn **Lưu XML**. App kiểm tra cú pháp, giữ mã hóa gốc và hỗ trợ XML văn bản UTF-8 hoặc UTF-16 đến 2 MiB.
5. Chọn tạo ảnh. Ứng dụng đọc slot và dung lượng cấp phát thực tế của slot đích, đưa các XML đã lưu vào ảnh EXT4 và kiểm tra bằng `e2fsck`. Quyền, chủ sở hữu, symlink, hardlink tệp thường và xattr được sao chép. Sau khi tháo mount, app ghi và xác minh nhãn SELinux trong tệp ảnh EXT4 rồi mới kiểm tra hệ thống tệp.
6. Kiểm tra danh sách đầy đủ và xác nhận flash. Các phân vùng đã xử lý dùng ảnh EXT4 mới, các phân vùng khác dùng IMG gốc từ payload, kể cả `boot`, `vendor_boot`, `dtbo` và `vbmeta` khi có trong OTA. Slot A ghi sang B và slot B ghi sang A. App ghi và đối chiếu SHA‑256 theo số byte của từng ảnh. Máy tiếp tục dùng slot hiện tại. Xóa phiên làm việc trong ứng dụng để thu hồi dung lượng ảnh tạm.

Phân vùng được quét gồm `my_bigball`, `my_carrier`, `my_company`, `my_heytap`, `my_manifest`, `my_preload`, `my_product`, `my_region`, `my_reserve`, `my_stock`, `odm`, `product`, `system`, `system_dlkm`, `system_dlkm_oki`, `system_ext`, `vendor` và `vendor_dlkm` khi xuất hiện trong OTA với ảnh có dữ liệu. App dùng loop mount để mở cây thư mục của từng ảnh. Với OTA chỉ chứa ảnh gốc, app có thể chuẩn bị ghi ngay từ bước xem danh sách.

App hỗ trợ REPLACE, REPLACE_BZ, REPLACE_XZ, ZERO, DISCARD, MOVE, SOURCE_COPY, BSDIFF, SOURCE_BSDIFF, BROTLI_BSDIFF, PUFFDIFF dùng BSDIFF và LZ4DIFF dùng các kiểu vá này. App dựng lại cây verity và dữ liệu FEC khi manifest khai báo. Với ZUCCHINI và biến thể chưa hỗ trợ, app báo phân vùng cần xử lý. Gói incremental dùng sai bản ROM gốc sẽ dừng ở bước xác minh nguồn.

App hỗ trợ cặp phân vùng GPT A/B và phân vùng động tuyến tính trên một `super` vật lý, bao gồm bố cục có ba slot metadata. Metadata của cả hai slot khởi động A và B phải đọc và kiểm tra được khi xử lý phân vùng động. App kiểm tra toàn bộ danh sách trước lần ghi đầu tiên. Một ảnh rỗng, phân vùng thiếu đích A/B, ảnh vượt dung lượng hoặc vùng ghi chồng lấn sẽ chặn cả lần flash. App cũng dừng khi có OTA đang chạy hoặc trạng thái snapshot Virtual A/B chưa xác minh được. Để tạo lại EXT4, thiết bị cần hỗ trợ loop, EXT4, hệ thống tệp của ảnh nguồn và cho phép tiến trình root giữ xattr. ZIP, payload và ảnh có thể cần nhiều GiB bộ nhớ trong quá trình xử lý.

Nếu nâng cấp từ bản 1.0 khi đang có phiên làm việc, app mở lại bước chọn APK để chuẩn bị danh sách ghi đầy đủ từ các ảnh đã tách.

Từ bản 1.3, app đọc trực tiếp từ tệp ZIP nếu bộ chọn tệp cho phép truy cập ngẫu nhiên. Khi `payload.bin` được lưu thẳng trong ZIP, app kiểm tra CRC rồi đọc các khối ngay trong ZIP. Nguồn tệp chỉ cho đọc tuần tự được sao chép tạm. App giải mã XZ bằng liblzma và xử lý tối đa ba thao tác độc lập cùng lúc. Thanh tiến độ hiển thị dung lượng theo từng bước đọc, dựng và xác minh ảnh.

Ảnh sửa đổi có thể bị AVB từ chối. Một số thiết bị yêu cầu EROFS trong `fstab` nên ảnh chuyển sang EXT4 có thể không khởi động. APK xác minh dữ liệu ảnh trong manifest payload. Chọn OTA đáng tin cậy và đúng thiết bị.

## Build

Cần Go 1.24 trở lên, JDK, Android SDK Platform 35, Build Tools 35, Bash, Make và `zip`. Các công cụ `mke2fs`, `e2fsck` và `selinuxlabel` trong APK được biên dịch tĩnh cho ARM64 với e2fsprogs 1.47.3. `build-apk.sh` cũng biên dịch tĩnh liblzma từ XZ Utils 5.8.1. Mã nguồn e2fsprogs, XZ Utils và các thông báo giấy phép đi cùng dự án trong `third_party`. Dùng GCC và G++ cross-compiler ARM64 musl có tiền tố `aarch64-buildroot-linux-musl`, chẳng hạn bản stable 2025.08-1 của Bootlin. Có thể chỉ đường dẫn trực tiếp qua `ARM64_CC` và `ARM64_CXX` khi build APK.

```sh
./build-ext4-tools.sh
ANDROID_JAR="$ANDROID_SDK_ROOT/platforms/android-35/android.jar" \
ANDROID_BUILD_TOOLS="$ANDROID_SDK_ROOT/build-tools/35.0.0" \
EXT4_TOOLS="$PWD/build/ext4-arm64" ./build-apk.sh
```

Bản ký debug nằm ở `build/OTA-Slot.apk`. Các kiểm thử bộ xử lý chạy được trên Linux.

```sh
cd worker
go test -buildvcs=false ./...
```
