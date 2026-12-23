// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"time"

	"homelab-control/backend/internal/storageapply"
	"homelab-control/backend/internal/storageprobe"
)

const (
	maxStdout = 1 << 20
	maxStderr = 4 << 10
)

// toolCandidates are where the distributions install the tools.
var toolCandidates = map[string][]string{
	"sfdisk":    {"/usr/sbin/sfdisk", "/usr/bin/sfdisk", "/sbin/sfdisk"},
	"mkfs.ext4": {"/usr/sbin/mkfs.ext4", "/sbin/mkfs.ext4"},
}

// capped keeps the first n bytes written and counts the rest.
type capped struct {
	buf bytes.Buffer
	n   int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.n - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// pinnedDevice is the path the command opens in place of the by-id path: the
// device the helper pinned, passed as the child's fd 3 (C-3-1).
const pinnedDevice = "/dev/fd/3"

// run is the helper's only exec site. It checks the grammar itself, resolves
// a trusted root-owned binary, uses a fixed environment, the given stdin (or
// none) and a timeout, and returns the exit status and capped stdout. The
// command writes the pinned device dev, never a path it resolves itself.
func run(ctx context.Context, argv []string, stdin []byte, timeout time.Duration, dev *os.File) (int, []byte, error) {
	if !storageapply.ValidArgv(argv) {
		return -1, nil, errors.New("refused: outside the grammar")
	}
	if dev == nil {
		return -1, nil, errors.New("refused: no pinned device")
	}
	if len(stdin) > 0 && !storageapply.ReadsStdin(argv) {
		return -1, nil, errors.New("refused: this command takes no input")
	}
	bin, err := storageprobe.SecureToolPath(toolCandidates[argv[0]])
	if err != nil {
		return -1, nil, fmt.Errorf("%s is not installed in a trusted location", argv[0])
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := command(ctx, bin, argv, stdin, dev)
	stdout, stderr := &capped{n: maxStdout}, &capped{n: maxStderr}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return -1, stdout.buf.Bytes(), storageapply.ErrTimeout
	case errors.As(err, &ee):
		return ee.ExitCode(), stdout.buf.Bytes(), nil
	case err != nil:
		return -1, nil, err
	}
	return 0, stdout.buf.Bytes(), nil
}

// command builds the child: argv with its device path replaced by the pinned
// device, which is the child's fd 3 and the only file it inherits, a fixed
// environment and the given stdin.
func command(ctx context.Context, bin string, argv []string, stdin []byte, dev *os.File) *exec.Cmd {
	args := append(slices.Clone(argv[1:len(argv)-1]), pinnedDevice)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.ExtraFiles = []*os.File{dev}
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.Stdin = bytes.NewReader(stdin)
	return cmd
}
