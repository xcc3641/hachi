//go:build unix

package spool

import (
	"errors"
	"os"
	"syscall"
)

// lockDir 在 dir/LOCK 上拿排他 flock。进程退出（含被杀）时内核自动释放。
func lockDir(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return f, nil
}

// plainFsync 调 fsync(2)。macOS 上它只把数据交给磁盘控制器，不保证落到介质；
// os.File.Sync 在 macOS 上是 F_FULLFSYNC，在 Linux 上就是 fsync(2)。
func plainFsync(f *os.File) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	if err := rc.Control(func(fd uintptr) {
		for {
			serr = syscall.Fsync(int(fd))
			if serr != syscall.EINTR {
				return
			}
		}
	}); err != nil {
		return err
	}
	return serr
}
