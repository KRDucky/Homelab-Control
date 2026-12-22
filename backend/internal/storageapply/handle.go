// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package storageapply

import (
	"context"
	"os"
	"syscall"
)

// Handle answers one request. An apply takes the host-wide write lock at
// lockPath without waiting, so one storage write runs at a time on the host
// whichever by-id alias names the disk; a second is refused and runs nothing.
func Handle(ctx context.Context, host Host, req Request, lockPath string) Result {
	switch req.Mode {
	case ModeReview:
		return Review(host, req)
	case ModeApply:
		unlock, err := writeLock(lockPath)
		if err != nil {
			return Result{Version: ProtocolVersion, Code: CodeConflict, Refused: "another storage write is running on this host"}
		}
		defer unlock()
		return Apply(ctx, host, req)
	}
	return Result{Version: ProtocolVersion, Code: CodeBadRequest, Refused: "unsupported request"}
}

func writeLock(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}
