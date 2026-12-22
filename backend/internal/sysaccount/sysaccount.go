// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package sysaccount decides which local system accounts may administer the
// host through Homelab Control (ADR 0018 rule 1). hc-api uses it to re-check
// a session's account on each request; the broker applies the same rule
// before it checks a password. It reads /etc/passwd and /etc/group only
// (world-readable); passwords are checked by the broker's auth.verify.
package sysaccount

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// AdminGroups are the groups whose explicit members administer the host: the
// group Debian's and Ubuntu's sudoers grant (%sudo). Ubuntu's legacy %admin
// is not included, because Debian's sudoers does not grant it and a group of
// that name can exist for other reasons. Only an explicit member listing
// counts (usermod -aG sudo, the Ubuntu installer), never a primary group.
var AdminGroups = []string{"sudo"}

// MinUID is the first regular-user UID on Debian and Ubuntu (login.defs UID_MIN).
const MinUID = 1000

// Root is the superuser account. It may sign in only while the account is
// enabled: a locked root (Ubuntu's default, "!" or "*" in shadow) fails the
// unix_chkpwd password check. A root sign-in is flagged and warned against
// (owner 2026-12-21, ADR 0018); the default administrator is a sudo account.
const Root = "root"

// maxFileBytes bounds the account files read.
const maxFileBytes = 8 << 20

var nameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// ValidName reports whether name follows the account name policy (lowercase,
// at most 32 characters, Debian's default NAME_REGEX without "$").
func ValidName(name string) bool { return nameRE.MatchString(name) }

// Account is one /etc/passwd entry with its group names.
type Account struct {
	Name   string
	UID    int
	GID    int
	Shell  string
	Groups []string // primary and supplementary
	// Members are the groups that list the account as a member.
	Members []string
}

// Reasons an account may not administer the host. Callers show the person
// only "invalid username or password"; the reason goes to the audit log.
var (
	ErrNotFound   = errors.New("no such account")
	ErrSystemUser = errors.New("root or system account")
	ErrNoShell    = errors.New("account has no login shell")
	ErrNotAdmin   = errors.New("account is not in the sudo group")
	ErrUnreadable = errors.New("account files could not be read")
)

// Admin returns the account named name from etc/passwd and etc/group when it
// may administer the host: UID >= MinUID, a login shell and an explicit
// membership of the sudo group; or the account named root with UID 0 and a
// login shell (whether it is enabled is the password check's answer). Other
// UID-0 aliases are refused. etc is "/etc" in production.
func Admin(etc, name string) (Account, error) {
	if !ValidName(name) {
		return Account{}, ErrNotFound
	}
	a, err := Lookup(etc, name)
	if err != nil {
		return Account{}, err
	}
	switch {
	case a.Name == Root && a.UID == 0:
		if !loginShell(a.Shell) {
			return a, ErrNoShell
		}
		return a, nil
	case a.UID < MinUID:
		return a, ErrSystemUser
	case !loginShell(a.Shell):
		return a, ErrNoShell
	case !slices.ContainsFunc(a.Members, func(g string) bool { return slices.Contains(AdminGroups, g) }):
		return a, ErrNotAdmin
	}
	return a, nil
}

// Lookup reads one account and the names of its groups.
func Lookup(etc, name string) (Account, error) {
	var a Account
	found := false
	err := eachLine(filepath.Join(etc, "passwd"), func(f []string) bool {
		if len(f) != 7 || f[0] != name {
			return true
		}
		uid, err1 := strconv.Atoi(f[2])
		gid, err2 := strconv.Atoi(f[3])
		if err1 != nil || err2 != nil || uid < 0 || gid < 0 {
			return false
		}
		a, found = Account{Name: name, UID: uid, GID: gid, Shell: f[6]}, true
		return false
	})
	if err != nil {
		return Account{}, ErrUnreadable
	}
	// The group file is read for unknown names too, so an unreadable file is
	// the same answer for every name and does not tell existing ones apart.
	err = eachLine(filepath.Join(etc, "group"), func(f []string) bool {
		if !found || len(f) != 4 {
			return true
		}
		gid, err := strconv.Atoi(f[2])
		member := slices.Contains(strings.Split(f[3], ","), name)
		if (err == nil && gid == a.GID) || member {
			if !slices.Contains(a.Groups, f[0]) {
				a.Groups = append(a.Groups, f[0])
			}
		}
		if member && !slices.Contains(a.Members, f[0]) {
			a.Members = append(a.Members, f[0])
		}
		return true
	})
	if err != nil {
		return Account{}, ErrUnreadable
	}
	if !found {
		return Account{}, ErrNotFound
	}
	return a, nil
}

// loginShell is false for the shells that refuse logins.
func loginShell(shell string) bool {
	switch filepath.Base(shell) {
	case "nologin", "false":
		return false
	}
	return true
}

// eachLine calls fn with the colon-separated fields of each non-comment line
// until fn returns false.
func eachLine(path string, fn func([]string) bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, maxFileBytes))
	// A line may be as long as the file allows: a large group line must not
	// make every account unreadable (that ends every session).
	sc.Buffer(make([]byte, 0, 4096), maxFileBytes)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !fn(strings.Split(line, ":")) {
			return nil
		}
	}
	return sc.Err()
}
