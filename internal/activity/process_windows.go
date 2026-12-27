package activity

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func isReparsePoint(info os.FileInfo) bool {
	return info.Sys().(*syscall.Win32FileAttributeData).FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func inspectProcess(pid int) (processIdentity, error) {
	if pid <= 0 || uint64(pid) > uint64(^uint32(0)) {
		return processIdentity{}, os.ErrNotExist
	}
	process := windows.CurrentProcess()
	if pid != os.Getpid() {
		var err error
		process, err = windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return processIdentity{}, os.ErrNotExist
		}
		if err != nil {
			return processIdentity{}, err
		}
		defer windows.CloseHandle(process)
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(process, &created, &exited, &kernel, &user); err != nil {
		return processIdentity{}, err
	}
	if pid != os.Getpid() {
		state, err := windows.WaitForSingleObject(process, 0)
		if err != nil {
			return processIdentity{}, err
		}
		if state == windows.WAIT_OBJECT_0 {
			return processIdentity{}, os.ErrNotExist
		}
	}
	return processIdentity{born: int64(created.HighDateTime)<<32 | int64(created.LowDateTime)}, nil
}
