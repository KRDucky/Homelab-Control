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
	"sfdisk":     {"/usr/sbin/sfdisk", "/usr/bin/sfdisk", "/sbin/sfdisk"},
	"mkfs.ext4":  {"/usr/sbin/mkfs.ext4", "/sbin/mkfs.ext4"},
	"mkfs.xfs":   {"/usr/sbin/mkfs.xfs", "/sbin/mkfs.xfs"},
	"mkfs.btrfs": {"/usr/sbin/mkfs.btrfs", "/usr/bin/mkfs.btrfs", "/sbin/mkfs.btrfs", "/bin/mkfs.btrfs"},
	"systemctl":  {"/usr/bin/systemctl", "/bin/systemctl"},
	"lvm":        {"/usr/sbin/lvm", "/sbin/lvm"},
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
	args, err := childArgs(argv, dev)
	if err != nil {
		return -1, nil, err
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
	cmd := command(ctx, bin, args, stdin, dev)
	stdout, stderr := &capped{n: maxStdout}, &capped{n: maxStderr}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return -1, stdout.buf.Bytes(), storageapply.ErrTimeout
	case errors.As(err, &ee):
		// The tool's own reason goes to the journal (stderr), bounded and printable.
		fmt.Fprintf(os.Stderr, "hc-storage-apply: %s exited %d: %s\n", argv[0], ee.ExitCode(), journalText(stderr.buf.Bytes()))
		return ee.ExitCode(), stdout.buf.Bytes(), nil
	case err != nil:
		return -1, nil, err
	}
	return 0, stdout.buf.Bytes(), nil
}

// journalText is a tool's stderr for one journal line: printable ASCII only,
// newlines as " | ", at most maxStderr bytes (the capture bound).
func journalText(b []byte) string {
	out := make([]byte, 0, len(b))
	for _, c := range bytes.TrimSpace(b) {
		switch {
		case c == '\n':
			out = append(out, " | "...)
		case c >= 0x20 && c < 0x7f:
			out = append(out, c)
		}
	}
	return string(out)
}

// childArgs is argv without the tool name, with the device path replaced by
// the pinned device for a command that writes or reads one. A command that
// names a device needs one pinned; any other must not get one.
func childArgs(argv []string, dev *os.File) ([]string, error) {
	args := slices.Clone(argv[1:])
	switch {
	case storageapply.UsesDevice(argv) && dev == nil:
		return nil, errors.New("refused: no pinned device")
	case storageapply.UsesDevice(argv):
		args[len(args)-1] = pinnedDevice
	case dev != nil:
		return nil, errors.New("refused: this command takes no device")
	}
	return args, nil
}

// command builds the child: the pinned device, if any, as its fd 3 and the
// only file it inherits, a fixed environment and the given stdin.
func command(ctx context.Context, bin string, args []string, stdin []byte, dev *os.File) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	if dev != nil {
		cmd.ExtraFiles = []*os.File{dev}
	}
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.Stdin = bytes.NewReader(stdin)
	return cmd
}
