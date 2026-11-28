//go:build !unix

package spool

import "os"

// 非 unix 平台不加锁（hachi 只跑在 Linux / macOS）。
func lockDir(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
}

func plainFsync(f *os.File) error { return f.Sync() }
