// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package execution

import (
	"os"
	"reflect"
	"syscall"
	"unsafe"
)

// Match the opened file to the vnode backing a PC in the main executable.
// The SDK's sys/proc_info.h layout is identical for Darwin amd64 and arm64.
// Only the address range and the vnode's device/inode are needed here.
func isRunningImage(info os.FileInfo) bool {
	const procInfoCallPIDInfo = 2
	const procPIDRegionPathInfo = 8
	var region struct {
		_             [80]byte
		Address, Size uint64
		Device        uint32
		_             [4]byte
		Inode         uint64
		_             [1160]byte
	}
	pc := reflect.ValueOf(SelfBinarySHA256).Pointer()
	n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoCallPIDInfo, uintptr(os.Getpid()), procPIDRegionPathInfo, pc, uintptr(unsafe.Pointer(&region)), unsafe.Sizeof(region))
	stat, ok := info.Sys().(*syscall.Stat_t)
	return errno == 0 && n == unsafe.Sizeof(region) && uint64(pc) >= region.Address && uint64(pc)-region.Address < region.Size &&
		ok && stat.Ino == region.Inode && uint32(stat.Dev) == region.Device
}
