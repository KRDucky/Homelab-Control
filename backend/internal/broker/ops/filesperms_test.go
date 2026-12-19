// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/broker/proto"
	. "homelab-control/backend/internal/broker/types"
	"homelab-control/backend/internal/filesperms"
	"homelab-control/backend/internal/filesperms/walk"
)

// permsEnv wires the real filesperms engine over a labelled temp tree (not
// captured from a host) in place of the helper socket.
func permsEnv(t *testing.T) (*Env, string, *int) {
	t.Helper()
	env := mergerfsEnv(t)
	root := t.TempDir()
	for _, p := range []string{"appdata/sonarr/config.xml", "appdata/radarr/x.db"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	eng := walk.New(func(id string) (string, bool) { return root, id == "data" })
	env.FilesPerms = func(_ context.Context, req filesperms.Request) (filesperms.Result, error) {
		calls++
		return eng.Run(req), nil
	}
	return env, root, &calls
}

func permsTargets(mode string) string {
	return fmt.Sprintf(`[{"root":"data","path":"appdata","uid":%d,"gid":%d,"dirMode":"0750","fileMode":%q,"recursive":true}]`, os.Getuid(), os.Getgid(), mode)
}

func permsApplyArgs(t *testing.T, targets string, plan FilesPermsPlan, token string) json.RawMessage {
	t.Helper()
	var ts []map[string]any
	if err := json.Unmarshal([]byte(targets), &ts); err != nil {
		t.Fatal(err)
	}
	for i := range ts {
		ts[i]["expect"] = plan.Expect[i]
	}
	b, _ := json.Marshal(map[string]any{"targets": ts, "token": token})
	return b
}

func TestFilesPermissionsPlanApplyNeedsStepUpAndBindsTargets(t *testing.T) {
	env, root, calls := permsEnv(t)
	targets := permsTargets("0640")
	got, err := filesPermsPlan(context.Background(), env, json.RawMessage(`{"targets":`+targets+`}`))
	if err != nil {
		t.Fatal(err)
	}
	plan := got.(FilesPermsPlan)
	if !plan.Ready || plan.Token == "" || !plan.StepUpRequired || plan.Risk != RiskDisruptive || plan.Targets[0].Change == 0 {
		t.Fatalf("plan: %+v", plan)
	}
	raw := permsApplyArgs(t, targets, plan, plan.Token)
	before := *calls
	if _, err := filesPermsApply(context.Background(), env, raw); code(err) != proto.CodeStepUpRequired || *calls != before {
		t.Fatalf("no step-up: %v", err)
	}
	env.Actor.StepUpAt = time.Now().Unix()
	// A different change than the reviewed one is refused, and nothing runs.
	tampered := permsApplyArgs(t, permsTargets("0600"), plan, plan.Token)
	if _, err := filesPermsApply(context.Background(), env, tampered); code(err) != proto.CodeInvalidToken && code(err) != proto.CodeConflict {
		t.Fatalf("tampered: %v", err)
	}
	// Fresh plan, then the reviewed apply.
	got, _ = filesPermsPlan(context.Background(), env, json.RawMessage(`{"targets":`+targets+`}`))
	plan = got.(FilesPermsPlan)
	out, err := filesPermsApply(context.Background(), env, permsApplyArgs(t, targets, plan, plan.Token))
	if err != nil {
		t.Fatal(err)
	}
	o := out.(FilesPermsOutcome)
	if o.Outcome != OutcomeSucceeded || o.Targets[0].Changed == 0 || strings.Contains(o.Message, root) {
		t.Fatalf("outcome: %+v", o)
	}
	if fi, _ := os.Stat(filepath.Join(root, "appdata/radarr/x.db")); fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if _, err := filesPermsApply(context.Background(), env, permsApplyArgs(t, targets, plan, plan.Token)); code(err) != proto.CodeInvalidToken {
		t.Fatalf("replay: %v", err)
	}
}

func TestFilesPermissionsRootOwnerNeedsTypedAck(t *testing.T) {
	env, _, calls := permsEnv(t)
	raw := json.RawMessage(`{"targets":[{"root":"data","path":"appdata","uid":0,"recursive":true}]}`)
	if _, err := filesPermsPlan(context.Background(), env, raw); code(err) != proto.CodePolicyDenied || *calls != 0 {
		t.Fatalf("uid 0 without ack: %v", err)
	}
	raw = json.RawMessage(`{"targets":[{"root":"data","path":"appdata","uid":0}],"acknowledge_root_owner":"yes"}`)
	if _, err := filesPermsPlan(context.Background(), env, raw); code(err) != proto.CodeBadRequest {
		t.Fatalf("wrong ack: %v", err)
	}
}

func TestFilesPermissionsRefusedTargetGetsNoToken(t *testing.T) {
	env, root, _ := permsEnv(t)
	if err := os.Symlink("/etc", filepath.Join(root, "etc-link")); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"targets":[{"root":"data","path":"etc-link","uid":1000,"recursive":true}]}`)
	got, err := filesPermsPlan(context.Background(), env, raw)
	if err != nil {
		t.Fatal(err)
	}
	plan := got.(FilesPermsPlan)
	if plan.Ready || plan.Token != "" || plan.Targets[0].Refused != filesperms.RefuseSymlink {
		t.Fatalf("symlink plan: %+v", plan)
	}
	for _, bad := range []string{`{"targets":[{"root":"data","path":"../x","uid":1}]}`, `{"targets":[{"root":"data","path":"/etc","uid":1}]}`, `{"targets":[],"x":1}`, `{"targets":[{"root":"data","path":"a","uid":1}],"token":"abc"}`} {
		if _, err := filesPermsPlan(context.Background(), env, json.RawMessage(bad)); code(err) != proto.CodeBadRequest {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestFilesPermissionsHelperDisabled(t *testing.T) {
	env := mergerfsEnv(t)
	old := filesPermsSock
	filesPermsSock = filepath.Join(t.TempDir(), "absent.sock")
	t.Cleanup(func() { filesPermsSock = old })
	got, err := filesPermsCheck(context.Background(), env, json.RawMessage(`{"targets":[{"root":"data","path":"a","uid":1}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c := got.(FilesPermsCheck); c.Helper != FilesPermsHelperDisabled || c.Reason == "" {
		t.Fatalf("%+v", c)
	}
	got, _ = filesPermsPlan(context.Background(), env, json.RawMessage(`{"targets":[{"root":"data","path":"a","uid":1}]}`))
	if p := got.(FilesPermsPlan); p.Ready || p.Token != "" {
		t.Fatalf("%+v", p)
	}
}

func TestDockerOnboardingPlanApplyCreatesAndRevalidates(t *testing.T) {
	env, root, _ := permsEnv(t)
	uid, gid := os.Getuid(), os.Getgid()
	dirs := fmt.Sprintf(`[{"root":"data","path":"stacks","uid":%d,"gid":%d,"mode":"0750"},{"root":"data","path":"media/torrents/tv","uid":%d,"gid":%d,"mode":"2775"},{"root":"data","path":"appdata","uid":%d,"gid":%d,"mode":"0750"}]`, uid, gid, uid, gid, uid, gid)
	presets := strings.Repeat("a", 64)
	got, err := dockerOnboardingPlan(context.Background(), env, json.RawMessage(`{"dirs":`+dirs+`,"presets":"`+presets+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	plan := got.(DockerOnboardingPlan)
	if !plan.Ready || plan.StepUpRequired || plan.Dirs[1].Missing != 3 || !plan.Dirs[2].Exists {
		t.Fatalf("plan: %+v", plan)
	}
	if _, err := os.Stat(filepath.Join(root, "stacks")); !os.IsNotExist(err) {
		t.Fatal("plan created a directory")
	}
	// The presets digest is bound: other presets are refused.
	other := `{"dirs":` + dirs + `,"presets":"` + strings.Repeat("b", 64) + `","token":"` + plan.Token + `"}`
	if _, err := dockerOnboardingApply(context.Background(), env, json.RawMessage(other)); code(err) != proto.CodeConflict {
		t.Fatalf("other presets: %v", err)
	}
	got, _ = dockerOnboardingPlan(context.Background(), env, json.RawMessage(`{"dirs":`+dirs+`,"presets":"`+presets+`"}`))
	plan = got.(DockerOnboardingPlan)
	// A directory that appears after the plan makes it stale.
	if err := os.Mkdir(filepath.Join(root, "stacks"), 0o755); err != nil {
		t.Fatal(err)
	}
	apply := `{"dirs":` + dirs + `,"presets":"` + presets + `","token":"` + plan.Token + `"}`
	if _, err := dockerOnboardingApply(context.Background(), env, json.RawMessage(apply)); code(err) != proto.CodeConflict {
		t.Fatalf("stale: %v", err)
	}
	got, _ = dockerOnboardingPlan(context.Background(), env, json.RawMessage(`{"dirs":`+dirs+`,"presets":"`+presets+`"}`))
	plan = got.(DockerOnboardingPlan)
	apply = `{"dirs":` + dirs + `,"presets":"` + presets + `","token":"` + plan.Token + `"}`
	out, err := dockerOnboardingApply(context.Background(), env, json.RawMessage(apply))
	if err != nil {
		t.Fatal(err)
	}
	o := out.(DockerOnboardingOutcome)
	if o.Outcome != OutcomeSucceeded || o.Dirs[1].Created != 3 || !o.Dirs[1].Verified || o.Dirs[0].Created != 0 {
		t.Fatalf("outcome: %+v", o)
	}
	if fi, _ := os.Stat(filepath.Join(root, "stacks")); fi.Mode().Perm() != 0o755 {
		t.Fatalf("existing directory changed: %v", fi.Mode())
	}
	if _, err := dockerOnboardingPlan(context.Background(), env, json.RawMessage(`{"dirs":[{"root":"data","path":"x","uid":0,"gid":0,"mode":"0750"}],"presets":"`+presets+`"}`)); code(err) != proto.CodeBadRequest {
		t.Fatalf("root-owned directory: %v", err)
	}
}
