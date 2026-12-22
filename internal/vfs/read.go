package vfs

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"syscall"
)

// maxFileSize bounds a single read. It is far above any real Nix source file.
const maxFileSize = 64 << 20

// ReadRegular returns the content of the regular file at path, following
// symlinks. It fails instead of blocking on a FIFO or a device, and refuses
// files over 64 MiB.
func ReadRegular(path string) ([]byte, error) {
	return ReadRegularAfter(path, func(int64) error { return nil })
}

// ReadRegularAfter is ReadRegular, but calls ready with the size of the file
// before it reads the content, and fails if ready does.
func ReadRegularAfter(path string, ready func(size int64) error) ([]byte, error) {
	// O_NONBLOCK keeps the open itself from waiting for a FIFO's writer.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("vfs: %s is not a regular file", path)
	}
	if err := ready(info.Size()); err != nil {
		return nil, err
	}
	// One allocation holds the file. ReadFrom wants MinRead spare bytes to see its
	// end, and the size is only a hint because the file can still grow.
	var content bytes.Buffer
	content.Grow(int(min(info.Size(), maxFileSize)) + bytes.MinRead)
	if _, err := content.ReadFrom(io.LimitReader(file, maxFileSize+1)); err != nil {
		return nil, err
	}
	if content.Len() > maxFileSize {
		return nil, fmt.Errorf("vfs: %s is larger than %d bytes", path, maxFileSize)
	}
	return content.Bytes(), nil
}
