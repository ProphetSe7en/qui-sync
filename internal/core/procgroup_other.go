//go:build !unix

package core

import "os/exec"

// ownProcessGroup is a no-op where process groups do not exist;
// cmd.WaitDelay still stops the call from waiting on a helper.
func ownProcessGroup(cmd *exec.Cmd) {}
