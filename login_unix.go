//go:build unix

package main

import "syscall"

// Codex closes the entire STDIO process group after a one-off tools/list.
func loginProcessAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
