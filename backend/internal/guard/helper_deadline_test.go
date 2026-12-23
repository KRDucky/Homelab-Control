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
	"homelab-control/backend/internal/brokerclient"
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
			if d <= storageapply.MkfsTimeout+storageapply.ReadBackTimeout || d <= storageapply.LVMBudget() {
				t.Errorf("unit TimeoutStartSec %v does not outlast the longest command or the LVM apply (%v)", d, storageapply.LVMBudget())
			}
			return
		}
	}
	t.Error("the storage write unit has no TimeoutStartSec")
}

// TestStorageApplyDeadlinesNest (Codex review of #241 round 2, finding 4):
// for each storage write the broker client waits longer than the broker op,
// so the op's answer is received; the API handler then extends the HTTP
// write deadline past the client's (api.brokerWriteDeadline), so the answer
// reaches the browser instead of the server's 120 s write timeout.
func TestStorageApplyDeadlinesNest(t *testing.T) {
	reg := ops.Registry()
	for _, name := range []string{"ext4.format.apply", "storage.partition.apply", "storage.mount.apply", "storage.unmount.apply", "storage.lvm.create.apply"} {
		op, ok := reg[name]
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		if c := brokerclient.DefaultDeadline(name); c < op.Timeout+15*time.Second {
			t.Errorf("%s: the client waits %v, under the broker's %v plus 15 s", name, c, op.Timeout)
		}
	}
	for _, f := range []string{"ext4format.go", "partapply.go", "mountapply.go"} {
		b, err := os.ReadFile("../api/" + f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		call := strings.Index(src, "s.broker.CallWithArgs(context.WithoutCancel(")
		if call < 0 || !strings.Contains(src[max(0, call-200):call], "brokerWriteDeadline(w, ") {
			t.Errorf("%s: the apply does not extend the HTTP write deadline before its broker call", f)
		}
	}
}
