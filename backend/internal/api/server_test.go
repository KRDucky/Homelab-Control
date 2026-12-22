// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"homelab-control/backend/internal/audit"
	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/auth/authtest"
	"homelab-control/backend/internal/hostinfo"
)

const testOrigin = "http://hc.test"

type harness struct {
	t      *testing.T
	srv    *Server
	audit  *bytes.Buffer
	users  *authtest.Users
	cookie *http.Cookie
	csrf   string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h1 := "reader-password-123"
	h2 := "noscope-password-123"
	uf := &authtest.Users{Users: []authtest.User{
		{Username: "reader", Password: h1, Scopes: []string{auth.ScopeSystemRead}},
		{Username: "noscope", Password: h2, Scopes: nil},
	}}
	root, _ := filepath.Abs("../hostinfo/testdata/host")
	col := &hostinfo.Collector{Roots: hostinfo.Roots{Proc: root + "/proc", Sys: root + "/sys", Etc: root + "/etc"},
		Statfs: func(string) (uint64, uint64, uint64, error) { return 10, 5, 5, nil }}
	buf := &bytes.Buffer{}
	ui := fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>hc</title>")}, "assets/app.js": {Data: []byte("console.log(1)")}}
	return &harness{t: t, srv: New(Config{}, authtest.New(uf), audit.New(buf), col, ui), audit: buf, users: uf}
}

func (h *harness) do(method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	h.t.Helper()
	req := httptest.NewRequest(method, "http://hc.test"+path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if h.cookie != nil {
		req.AddCookie(h.cookie)
	}
	rr := httptest.NewRecorder()
	h.srv.ServeHTTP(rr, req)
	return rr
}

func (h *harness) login(user, pw string) *httptest.ResponseRecorder {
	h.t.Helper()
	b, _ := json.Marshal(map[string]string{"username": user, "password": pw})
	rr := h.do("POST", "/api/v1/auth/login", string(b), map[string]string{"Content-Type": "application/json", "Origin": testOrigin})
	if rr.Code == http.StatusOK {
		for _, c := range rr.Result().Cookies() {
			if c.Name == "hc_session" {
				h.cookie = c
			}
		}
		var s sessionResponse
		_ = json.Unmarshal(rr.Body.Bytes(), &s)
		h.csrf = s.CSRFToken
	}
	return rr
}

func TestHealthIsPublicAndMinimal(t *testing.T) {
	h := newHarness(t)
	rr := h.do("GET", "/api/v1/health", "", nil)
	if rr.Code != 200 || strings.Contains(rr.Body.String(), "fixture-host") {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
}

func TestOverviewRequiresAuthentication(t *testing.T) {
	h := newHarness(t)
	if rr := h.do("GET", "/api/v1/host/overview", "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("got %d", rr.Code)
	}
	h.cookie = &http.Cookie{Name: "hc_session", Value: "forged"}
	if rr := h.do("GET", "/api/v1/host/overview", "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("forged cookie: got %d", rr.Code)
	}
}

func TestLoginAndReadOverview(t *testing.T) {
	h := newHarness(t)
	rr := h.login("reader", "reader-password-123")
	if rr.Code != 200 || h.cookie == nil || h.csrf == "" {
		t.Fatalf("login failed: %d %s", rr.Code, rr.Body)
	}
	c := h.cookie
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Fatalf("cookie attributes: %+v", c)
	}
	if strings.Contains(rr.Body.String(), "password") {
		t.Fatal("login response leaks password data")
	}
	rr = h.do("GET", "/api/v1/host/overview", "", nil)
	if rr.Code != 200 {
		t.Fatalf("overview %d %s", rr.Code, rr.Body)
	}
	var o hostinfo.Overview
	if err := json.Unmarshal(rr.Body.Bytes(), &o); err != nil {
		t.Fatal(err)
	}
	if o.System.Hostname != "fixture-host" || o.Memory.TotalBytes == 0 {
		t.Fatalf("overview content: %+v", o.System)
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("API response cacheable")
	}
	if !strings.Contains(h.audit.String(), `"event":"auth.login"`) || !strings.Contains(h.audit.String(), `"outcome":"success"`) {
		t.Fatalf("login not audited: %s", h.audit)
	}
	if strings.Contains(h.audit.String(), "reader-password-123") || strings.Contains(h.audit.String(), c.Value) || strings.Contains(h.audit.String(), h.csrf) {
		t.Fatal("secret written to audit log")
	}
}

func TestScopeEnforcedServerSide(t *testing.T) {
	h := newHarness(t)
	if rr := h.login("noscope", "noscope-password-123"); rr.Code != 200 {
		t.Fatal(rr.Body)
	}
	if rr := h.do("GET", "/api/v1/host/overview", "", nil); rr.Code != http.StatusForbidden {
		t.Fatalf("missing scope: got %d", rr.Code)
	}
	if !strings.Contains(h.audit.String(), "authz.denied") {
		t.Fatal("denial not audited")
	}
}

func TestBadCredentialsAndThrottle(t *testing.T) {
	h := newHarness(t)
	for i := 0; i < 5; i++ {
		if rr := h.login("reader", "wrong-password-xx"); rr.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, rr.Code)
		}
	}
	if rr := h.login("reader", "reader-password-123"); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("expected throttling, got %d", rr.Code)
	}
	if rr := h.login("ghost", "whatever-password"); rr.Code != http.StatusUnauthorized || !strings.Contains(rr.Body.String(), "invalid username or password") {
		t.Fatal("unknown user must be indistinguishable from bad password")
	}
}

func TestLoginRequiresSameOrigin(t *testing.T) {
	h := newHarness(t)
	body := `{"username":"reader","password":"reader-password-123"}`
	for _, origin := range []string{"", "null", "http://evil.test", "https://hc.test", "http://hc.test.evil.test"} {
		rr := h.do("POST", "/api/v1/auth/login", body, map[string]string{"Content-Type": "application/json", "Origin": origin})
		if rr.Code != http.StatusForbidden {
			t.Errorf("origin %q: got %d", origin, rr.Code)
		}
	}
}

func TestLoginStrictJSON(t *testing.T) {
	h := newHarness(t)
	hdr := map[string]string{"Origin": testOrigin, "Content-Type": "application/json"}
	if rr := h.do("POST", "/api/v1/auth/login", `{"username":"reader","password":"reader-password-123","admin":true}`, hdr); rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rr.Code)
	}
	if rr := h.do("POST", "/api/v1/auth/login", "username=reader", map[string]string{"Origin": testOrigin, "Content-Type": "application/x-www-form-urlencoded"}); rr.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("form post: %d", rr.Code)
	}
	big := `{"username":"reader","password":"` + strings.Repeat("a", 70<<10) + `"}`
	if rr := h.do("POST", "/api/v1/auth/login", big, hdr); rr.Code != http.StatusBadRequest {
		t.Fatalf("oversized body: %d", rr.Code)
	}
}

func TestLogoutRequiresCSRFToken(t *testing.T) {
	h := newHarness(t)
	h.login("reader", "reader-password-123")
	if rr := h.do("POST", "/api/v1/auth/logout", "", map[string]string{"Origin": testOrigin}); rr.Code != http.StatusForbidden {
		t.Fatalf("logout without token: %d", rr.Code)
	}
	if rr := h.do("POST", "/api/v1/auth/logout", "", map[string]string{"Origin": testOrigin, "X-CSRF-Token": "wrong"}); rr.Code != http.StatusForbidden {
		t.Fatalf("logout with wrong token: %d", rr.Code)
	}
	if rr := h.do("POST", "/api/v1/auth/logout", "", map[string]string{"Origin": "http://evil.test", "X-CSRF-Token": h.csrf}); rr.Code != http.StatusForbidden {
		t.Fatalf("cross-origin logout: %d", rr.Code)
	}
	if rr := h.do("POST", "/api/v1/auth/logout", "", map[string]string{"Origin": testOrigin, "X-CSRF-Token": h.csrf}); rr.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", rr.Code)
	}
	if rr := h.do("GET", "/api/v1/host/overview", "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatal("session survived logout")
	}
}

func TestDisabledAccountLosesSession(t *testing.T) {
	h := newHarness(t)
	h.login("reader", "reader-password-123")
	h.users.Users[0].Disabled = true
	h.srv.users = authtest.New(h.users)
	if rr := h.do("GET", "/api/v1/host/overview", "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user kept access: %d", rr.Code)
	}
}

func TestSessionFixationDefence(t *testing.T) {
	h := newHarness(t)
	h.login("reader", "reader-password-123")
	first := h.cookie.Value
	h.login("reader", "reader-password-123")
	if h.cookie.Value == first {
		t.Fatal("session ID not rotated on login")
	}
	if _, ok := h.srv.Sessions().Get(first); ok {
		t.Fatal("previous session still valid after re-login")
	}
}

func TestSecurityHeadersAndUnknownRoutes(t *testing.T) {
	h := newHarness(t)
	rr := h.do("GET", "/", "", nil)
	for k, want := range map[string]string{"X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer"} {
		if rr.Header().Get(k) != want {
			t.Errorf("%s = %q", k, rr.Header().Get(k))
		}
	}
	if csp := rr.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || strings.Contains(csp, "unsafe") {
		t.Errorf("CSP: %s", csp)
	}
	if rr := h.do("GET", "/api/v1/exec?cmd=id", "", nil); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown api route: %d", rr.Code)
	}
	if rr := h.do("GET", "/some/client/route", "", nil); rr.Code != 200 || !strings.Contains(rr.Body.String(), "<title>hc") {
		t.Fatalf("SPA fallback: %d", rr.Code)
	}
	if rr := h.do("GET", "/../../etc/passwd", "", nil); strings.Contains(rr.Body.String(), "root:") {
		t.Fatal("path traversal")
	}
	if rr := h.do("POST", "/", "", map[string]string{"Origin": testOrigin}); rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST to UI: %d", rr.Code)
	}
}

func TestSecureCookieModeUsesHostPrefix(t *testing.T) {
	h := newHarness(t)
	h.srv.cfg.SecureCookies = true
	b := `{"username":"reader","password":"reader-password-123"}`
	req := httptest.NewRequest("POST", "https://hc.test/api/v1/auth/login", strings.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://hc.test")
	rr := httptest.NewRecorder()
	h.srv.ServeHTTP(rr, req)
	if rr.Code != 200 {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	c := rr.Result().Cookies()[0]
	if c.Name != "__Host-hc_session" || !c.Secure {
		t.Fatalf("cookie %+v", c)
	}
	if rr.Header().Get("Strict-Transport-Security") == "" {
		t.Fatal("HSTS missing in secure mode")
	}
}

func TestRequestBodyCapTargetsLayoutResources(t *testing.T) {
	tests := []struct {
		method string
		path   string
		want   int64
	}{
		{http.MethodPost, "/api/v1/storage/layout/import", layoutImportMaxBytes},
		{http.MethodPost, "/api/v1/storage/layout/chassis", layoutChassisMaxBytes},
		{http.MethodPut, "/api/v1/storage/layout/chassis/4", layoutChassisMaxBytes},
		{http.MethodPut, "/api/v1/storage/layout/chassis/4/bays/0/0/assignment", 64 << 10},
		{http.MethodDelete, "/api/v1/storage/layout/chassis/4", 64 << 10},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.path, nil)
			if got := requestBodyCap(r); got != tt.want {
				t.Fatalf("requestBodyCap(%s %s) = %d, want %d", tt.method, tt.path, got, tt.want)
			}
		})
	}
}

// A root sign-in (an enabled root account) is flagged so the UI warns, and the
// audit log records it; other accounts carry no flag (owner 2026-12-21).
func TestRootSignInIsFlagged(t *testing.T) {
	h := newHarness(t)
	h.users.Users = append(h.users.Users, authtest.User{Username: "root", Password: "root-password-123", Scopes: auth.AllScopes()})
	h.srv.users = authtest.New(h.users)
	rr := h.login("reader", "reader-password-123")
	if rr.Code != 200 || strings.Contains(rr.Body.String(), "root_account") {
		t.Fatalf("reader: %d %s", rr.Code, rr.Body)
	}
	rr = h.login("root", "root-password-123")
	var s sessionResponse
	if rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &s) != nil || !s.RootAccount {
		t.Fatalf("root login: %d %s", rr.Code, rr.Body)
	}
	if rr := h.do("GET", "/api/v1/auth/session", "", nil); !strings.Contains(rr.Body.String(), `"root_account":true`) {
		t.Fatalf("session: %s", rr.Body)
	}
	if !strings.Contains(h.audit.String(), "root account (warned)") {
		t.Fatalf("audit: %s", h.audit)
	}
}

// A password that was never checked (broker unreachable, busy or timed out) is
// 503 and does not count toward the lockout; an expired password gets its own
// hint, given only after the correct password (ADR 0018).
func TestLoginRefusalsThatAreNotWrongPasswords(t *testing.T) {
	h := newHarness(t)
	for _, reason := range []string{auth.ReasonUnavailable} {
		h.users.Refuse = reason
		for i := 0; i < 10; i++ {
			if rr := h.login("reader", "reader-password-123"); rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "auth_unavailable") {
				t.Fatalf("%s: %d %s", reason, rr.Code, rr.Body)
			}
		}
	}
	h.users.Refuse = ""
	if rr := h.login("reader", "reader-password-123"); rr.Code != 200 {
		t.Fatalf("locked out by checks that never happened: %d %s", rr.Code, rr.Body)
	}
	h.users.Refuse = auth.ReasonExpired
	if rr := h.login("reader", "reader-password-123"); rr.Code != 401 || !strings.Contains(rr.Body.String(), "password_expired") {
		t.Fatalf("expired: %d %s", rr.Code, rr.Body)
	}
}

// A NUL in the password is a counted wrong password, answered like any other
// and never sent on (re-review finding 1): even with the broker reporting
// unavailable it is 401, and five of them lock the account and address.
func TestLoginNULPasswordIsACountedFailure(t *testing.T) {
	h := newHarness(t)
	h.users.Refuse = auth.ReasonUnavailable
	for i := 0; i < 5; i++ {
		if rr := h.login("reader", "reader\x00password"); rr.Code != http.StatusUnauthorized || !strings.Contains(rr.Body.String(), "invalid_credentials") {
			t.Fatalf("NUL %d: %d %s", i, rr.Code, rr.Body)
		}
	}
	h.users.Refuse = ""
	if rr := h.login("reader", "reader-password-123"); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("NUL attempts not counted: %d", rr.Code)
	}
}

// The broker's own rate limit is an ordinary counted refusal with the same
// answer as a wrong password: only administrator names reach those limits, so
// a distinct answer would tell them apart (third review, finding 1).
func TestLoginBrokerRateLimitIsAnOrdinaryRefusal(t *testing.T) {
	h := newHarness(t)
	h.users.Refuse = auth.ReasonLimited
	limited := h.login("reader", "reader-password-123")
	h.users.Refuse = ""
	wrong := h.login("noscope", "wrong-password")
	if limited.Code != http.StatusUnauthorized || limited.Body.String() != wrong.Body.String() {
		t.Fatalf("limited %d %s vs wrong %d %s", limited.Code, limited.Body, wrong.Code, wrong.Body)
	}
	h.users.Refuse = auth.ReasonLimited
	for i := 0; i < 4; i++ {
		h.login("reader", "reader-password-123")
	}
	h.users.Refuse = ""
	if rr := h.login("reader", "reader-password-123"); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("limited answers not counted: %d", rr.Code)
	}
}
