package runtimequalification_test

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// On macOS the original Cmd owns the child until Wait reaps it. Never look up
// a second process by PID, since the PID can be reused after the child exits.
func retainREL001ProcessHandle(int) (uintptr, error) { return 0, nil }

func stopREL001Process(app *runningApp, requireKill bool) error {
	if app == nil || app.command == nil || app.command.Process == nil {
		return errors.New("REL001_KILL_PROCESS_INVALID")
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.finished {
		return nil
	}
	killErr := app.command.Process.Kill()
	waitErr, reaped := app.awaitWaitLocked(processReapTimeout)
	if !reaped {
		return errors.New("REL001_KILL_PROCESS_REAP_FAILED")
	}
	if errors.Is(killErr, os.ErrProcessDone) && !requireKill {
		return nil
	}
	var exit *exec.ExitError
	if killErr != nil || !errors.As(waitErr, &exit) {
		return errors.New("REL001_KILL_PROCESS_TERMINATION_INVALID")
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		return errors.New("REL001_KILL_PROCESS_TERMINATION_INVALID")
	}
	return nil
}
