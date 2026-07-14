// +build !confonly

package sspanel

import (
	"context"
	"database/sql/driver"
	"errors"
	"os"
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
