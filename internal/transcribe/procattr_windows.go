//go:build windows

package transcribe

import (
	"os/exec"
	"syscall"
)

// hideWindow keeps CLI helper processes from flashing a console window when
// the receiver is running from the tray (a GUI subsystem session).
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
