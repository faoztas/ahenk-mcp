// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
)

const maxCLIStdoutBytes = 8 << 20

type cliCapture struct {
	stdout  []byte
	stderr  cliStderr
	exitErr error
}

// A scheduled probe or worker inherits the attempt lock across exec. A daemon
// crash leaves the durable cleanup marker absent, even after the last fd closes.
func startCLIProcess(cmd *exec.Cmd, attemptDir string) (*os.File, error) {
	if attemptDir == "" {
		return nil, cmd.Start()
	}
	lease, err := execution.OpenWorkerLease(attemptDir)
	if err != nil {
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{lease}
	if err := cmd.Start(); err != nil {
		lease.Close()
		return nil, errors.Join(execution.ErrCleanup, err)
	}
	return lease, nil
}

func finishCLIProcess(attemptDir string, lease *os.File, stopErr error) error {
	if lease != nil {
		if stopErr == nil {
			stopErr = execution.MarkWorkerCleaned(attemptDir, lease)
		}
		if err := lease.Close(); err != nil || !execution.LeaseReleased(attemptDir) {
			return execution.ErrCleanup
		}
	}
	if stopErr != nil {
		return execution.ErrCleanup
	}
	return nil
}

// Own the output pipes independently of Cmd.Wait. The leader can exit while
// descendants still hold pipe writers; waiting for EOF first would deadlock.
func captureCLI(ctx context.Context, attemptDir, dir, bin string, args, env []string, prompt, launchCode string, onStart func()) (cliCapture, error) {
	var out cliCapture
	launchFault := model.Error(launchCode, "The CLI could not start.")
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return out, launchFault
	}
	defer stdoutR.Close()
	defer stdoutW.Close()
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		return out, launchFault
	}
	defer stderrR.Close()
	defer stderrW.Close()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, stdoutW, stderrW
	if prompt != "" {
		cmd.Stdin = strings.NewReader(prompt)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = time.Second
	if err := ctx.Err(); err != nil {
		return out, err
	}
	lease, err := startCLIProcess(cmd, attemptDir)
	if err != nil {
		if errors.Is(err, execution.ErrCleanup) {
			return out, execution.ErrCleanup
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, launchFault
	}
	if onStart != nil {
		onStart()
	}
	stdoutW.Close()
	stderrW.Close()
	drained := make(chan error, 2)
	go func() {
		var readErr error
		out.stdout, readErr = io.ReadAll(io.LimitReader(stdoutR, maxCLIStdoutBytes+1))
		if readErr == nil && len(out.stdout) > maxCLIStdoutBytes {
			_, readErr = io.Copy(io.Discard, stdoutR)
		}
		drained <- readErr
	}()
	go func() { _, err := io.Copy(&out.stderr, stderrR); drained <- err }()

	out.exitErr = cmd.Wait()
	cleanup := finishCLIProcess(attemptDir, lease, execution.StopProcessGroup(cmd.Process.Pid))
	// An escaped writer must not hold completion open indefinitely. Closing the
	// readers wakes both copies; wait for them before exposing their buffers.
	expire := time.AfterFunc(time.Second, func() { stdoutR.Close(); stderrR.Close() })
	readErr := errors.Join(<-drained, <-drained)
	expire.Stop()
	if cleanup != nil {
		return cliCapture{}, execution.ErrCleanup
	}
	if ctx.Err() != nil {
		return cliCapture{}, ctx.Err()
	}
	if readErr != nil || len(out.stdout) > maxCLIStdoutBytes {
		return cliCapture{}, model.Error("INVALID_OUTPUT", "CLI output was incomplete or exceeded the 8 MiB limit.")
	}
	return out, nil
}

// Direct legacy runs can omit an identity. Dispatch checks any registered
// fingerprint against the actual executable at the selected canonical path.
func verifyCLIBinary(path, expected string) error {
	if expected == "" {
		return nil
	}
	actual, err := Fingerprint(path)
	if err != nil {
		return model.Error("BINARY_UNVERIFIED", "The selected CLI executable could not be verified.")
	}
	if actual != expected {
		return model.Error("BINARY_CHANGED", "The selected CLI executable changed after discovery.")
	}
	return nil
}
