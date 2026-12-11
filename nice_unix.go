//go:build unix

package reelmark

import "syscall"

// lower lowers a running program's priority to nice (1 to 19).
func lower(pid, nice int) {
	syscall.Setpriority(syscall.PRIO_PROCESS, pid, nice)
}
