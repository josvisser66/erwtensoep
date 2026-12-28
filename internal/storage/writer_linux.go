package storage

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

func systemIDs() (string, string) {
	var machine string
	for _, path := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		data, _ := os.ReadFile(path)
		if id := strings.TrimSpace(string(data)); validToken(id) && id != strings.Repeat("0", 32) {
			machine = id
			break
		}
	}
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return machine, strings.TrimSpace(string(boot))
}

func processStart(pid int) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	// Field 2 (comm) may contain spaces and parentheses. Field 22 is
	// the process start time in clock ticks relative to this boot.
	end := strings.LastIndexByte(string(data), ')')
	fields := strings.Fields(string(data[end+1:]))
	if end < 0 || len(fields) <= 19 {
		return "", errors.New("incomplete process start time")
	}
	_, err = strconv.ParseUint(fields[19], 10, 64)
	return fields[19], err
}
