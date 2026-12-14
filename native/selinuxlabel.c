/*
 * Restore SELinux xattrs in a closed EXT4 image. Input records on stdin are
 * little-endian uint32 inode and length followed by label bytes. A length of
 * UINT32_MAX means the source inode had no label.
 */
#include <errno.h>
#include <fcntl.h>
#include <inttypes.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#include <ext2fs/ext2fs.h>

static const char label_key[] = "security.selinux";
static const uint32_t max_label_size = 65536;

static uint32_t read_u32(const uint8_t *bytes)
{
    return (uint32_t)bytes[0] | (uint32_t)bytes[1] << 8 |
           (uint32_t)bytes[2] << 16 | (uint32_t)bytes[3] << 24;
}

static errcode_t update_label(ext2_filsys fs, ext2_ino_t inode,
                              const uint8_t *label, uint32_t length)
{
    struct ext2_xattr_handle *attrs = NULL;
    errcode_t err = ext2fs_xattrs_open(fs, inode, &attrs);
    if (!err)
        err = ext2fs_xattrs_read(attrs);
    if (!err) {
        if (length == UINT32_MAX)
            err = ext2fs_xattr_remove(attrs, label_key);
        else
            err = ext2fs_xattr_set(attrs, label_key, label, length);
    }
    if (attrs) {
        errcode_t close_err = ext2fs_xattrs_close(&attrs);
        if (!err)
            err = close_err;
    }
    return err;
}

static bool label_matches(ext2_filsys fs, ext2_ino_t inode,
                          const uint8_t *label, uint32_t length)
{
    struct ext2_xattr_handle *attrs = NULL;
    void *value = NULL;
    size_t value_length = 0;
    bool matches = false;
    errcode_t err = ext2fs_xattrs_open(fs, inode, &attrs);
    if (!err)
        err = ext2fs_xattrs_read(attrs);
    if (!err) {
        err = ext2fs_xattr_get(attrs, label_key, &value, &value_length);
        if (length == UINT32_MAX)
            matches = err == EXT2_ET_EA_KEY_NOT_FOUND;
        else
            matches = !err && value_length == length &&
                      (length == 0 || memcmp(value, label, length) == 0);
    }
    if (value)
        ext2fs_free_mem(&value);
    if (attrs && ext2fs_xattrs_close(&attrs))
        matches = false;
    return matches;
}

static int restore_labels(ext2_filsys fs)
{
    uint8_t header[8];
    uint8_t label[65536];
    size_t got;
    while ((got = fread(header, 1, sizeof(header), stdin)) != 0) {
        if (got != sizeof(header)) {
            fprintf(stderr, "Incomplete SELinux journal record\n");
            return 1;
        }
        uint32_t inode = read_u32(header);
        uint32_t length = read_u32(header + 4);
        if (inode < EXT2_ROOT_INO || inode > fs->super->s_inodes_count ||
            !ext2fs_test_inode_bitmap2(fs->inode_map, inode)) {
            fprintf(stderr, "Invalid EXT4 inode %" PRIu32 "\n", inode);
            return 1;
        }
        if (length != UINT32_MAX &&
            (length > max_label_size || fread(label, 1, length, stdin) != length)) {
            fprintf(stderr, "Invalid label for inode %" PRIu32 "\n", inode);
            return 1;
        }
        errcode_t err = update_label(fs, inode, label, length);
        if (err) {
            fprintf(stderr, "Cannot write SELinux label for inode %" PRIu32 ": %s\n",
                    inode, error_message(err));
            return 1;
        }
        if (!label_matches(fs, inode, label, length)) {
            fprintf(stderr, "SELinux label verification failed for inode %" PRIu32 "\n", inode);
            return 1;
        }
    }
    if (ferror(stdin)) {
        perror("Cannot read SELinux journal");
        return 1;
    }
    return 0;
}

int main(int argc, char **argv)
{
    if (argc != 2) {
        fprintf(stderr, "Usage: selinuxlabel <offline-ext4-image>\n");
        return 1;
    }
    int fd = open(argv[1], O_RDWR | O_CLOEXEC | O_NOFOLLOW);
    if (fd < 0) {
        perror("Cannot open EXT4 image");
        return 1;
    }
    struct stat info;
    if (fstat(fd, &info) != 0 || !S_ISREG(info.st_mode)) {
        fprintf(stderr, "Expected a regular EXT4 image file\n");
        close(fd);
        return 1;
    }

    initialize_ext2_error_table();
    char path[64];
    snprintf(path, sizeof(path), "/proc/self/fd/%d", fd);
    ext2_filsys fs = NULL;
    errcode_t err = ext2fs_open(path, EXT2_FLAG_RW | EXT2_FLAG_64BITS,
                                0, 0, unix_io_manager, &fs);
    if (!err)
        err = ext2fs_read_bitmaps(fs);
    int result;
    if (err) {
        fprintf(stderr, "Cannot read EXT4 metadata: %s\n", error_message(err));
        result = 1;
    } else {
        result = restore_labels(fs);
    }
    if (fs) {
        err = ext2fs_close_free(&fs);
        if (err) {
            fprintf(stderr, "Cannot finish EXT4 changes: %s\n", error_message(err));
            result = 1;
        }
    }
    close(fd);
    return result;
}
