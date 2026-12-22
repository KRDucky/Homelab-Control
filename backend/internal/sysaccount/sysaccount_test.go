// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package sysaccount

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func etcDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	passwd := `root:x:0:0:root:/root:/bin/bash
daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin
alice:x:1000:1000:Alice:/home/alice:/bin/bash
bob:x:1001:1001:Bob:/home/bob:/bin/bash
carol:x:1002:27:Carol:/home/carol:/bin/bash
dave:x:1003:1003:Dave:/home/dave:/usr/sbin/nologin
erin:x:1004:1004:Erin:/home/erin:/bin/false
svc:x:999:27::/nonexistent:/bin/bash
toor:x:0:0::/root:/bin/bash
`
	group := `root:x:0:
sudo:x:27:alice,dave,erin,svc
admin:x:115:frank
alice:x:1000:
bob:x:1001:
frank:x:1005:
`
	passwd += "frank:x:1005:1005:Frank:/home/frank:/bin/zsh\n"
	// A user named admin with its private group admin (Debian adduser).
	passwd += "admin:x:1006:115:Admin:/home/admin:/bin/bash\n"
	for name, body := range map[string]string{"passwd": passwd, "group": group} {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestAdminRule(t *testing.T) {
	etc := etcDir(t)
	for name, want := range map[string]error{
		"alice":   nil,           // supplementary sudo
		"carol":   ErrNotAdmin,   // primary group sudo only: not a member listing
		"admin":   ErrNotAdmin,   // own private group named admin
		"frank":   ErrNotAdmin,   // group admin: not granted by Debian's sudoers
		"bob":     ErrNotAdmin,   // not in sudo
		"dave":    ErrNoShell,    // nologin
		"erin":    ErrNoShell,    // false
		"svc":     ErrSystemUser, // uid < 1000 even in sudo
		"root":    nil,           // enabled or not is the password check's answer
		"toor":    ErrSystemUser, // another UID-0 name: only root itself
		"daemon":  ErrSystemUser,
		"nobody":  ErrNotFound,
		"Alice":   ErrNotFound, // invalid name, never looked up
		"a:b":     ErrNotFound,
		"../root": ErrNotFound,
	} {
		_, err := Admin(etc, name)
		if !errors.Is(err, want) && !(want == nil && err == nil) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}
	a, err := Admin(etc, "alice")
	if err != nil || a.UID != 1000 || !slices.Contains(a.Groups, "sudo") || !slices.Contains(a.Groups, "alice") {
		t.Fatalf("%+v %v", a, err)
	}
}

func TestUnreadableFilesFailClosed(t *testing.T) {
	if _, err := Admin(t.TempDir(), "alice"); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("%v", err)
	}
}

func TestRootWithoutShellRefused(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "passwd"), []byte("root:x:0:0::/root:/usr/sbin/nologin\n"), 0o644)
	os.WriteFile(filepath.Join(d, "group"), []byte("root:x:0:\n"), 0o644)
	if _, err := Admin(d, "root"); !errors.Is(err, ErrNoShell) {
		t.Fatalf("%v", err)
	}
}

// A group line longer than 64 KiB (thousands of members) is read, not treated
// as an unreadable file that would end every session (third review 5).
func TestLongGroupLine(t *testing.T) {
	d := t.TempDir()
	var m strings.Builder
	for i := 0; i < 8000; i++ {
		fmt.Fprintf(&m, "user%05d,", i)
	}
	os.WriteFile(filepath.Join(d, "passwd"), []byte("alice:x:1000:1000::/home/alice:/bin/bash\n"), 0o644)
	os.WriteFile(filepath.Join(d, "group"), []byte("big:x:500:"+strings.TrimSuffix(m.String(), ",")+"\nsudo:x:27:alice\n"), 0o644)
	if _, err := Admin(d, "alice"); err != nil {
		t.Fatalf("%v", err)
	}
}

// An unreadable group file is the same answer for an unknown name and an
// existing one (fifth review 1).
func TestUnreadableGroupSameForEveryName(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "passwd"), []byte("alice:x:1000:1000::/home/alice:/bin/bash\n"), 0o644)
	for _, name := range []string{"alice", "nobody-here"} {
		if _, err := Lookup(d, name); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
