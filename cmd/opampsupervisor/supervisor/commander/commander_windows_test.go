// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package commander

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// A Supervisor that is force-killed never gets to run Commander.Stop, so nothing
// in user space can clean up the agent it started. The job object is what makes
// the OS do it instead. The stand-in process below is killed with
// TerminateProcess - no shutdown signal, no Stop - and the agent it started
// ignores shutdown signals, so a surviving agent can only mean the job object
// did not take effect.
func TestAgentIsTerminatedWhenSupervisorIsKilled(t *testing.T) {
	standIn := exec.Command(os.Args[0]) // #nosec G204 -- re-exec of this test binary.
	standIn.Env = append(standIn.Environ(), passthroughTestModeEnv+"=spawn-agent-and-block")
	stdout, err := standIn.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, standIn.Start())

	t.Cleanup(func() {
		_ = standIn.Process.Kill()
		_, _ = standIn.Process.Wait()
	})

	agentPID := readGrandchildPID(t, stdout)

	// Open the handle while the agent is still alive: once it exits, its PID can
	// be reused and waiting on a PID alone would prove nothing.
	agent, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(agentPID))
	require.NoError(t, err, "could not open a handle to the agent process")
	t.Cleanup(func() {
		_ = windows.TerminateProcess(agent, 1)
		_ = windows.CloseHandle(agent)
	})

	// Force-kill the stand-in Supervisor. This is TerminateProcess on Windows, so
	// no shutdown path of ours runs.
	require.NoError(t, standIn.Process.Kill())

	state, err := windows.WaitForSingleObject(agent, 15_000)
	require.NoError(t, err)
	require.Equal(t, uint32(windows.WAIT_OBJECT_0), state,
		"the agent outlived the supervisor that started it: the job object did not terminate it")
}

func readGrandchildPID(t *testing.T, stdout io.Reader) int {
	t.Helper()

	type result struct {
		pid int
		err error
	}
	ch := make(chan result, 1)

	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, grandchildPIDLine) {
				continue
			}
			pid, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, grandchildPIDLine)))
			ch <- result{pid: pid, err: err}
			return
		}
		ch <- result{err: scanner.Err()}
	}()

	select {
	case r := <-ch:
		require.NoError(t, r.err)
		require.NotZero(t, r.pid, "stand-in supervisor did not report an agent PID")
		return r.pid
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for the stand-in supervisor to start an agent")
		return 0
	}
}
