// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package composeexec

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// dockerCandidates are where Debian, Ubuntu and Docker CE install the CLI.
var dockerCandidates = []string{"/usr/bin/docker"}

var errNoDocker = errors.New("docker CLI missing or not root-owned")

// maxCaptured bounds the output kept from one command (the tail is kept).
const maxCaptured = 64 << 10

// dockerBin returns the CLI if it is a root-owned regular file that only
// root can write.
func dockerBin() (string, error) {
	for _, p := range dockerCandidates {
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o022 != 0 {
			continue
		}
		if s, ok := st.Sys().(*syscall.Stat_t); ok && s.Uid == 0 {
			return p, nil
		}
	}
	return "", errNoDocker
}

// tail keeps the last maxCaptured bytes written to it.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > maxCaptured {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-maxCaptured:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// execRun runs one grammar-checked argv with the trusted CLI, the fixed
// environment, the endpoint user for rootless endpoints, its own process
// group (killed on timeout) and no stdin.
func execRun(ctx context.Context, c Cmd) (int, string, error) {
	if !ValidArgv(c.Argv) {
		return -1, "", errors.New("argv outside the grammar")
	}
	bin, err := dockerBin()
	if err != nil {
		return -1, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, c.Argv[1:]...)
	cmd.Env = c.Env
	cmd.Dir = c.Dir
	cmd.Stdin = nil
	out := &tail{}
	// Service names and model JSON are parsed internally. Never mix stderr
	// diagnostics into those data streams or a service list returned to the API.
	cmd.Stdout = out
	if c.Argv[len(c.Argv)-1] != "--services" && c.Argv[len(c.Argv)-1] != "json" {
		cmd.Stderr = out
	}
	attr := &syscall.SysProcAttr{Setpgid: true}
	if c.UID >= 0 {
		attr.Credential = &syscall.Credential{Uid: uint32(c.UID), Gid: uint32(c.GID), Groups: []uint32{}}
	}
	cmd.SysProcAttr = attr
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return -1, out.String(), context.DeadlineExceeded
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), out.String(), nil
	}
	if err != nil {
		return -1, out.String(), err
	}
	return 0, out.String(), nil
}
