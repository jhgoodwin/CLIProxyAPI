//go:build linux && cgo

package main

import (
	"testing"
	"time"
)

func TestWorkingRefreshSQLRatchets(t *testing.T) {
	path, r := identityFixture(t)
	now := time.Now()
	policyNow = func() time.Time { return now }
	t.Cleanup(func() { policyNow = time.Now })
	auth := func() {
		t.Helper()
		if _, ok, err := activeKeyUser(path, KeyHash("test-secret")); err != nil || !ok {
			t.Fatalf("auth %v %v", ok, err)
		}
	}
	start := readSQLCounts()
	auth()
	cold := readSQLCounts().sub(start)
	if cold.Queries != 22 || cold.Execs != 0 || cold.Txs != 1 {
		t.Fatalf("cold %+v", cold)
	}
	start = readSQLCounts()
	auth()
	if got := readSQLCounts().sub(start); got != (sqlCounts{}) {
		t.Fatalf("warm %+v", got)
	}
	if afterCall(t, r).Terminate {
		t.Fatal("admission rejected")
	}
	now = now.Add(policyRefreshInterval)
	start = readSQLCounts()
	auth()
	if got := readSQLCounts().sub(start); got != (sqlCounts{Queries: 1, Txs: 1}) {
		t.Fatalf("own commit caused reload %+v", got)
	}
	runCLIProcess(t, "--state", path, "user-set", "u", "42", "p")
	now = now.Add(policyRefreshInterval)
	start = readSQLCounts()
	auth()
	if got := readSQLCounts().sub(start); got != (sqlCounts{Queries: 22, Txs: 1}) {
		t.Fatalf("external refresh %+v", got)
	}
}
