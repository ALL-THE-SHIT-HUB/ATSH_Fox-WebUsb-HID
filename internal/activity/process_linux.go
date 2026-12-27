package activity

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

var bootID = sync.OnceValues(func() (string, error) {
	id, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(id)), err
})

func inspectProcess(pid int) (processIdentity, error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return processIdentity{}, err
	}
	// The parenthesized executable name can itself contain spaces and ')'.
	_, tail, ok := strings.Cut(string(stat), "(")
	end := strings.LastIndexByte(tail, ')')
	if !ok || end < 0 {
		return processIdentity{}, fmt.Errorf("invalid Linux process stat for PID %d", pid)
	}
	fields := strings.Fields(tail[end+1:]) // Starts at field 3 (state).
	if len(fields) < 20 {
		return processIdentity{}, fmt.Errorf("invalid Linux process stat for PID %d", pid)
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return processIdentity{}, os.ErrNotExist
	}
	start, err := strconv.ParseInt(fields[19], 10, 64) // Field 22 (start time).
	if err != nil {
		return processIdentity{}, err
	}
	boot, err := bootID()
	return processIdentity{born: start, boot: boot}, err
}
