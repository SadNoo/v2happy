//go:build !confonly
// +build !confonly

package sspanel

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	appStats "v2ray.com/core/app/stats"
	v2net "v2ray.com/core/common/net"
	"v2ray.com/core/common/protocol"
	"v2ray.com/core/common/sspanelruntime"
	"v2ray.com/core/features/routing"
	coreProxy "v2ray.com/core/proxy"
	"v2ray.com/core/transport/internet"
)

type testInbound struct {
	removed []string
}

func (*testInbound) Network() []v2net.Network { return []v2net.Network{v2net.Network_TCP} }

func (*testInbound) Process(context.Context, v2net.Network, internet.Connection, routing.Dispatcher) error {
	return nil
}

func (*testInbound) AddUser(context.Context, *protocol.MemoryUser) error { return nil }

func (i *testInbound) RemoveUser(_ context.Context, email string) error {
	i.removed = append(i.removed, email)
	return nil
}

type testInboundHandler struct {
	inbound coreProxy.Inbound
}

func (*testInboundHandler) Start() error { return nil }
func (*testInboundHandler) Close() error { return nil }
func (*testInboundHandler) Tag() string  { return "test-inbound" }
func (*testInboundHandler) GetRandomInboundProxy() (interface{}, v2net.Port, int) {
	return nil, 0, 0
}
func (h *testInboundHandler) GetInbound() coreProxy.Inbound { return h.inbound }

type closeTrackingDriver struct{}

func (closeTrackingDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("direct driver open is not supported")
}

type closeTrackingConnector struct {
	closed *int32
}

func (c *closeTrackingConnector) Connect(context.Context) (driver.Conn, error) {
	return &closeTrackingConn{closed: c.closed}, nil
}

func (*closeTrackingConnector) Driver() driver.Driver { return closeTrackingDriver{} }

type closeTrackingConn struct {
	closed *int32
}

func (*closeTrackingConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare is not supported")
}

func (c *closeTrackingConn) Close() error {
	atomic.AddInt32(c.closed, 1)
	return nil
}

func (*closeTrackingConn) Begin() (driver.Tx, error) {
	return nil, errors.New("transactions are not supported")
}

func (*closeTrackingConn) Ping(context.Context) error { return nil }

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

func TestNodeConnectionLimitIsAtomic(t *testing.T) {
	const limit = 64
	const attempts = 256
	rt := &nodeRuntime{
		activeConns:    make(map[int]int),
		maxConnections: limit,
	}
	acceptedUsers := make(chan int, attempts)
	var workers sync.WaitGroup
	for userID := 1; userID <= attempts; userID++ {
		workers.Add(1)
		go func(id int) {
			defer workers.Done()
			if rt.tryAddActiveConnection(id, 0) {
				acceptedUsers <- id
			}
		}(userID)
	}
	workers.Wait()
	close(acceptedUsers)

	var accepted []int
	for userID := range acceptedUsers {
		accepted = append(accepted, userID)
	}
	if len(accepted) != limit {
		t.Fatalf("accepted=%d, want %d", len(accepted), limit)
	}
	metrics := rt.runtimeMapCounts()
	if metrics.ActiveConnections != limit || metrics.AccountedConnections != limit {
		t.Fatalf("active/accounted=%d/%d, want %d/%d", metrics.ActiveConnections, metrics.AccountedConnections, limit, limit)
	}
	if metrics.PeakConnections != limit {
		t.Fatalf("peak connections=%d, want %d", metrics.PeakConnections, limit)
	}
	if metrics.NodeRejected != attempts-limit {
		t.Fatalf("node rejected=%d, want %d", metrics.NodeRejected, attempts-limit)
	}

	for _, userID := range accepted {
		if !rt.removeActiveConnection(userID) {
			t.Fatalf("accepted user %d had no active connection", userID)
		}
	}
	if !rt.tryAddActiveConnection(attempts+1, 0) {
		t.Fatal("released node connection slot was not reusable")
	}
	metrics = rt.runtimeMapCounts()
	if metrics.ActiveConnections != 1 || metrics.PeakConnections != limit {
		t.Fatalf("active/peak after reuse=%d/%d, want 1/%d", metrics.ActiveConnections, metrics.PeakConnections, limit)
	}
}

func TestNodeConnectionLimitDoesNotConsumeGlobalSlot(t *testing.T) {
	app := &App{
		nodes:          make(map[int]*nodeRuntime),
		nodeOrder:      []int{1},
		lifecycleState: appLifecycleRunning,
		maxUserConns:   10,
		maxNodeConns:   2,
		maxTotalConns:  10,
	}
	rt := newNodeRuntime(app, 1, false)
	app.nodes[1] = rt
	rt.storeUsers([]panelUser{{ID: 41}, {ID: 42}, {ID: 43}})

	var releases []func()
	for _, userID := range []int{41, 42} {
		reason, release := app.TryAdmitConnection(userEmail(1, userID, false), "203.0.113.1", "example.com", 443)
		if reason != "" || release == nil {
			t.Fatalf("user %d admission=(%q, %v), want success", userID, reason, release != nil)
		}
		releases = append(releases, release)
	}
	reason, release := app.TryAdmitConnection(userEmail(1, 43, false), "203.0.113.1", "example.com", 443)
	if reason != "node_connection_limit" || release != nil {
		t.Fatalf("third admission=(%q, %v), want node_connection_limit", reason, release != nil)
	}
	if got := atomic.LoadInt64(&app.activeTotalConns); got != 2 {
		t.Fatalf("global active connections=%d, want 2", got)
	}
	if got := atomic.LoadUint64(&app.globalRejected); got != 0 {
		t.Fatalf("global rejected=%d, want 0", got)
	}
	for _, release := range releases {
		release()
	}
}

func TestParseNodeConnectionOverrides(t *testing.T) {
	overrides, err := parseNodeConnectionOverrides("37:3000, 38:2000,39:0", []uint32{37, 38, 39})
	if err != nil {
		t.Fatal(err)
	}
	if len(overrides) != 3 || overrides[37] != 3000 || overrides[38] != 2000 || overrides[39] != 0 {
		t.Fatalf("unexpected overrides: %#v", overrides)
	}
	if got := formatNodeConnectionOverrides(overrides); got != "37:3000,38:2000,39:0" {
		t.Fatalf("formatted overrides=%q", got)
	}
	app := &App{maxNodeConns: 2500, nodeConnOverrides: overrides}
	if got := newNodeRuntime(app, 37, true).maxConnections; got != 3000 {
		t.Fatalf("node 37 connection limit=%d, want 3000", got)
	}
	if got := newNodeRuntime(app, 40, true).maxConnections; got != 2500 {
		t.Fatalf("node 40 default connection limit=%d, want 2500", got)
	}

	invalid := []string{
		"37",
		"node:100",
		"37:-1",
		"37:1000001",
		"37:100,37:200",
		"40:100",
	}
	for _, raw := range invalid {
		if _, err := parseNodeConnectionOverrides(raw, []uint32{37, 38, 39}); err == nil {
			t.Errorf("parseNodeConnectionOverrides(%q) succeeded, want error", raw)
		}
	}
}

func TestParseProcOpenFileLimits(t *testing.T) {
	raw := "Limit                     Soft Limit           Hard Limit           Units\n" +
		"Max open files            131072               524288               files\n"
	soft, hard, ok := parseProcOpenFileLimits(raw)
	if !ok || soft != 131072 || hard != 524288 {
		t.Fatalf("parsed limits=(%d, %d, %v), want (131072, 524288, true)", soft, hard, ok)
	}
	soft, hard, ok = parseProcOpenFileLimits("Max open files            unlimited            unlimited            files\n")
	if !ok || soft != -1 || hard != -1 {
		t.Fatalf("parsed unlimited limits=(%d, %d, %v), want (-1, -1, true)", soft, hard, ok)
	}
}

func TestFDPressureLevel(t *testing.T) {
	cases := []struct {
		open  int
		limit int64
		want  uint8
	}{
		{open: 699, limit: 1000, want: 0},
		{open: 700, limit: 1000, want: 1},
		{open: 850, limit: 1000, want: 2},
		{open: 950, limit: 1000, want: 3},
	}
	for _, test := range cases {
		status := procFDStatus{Open: test.open, SoftLimit: test.limit, UsagePercent: float64(test.open) * 100 / float64(test.limit), Available: true}
		if got := fdPressureLevel(status); got != test.want {
			t.Errorf("fdPressureLevel(open=%d limit=%d)=%d, want %d", test.open, test.limit, got, test.want)
		}
	}
}

func TestReadProcFDStatusOnLinux(t *testing.T) {
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("procfs is unavailable")
	}
	status := readProcFDStatus()
	if !status.Available {
		t.Fatal("procfs is present but FD status is unavailable")
	}
	if status.Open <= 0 || status.SoftLimit == 0 || status.HardLimit == 0 {
		t.Fatalf("invalid FD status: %#v", status)
	}
}

func TestGlobalConnectionLimitIsAtomicAcrossNodes(t *testing.T) {
	const limit = 64
	const attempts = 256
	app := &App{
		nodes:          make(map[int]*nodeRuntime),
		nodeOrder:      []int{1, 2},
		lifecycleState: appLifecycleRunning,
		maxUserConns:   attempts,
		maxTotalConns:  limit,
	}
	for _, nodeID := range app.nodeOrder {
		rt := newNodeRuntime(app, nodeID, true)
		app.nodes[nodeID] = rt
		rt.storeUsers([]panelUser{{ID: 42}})
	}

	type admissionResult struct {
		reason  string
		release func()
	}
	results := make(chan admissionResult, attempts)
	var workers sync.WaitGroup
	for index := 0; index < attempts; index++ {
		workers.Add(1)
		go func(nodeID int) {
			defer workers.Done()
			reason, release := app.TryAdmitConnection(userEmail(nodeID, 42, true), "203.0.113.42", "example.com", 443)
			results <- admissionResult{reason: reason, release: release}
		}(app.nodeOrder[index%len(app.nodeOrder)])
	}
	workers.Wait()
	close(results)

	accepted := 0
	rejected := 0
	var releases []func()
	for result := range results {
		switch result.reason {
		case "":
			accepted++
			releases = append(releases, result.release)
		case "global_connection_limit":
			rejected++
		default:
			t.Fatalf("unexpected admission reason: %s", result.reason)
		}
	}
	if accepted != limit || rejected != attempts-limit {
		t.Fatalf("accepted/rejected=%d/%d, want %d/%d", accepted, rejected, limit, attempts-limit)
	}
	if got := atomic.LoadInt64(&app.activeTotalConns); got != limit {
		t.Fatalf("global active connections=%d, want %d", got, limit)
	}
	if got := atomic.LoadInt64(&app.peakTotalConns); got != limit {
		t.Fatalf("global peak connections=%d, want %d", got, limit)
	}
	if got := atomic.LoadUint64(&app.globalRejected); got != attempts-limit {
		t.Fatalf("global rejected connections=%d, want %d", got, attempts-limit)
	}

	for _, release := range releases {
		release()
		release()
	}
	if got := atomic.LoadInt64(&app.activeTotalConns); got != 0 {
		t.Fatalf("global active connections after release=%d, want 0", got)
	}
	if got := atomic.LoadInt64(&app.peakTotalConns); got != limit {
		t.Fatalf("global peak connections after release=%d, want %d", got, limit)
	}
	for _, rt := range app.nodes {
		if got := rt.activeConnectionCount(42); got != 0 {
			t.Fatalf("node %d active connections after release=%d, want 0", rt.nodeID, got)
		}
	}
}

func TestGlobalConnectionLimitReleasesAndReusesSlots(t *testing.T) {
	app := &App{
		nodes:          make(map[int]*nodeRuntime),
		nodeOrder:      []int{1},
		lifecycleState: appLifecycleRunning,
		maxUserConns:   1,
		maxTotalConns:  2,
	}
	rt := newNodeRuntime(app, 1, false)
	app.nodes[1] = rt
	rt.storeUsers([]panelUser{{ID: 41}, {ID: 42}, {ID: 43}})

	firstReason, firstRelease := app.TryAdmitConnection("sspanel-user-41", "203.0.113.41", "example.com", 443)
	if firstReason != "" || firstRelease == nil {
		t.Fatalf("first admission=(%q, %v), want success", firstReason, firstRelease != nil)
	}
	if reason, release := app.TryAdmitConnection("sspanel-user-41", "203.0.113.41", "example.com", 443); reason != "connection_limit" || release != nil {
		t.Fatalf("per-user admission=(%q, %v), want connection_limit", reason, release != nil)
	}
	secondReason, secondRelease := app.TryAdmitConnection("sspanel-user-42", "203.0.113.42", "example.com", 443)
	if secondReason != "" || secondRelease == nil {
		t.Fatalf("second admission=(%q, %v), want success", secondReason, secondRelease != nil)
	}
	if reason, release := app.TryAdmitConnection("sspanel-user-43", "203.0.113.43", "example.com", 443); reason != "global_connection_limit" || release != nil {
		t.Fatalf("global admission=(%q, %v), want global_connection_limit", reason, release != nil)
	}

	firstRelease()
	thirdReason, thirdRelease := app.TryAdmitConnection("sspanel-user-43", "203.0.113.43", "example.com", 443)
	if thirdReason != "" || thirdRelease == nil {
		t.Fatalf("reused slot admission=(%q, %v), want success", thirdReason, thirdRelease != nil)
	}
	secondRelease()
	thirdRelease()
	if got := atomic.LoadInt64(&app.activeTotalConns); got != 0 {
		t.Fatalf("global active connections=%d, want 0", got)
	}
}

func TestLegacyConnectionAdmissionUsesGlobalLimit(t *testing.T) {
	app := &App{
		nodes:         make(map[int]*nodeRuntime),
		nodeOrder:     []int{1},
		maxUserConns:  10,
		maxTotalConns: 1,
	}
	rt := newNodeRuntime(app, 1, false)
	app.nodes[1] = rt
	rt.storeUsers([]panelUser{{ID: 41}, {ID: 42}})

	if reason := app.TryRecordConnectionOpen("sspanel-user-41"); reason != "" {
		t.Fatalf("first legacy admission rejected: %s", reason)
	}
	if reason := app.TryRecordConnectionOpen("sspanel-user-42"); reason != "global_connection_limit" {
		t.Fatalf("second legacy admission=%q, want global_connection_limit", reason)
	}
	app.RecordConnectionClose("sspanel-user-41")
	if reason := app.TryRecordConnectionOpen("sspanel-user-42"); reason != "" {
		t.Fatalf("released legacy slot was not reusable: %s", reason)
	}
	app.RecordConnectionClose("sspanel-user-42")
	if got := atomic.LoadInt64(&app.activeTotalConns); got != 0 {
		t.Fatalf("global active connections=%d, want 0", got)
	}
}

func TestConnectionAdmissionRejectsRemovedUser(t *testing.T) {
	app := &App{
		nodes:     make(map[int]*nodeRuntime),
		nodeOrder: []int{1},
	}
	rt := newNodeRuntime(app, 1, false)
	app.nodes[1] = rt
	user := panelUser{ID: 42}
	rt.storeUsers([]panelUser{user})

	const email = "sspanel-user-42"
	if reason := app.TryRecordConnectionOpen(email); reason != "" {
		t.Fatalf("active user rejected: %s", reason)
	}
	app.RecordConnectionClose(email)

	rt.storeUsers(nil)
	if reason := app.TryRecordConnectionOpen(email); reason != "user_inactive" {
		t.Fatalf("removed user rejection=%q, want user_inactive", reason)
	}
	if got := rt.activeConnectionCount(user.ID); got != 0 {
		t.Fatalf("removed user active connections=%d, want 0", got)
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

func TestParseVMessNodeServerRequiresTCPCarrier(t *testing.T) {
	settings, err := parseVMessNodeServer("example.com;443;0;tcp;;")
	if err != nil {
		t.Fatal(err)
	}
	if settings.Network != "tcp" {
		t.Fatalf("carrier network = %q; want tcp", settings.Network)
	}

	if _, err := parseVMessNodeServer("example.com;443;0;udp;;"); err == nil {
		t.Fatal("native UDP carrier was unexpectedly accepted")
	}
}

func TestUserSnapshotRetriesPublishAfterInboundFailure(t *testing.T) {
	app := &App{ctx: context.Background()}
	rt := newNodeRuntime(app, 1, false)
	oldUser := panelUser{ID: 1, UplinkCounterName: "old-uplink", DownlinkCounterName: "old-downlink"}
	oldSettings := vmessNodeSettings{Port: 2443, Network: "tcp"}
	rt.users[oldUser.ID] = oldUser
	rt.admissionUsers[oldUser.ID] = struct{}{}
	rt.cachedUsers = []panelUser{oldUser}
	rt.userListSignature = "old"
	rt.inboundSettings = oldSettings
	rt.inboundSignature = inboundFingerprint(oldSettings, []panelUser{oldUser})

	newUser := panelUser{
		ID:                  2,
		Passwd:              "database-secret",
		DisconnectIP:        "203.0.113.2",
		VmessEmail:          "sspanel-user-2",
		VmessUUID:           "22222222-2222-2222-2222-222222222222",
		UplinkCounterName:   "new-uplink",
		DownlinkCounterName: "new-downlink",
	}
	pending := userSnapshot{users: []panelUser{newUser}, signature: "new", changed: true}

	if _, err := rt.applyUserSnapshot(vmessNodeSettings{Port: 70000, Network: "tcp"}, pending); err == nil {
		t.Fatal("invalid inbound unexpectedly succeeded")
	}
	if rt.userListSignature != "old" || len(rt.cachedUsers) != 1 || rt.cachedUsers[0].ID != oldUser.ID {
		t.Fatal("failed inbound published the pending cache or signature")
	}
	if _, ok := rt.users[oldUser.ID]; !ok {
		t.Fatal("failed inbound replaced the active runtime user snapshot")
	}
	if _, ok := rt.admissionUsers[oldUser.ID]; ok {
		t.Fatal("failed inbound re-authorized a user removed by the pending snapshot")
	}
	if _, ok := rt.admissionUsers[newUser.ID]; ok {
		t.Fatal("failed inbound left the pending user authorized")
	}
	if !rt.admissionPaused {
		t.Fatal("failed inbound did not preserve the fail-closed admission state")
	}

	rolledBack := userSnapshot{users: rt.cachedUsers, signature: "old"}
	if _, err := rt.applyUserSnapshot(oldSettings, rolledBack); err != nil {
		t.Fatal("restoring the previous database snapshot failed:", err)
	}
	if _, ok := rt.admissionUsers[oldUser.ID]; !ok {
		t.Fatal("database rollback to the active snapshot did not resume admission")
	}
	if rt.admissionPaused {
		t.Fatal("database rollback left admission paused")
	}

	settings := vmessNodeSettings{Port: 443, Network: "tcp"}
	rt.inboundSignature = inboundFingerprint(settings, pending.users)
	if _, err := rt.applyUserSnapshot(settings, pending); err != nil {
		t.Fatal("retrying the pending user snapshot failed:", err)
	}
	if rt.userListSignature != "new" || len(rt.cachedUsers) != 1 || rt.cachedUsers[0].ID != newUser.ID {
		t.Fatal("successful retry did not publish the pending cache and signature")
	}
	if rt.cachedUsers[0].Passwd != "" {
		t.Fatal("published cache retained the database password material")
	}
	if _, ok := rt.users[newUser.ID]; !ok {
		t.Fatal("successful retry did not publish the runtime user snapshot")
	}
	if _, ok := rt.admissionUsers[newUser.ID]; !ok {
		t.Fatal("successful retry did not publish the admission snapshot")
	}
	if _, ok := rt.admissionUsers[oldUser.ID]; ok {
		t.Fatal("successful retry left the old user authorized")
	}
	if _, ok := rt.disconnected[newUser.ID]["203.0.113.2"]; !ok {
		t.Fatal("successful retry did not publish the user policy snapshot")
	}
}

func TestConnectionAdmissionUsesAtomicUserPolicySnapshot(t *testing.T) {
	app := &App{
		nodes:          make(map[int]*nodeRuntime),
		nodeOrder:      []int{1},
		lifecycleState: appLifecycleRunning,
	}
	rt := newNodeRuntime(app, 1, false)
	app.nodes[1] = rt
	blockedUser := panelUser{ID: 42, DisconnectIP: "203.0.113.42"}
	rt.storeUsers([]panelUser{blockedUser})

	const iterations = 2000
	errCh := make(chan error, 1)
	var workers sync.WaitGroup
	workers.Add(3)
	go func() {
		defer workers.Done()
		for index := 0; index < iterations; index++ {
			rt.storeUsers([]panelUser{blockedUser})
			rt.storeUsers(nil)
		}
	}()
	for worker := 0; worker < 2; worker++ {
		go func() {
			defer workers.Done()
			for index := 0; index < iterations; index++ {
				reason, release := app.TryAdmitConnection("sspanel-user-42", "203.0.113.42", "example.com", 443)
				if release != nil {
					release()
				}
				if reason != "disconnect_ip" && reason != "user_inactive" {
					select {
					case errCh <- errors.New("observed torn user and policy snapshot"):
					default:
					}
					return
				}
			}
		}()
	}
	workers.Wait()
	select {
	case err := <-errCh:
		t.Fatal(err)
	default:
	}
}

func TestRemovedUserRetiresWhenRuntimeStateStillExists(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*testing.T, *nodeRuntime, panelUser)
	}{
		{
			name: "traffic counter exists without cursor",
			setup: func(t *testing.T, rt *nodeRuntime, user panelUser) {
				manager, err := appStats.NewManager(context.Background(), &appStats.Config{})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := manager.RegisterCounter(user.UplinkCounterName); err != nil {
					t.Fatal(err)
				}
				rt.app.statsManager = manager
			},
		},
		{
			name: "active connection exists",
			setup: func(_ *testing.T, rt *nodeRuntime, user panelUser) {
				rt.activeConns[user.ID] = 1
			},
		},
		{
			name: "traffic cursor exists",
			setup: func(_ *testing.T, rt *nodeRuntime, user panelUser) {
				rt.lastTraffic[user.ID] = trafficPair{Uplink: 10}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			app := &App{}
			rt := newNodeRuntime(app, 1, false)
			user := panelUser{ID: 42, UplinkCounterName: "user-uplink", DownlinkCounterName: "user-downlink"}
			rt.users[user.ID] = user
			test.setup(t, rt, user)

			rt.storeUsers(nil)

			if _, ok := rt.retiringUsers[user.ID]; !ok {
				t.Fatal("removed user with live runtime state was not retired")
			}
			if _, ok := rt.users[user.ID]; ok {
				t.Fatal("removed user remained authorized in the active runtime snapshot")
			}
		})
	}
}

func TestRemovedUserAuthorizationAndCounterLifetimesAreSeparate(t *testing.T) {
	manager, err := appStats.NewManager(context.Background(), &appStats.Config{})
	if err != nil {
		t.Fatal(err)
	}
	app := &App{statsManager: manager}
	rt := newNodeRuntime(app, 1, false)
	user := panelUser{
		ID:                  42,
		VmessEmail:          "sspanel-user-42",
		VmessUUID:           "42424242-4242-4242-4242-424242424242",
		UplinkCounterName:   "user-uplink",
		DownlinkCounterName: "user-downlink",
	}
	if _, err := manager.RegisterCounter(user.UplinkCounterName); err != nil {
		t.Fatal(err)
	}
	rt.users[user.ID] = compactTrafficUser(user)
	rt.inboundUsers = cloneInboundUsers([]panelUser{user})
	settings := vmessNodeSettings{Port: 443, Network: "tcp"}
	rt.inboundSettings = settings
	rt.inboundSignature = inboundFingerprint(settings, []panelUser{user})
	validator := &testInbound{}
	rt.inboundHandler = &testInboundHandler{inbound: validator}

	empty := userSnapshot{users: []panelUser{}, signature: "empty", changed: true}
	if _, err := rt.applyUserSnapshot(settings, empty); err != nil {
		t.Fatal("removing user failed:", err)
	}
	if len(validator.removed) != 1 || validator.removed[0] != user.VmessEmail {
		t.Fatal("removed user was not revoked from the VMess validator")
	}
	if _, ok := rt.users[user.ID]; ok {
		t.Fatal("removed user remained in the active runtime user snapshot")
	}
	if _, ok := rt.retiringUsers[user.ID]; !ok {
		t.Fatal("removed user was not retained for final traffic collection")
	}
	if manager.GetCounter(user.UplinkCounterName) == nil {
		t.Fatal("revoking authorization prematurely removed the traffic counter")
	}
}

func TestCloseWaitsForInFlightWorkAndIsIdempotent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	app := &App{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	started := make(chan struct{})
	finished := make(chan struct{})
	app.loopWG.Add(1)
	go func() {
		defer app.loopWG.Done()
		close(started)
		<-ctx.Done()
		close(finished)
	}()
	<-started

	if err := app.Close(); err != nil {
		t.Fatal("first close failed:", err)
	}
	select {
	case <-finished:
	default:
		t.Fatal("Close returned before in-flight work exited")
	}
	if err := app.Close(); err != nil {
		t.Fatal("second close failed:", err)
	}
}

func TestCloseWaitsForStartingWorkAndAdmissionFailsClosed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	app := &App{
		ctx:          ctx,
		cancel:       cancel,
		done:         make(chan struct{}),
		nodes:        make(map[int]*nodeRuntime),
		nodeOrder:    []int{1},
		maxUserConns: 10,
	}
	rt := newNodeRuntime(app, 1, false)
	app.nodes[1] = rt
	rt.storeUsers([]panelUser{{ID: 42}})
	if err := app.beginStart(); err != nil {
		t.Fatal(err)
	}
	sspanelruntime.SetHook(app)
	defer sspanelruntime.ClearHook(app)
	reason, release := sspanelruntime.TryAdmitConnection("sspanel-user-42", "203.0.113.42:1234", "example.com", 443)
	if release != nil {
		release()
	}
	if reason != "service_starting" {
		app.loopWG.Done()
		t.Fatalf("admission during Start=%q, want service_starting", reason)
	}

	closeResult := make(chan error, 1)
	go func() { closeResult <- app.Close() }()
	deadline := time.Now().Add(time.Second)
	for {
		app.lifecycleAccess.RLock()
		closing := app.lifecycleState == appLifecycleClosing
		app.lifecycleAccess.RUnlock()
		if closing {
			break
		}
		if time.Now().After(deadline) {
			app.loopWG.Done()
			t.Fatal("Close did not enter the closing state")
		}
		time.Sleep(time.Millisecond)
	}

	reason, release = sspanelruntime.TryAdmitConnection("sspanel-user-42", "203.0.113.42:1234", "example.com", 443)
	if release != nil {
		release()
	}
	if reason != "service_closing" {
		app.loopWG.Done()
		t.Fatalf("admission during Close=%q, want service_closing", reason)
	}
	select {
	case err := <-closeResult:
		t.Fatalf("Close returned before starting work exited: %v", err)
	default:
	}

	app.loopWG.Done()
	select {
	case err := <-closeResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not finish after starting work exited")
	}
}

func TestAdmissionReleaseRemainsBoundAcrossHookSwap(t *testing.T) {
	newRunningApp := func() (*App, *nodeRuntime) {
		app := &App{
			nodes:          make(map[int]*nodeRuntime),
			nodeOrder:      []int{1},
			lifecycleState: appLifecycleRunning,
			maxUserConns:   10,
		}
		rt := newNodeRuntime(app, 1, false)
		app.nodes[1] = rt
		rt.storeUsers([]panelUser{{ID: 42}})
		return app, rt
	}
	firstApp, firstRuntime := newRunningApp()
	secondApp, secondRuntime := newRunningApp()
	sspanelruntime.SetHook(firstApp)
	defer sspanelruntime.ClearHook(firstApp)
	defer sspanelruntime.ClearHook(secondApp)
	boundContext := sspanelruntime.ContextWithCurrentHook(context.Background())

	reason, release := sspanelruntime.TryAdmitConnectionFromContext(boundContext, "sspanel-user-42", "203.0.113.42:1234", "example.com", 443)
	if reason != "" || release == nil {
		t.Fatalf("initial admission=(%q, %v), want success with release", reason, release != nil)
	}
	if got := firstRuntime.activeConnectionCount(42); got != 1 {
		t.Fatalf("first hook active connections=%d, want 1", got)
	}

	sspanelruntime.SetHook(secondApp)
	logicalReason, logicalRelease := sspanelruntime.TryAdmitConnectionFromContext(boundContext, "sspanel-user-42", "203.0.113.42:1234", "example.net", 443)
	if logicalReason != "" || logicalRelease == nil {
		t.Fatalf("bound logical admission=(%q, %v), want success with release", logicalReason, logicalRelease != nil)
	}
	if got := firstRuntime.activeConnectionCount(42); got != 2 {
		t.Fatalf("bound context used the wrong hook: first active=%d, want 2", got)
	}
	if got := secondRuntime.activeConnectionCount(42); got != 0 {
		t.Fatalf("bound context used replacement hook: second active=%d", got)
	}
	sspanelruntime.RecordAliveIPFromContext(boundContext, "sspanel-user-42", "203.0.113.42:1234")
	if _, found := firstRuntime.aliveIPs[42]["203.0.113.42"]; !found {
		t.Fatal("bound context did not record alive IP on the accepting hook")
	}
	if _, found := secondRuntime.aliveIPs[42]["203.0.113.42"]; found {
		t.Fatal("bound context recorded alive IP on the replacement hook")
	}
	release()
	release()
	logicalRelease()
	logicalRelease()
	if got := firstRuntime.activeConnectionCount(42); got != 0 {
		t.Fatalf("release did not decrement accepting hook: got %d", got)
	}
	if got := secondRuntime.activeConnectionCount(42); got != 0 {
		t.Fatalf("release was misattributed to replacement hook: got %d", got)
	}

	sspanelruntime.ClearHook(secondApp)
	missingHookContext := sspanelruntime.ContextWithCurrentHook(context.Background())
	sspanelruntime.SetHook(secondApp)
	missingReason, missingRelease := sspanelruntime.TryAdmitConnectionFromContext(missingHookContext, "sspanel-user-42", "203.0.113.42:1234", "example.org", 443)
	if missingRelease != nil {
		missingRelease()
	}
	if missingReason != "service_unavailable" {
		t.Fatalf("connection bound without a hook switched authority: got %q", missingReason)
	}
}

func TestInitialSyncFailureCleanupClosesDBAndClearsHook(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var closed int32
	db := sql.OpenDB(&closeTrackingConnector{closed: &closed})
	if err := db.Ping(); err != nil {
		t.Fatal("opening tracking database:", err)
	}
	app := &App{
		ctx:          ctx,
		cancel:       cancel,
		db:           db,
		done:         make(chan struct{}),
		nodes:        make(map[int]*nodeRuntime),
		nodeOrder:    []int{1},
		maxUserConns: 10,
	}
	rt := newNodeRuntime(app, 1, false)
	app.nodes[1] = rt
	sspanelruntime.SetHook(app)
	defer sspanelruntime.ClearHook(app)
	defer db.Close()
	sspanelruntime.RecordConnectionOpen("sspanel-user-7")
	if got := rt.activeConnectionCount(7); got != 1 {
		t.Fatalf("active connections before cleanup=%d, want 1", got)
	}

	app.cleanupStartFailure()
	app.cleanupStartFailure()

	if got := atomic.LoadInt32(&closed); got != 1 {
		t.Fatalf("database close count=%d, want 1", got)
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("startup cleanup did not cancel the app context")
	}
	sspanelruntime.RecordConnectionOpen("sspanel-user-7")
	if got := rt.activeConnectionCount(7); got != 1 {
		t.Fatalf("cleared hook still recorded a connection: got %d, want 1", got)
	}
}
