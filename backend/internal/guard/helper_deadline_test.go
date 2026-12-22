// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package guard

import (
	"os"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/broker/ops"
	"homelab-control/backend/internal/storageapply"
	"homelab-control/backend/internal/storagetools"
)

// TestStorageHelperOpsOutlastTheHelper: a broker op that waits on the storage
// helper must allow longer than the helper's own budget for that scope, or a
// slow report that the helper would still deliver is cancelled by the broker
// (zfs.status had 20 s against the helper's 3 × 10 s command sequence).
func TestStorageHelperOpsOutlastTheHelper(t *testing.T) {
	reg := ops.Registry()
	for name, scope := range map[string]string{"storage.probe": "", "zfs.status": storagetools.ScopeZFS, "btrfs.status": storagetools.ScopeBtrfs, "mdadm.status": storagetools.ScopeMd, "lvm.status": storagetools.ScopeLVM, "ext4.status": storagetools.ScopeExt4, "xfs.status": storagetools.ScopeXFS} {
		op, ok := reg[name]
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		if budget := storagetools.HelperBudget(scope); op.Timeout <= budget {
			t.Errorf("%s: broker timeout %v does not exceed the helper budget %v", name, op.Timeout, budget)
		}
	}
}

// TestStorageApplyOpsOutlastTheHelper: the storage write ops must wait longer
// than the helper's command and read-back budget, and systemd must not stop
// the helper instance before its longest command can end.
func TestStorageApplyOpsOutlastTheHelper(t *testing.T) {
	reg := ops.Registry()
	for name, budget := range map[string]time.Duration{
		"ext4.format.apply":        storageapply.MkfsTimeout,
		"storage.partition.apply":  storageapply.PartitionTimeout + storageapply.ReadBackTimeout,
		"storage.mount.apply":      4 * storageapply.SystemctlTimeout,
		"storage.unmount.apply":    3 * storageapply.SystemctlTimeout,
		"storage.lvm.create.apply": storageapply.LVMBudget(),
	} {
		op, ok := reg[name]
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		if op.Timeout <= budget+time.Minute {
			t.Errorf("%s: broker timeout %v leaves under a minute over the helper budget %v", name, op.Timeout, budget)
		}
	}
	unit, err := os.ReadFile("../../../packaging/common/homelab-control-storage-apply@.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(unit), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "TimeoutStartSec="); ok {
			d, err := time.ParseDuration(strings.ReplaceAll(v, "min", "m"))
			if err != nil {
				t.Fatalf("TimeoutStartSec=%s: %v", v, err)
			}
			if d <= storageapply.MkfsTimeout+storageapply.ReadBackTimeout {
				t.Errorf("unit TimeoutStartSec %v does not outlast the longest command", d)
			}
			return
		}
	}
	t.Error("the storage write unit has no TimeoutStartSec")
}
