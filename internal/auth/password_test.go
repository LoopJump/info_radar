package auth

import "testing"

func TestPassword(t *testing.T) {
	hash, err := Hash("a sufficiently long test password")
	if err != nil {
		t.Fatal(err)
	}
	if !Verify(hash, "a sufficiently long test password") {
		t.Fatal("valid password rejected")
	}
	if Verify(hash, "wrong password") {
		t.Fatal("wrong password accepted")
	}
	if Verify("malformed", "anything") {
		t.Fatal("malformed hash accepted")
	}
	if _, err := Hash("short"); err == nil {
		t.Fatal("short password accepted")
	}
}
