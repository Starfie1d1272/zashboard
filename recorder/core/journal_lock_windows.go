//go:build windows

package recorder

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

var lockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

func lockJournal(path string) (*os.File, error) {
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	var overlapped syscall.Overlapped
	const lockfileExclusiveLock = 2
	const lockfileFailImmediately = 1
	ret, _, _ := lockFileEx.Call(f.Fd(), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	if ret == 0 {
		f.Close()
		return nil, errors.New("journal is already locked by another recorder")
	}
	return f, nil // Closing the handle or process death releases the OS lock.
}

var moveFileExW = syscall.NewLazyDLL("kernel32.dll").NewProc("MoveFileExW")

func publishJournal(src, dst string) (bool, error) {
	a, e := syscall.UTF16PtrFromString(src)
	if e != nil {
		return false, e
	}
	b, e := syscall.UTF16PtrFromString(dst)
	if e != nil {
		return false, e
	}
	const replaceExisting = 1
	const writeThrough = 8
	r, _, err := moveFileExW.Call(uintptr(unsafe.Pointer(a)), uintptr(unsafe.Pointer(b)), replaceExisting|writeThrough)
	if r == 0 {
		return false, err
	}
	return true, nil
}

var getDiskFreeSpaceExW = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

func availableSpace(dir string) (uint64, error) {
	ptr, e := syscall.UTF16PtrFromString(dir)
	if e != nil {
		return 0, e
	}
	var free uint64
	r, _, err := getDiskFreeSpaceExW.Call(uintptr(unsafe.Pointer(ptr)), uintptr(unsafe.Pointer(&free)), 0, 0)
	if r == 0 {
		return 0, err
	}
	return free, nil
}
