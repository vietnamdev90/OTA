package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"

	"golang.org/x/sys/unix"
)

const selinuxAttribute = "security.selinux"

type selinuxJournal struct {
	file   *os.File
	writer *bufio.Writer
}

func newSELinuxJournal(dir string) (*selinuxJournal, error) {
	file, err := os.CreateTemp(dir, ".selinux-*")
	if err != nil {
		return nil, err
	}
	return &selinuxJournal{file, bufio.NewWriterSize(file, 64<<10)}, nil
}

func (j *selinuxJournal) close() {
	_ = j.file.Close()
	_ = os.Remove(j.file.Name())
}

func (j *selinuxJournal) record(path string, label []byte) error {
	var info unix.Stat_t
	if err := unix.Lstat(path, &info); err != nil {
		return err
	}
	if info.Ino < 2 || info.Ino > math.MaxUint32 || len(label) > 65536 {
		return errors.New("Inode hoặc nhãn SELinux vượt giới hạn EXT4")
	}
	var header [8]byte
	binary.LittleEndian.PutUint32(header[:4], uint32(info.Ino))
	length := uint32(len(label))
	if label == nil {
		length = math.MaxUint32
	}
	binary.LittleEndian.PutUint32(header[4:], length)
	if _, err := j.writer.Write(header[:]); err != nil {
		return err
	}
	_, err := j.writer.Write(label)
	return err
}

func (j *selinuxJournal) apply(image string) error {
	if err := j.writer.Flush(); err != nil {
		return err
	}
	if _, err := j.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := extToolInput("selinuxlabel", j.file, image); err != nil {
		return fmt.Errorf("Ghi nhãn SELinux vào ảnh EXT4: %w", err)
	}
	return nil
}
