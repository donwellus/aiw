//go:build darwin

package process

import (
	"errors"

	"golang.org/x/sys/unix"
)

// statZombie é SZOMB em sys/proc.h. O pacote unix não expõe a constante.
const statZombie = 5

func platformAlive(pid int) bool {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		// O processo pode ter saído entre Kill(pid, 0) e o sysctl.
		if errors.Is(err, unix.ESRCH) || errors.Is(err, unix.ENOENT) {
			return false
		}
		// EPERM/EIO ou outro erro inesperado: conservador. Kill(pid, 0) já
		// indicou que o processo existe (ou EPERM).
		return true
	}
	return info.Proc.P_stat != statZombie
}
