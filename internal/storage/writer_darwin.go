package storage

import (
	"fmt"
	"os/exec"
	"strings"

	"golang.org/x/sys/unix"
)

func systemIDs() (string, string) {
	boot, _ := unix.Sysctl("kern.bootsessionuuid")
	out, err := exec.Command("/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if _, value, ok := strings.Cut(line, `"IOPlatformUUID" = "`); ok {
				return strings.TrimSuffix(strings.TrimSpace(value), `"`), boot
			}
		}
	}
	return "", boot
}

func processStart(pid int) (string, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", err
	}
	if int(info.Proc.P_pid) != pid {
		return "", fmt.Errorf("could not identify process %d", pid)
	}
	start := info.Proc.P_starttime
	return fmt.Sprintf("%d.%06d", start.Sec, start.Usec), nil
}
