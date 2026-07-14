// +build !confonly

package sspanel

import (
	"context"
	"database/sql/driver"
	"errors"
	"os"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func TestDatabaseBackoff(t *testing.T) {
	rt := &nodeRuntime{}
	now := time.Unix(100, 0)
	base := 30 * time.Second
	maximum := 5 * time.Minute
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute}
	for i, expected := range want {
		if got := rt.markDatabaseFailure(now, base, maximum); got != expected {
			t.Fatalf("attempt %d: backoff=%s, want %s", i+1, got, expected)
		}
		if got := rt.nextDBRetry.Sub(now); got != expected {
			t.Fatalf("attempt %d: retry delay=%s, want %s", i+1, got, expected)
		}
	}
	rt.clearDatabaseFailure()
	if rt.dbFailureCount != 0 || !rt.nextDBRetry.IsZero() {
		t.Fatal("successful sync did not clear database backoff")
	}
}

func TestIsDatabaseFailure(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{context.DeadlineExceeded, true},
		{driver.ErrBadConn, true},
		{&mysql.MySQLError{Number: 2006, Message: "server has gone away"}, true},
		{errors.New("read tcp: connection reset by peer"), true},
		{errors.New("invalid inbound configuration"), false},
	}
	for _, test := range cases {
		if got := isDatabaseFailure(test.err); got != test.want {
			t.Errorf("isDatabaseFailure(%q)=%v, want %v", test.err, got, test.want)
		}
	}
}

func TestDurationFromEnv(t *testing.T) {
	const name = "SSPANEL_TEST_DURATION"
	defer os.Unsetenv(name)
	os.Setenv(name, "2500")
	if got := durationFromEnvMilliseconds(name, 2000, 0, 5000); got != 2500*time.Millisecond {
		t.Fatalf("duration=%s, want 2500ms", got)
	}
	os.Setenv(name, "invalid")
	if got := durationFromEnvMilliseconds(name, 2000, 0, 5000); got != 2*time.Second {
		t.Fatalf("fallback duration=%s, want 2s", got)
	}
}

func TestUserConnectionLimitIsAtomic(t *testing.T) {
	const limit = 800
	const attempts = 1000
	rt := &nodeRuntime{activeConns: make(map[int]int)}
	var accepted int64
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if rt.tryAddActiveConnection(42, limit) {
				atomic.AddInt64(&accepted, 1)
			}
		}()
	}
	wg.Wait()
	if accepted != limit {
		t.Fatalf("accepted=%d, want %d", accepted, limit)
	}
	if got := rt.activeConnectionCount(42); got != limit {
		t.Fatalf("active connections=%d, want %d", got, limit)
	}
	if rt.connectionRejected != attempts-limit {
		t.Fatalf("rejected=%d, want %d", rt.connectionRejected, attempts-limit)
	}

	rt.removeActiveConnection(42)
	if !rt.tryAddActiveConnection(42, limit) {
		t.Fatal("released connection slot was not reusable")
	}
}

func TestApplyBlockIPEventsUsesNewestEvent(t *testing.T) {
	tests := []struct {
		name        string
		blockTime   int64
		unblockTime int64
		wantBlocked bool
	}{
		{name: "newer block wins", blockTime: 101, unblockTime: 100, wantBlocked: true},
		{name: "newer unblock wins", blockTime: 100, unblockTime: 101, wantBlocked: false},
		{name: "equal timestamps fail closed", blockTime: 100, unblockTime: 100, wantBlocked: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			blocked := make(map[string]int64)
			applyBlockIPEvents(
				blocked,
				map[string]int64{"203.0.113.10": test.blockTime},
				map[string]int64{"203.0.113.10": test.unblockTime},
			)
			_, found := blocked["203.0.113.10"]
			if found != test.wantBlocked {
				t.Fatalf("blocked=%v, want %v", found, test.wantBlocked)
			}
		})
	}
}

func TestApplyBlockIPEventsPreservesNewerExistingBlock(t *testing.T) {
	blocked := map[string]int64{"203.0.113.10": 105}
	added, removed := applyBlockIPEvents(
		blocked,
		map[string]int64{"203.0.113.10": 100},
		map[string]int64{"203.0.113.10": 101},
	)
	if added != 0 || removed != 0 {
		t.Fatalf("added=%d removed=%d, want 0/0", added, removed)
	}
	if got := blocked["203.0.113.10"]; got != 105 {
		t.Fatalf("block timestamp=%d, want 105", got)
	}
}

func TestAliveIPRecordCountStaysExactAcrossDrainRestore(t *testing.T) {
	rt := newNodeRuntime(&App{}, 1, false)
	rt.recordAliveIP(10, "203.0.113.1")
	rt.recordAliveIP(10, "203.0.113.1")
	rt.recordAliveIP(10, "203.0.113.2")
	if users, records := rt.aliveIPPendingCounts(); users != 1 || records != 2 {
		t.Fatalf("before drain users=%d records=%d, want 1/2", users, records)
	}
	drained := rt.drainAliveIP()
	if users, records := rt.aliveIPPendingCounts(); users != 0 || records != 0 {
		t.Fatalf("after drain users=%d records=%d, want 0/0", users, records)
	}
	rt.recordAliveIP(10, "203.0.113.2")
	rt.restoreAliveIP(drained)
	if users, records := rt.aliveIPPendingCounts(); users != 1 || records != 2 {
		t.Fatalf("after restore users=%d records=%d, want 1/2", users, records)
	}
}

func TestCloneInboundUsersDropsDatabaseOnlyFields(t *testing.T) {
	users := []panelUser{{
		ID:            42,
		Passwd:        "secret",
		DisconnectIP:  "203.0.113.1",
		ForbiddenIP:   "198.51.100.1",
		ForbiddenPort: "25",
		VmessEmail:    "sspanel-user-42",
		VmessUUID:     "11111111-1111-1111-1111-111111111111",
	}}
	cloned := cloneInboundUsers(users)
	if len(cloned) != 1 {
		t.Fatalf("cloned users=%d, want 1", len(cloned))
	}
	if cloned[0].VmessEmail != users[0].VmessEmail || cloned[0].VmessUUID != users[0].VmessUUID {
		t.Fatal("VMess identity was not preserved")
	}
	if cloned[0].ID != 0 || cloned[0].Passwd != "" || cloned[0].DisconnectIP != "" || cloned[0].ForbiddenIP != "" || cloned[0].ForbiddenPort != "" {
		t.Fatal("database-only fields were retained in inbound snapshot")
	}
}

func TestSharedDetectRuleMatch(t *testing.T) {
	app := &App{detectRules: []detectRule{{ID: 7, Pattern: regexp.MustCompile(`(^|\.)example\.com$`)}}}
	if got := app.matchDetectRule("www.example.com", "www.example.com:443"); got != 7 {
		t.Fatalf("matched rule=%d, want 7", got)
	}
	if got := app.matchDetectRule("example.net", "example.net:443"); got != 0 {
		t.Fatalf("matched unrelated rule=%d, want 0", got)
	}
}

func TestIntegerFromEnv(t *testing.T) {
	const name = "SSPANEL_TEST_INTEGER"
	defer os.Unsetenv(name)
	os.Setenv(name, "800")
	if got := integerFromEnv(name, 100, 0, 1000); got != 800 {
		t.Fatalf("integer=%d, want 800", got)
	}
	os.Setenv(name, "1001")
	if got := integerFromEnv(name, 100, 0, 1000); got != 100 {
		t.Fatalf("fallback integer=%d, want 100", got)
	}
}
