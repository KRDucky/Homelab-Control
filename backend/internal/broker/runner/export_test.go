package runner

import "testing"

// FakeChkpwdRoot is visible only to this package's external tests: a root
// handle whose unix_chkpwd is the given stand-in script, restricted to the
// two auth.verify templates as the broker does.
func FakeChkpwdRoot(t *testing.T, script string) *Root {
	r := testRunner(t)
	r.skipOwnerCheck = true
	r.paths["unix_chkpwd"] = script
	return r.RootExec().Restrict(RootUnixChkpwdVerify, RootUnixChkpwdExpiry)
}
