package activity

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func inspectProcess(pid int) (processIdentity, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	// An absent PID returns zero bytes; SysctlKinfoProc reports that as EIO.
	if errors.Is(err, unix.EIO) || errors.Is(err, unix.ESRCH) {
		return processIdentity{}, os.ErrNotExist
	}
	if err != nil {
		return processIdentity{}, err
	}
	const zombie = 5 // SZOMB in Darwin's sys/proc.h.
	if int(info.Proc.P_pid) != pid || info.Proc.P_stat == zombie {
		return processIdentity{}, os.ErrNotExist
	}
	start := info.Proc.P_starttime
	return processIdentity{born: start.Sec*1_000_000 + int64(start.Usec)}, nil
}
