package runtime

import (
	"context"
	"os/exec"
	"time"
)

const processTerminationGrace = 2 * time.Second

func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, name, args...)
	configureChild(command)
	command.Cancel = func() error {
		killTree(command)
		return nil
	}
	command.WaitDelay = processTerminationGrace
	return command
}

func ConfigureChild(command *exec.Cmd) {
	configureChild(command)
	command.WaitDelay = processTerminationGrace
}

func KillTree(command *exec.Cmd) {
	killTree(command)
}

func waitForTermination(done <-chan error, terminate func(), grace time.Duration) (error, bool) {
	go terminate()
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case err := <-done:
		return err, true
	case <-timer.C:
		return nil, false
	}
}

func WaitForTermination(done <-chan error, terminate func(), grace time.Duration) (error, bool) {
	return waitForTermination(done, terminate, grace)
}
