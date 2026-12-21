// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ADR 0018: an administrator holds every known scope.
func TestAllScopes(t *testing.T) {
	all := AllScopes()
	if len(all) != len(KnownScopes) || !slices.IsSorted(all) {
		t.Fatalf("%v", all)
	}
	for _, sc := range all {
		if !KnownScopes[sc] {
			t.Fatalf("unknown %q", sc)
		}
	}
	if ValidateUsername("alice") != nil || ValidateUsername("Alice") == nil || ValidateUsername("a:b") == nil {
		t.Fatal("username policy")
	}
}

func TestSessionLifecycle(t *testing.T) {
	m := NewSessionManager()
	now := time.Unix(1_700_000_000, 0)
	m.now = func() time.Time { return now }
	id, s, err := m.Create(User{Username: "admin", Scopes: []string{ScopeSystemRead}}, "127.0.0.1", "test-agent")
	if err != nil {
		t.Fatal(err)
	}
	if len(id) < 40 || s.CSRFToken == "" || s.CSRFToken == id {
		t.Fatal("weak or reused tokens")
	}
	all, _ := m.store.ListUser("admin")
	for _, x := range all {
		if x.Key == id || x.Key != KeyFor(id) {
			t.Fatal("raw session ID stored server-side")
		}
	}
	if got, ok := m.Get(id); !ok || !got.HasScope(ScopeSystemRead) {
		t.Fatal("session lookup failed")
	}
	now = now.Add(31 * time.Minute)
	if _, ok := m.Get(id); ok {
		t.Fatal("idle session not expired")
	}
	id, _, _ = m.Create(User{Username: "admin"}, "127.0.0.1", "test-agent")
	for i := 0; i < 50; i++ { // keep alive but exceed max lifetime
		now = now.Add(20 * time.Minute)
		m.Get(id)
	}
	if _, ok := m.Get(id); ok {
		t.Fatal("absolute lifetime not enforced")
	}
	id, _, _ = m.Create(User{Username: "admin"}, "127.0.0.1", "test-agent")
	m.DestroyUser("admin")
	if _, ok := m.Get(id); ok {
		t.Fatal("DestroyUser left a session")
	}
	if _, ok := m.Get(strings.Repeat("x", 500)); ok {
		t.Fatal("oversized id accepted")
	}
}

func TestSessionCap(t *testing.T) {
	m := NewSessionManager()
	m.MaxSessions = 3
	for i := 0; i < 10; i++ {
		if _, _, err := m.Create(User{Username: "u"}, "ip", ""); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := m.store.Count(); n != 3 {
		t.Fatalf("session table not bounded: %d", n)
	}
}

func TestCSRF(t *testing.T) {
	s := &Session{CSRFToken: "abc"}
	if CheckCSRF(s, "") || CheckCSRF(s, "abd") || !CheckCSRF(s, "abc") {
		t.Fatal("CSRF comparison wrong")
	}
	if CheckCSRF(&Session{}, "") {
		t.Fatal("empty token accepted")
	}
}

func TestThrottle(t *testing.T) {
	th := NewThrottle()
	now := time.Unix(1_700_000_000, 0)
	th.now = func() time.Time { return now }
	for i := 0; i < 5; i++ {
		if !th.Allowed("admin", "10.0.0.1") {
			t.Fatalf("locked too early at %d", i)
		}
		th.Fail("admin", "10.0.0.1")
	}
	if th.Allowed("admin", "10.0.0.1") {
		t.Fatal("not locked after 5 failures")
	}
	if !th.Allowed("admin", "10.0.0.2") {
		t.Fatal("other IP must not be locked by per-user limit")
	}
	now = now.Add(16 * time.Minute)
	if !th.Allowed("admin", "10.0.0.1") {
		t.Fatal("lockout did not expire")
	}
	for i := 0; i < 20; i++ {
		th.Fail("user"+string(rune('a'+i)), "10.0.0.9")
	}
	if th.Allowed("fresh", "10.0.0.9") {
		t.Fatal("per-IP limit not enforced across usernames")
	}
}

func TestThrottleMemoryBounded(t *testing.T) {
	th := NewThrottle()
	now := time.Unix(1_700_000_000, 0)
	th.now = func() time.Time { return now }
	for i := 0; i < maxTracked+500; i++ {
		th.Fail("user", "2001:db8::"+strconv.Itoa(i))
		if i == maxTracked/2 {
			now = now.Add(16 * time.Minute) // first half becomes stale
		}
	}
	if n := th.Tracked(); n > maxTracked+2 {
		t.Fatalf("throttle table unbounded: %d entries", n)
	}
}
