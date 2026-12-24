// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"homelab-control/backend/internal/broker/runner"
)

type fakeSystemd struct {
	boot, load string
	state      string // of a.service
	exit       int    // of list-unit-files
	body       string // overrides the list-unit-files output
	showErr    error
	lists      int
	duringList func()
}

func (f *fakeSystemd) run(_ context.Context, args ...string) (runner.Result, error) {
	switch args[0] {
	case "show":
		if f.showErr != nil {
			return runner.Result{}, f.showErr
		}
		out := ""
		if f.boot != "" {
			out += "UnitsLoadStartTimestampMonotonic=" + f.boot + "\n"
		}
		if f.load != "" {
			out += "UnitsLoadTimestampMonotonic=" + f.load + "\n"
		}
		return runner.Result{Stdout: []byte(out)}, nil
	case "--version":
		return runner.Result{Stdout: []byte("systemd 257 (257.13-1)\n+PAM\n")}, nil
	case "list-unit-files":
		f.lists++
		body := f.body
		if body == "" {
			body = fmt.Sprintf(`[{"unit_file":"a.service","state":%q,"preset":"enabled"}]`, f.state)
		}
		if f.duringList != nil {
			f.duringList()
		}
		return runner.Result{Stdout: []byte(body), ExitCode: f.exit}, nil
	}
	return runner.Result{}, errors.New("unexpected argv " + strings.Join(args, " "))
}

func newFakeSystemd() (*fakeSystemd, *UnitFileCache, *time.Time) {
	now := time.Unix(1000, 0)
	return &fakeSystemd{boot: "1778373", load: "0", state: "enabled"}, &UnitFileCache{now: func() time.Time { return now }}, &now
}

func (f *fakeSystemd) want(t *testing.T, c *UnitFileCache, state string, lists int) {
	t.Helper()
	v, files := c.get(context.Background(), f.run)
	if v != "systemd 257 (257.13-1)" || files["a.service"].State != state || f.lists != lists {
		t.Fatalf("version %q state %q lists %d, want state %q lists %d", v, files["a.service"].State, f.lists, state, lists)
	}
}

func TestUnitFilesReadOnceUntilReloadOrAge(t *testing.T) {
	f, c, now := newFakeSystemd()
	f.want(t, c, "enabled", 1)
	f.want(t, c, "enabled", 1) // load=0 (Debian before any reload) is a valid stamp
	f.load, f.state = "8098215", "disabled"
	f.want(t, c, "disabled", 2)
	f.state = "enabled" // changed without a reload: seen once the list is too old
	*now = now.Add(unitFilesMaxAge - time.Second)
	f.want(t, c, "disabled", 2)
	*now = now.Add(time.Second)
	f.want(t, c, "enabled", 3)
	f.boot, f.state = "1778999", "masked"
	f.want(t, c, "masked", 4)
}

func TestUnitFilesInvalidate(t *testing.T) {
	f, c, _ := newFakeSystemd()
	f.want(t, c, "enabled", 1)
	f.state = "disabled"
	c.Invalidate()
	f.want(t, c, "disabled", 2)
}

// A read that overlaps an operation saw the state from before it and must not
// be kept.
func TestUnitFilesInvalidateDuringRead(t *testing.T) {
	f, c, _ := newFakeSystemd()
	f.duringList = func() { f.state = "disabled"; c.Invalidate() }
	f.want(t, c, "enabled", 1)
	f.duringList = nil
	f.want(t, c, "disabled", 2)
	f.want(t, c, "disabled", 2)
}

func TestUnitFilesNotKept(t *testing.T) {
	for name, breakIt := range map[string]func(*fakeSystemd){
		"show fails":         func(f *fakeSystemd) { f.showErr = errors.New("x") },
		"no load property":   func(f *fakeSystemd) { f.load = "" },
		"no boot property":   func(f *fakeSystemd) { f.boot = "" },
		"zero boot property": func(f *fakeSystemd) { f.boot = "0" },
	} {
		t.Run(name, func(t *testing.T) {
			f, c, _ := newFakeSystemd()
			f.want(t, c, "enabled", 1)
			breakIt(f)
			f.state = "disabled"
			f.want(t, c, "disabled", 2)
			f.want(t, c, "disabled", 3)
		})
	}
	t.Run("nil cache", func(t *testing.T) {
		f, _, _ := newFakeSystemd()
		f.want(t, nil, "enabled", 1)
		f.want(t, nil, "enabled", 2)
		(*UnitFileCache)(nil).Invalidate()
	})
	t.Run("over the unit limit", func(t *testing.T) {
		f, c, _ := newFakeSystemd()
		var b strings.Builder
		b.WriteString(`[{"unit_file":"a.service","state":"enabled"}`)
		for i := range maxUnits {
			fmt.Fprintf(&b, `,{"unit_file":"u%d.service","state":"static"}`, i)
		}
		f.body = b.String() + "]"
		f.want(t, c, "enabled", 1)
		f.want(t, c, "enabled", 2)
	})
}

// One failed stamp query: the fresh answer it causes must not be followed by
// the older kept one when the stamp is readable again.
func TestUnitFilesNothingOlderAfterAFreshRead(t *testing.T) {
	f, c, _ := newFakeSystemd()
	f.want(t, c, "enabled", 1)
	f.state, f.showErr = "disabled", errors.New("x")
	f.want(t, c, "disabled", 2)
	f.showErr = nil
	f.want(t, c, "disabled", 3)
}

// A failed refresh reports no files; it never answers with the older list.
func TestUnitFilesFailedReadIsNotStale(t *testing.T) {
	for name, breakIt := range map[string]func(*fakeSystemd){
		"exit code": func(f *fakeSystemd) { f.exit = 1 },
		"bad json":  func(f *fakeSystemd) { f.body = "{" },
	} {
		t.Run(name, func(t *testing.T) {
			f, c, _ := newFakeSystemd()
			f.want(t, c, "enabled", 1)
			f.load = "5"
			breakIt(f)
			if _, files := c.get(context.Background(), f.run); len(files) != 0 {
				t.Fatalf("got %v", files)
			}
			f.exit, f.body = 0, ""
			f.want(t, c, "enabled", 3)
		})
	}
}
