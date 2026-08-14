//go:build !confonly
// +build !confonly

package sspanel

//go:generate go run v2ray.com/core/common/errors/errorgen

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/ioutil"
	"math"
	"net"
	"os"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-sql-driver/mysql"

	"v2ray.com/core"
	"v2ray.com/core/app/proxyman"
	proxymanInbound "v2ray.com/core/app/proxyman/inbound"
	"v2ray.com/core/common"
	v2net "v2ray.com/core/common/net"
	"v2ray.com/core/common/protocol"
	"v2ray.com/core/common/serial"
	"v2ray.com/core/common/sspanelruntime"
	"v2ray.com/core/features/inbound"
	featureStats "v2ray.com/core/features/stats"
	coreProxy "v2ray.com/core/proxy"
	"v2ray.com/core/proxy/vmess"
	vmessInbound "v2ray.com/core/proxy/vmess/inbound"
	"v2ray.com/core/transport/internet"
)

const mainInboundTagPrefix = "sspanel-vmess-node-"
const reportBatchSize = 200
const reportFailureRetrySeconds = 30
const dbOperationTimeout = 15 * time.Second
const retiringTrafficGraceReports = 5
const detectLogMaxPending = 10000
const blockIPRetentionSeconds = 3600
const blockIPSyncOverlapSeconds = 2
const blockIPMaxEntries = 20000
const blockIPQueryLimit = 50000
const aliveIPPerUserMax = 8
const aliveIPNodeMax = 20000
const maxConfiguredConnectionLimit = 1000000

var (
	backendVersion = "development"
	backendCommit  = "unknown"
)

var (
	errNodeNotFound              = errors.New("sspanel node not found")
	errNodeBandwidthLimitReached = errors.New("sspanel node bandwidth limit reached")
)

type appLifecycleState uint8

const (
	appLifecycleNew appLifecycleState = iota
	appLifecycleStarting
	appLifecycleRunning
	appLifecycleClosing
	appLifecycleClosed
)

type App struct {
	ctx            context.Context
	cancel         context.CancelFunc
	config         *Config
	db             *sql.DB
	inboundManager inbound.Manager
	statsManager   featureStats.Manager

	ticker          *time.Ticker
	done            chan struct{}
	loopWG          sync.WaitGroup
	closeOnce       sync.Once
	closeErr        error
	lifecycleAccess sync.RWMutex
	lifecycleState  appLifecycleState

	nodes      map[int]*nodeRuntime
	nodeOrder  []int
	multiNode  bool
	portAccess sync.Mutex
	portOwners map[int]int

	policyAccess      sync.RWMutex
	detectRules       []detectRule
	detectSignature   string
	unblockedIPs      map[string]int64
	lastUnblockIPSync int64

	lastMemoryReport time.Time
	initialSyncDone  bool
	fdPressureLevel  uint8

	dbSlowThreshold   time.Duration
	dbBackoffBase     time.Duration
	dbBackoffMax      time.Duration
	dbConnMaxLifetime time.Duration
	dbMaxOpenConns    int
	dbMaxIdleConns    int
	multiNodeStagger  time.Duration
	maxUserConns      int
	maxNodeConns      int
	nodeConnOverrides map[int]int
	maxTotalConns     int64
	activeTotalConns  int64
	peakTotalConns    int64
	globalRejected    uint64
}

type nodeRuntime struct {
	app        *App
	nodeID     int
	inboundTag string
	multiNode  bool

	access          sync.RWMutex
	users           map[int]panelUser
	admissionUsers  map[int]struct{}
	admissionPaused bool
	retiringUsers   map[int]panelUser
	retiringIdle    map[int]int
	aliveIPs        map[int]map[string]struct{}
	aliveIPRecords  int
	disconnected    map[int]map[string]struct{}
	forbiddenIPs    map[int]map[string]struct{}
	forbiddenPort   map[int][]portRange
	blockedIPs      map[string]int64
	detectLogs      map[detectLogKey]struct{}
	lastTraffic     map[int]trafficPair
	activeConns     map[int]int
	maxConnections  int
	activeTotal     int
	activePeak      int
	nodeRejected    uint64

	inboundSignature    string
	inboundSettings     vmessNodeSettings
	inboundHandler      inbound.Handler
	inboundUsers        []panelUser
	cachedUsers         []panelUser
	userListSignature   string
	lastTrafficReport   time.Time
	lastAliveIPReport   time.Time
	lastNodeReport      time.Time
	lastOnlineReport    time.Time
	lastBlockIPSync     int64
	inboundRebuilds     int64
	inboundUserUpdates  int64
	inboundUsersAdded   int64
	inboundUsersRemoved int64
	inboundUsersChanged int64
	dbFailureCount      int
	nextDBRetry         time.Time
	connectionRejected  uint64
}

type panelNode struct {
	ID                 int
	Server             string
	NodeGroup          int
	NodeClass          int
	NodeSpeedLimit     int
	TrafficRate        float64
	NodeBandwidth      int64
	NodeBandwidthLimit int64
}

type panelUser struct {
	ID                  int
	Passwd              string
	DisconnectIP        string
	ForbiddenIP         string
	ForbiddenPort       string
	VmessEmail          string
	VmessUUID           string
	UplinkCounterName   string
	DownlinkCounterName string
}

type vmessNodeSettings struct {
	Host       string
	Port       int
	AlterID    uint32
	Network    string
	Header     string
	RawOptions []string
}

type trafficPair struct {
	Uplink   int64
	Downlink int64
}

type trafficDelta struct {
	UserID int
	U      int64
	D      int64
	RatedU int64
	RatedD int64
	Rate   float64
}

type trafficReportStats struct {
	Users              int
	RawU               int64
	RawD               int64
	NodeBandwidthDelta int64
}

type userSnapshot struct {
	users     []panelUser
	signature string
	changed   bool
}

type aliveIPRecord struct {
	UserID int
	IP     string
}

type portRange struct {
	From uint16
	To   uint16
}

type detectRule struct {
	ID      int
	Regexp  string
	Pattern *regexp.Regexp
}

type detectLogKey struct {
	UserID int
	ListID int
}

type blockIPItem struct {
	IP        string
	Timestamp int64
}

func New(ctx context.Context, config *Config) (*App, error) {
	if config == nil {
		return nil, newError("SSPanel ERROR: config is required").AtError()
	}
	nodeIDs, err := normalizeNodeIDs(config.GetNodeIds())
	if err != nil {
		return nil, err
	}
	nodeConnOverrides, err := parseNodeConnectionOverrides(os.Getenv("MAX_CONNECTIONS_BY_NODE"), nodeIDs)
	if err != nil {
		return nil, newError("SSPanel ERROR: invalid MAX_CONNECTIONS_BY_NODE").Base(err).AtError()
	}
	appCtx, cancel := context.WithCancel(ctx)
	app := &App{
		ctx:               appCtx,
		cancel:            cancel,
		config:            config,
		done:              make(chan struct{}),
		nodes:             make(map[int]*nodeRuntime, len(nodeIDs)),
		nodeOrder:         make([]int, 0, len(nodeIDs)),
		multiNode:         len(nodeIDs) > 1,
		portOwners:        make(map[int]int),
		unblockedIPs:      make(map[string]int64),
		dbSlowThreshold:   durationFromEnvMilliseconds("DB_SLOW_QUERY_MS", 2000, 0, 60000),
		dbBackoffBase:     durationFromEnvSeconds("DB_BACKOFF_BASE_SEC", 30, 1, 3600),
		dbBackoffMax:      durationFromEnvSeconds("DB_BACKOFF_MAX_SEC", 300, 1, 86400),
		dbConnMaxLifetime: durationFromEnvSeconds("DB_CONN_MAX_LIFETIME_SEC", 300, 30, 86400),
		dbMaxOpenConns:    integerFromEnv("DB_MAX_OPEN_CONNS", 8, 1, 100),
		dbMaxIdleConns:    integerFromEnv("DB_MAX_IDLE_CONNS", 4, 0, 100),
		multiNodeStagger:  durationFromEnvMilliseconds("MULTI_NODE_STAGGER_MS", 3000, 0, 30000),
		maxUserConns:      integerFromEnv("MAX_CONNECTIONS_PER_USER", 800, 0, 1000000),
		maxNodeConns:      integerFromEnv("MAX_CONNECTIONS_PER_NODE", 2500, 0, maxConfiguredConnectionLimit),
		nodeConnOverrides: nodeConnOverrides,
		maxTotalConns:     int64(integerFromEnv("MAX_CONNECTIONS_TOTAL", 6000, 0, maxConfiguredConnectionLimit)),
	}
	if app.dbBackoffMax < app.dbBackoffBase {
		app.dbBackoffMax = app.dbBackoffBase
	}
	if app.dbMaxIdleConns > app.dbMaxOpenConns {
		logWarning("SSPanel WARNING: DB_MAX_IDLE_CONNS exceeds DB_MAX_OPEN_CONNS; clamping idle connections to "+strconv.Itoa(app.dbMaxOpenConns), nil)
		app.dbMaxIdleConns = app.dbMaxOpenConns
	}
	for _, nodeID := range nodeIDs {
		rt := newNodeRuntime(app, int(nodeID), len(nodeIDs) > 1)
		app.nodes[rt.nodeID] = rt
		app.nodeOrder = append(app.nodeOrder, rt.nodeID)
	}

	if err := core.RequireFeatures(ctx, func(im inbound.Manager, sm featureStats.Manager) {
		app.inboundManager = im
		app.statsManager = sm
	}); err != nil {
		cancel()
		return nil, err
	}

	return app, nil
}

func normalizeNodeIDs(raw []uint32) ([]uint32, error) {
	if len(raw) == 0 {
		return nil, newError("SSPanel ERROR: node_id is required").AtError()
	}
	seen := make(map[uint32]struct{}, len(raw))
	result := make([]uint32, 0, len(raw))
	for _, nodeID := range raw {
		if nodeID == 0 {
			return nil, newError("SSPanel ERROR: node_id must be greater than 0").AtError()
		}
		if _, ok := seen[nodeID]; ok {
			return nil, newError("SSPanel ERROR: duplicate node_id=", nodeID).AtError()
		}
		seen[nodeID] = struct{}{}
		result = append(result, nodeID)
	}
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result, nil
}

func parseNodeConnectionOverrides(raw string, nodeIDs []uint32) (map[int]int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	configured := make(map[int]struct{}, len(nodeIDs))
	for _, nodeID := range nodeIDs {
		configured[int(nodeID)] = struct{}{}
	}
	result := make(map[int]int)
	for _, rawItem := range strings.Split(raw, ",") {
		item := strings.TrimSpace(rawItem)
		if item == "" {
			continue
		}
		parts := strings.SplitN(item, ":", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("entry %q must use node_id:limit", item)
		}
		nodeID, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil || nodeID <= 0 {
			return nil, fmt.Errorf("entry %q has an invalid node_id", item)
		}
		if _, ok := configured[nodeID]; !ok {
			return nil, fmt.Errorf("entry %q refers to an unconfigured node", item)
		}
		if _, duplicate := result[nodeID]; duplicate {
			return nil, fmt.Errorf("entry %q duplicates node_id %d", item, nodeID)
		}
		limit, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil || limit < 0 || limit > maxConfiguredConnectionLimit {
			return nil, fmt.Errorf("entry %q has an invalid connection limit", item)
		}
		result[nodeID] = limit
	}
	return result, nil
}

func formatNodeConnectionOverrides(overrides map[int]int) string {
	if len(overrides) == 0 {
		return "none"
	}
	nodeIDs := make([]int, 0, len(overrides))
	for nodeID := range overrides {
		nodeIDs = append(nodeIDs, nodeID)
	}
	sort.Ints(nodeIDs)
	parts := make([]string, 0, len(nodeIDs))
	for _, nodeID := range nodeIDs {
		parts = append(parts, strconv.Itoa(nodeID)+":"+strconv.Itoa(overrides[nodeID]))
	}
	return strings.Join(parts, ",")
}

func newNodeRuntime(app *App, nodeID int, multiNode bool) *nodeRuntime {
	maxConnections := app.maxNodeConns
	if override, ok := app.nodeConnOverrides[nodeID]; ok {
		maxConnections = override
	}
	return &nodeRuntime{
		app:            app,
		nodeID:         nodeID,
		inboundTag:     inboundTag(nodeID),
		multiNode:      multiNode,
		users:          make(map[int]panelUser),
		admissionUsers: make(map[int]struct{}),
		retiringUsers:  make(map[int]panelUser),
		retiringIdle:   make(map[int]int),
		aliveIPs:       make(map[int]map[string]struct{}),
		disconnected:   make(map[int]map[string]struct{}),
		forbiddenIPs:   make(map[int]map[string]struct{}),
		forbiddenPort:  make(map[int][]portRange),
		blockedIPs:     make(map[string]int64),
		detectLogs:     make(map[detectLogKey]struct{}),
		lastTraffic:    make(map[int]trafficPair),
		activeConns:    make(map[int]int),
		maxConnections: maxConnections,
	}
}

func (*App) Type() interface{} {
	return (*App)(nil)
}

func (a *App) Start() (startErr error) {
	if err := a.beginStart(); err != nil {
		return err
	}
	loopStarted := false
	defer func() {
		if loopStarted {
			return
		}
		a.loopWG.Done()
		if startErr != nil {
			a.cleanupStartFailure()
		}
	}()

	logInfo("SSPanel INFO: new config")
	logInfo("SSPanel INFO: backend build",
		" backend_version=", backendVersion,
		" source_commit=", backendCommit,
		" v2ray_version=", core.Version(),
		" go_version=", runtime.Version(),
		" db_slow_query_ms=", a.dbSlowThreshold.Milliseconds(),
		" db_backoff_base_sec=", int64(a.dbBackoffBase/time.Second),
		" db_backoff_max_sec=", int64(a.dbBackoffMax/time.Second),
		" db_max_open_connections=", a.dbMaxOpenConns,
		" db_max_idle_connections=", a.dbMaxIdleConns,
		" db_conn_max_lifetime_sec=", int64(a.dbConnMaxLifetime/time.Second),
		" multi_node_stagger_ms=", a.multiNodeStagger.Milliseconds(),
		" max_connections_per_user=", a.maxUserConns,
		" max_connections_per_node=", a.maxNodeConns,
		" max_connections_by_node=", formatNodeConnectionOverrides(a.nodeConnOverrides),
		" max_connections_total=", a.maxTotalConns)
	logInfo("SSPanel INFO: using SSpanel direct MySQL mode")
	logInfo("SSPanel INFO: configured nodes=", a.nodeOrder)
	if a.config.GetUseMySQL() == 0 {
		return newError("SSPanel ERROR: only direct MySQL mode is implemented; set sspanel.usemysql to 1").AtError()
	}
	db, err := sql.Open("mysql", a.mysqlDSN())
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(a.dbMaxOpenConns)
	db.SetMaxIdleConns(a.dbMaxIdleConns)
	db.SetConnMaxLifetime(a.dbConnMaxLifetime)
	if err := db.PingContext(a.ctx); err != nil {
		_ = db.Close()
		return err
	}
	a.db = db
	logInfo("SSPanel INFO: database connected")

	sspanelruntime.SetHook(a)

	if err := a.syncOnce(); err != nil {
		return err
	}

	a.lifecycleAccess.Lock()
	if a.lifecycleState != appLifecycleStarting {
		a.lifecycleAccess.Unlock()
		return newError("SSPanel ERROR: application closed while starting").AtError()
	}
	a.ticker = time.NewTicker(time.Duration(a.config.GetCheckRate()) * time.Second)
	a.lifecycleState = appLifecycleRunning
	a.lifecycleAccess.Unlock()
	loopStarted = true
	go a.loop()
	return nil
}

func (a *App) beginStart() error {
	a.lifecycleAccess.Lock()
	defer a.lifecycleAccess.Unlock()
	if a.lifecycleState != appLifecycleNew {
		return newError("SSPanel ERROR: application cannot be started in its current lifecycle state").AtError()
	}
	a.lifecycleState = appLifecycleStarting
	// The initial database sync and the recurring loop share one in-flight slot.
	// This prevents Close from observing a zero WaitGroup before Start launches
	// the loop.
	a.loopWG.Add(1)
	return nil
}

func (a *App) cleanupStartFailure() {
	if closeErr := a.Close(); closeErr != nil {
		logWarning("SSPanel WARNING: failed to clean up after initial sync failure", closeErr)
	}
}

func (a *App) Close() error {
	a.closeOnce.Do(func() {
		a.lifecycleAccess.Lock()
		a.lifecycleState = appLifecycleClosing
		ticker := a.ticker
		a.lifecycleAccess.Unlock()
		if ticker != nil {
			ticker.Stop()
		}
		if a.cancel != nil {
			a.cancel()
		}
		if a.done != nil {
			close(a.done)
		}
		a.loopWG.Wait()
		if a.inboundManager != nil {
			for _, rt := range a.nodes {
				_ = a.inboundManager.RemoveHandler(context.Background(), rt.inboundTag)
			}
		}
		if a.db != nil {
			a.closeErr = a.db.Close()
		}
		// Keep the hook installed in a fail-closed lifecycle state until all
		// listeners and background work are stopped.
		sspanelruntime.ClearHook(a)
		a.lifecycleAccess.Lock()
		a.lifecycleState = appLifecycleClosed
		a.lifecycleAccess.Unlock()
	})
	return a.closeErr
}

func (a *App) RecordAliveIP(email string, ip string) {
	rt, userID, ok := a.nodeByUserEmail(email)
	if !ok {
		return
	}
	rt.recordAliveIP(userID, ip)
}

func (a *App) RecordConnectionOpen(email string) {
	rt, userID, ok := a.nodeByUserEmail(email)
	if !ok {
		return
	}
	if !a.tryReserveGlobalConnection() {
		return
	}
	if !rt.tryAddActiveConnection(userID, 0) {
		a.releaseGlobalConnection()
	}
}

func (a *App) TryRecordConnectionOpen(email string) string {
	a.lifecycleAccess.RLock()
	defer a.lifecycleAccess.RUnlock()
	if a.lifecycleState == appLifecycleClosing || a.lifecycleState == appLifecycleClosed {
		return "service_closing"
	}
	rt, userID, ok := a.nodeByUserEmail(email)
	if !ok {
		return ""
	}
	if !a.tryReserveGlobalConnection() {
		return "global_connection_limit"
	}
	if reason := rt.tryAddAuthorizedConnection(userID, a.maxUserConns); reason != "" {
		a.releaseGlobalConnection()
		return reason
	}
	return ""
}

// TryAdmitConnection validates an SSPanel connection against one consistent
// user and policy snapshot, then accounts for it before releasing the locks.
// The lock order is lifecycle -> shared policy -> node runtime.
func (a *App) TryAdmitConnection(email string, sourceIP string, address string, port uint16) (string, func()) {
	a.lifecycleAccess.RLock()
	defer a.lifecycleAccess.RUnlock()
	if a.lifecycleState == appLifecycleClosing || a.lifecycleState == appLifecycleClosed {
		return "service_closing", nil
	}
	if a.lifecycleState != appLifecycleRunning {
		return "service_starting", nil
	}
	rt, userID, ok := a.nodeByUserEmail(email)
	if !ok {
		return "user_inactive", nil
	}

	normalizedSource := normalizeRuleToken(sourceIP)
	normalizedAddress := normalizeRuleToken(address)
	target := normalizedAddress + ":" + strconv.Itoa(int(port))

	a.policyAccess.RLock()
	defer a.policyAccess.RUnlock()
	rt.access.Lock()
	defer rt.access.Unlock()

	if _, ok := rt.admissionUsers[userID]; !ok {
		rt.connectionRejected++
		return "user_inactive", nil
	}
	if normalizedSource != "" {
		if _, found := rt.blockedIPs[normalizedSource]; found {
			return "blockedip", nil
		}
		if blocked := rt.disconnected[userID]; blocked != nil {
			if _, found := blocked[normalizedSource]; found {
				return "disconnect_ip", nil
			}
		}
	}
	if blocked := rt.forbiddenIPs[userID]; len(blocked) > 0 {
		if _, found := blocked[normalizedAddress]; found {
			return "forbidden_ip", nil
		}
	}
	for _, item := range rt.forbiddenPort[userID] {
		if item.From <= port && port <= item.To {
			return "forbidden_port", nil
		}
	}
	if matchedRuleID := a.matchDetectRuleLocked(normalizedAddress, target); matchedRuleID != 0 {
		rt.queueDetectLogLocked(userID, matchedRuleID)
		return "blockedrule", nil
	}
	if reason := rt.connectionLimitReasonLocked(userID, a.maxUserConns); reason != "" {
		return reason, nil
	}
	if !a.tryReserveGlobalConnection() {
		return "global_connection_limit", nil
	}
	rt.addActiveConnectionLocked(userID)
	var releaseOnce sync.Once
	return "", func() {
		releaseOnce.Do(func() {
			if rt.removeActiveConnection(userID) {
				a.releaseGlobalConnection()
			}
		})
	}
}

func (a *App) RecordConnectionClose(email string) {
	rt, userID, ok := a.nodeByUserEmail(email)
	if !ok {
		return
	}
	if rt.removeActiveConnection(userID) {
		a.releaseGlobalConnection()
	}
}

func (a *App) tryReserveGlobalConnection() bool {
	for {
		current := atomic.LoadInt64(&a.activeTotalConns)
		if a.maxTotalConns > 0 && current >= a.maxTotalConns {
			atomic.AddUint64(&a.globalRejected, 1)
			return false
		}
		if atomic.CompareAndSwapInt64(&a.activeTotalConns, current, current+1) {
			updateAtomicPeak(&a.peakTotalConns, current+1)
			return true
		}
	}
}

func (a *App) releaseGlobalConnection() {
	for {
		current := atomic.LoadInt64(&a.activeTotalConns)
		if current <= 0 {
			return
		}
		if atomic.CompareAndSwapInt64(&a.activeTotalConns, current, current-1) {
			return
		}
	}
}

func (rt *nodeRuntime) tryAddActiveConnection(userID int, limit int) bool {
	rt.access.Lock()
	defer rt.access.Unlock()
	if rt.connectionLimitReasonLocked(userID, limit) != "" {
		return false
	}
	rt.addActiveConnectionLocked(userID)
	return true
}

func (rt *nodeRuntime) tryAddAuthorizedConnection(userID int, limit int) string {
	rt.access.Lock()
	defer rt.access.Unlock()
	if _, ok := rt.admissionUsers[userID]; !ok {
		rt.connectionRejected++
		return "user_inactive"
	}
	if reason := rt.connectionLimitReasonLocked(userID, limit); reason != "" {
		return reason
	}
	rt.addActiveConnectionLocked(userID)
	return ""
}

func (rt *nodeRuntime) connectionLimitReasonLocked(userID int, userLimit int) string {
	if userLimit > 0 && rt.activeConns[userID] >= userLimit {
		rt.connectionRejected++
		return "connection_limit"
	}
	if rt.maxConnections > 0 && rt.activeTotal >= rt.maxConnections {
		rt.nodeRejected++
		return "node_connection_limit"
	}
	return ""
}

func (rt *nodeRuntime) addActiveConnectionLocked(userID int) {
	if rt.activeConns == nil {
		rt.activeConns = make(map[int]int)
	}
	rt.activeConns[userID]++
	rt.activeTotal++
	if rt.activeTotal > rt.activePeak {
		rt.activePeak = rt.activeTotal
	}
}

func (rt *nodeRuntime) removeActiveConnection(userID int) bool {
	rt.access.Lock()
	count := rt.activeConns[userID]
	if count > 1 {
		rt.activeConns[userID] = count - 1
	} else if count == 1 {
		delete(rt.activeConns, userID)
	}
	if count > 0 && rt.activeTotal > 0 {
		rt.activeTotal--
	}
	rt.access.Unlock()
	return count > 0
}

func updateAtomicPeak(peak *int64, current int64) {
	for {
		observed := atomic.LoadInt64(peak)
		if current <= observed || atomic.CompareAndSwapInt64(peak, observed, current) {
			return
		}
	}
}

func (rt *nodeRuntime) recordAliveIP(userID int, ip string) {
	rt.access.RLock()
	if ips := rt.aliveIPs[userID]; ips != nil {
		if _, found := ips[ip]; found {
			rt.access.RUnlock()
			return
		}
	}
	rt.access.RUnlock()

	rt.access.Lock()
	defer rt.access.Unlock()
	if rt.aliveIPs == nil {
		rt.aliveIPs = make(map[int]map[string]struct{})
	}
	if _, ok := rt.aliveIPs[userID]; !ok {
		rt.aliveIPs[userID] = make(map[string]struct{})
	}
	if _, found := rt.aliveIPs[userID][ip]; found {
		return
	}
	if len(rt.aliveIPs[userID]) >= aliveIPPerUserMax || rt.aliveIPRecords >= aliveIPNodeMax {
		return
	}
	rt.aliveIPs[userID][ip] = struct{}{}
	rt.aliveIPRecords++
}

func (a *App) ShouldReject(email string, ip string) bool {
	return a.RejectSourceIP(email, ip) != ""
}

func (a *App) RejectSourceIP(email string, ip string) string {
	rt, userID, ok := a.nodeByUserEmail(email)
	if !ok {
		return ""
	}
	return rt.rejectSourceIP(userID, ip)
}

func (rt *nodeRuntime) rejectSourceIP(userID int, ip string) string {
	rt.access.RLock()
	defer rt.access.RUnlock()
	if _, found := rt.blockedIPs[normalizeRuleToken(ip)]; found {
		return "blockedip"
	}
	blocked := rt.disconnected[userID]
	if blocked == nil {
		return ""
	}
	if _, found := blocked[normalizeRuleToken(ip)]; found {
		return "disconnect_ip"
	}
	return ""
}

func (a *App) RejectDestination(email string, address string, port uint16) string {
	rt, userID, ok := a.nodeByUserEmail(email)
	if !ok {
		return ""
	}
	return rt.rejectDestination(userID, address, port)
}

func (rt *nodeRuntime) rejectDestination(userID int, address string, port uint16) string {
	normalizedAddress := normalizeRuleToken(address)
	rt.access.RLock()
	if blocked := rt.forbiddenIPs[userID]; len(blocked) > 0 {
		if _, found := blocked[normalizedAddress]; found {
			rt.access.RUnlock()
			return "forbidden_ip"
		}
	}
	for _, item := range rt.forbiddenPort[userID] {
		if item.From <= port && port <= item.To {
			rt.access.RUnlock()
			return "forbidden_port"
		}
	}
	rt.access.RUnlock()
	target := normalizedAddress + ":" + strconv.Itoa(int(port))
	matchedRuleID := rt.app.matchDetectRule(normalizedAddress, target)
	if matchedRuleID != 0 {
		rt.access.Lock()
		rt.queueDetectLogLocked(userID, matchedRuleID)
		rt.access.Unlock()
		return "blockedrule"
	}
	return ""
}

func (a *App) matchDetectRule(address string, target string) int {
	a.policyAccess.RLock()
	defer a.policyAccess.RUnlock()
	return a.matchDetectRuleLocked(address, target)
}

func (a *App) matchDetectRuleLocked(address string, target string) int {
	for _, rule := range a.detectRules {
		if rule.Pattern == nil {
			continue
		}
		if rule.Pattern.MatchString(address) || rule.Pattern.MatchString(target) {
			return rule.ID
		}
	}
	return 0
}

func (rt *nodeRuntime) queueDetectLogLocked(userID int, listID int) {
	if rt.detectLogs == nil {
		rt.detectLogs = make(map[detectLogKey]struct{})
	}
	if len(rt.detectLogs) >= detectLogMaxPending {
		return
	}
	rt.detectLogs[detectLogKey{UserID: userID, ListID: listID}] = struct{}{}
}

func (a *App) nodeByUserEmail(email string) (*nodeRuntime, int, bool) {
	nodeID, userID, hasNode, ok := userRefFromEmail(email)
	if !ok {
		return nil, 0, false
	}
	if hasNode {
		rt := a.nodes[nodeID]
		return rt, userID, rt != nil
	}
	if len(a.nodeOrder) != 1 {
		return nil, 0, false
	}
	rt := a.nodes[a.nodeOrder[0]]
	return rt, userID, rt != nil
}

func (a *App) mysqlDSN() string {
	cfg := a.config.GetMySQL()
	return (&mysql.Config{
		User:                 cfg.GetUser(),
		Passwd:               cfg.GetPassword(),
		Net:                  "tcp",
		Addr:                 fmt.Sprintf("%s:%d", cfg.GetHost(), cfg.GetPort()),
		DBName:               cfg.GetDBName(),
		Params:               map[string]string{"charset": "utf8mb4"},
		Loc:                  time.Local,
		ParseTime:            true,
		Timeout:              10 * time.Second,
		ReadTimeout:          15 * time.Second,
		WriteTimeout:         15 * time.Second,
		AllowNativePasswords: true,
	}).FormatDSN()
}

func (a *App) claimPort(nodeID int, port int) error {
	a.portAccess.Lock()
	defer a.portAccess.Unlock()
	if owner, ok := a.portOwners[port]; ok && owner != nodeID {
		return newError("SSPanel ERROR: duplicate node port=", port, " owner_node_id=", owner, " conflict_node_id=", nodeID).AtError()
	}
	for ownedPort, owner := range a.portOwners {
		if owner == nodeID && ownedPort != port {
			delete(a.portOwners, ownedPort)
		}
	}
	a.portOwners[port] = nodeID
	return nil
}

func (a *App) releasePort(nodeID int) {
	a.portAccess.Lock()
	for port, owner := range a.portOwners {
		if owner == nodeID {
			delete(a.portOwners, port)
		}
	}
	a.portAccess.Unlock()
}

func (a *App) loop() {
	defer a.loopWG.Done()
	for {
		select {
		case <-a.ticker.C:
			if err := a.syncOnce(); err != nil {
				logWarning("SSPanel WARNING: sync failed", err)
			}
		case <-a.done:
			return
		}
	}
}

func (a *App) syncOnce() error {
	defer a.logMemoryDiagnostics(time.Now())

	now := time.Now()
	if a.hasEligibleNode(now) {
		if err := a.syncUnblockIPs(now); err != nil {
			logWarning("SSPanel WARNING: failed to sync unblock ips", err)
		}
		if err := a.syncDetectRules(); err != nil {
			logWarning("SSPanel WARNING: failed to sync detect rules", err)
		}
	}

	var firstErr error
	successCount := 0
	eligibleIndex := 0
	for _, nodeID := range a.nodeOrder {
		rt := a.nodes[nodeID]
		if rt == nil {
			continue
		}
		now := time.Now()
		if !rt.nextDBRetry.IsZero() && now.Before(rt.nextDBRetry) {
			if rt.inboundSignature != "" {
				successCount++
			}
			continue
		}
		if a.initialSyncDone && a.multiNode && eligibleIndex > 0 && a.multiNodeStagger > 0 {
			if !a.waitForSyncStagger(a.multiNodeStagger) {
				return nil
			}
		}
		eligibleIndex++
		if err := rt.syncOnce(); err != nil {
			logWarning("SSPanel WARNING: sync failed, node_id="+strconv.Itoa(nodeID), err)
			if isDatabaseFailure(err) {
				delay := rt.markDatabaseFailure(time.Now(), a.dbBackoffBase, a.dbBackoffMax)
				logWarning("SSPanel WARNING: database backoff active, node_id="+strconv.Itoa(nodeID)+" failures="+strconv.Itoa(rt.dbFailureCount)+" retry_in="+delay.String(), err)
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		rt.clearDatabaseFailure()
		if rt.inboundSignature != "" {
			successCount++
		}
	}
	a.initialSyncDone = true
	if a.multiNode && successCount > 0 {
		return nil
	}
	if successCount == 0 {
		if firstErr != nil {
			return firstErr
		}
		return newError("SSPanel ERROR: no active inbound after sync").AtError()
	}
	return firstErr
}

func (a *App) hasEligibleNode(now time.Time) bool {
	for _, nodeID := range a.nodeOrder {
		rt := a.nodes[nodeID]
		if rt != nil && (rt.nextDBRetry.IsZero() || !now.Before(rt.nextDBRetry)) {
			return true
		}
	}
	return false
}

func (a *App) waitForSyncStagger(delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-a.done:
		return false
	}
}

func (rt *nodeRuntime) markDatabaseFailure(now time.Time, base time.Duration, maximum time.Duration) time.Duration {
	rt.dbFailureCount++
	delay := base
	for attempt := 1; attempt < rt.dbFailureCount && delay < maximum; attempt++ {
		if delay > maximum/2 {
			delay = maximum
			break
		}
		delay *= 2
	}
	if delay > maximum {
		delay = maximum
	}
	rt.nextDBRetry = now.Add(delay)
	return delay
}

func (rt *nodeRuntime) clearDatabaseFailure() {
	rt.dbFailureCount = 0
	rt.nextDBRetry = time.Time{}
}

func (rt *nodeRuntime) syncOnce() error {
	a := rt.app
	now := time.Now()
	node, err := a.loadNode(rt.nodeID)
	if err != nil {
		if errors.Is(err, errNodeNotFound) || errors.Is(err, errNodeBandwidthLimitReached) {
			if removeErr := rt.disableInbound(err.Error()); removeErr != nil {
				return removeErr
			}
			logWarning("SSPanel WARNING: node unavailable; inbound disabled, node_id="+strconv.Itoa(rt.nodeID), err)
			return nil
		}
		return err
	}
	if err := a.uploadNodeHeartbeat(node.ID, now); err != nil {
		return err
	}
	settings, err := parseVMessNodeServer(node.Server)
	if err != nil {
		if removeErr := rt.disableInbound(err.Error()); removeErr != nil {
			return removeErr
		}
		logWarning("SSPanel WARNING: invalid node server config; inbound disabled, node_id="+strconv.Itoa(rt.nodeID), err)
		return nil
	}
	if err := a.claimPort(rt.nodeID, settings.Port); err != nil {
		if removeErr := rt.disableInbound(err.Error()); removeErr != nil {
			return removeErr
		}
		logWarning("SSPanel WARNING: inbound port conflict; node disabled, node_id="+strconv.Itoa(rt.nodeID), err)
		return nil
	}
	snapshot, err := rt.loadUsersCached(node)
	if err != nil {
		return err
	}
	if err := rt.syncBlockIPs(now); err != nil {
		logWarning("SSPanel WARNING: failed to sync block ips, node_id="+strconv.Itoa(rt.nodeID), err)
	}
	inboundUpdated, err := rt.applyUserSnapshot(settings, snapshot)
	if err != nil {
		a.releasePort(rt.nodeID)
		if rt.inboundSignature != "" && rt.inboundSettings.Port > 0 {
			_ = a.claimPort(rt.nodeID, rt.inboundSettings.Port)
		}
		return err
	}
	users := snapshot.users
	trafficUsers := rt.trafficUsers(users)

	onlineUsers := rt.aliveUserCount()
	trafficReported := false
	trafficStats := trafficReportStats{}
	aliveReported := false
	aliveRecords := 0
	nodeReported := false
	onlineReported := false
	statsCountersUnregistered := 0

	if reportDue(rt.lastTrafficReport, a.config.GetTrafficReportInterval(), now) {
		trafficReported = true
		activeTraffic, stats, err := rt.collectTraffic(node, trafficUsers)
		if err != nil {
			markReportFailure(&rt.lastTrafficReport, a.config.GetTrafficReportInterval(), now)
			logWarning("SSPanel WARNING: failed to upload traffic, node_id="+strconv.Itoa(rt.nodeID), err)
		} else {
			markReportSuccess(&rt.lastTrafficReport, now)
			trafficStats = stats
			statsCountersUnregistered = rt.pruneRetiringUsers(activeTraffic)
		}
	}
	if reportDue(rt.lastOnlineReport, a.config.GetOnlineReportInterval(), now) {
		onlineReported = true
		if err := a.uploadOnlineLog(node.ID, onlineUsers); err != nil {
			markReportFailure(&rt.lastOnlineReport, a.config.GetOnlineReportInterval(), now)
			logWarning("SSPanel WARNING: failed to upload online log, node_id="+strconv.Itoa(rt.nodeID), err)
		} else {
			markReportSuccess(&rt.lastOnlineReport, now)
		}
	}
	if reportDue(rt.lastNodeReport, a.config.GetNodeReportInterval(), now) {
		nodeReported = true
		if err := a.uploadNodeInfo(node.ID, onlineUsers); err != nil {
			markReportFailure(&rt.lastNodeReport, a.config.GetNodeReportInterval(), now)
			logWarning("SSPanel WARNING: failed to upload node info, node_id="+strconv.Itoa(rt.nodeID), err)
		} else {
			markReportSuccess(&rt.lastNodeReport, now)
		}
	}
	if reportDue(rt.lastAliveIPReport, a.config.GetAliveIPReportInterval(), now) {
		aliveReported = true
		alive := rt.drainAliveIP()
		records, err := rt.uploadAliveIP(alive)
		if err != nil {
			markReportFailure(&rt.lastAliveIPReport, a.config.GetAliveIPReportInterval(), now)
			rt.restoreAliveIP(alive)
			logWarning("SSPanel WARNING: failed to upload alive ip, node_id="+strconv.Itoa(rt.nodeID), err)
		} else {
			markReportSuccess(&rt.lastAliveIPReport, now)
			aliveRecords = records
		}
	}
	if err := rt.uploadDetectLogs(); err != nil {
		logWarning("SSPanel WARNING: failed to upload detect logs, node_id="+strconv.Itoa(rt.nodeID), err)
	}

	logInfo("SSPanel INFO: sync completed, node_id=", rt.nodeID, " allowed_users=", len(users), " users_reloaded=", snapshot.changed, " online_users=", onlineUsers, " inbound_updated=", inboundUpdated, " traffic_reported=", trafficReported, " traffic_users=", trafficStats.Users, " raw_upload=", trafficStats.RawU, " raw_download=", trafficStats.RawD, " node_bandwidth_delta=", trafficStats.NodeBandwidthDelta, " stats_counters_unregistered=", statsCountersUnregistered, " alive_reported=", aliveReported, " alive_records=", aliveRecords, " node_reported=", nodeReported, " online_reported=", onlineReported)
	return nil
}

func (a *App) loadNode(nodeID int) (panelNode, error) {
	defer a.observeDBOperation("load_node", nodeID, time.Now())
	var node panelNode
	var nodeSpeedLimit sql.NullString
	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()
	row := a.db.QueryRowContext(ctx, `
SELECT id, server, node_group, node_class, node_speedlimit, traffic_rate, node_bandwidth, node_bandwidth_limit
FROM ss_node
WHERE id = ?`, nodeID)
	err := row.Scan(&node.ID, &node.Server, &node.NodeGroup, &node.NodeClass, &nodeSpeedLimit, &node.TrafficRate, &node.NodeBandwidth, &node.NodeBandwidthLimit)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return node, errNodeNotFound
		}
		return node, err
	}
	node.NodeSpeedLimit, err = parseDecimalInt(nodeSpeedLimit)
	if err != nil {
		return node, newError("SSPanel ERROR: invalid node_speedlimit").Base(err).AtError()
	}
	if node.NodeBandwidthLimit != 0 && node.NodeBandwidth >= node.NodeBandwidthLimit {
		return node, fmt.Errorf("%w: bandwidth=%d limit=%d", errNodeBandwidthLimitReached, node.NodeBandwidth, node.NodeBandwidthLimit)
	}
	return node, nil
}

func (a *App) loadUsers(node panelNode) ([]panelUser, error) {
	defer a.observeDBOperation("load_users", node.ID, time.Now())
	query := "SELECT id, passwd, COALESCE(disconnect_ip, ''), COALESCE(forbidden_ip, ''), COALESCE(forbidden_port, '')\n" +
		"FROM `user`\n" +
		"WHERE ((class >= ? AND node_group = ?) OR is_admin = 1)\n" +
		"  AND enable = 1\n" +
		"  AND expire_in > NOW()\n" +
		"  AND transfer_enable > u + d"
	args := []interface{}{node.NodeClass, node.NodeGroup}
	if node.NodeGroup == 0 {
		query = "SELECT id, passwd, COALESCE(disconnect_ip, ''), COALESCE(forbidden_ip, ''), COALESCE(forbidden_port, '')\n" +
			"FROM `user`\n" +
			"WHERE (class >= ? OR is_admin = 1)\n" +
			"  AND enable = 1\n" +
			"  AND expire_in > NOW()\n" +
			"  AND transfer_enable > u + d"
		args = []interface{}{node.NodeClass}
	}

	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	users := make([]panelUser, 0, 256)
	for rows.Next() {
		var user panelUser
		if err := rows.Scan(&user.ID, &user.Passwd, &user.DisconnectIP, &user.ForbiddenIP, &user.ForbiddenPort); err != nil {
			return nil, err
		}
		user.prepareRuntimeFields(node.ID, a.multiNode)
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(users, func(i, j int) bool { return users[i].ID < users[j].ID })
	return users, nil
}

func (rt *nodeRuntime) loadUsersCached(node panelNode) (userSnapshot, error) {
	signature, err := rt.app.loadUserListSignature(node)
	if err != nil {
		return userSnapshot{}, err
	}
	if rt.cachedUsers != nil && signature == rt.userListSignature {
		return userSnapshot{users: rt.cachedUsers, signature: signature}, nil
	}
	users, err := rt.app.loadUsers(node)
	if err != nil {
		return userSnapshot{}, err
	}
	return userSnapshot{users: users, signature: signature, changed: true}, nil
}

func (rt *nodeRuntime) publishUserSnapshot(snapshot userSnapshot) {
	if !snapshot.changed {
		rt.resumeAdmission()
		return
	}
	rt.storeUsers(snapshot.users)
	rt.cachedUsers = snapshot.users
	rt.userListSignature = snapshot.signature
	rt.compactCachedUsers()
}

func (rt *nodeRuntime) applyUserSnapshot(settings vmessNodeSettings, snapshot userSnapshot) (bool, error) {
	if snapshot.changed {
		// Deny new physical and logical sessions while the validator and policy
		// snapshot are being changed. On failure this remains fail-closed; the
		// next sync retries the still-pending database snapshot.
		rt.suspendAdmission()
	}
	updated, err := rt.ensureInbound(settings, snapshot.users, snapshot.changed)
	if err != nil {
		return false, err
	}
	rt.publishUserSnapshot(snapshot)
	return updated, nil
}

func (rt *nodeRuntime) suspendAdmission() {
	rt.access.Lock()
	rt.admissionUsers = make(map[int]struct{})
	rt.admissionPaused = true
	rt.access.Unlock()
}

func (rt *nodeRuntime) resumeAdmission() {
	rt.access.Lock()
	if !rt.admissionPaused {
		rt.access.Unlock()
		return
	}
	admissionUsers := make(map[int]struct{}, len(rt.users))
	for userID := range rt.users {
		admissionUsers[userID] = struct{}{}
	}
	rt.admissionUsers = admissionUsers
	rt.admissionPaused = false
	rt.access.Unlock()
}

func (a *App) loadUserListSignature(node panelNode) (string, error) {
	defer a.observeDBOperation("load_user_signature", node.ID, time.Now())
	query := "SELECT CAST(COUNT(*) AS CHAR), CAST(COALESCE(SUM(id), 0) AS CHAR), CAST(COALESCE(SUM(CRC32(CONCAT_WS('#', id, passwd, COALESCE(disconnect_ip, ''), COALESCE(forbidden_ip, ''), COALESCE(forbidden_port, '')))), 0) AS CHAR)\n" +
		"FROM `user`\n" +
		"WHERE ((class >= ? AND node_group = ?) OR is_admin = 1)\n" +
		"  AND enable = 1\n" +
		"  AND expire_in > NOW()\n" +
		"  AND transfer_enable > u + d"
	args := []interface{}{node.NodeClass, node.NodeGroup}
	if node.NodeGroup == 0 {
		query = "SELECT CAST(COUNT(*) AS CHAR), CAST(COALESCE(SUM(id), 0) AS CHAR), CAST(COALESCE(SUM(CRC32(CONCAT_WS('#', id, passwd, COALESCE(disconnect_ip, ''), COALESCE(forbidden_ip, ''), COALESCE(forbidden_port, '')))), 0) AS CHAR)\n" +
			"FROM `user`\n" +
			"WHERE (class >= ? OR is_admin = 1)\n" +
			"  AND enable = 1\n" +
			"  AND expire_in > NOW()\n" +
			"  AND transfer_enable > u + d"
		args = []interface{}{node.NodeClass}
	}
	var count, idSum, crcSum string
	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()
	if err := a.db.QueryRowContext(ctx, query, args...).Scan(&count, &idSum, &crcSum); err != nil {
		return "", err
	}
	return strconv.Itoa(node.NodeClass) + ":" + strconv.Itoa(node.NodeGroup) + ":" + count + ":" + idSum + ":" + crcSum, nil
}

func (rt *nodeRuntime) ensureInbound(settings vmessNodeSettings, users []panelUser, usersReloaded bool) (bool, error) {
	signature := inboundFingerprint(settings, users)
	if signature == rt.inboundSignature {
		return false, nil
	}

	if rt.inboundSignature != "" && sameInboundSettings(settings, rt.inboundSettings) {
		added, removed, changed, err := rt.updateInboundUsers(settings, users)
		if err == nil {
			rt.inboundUsers = cloneInboundUsers(users)
			rt.inboundSignature = signature
			rt.inboundUserUpdates++
			rt.inboundUsersAdded += int64(added)
			rt.inboundUsersRemoved += int64(removed)
			rt.inboundUsersChanged += int64(changed)
			logInfo("SSPanel INFO: inbound users updated, node_id=", rt.nodeID, " added=", added, " removed=", removed, " changed=", changed, " users=", len(users))
			return true, nil
		}
		logWarning("SSPanel WARNING: incremental inbound user update failed; rebuilding inbound, node_id="+strconv.Itoa(rt.nodeID), err)
	}

	reason := "initial"
	if rt.inboundSignature != "" {
		if sameInboundSettings(settings, rt.inboundSettings) {
			reason = "incremental_update_fallback"
		} else {
			reason = "settings_changed"
		}
	}
	if err := rt.replaceInbound(settings, users, reason); err != nil {
		return false, err
	}
	rt.inboundSignature = signature
	return true, nil
}

func (rt *nodeRuntime) replaceInbound(settings vmessNodeSettings, users []panelUser, reason string) error {
	handler, err := rt.newInboundHandler(settings, users)
	if err != nil {
		return err
	}
	oldSettings := rt.inboundSettings
	oldUsers := rt.inboundUsers
	hadOld := rt.inboundSignature != ""

	_ = rt.app.inboundManager.RemoveHandler(context.Background(), rt.inboundTag)
	if err := rt.app.inboundManager.AddHandler(context.Background(), handler); err != nil {
		if hadOld {
			if restoreErr := rt.restoreInbound(oldSettings, oldUsers); restoreErr != nil {
				logWarning("SSPanel WARNING: failed to restore previous inbound after replace failure, node_id="+strconv.Itoa(rt.nodeID), restoreErr)
			}
		}
		return err
	}
	rt.inboundSettings = settings
	rt.inboundHandler = handler
	rt.inboundUsers = cloneInboundUsers(users)
	rt.inboundRebuilds++
	debug.FreeOSMemory()
	logInfo("SSPanel INFO: inbound rebuilt, node_id=", rt.nodeID, " reason=", reason, " listen=0.0.0.0:", settings.Port, " users=", len(users), " rebuilds=", rt.inboundRebuilds)
	return nil
}

func (rt *nodeRuntime) newInboundHandler(settings vmessNodeSettings, users []panelUser) (inbound.Handler, error) {
	port, err := v2net.PortFromInt(uint32(settings.Port))
	if err != nil {
		return nil, err
	}

	vmessUsers := make([]*protocol.User, 0, len(users))
	for _, user := range users {
		account := &vmess.Account{
			Id:      user.VmessUUID,
			AlterId: settings.AlterID,
			SecuritySettings: &protocol.SecurityConfig{
				Type: protocol.SecurityType_AUTO,
			},
		}
		vmessUsers = append(vmessUsers, &protocol.User{
			Level:   0,
			Email:   user.VmessEmail,
			Account: serial.ToTypedMessage(account),
		})
	}

	stream := &internet.StreamConfig{Protocol: internet.TransportProtocol_TCP}
	receiver := &proxyman.ReceiverConfig{
		Listen:         v2net.NewIPOrDomain(v2net.AnyIP),
		PortRange:      v2net.SinglePortRange(port),
		StreamSettings: stream,
	}
	inboundConfig := &core.InboundHandlerConfig{
		Tag:              rt.inboundTag,
		ReceiverSettings: serial.ToTypedMessage(receiver),
		ProxySettings: serial.ToTypedMessage(&vmessInbound.Config{
			User: vmessUsers,
			Default: &vmessInbound.DefaultConfig{
				AlterId: settings.AlterID,
				Level:   0,
			},
		}),
	}
	handlerContext := sspanelruntime.ContextWithHook(rt.app.ctx, rt.app)
	return proxymanInbound.NewHandler(handlerContext, inboundConfig)
}

func (rt *nodeRuntime) updateInboundUsers(settings vmessNodeSettings, users []panelUser) (int, int, int, error) {
	if rt.inboundHandler == nil {
		return 0, 0, 0, newError("missing existing inbound handler").AtError()
	}
	getInbound, ok := rt.inboundHandler.(coreProxy.GetInbound)
	if !ok {
		return 0, 0, 0, newError("existing inbound handler does not expose proxy inbound").AtError()
	}
	userManager, ok := getInbound.GetInbound().(coreProxy.UserManager)
	if !ok {
		return 0, 0, 0, newError("existing VMess inbound does not support user management").AtError()
	}

	oldUsers := make(map[string]panelUser, len(rt.inboundUsers))
	for _, user := range rt.inboundUsers {
		oldUsers[user.VmessEmail] = user
	}
	newUsers := make(map[string]panelUser, len(users))
	for _, user := range users {
		newUsers[user.VmessEmail] = user
	}

	type userChange struct {
		oldUser panelUser
		newUser panelUser
	}
	removedUsers := make([]panelUser, 0)
	addedUsers := make([]panelUser, 0)
	changedUsers := make([]userChange, 0)

	for email, oldUser := range oldUsers {
		newUser, ok := newUsers[email]
		if !ok {
			removedUsers = append(removedUsers, oldUser)
			continue
		}
		if oldUser.VmessUUID != newUser.VmessUUID {
			changedUsers = append(changedUsers, userChange{oldUser: oldUser, newUser: newUser})
		}
	}
	for email, newUser := range newUsers {
		if _, ok := oldUsers[email]; !ok {
			addedUsers = append(addedUsers, newUser)
		}
	}

	ctx := context.Background()
	for _, user := range removedUsers {
		if err := userManager.RemoveUser(ctx, user.VmessEmail); err != nil {
			return 0, 0, 0, err
		}
	}
	for _, change := range changedUsers {
		if err := userManager.RemoveUser(ctx, change.oldUser.VmessEmail); err != nil {
			return 0, 0, 0, err
		}
	}
	for _, user := range addedUsers {
		memoryUser, err := vmessMemoryUser(settings, user)
		if err != nil {
			return 0, 0, 0, err
		}
		if err := userManager.AddUser(ctx, memoryUser); err != nil {
			return 0, 0, 0, err
		}
	}
	for _, change := range changedUsers {
		memoryUser, err := vmessMemoryUser(settings, change.newUser)
		if err != nil {
			return 0, 0, 0, err
		}
		if err := userManager.AddUser(ctx, memoryUser); err != nil {
			return 0, 0, 0, err
		}
	}

	return len(addedUsers), len(removedUsers), len(changedUsers), nil
}

func vmessMemoryUser(settings vmessNodeSettings, user panelUser) (*protocol.MemoryUser, error) {
	account := &vmess.Account{
		Id:      user.VmessUUID,
		AlterId: settings.AlterID,
		SecuritySettings: &protocol.SecurityConfig{
			Type: protocol.SecurityType_AUTO,
		},
	}
	return (&protocol.User{
		Level:   0,
		Email:   user.VmessEmail,
		Account: serial.ToTypedMessage(account),
	}).ToMemoryUser()
}

func cloneInboundUsers(users []panelUser) []panelUser {
	if len(users) == 0 {
		return nil
	}
	cloned := make([]panelUser, 0, len(users))
	for _, user := range users {
		cloned = append(cloned, panelUser{
			VmessEmail: user.VmessEmail,
			VmessUUID:  user.VmessUUID,
		})
	}
	return cloned
}

func (rt *nodeRuntime) restoreInbound(settings vmessNodeSettings, users []panelUser) error {
	handler, err := rt.newInboundHandler(settings, users)
	if err != nil {
		return err
	}
	if err := rt.app.inboundManager.AddHandler(context.Background(), handler); err != nil {
		return err
	}
	rt.inboundSettings = settings
	rt.inboundHandler = handler
	rt.inboundUsers = cloneInboundUsers(users)
	logInfo("SSPanel INFO: previous inbound restored, node_id=", rt.nodeID, " listen=0.0.0.0:", settings.Port, " users=", len(users))
	return nil
}

func (rt *nodeRuntime) disableInbound(reason string) error {
	if rt.app.inboundManager != nil {
		_ = rt.app.inboundManager.RemoveHandler(context.Background(), rt.inboundTag)
	}
	rt.app.releasePort(rt.nodeID)
	rt.inboundSignature = ""
	rt.inboundSettings = vmessNodeSettings{}
	rt.inboundHandler = nil
	rt.inboundUsers = nil
	rt.cachedUsers = nil
	rt.userListSignature = ""
	rt.access.Lock()
	rt.users = make(map[int]panelUser)
	rt.admissionUsers = make(map[int]struct{})
	rt.admissionPaused = false
	rt.retiringUsers = make(map[int]panelUser)
	rt.retiringIdle = make(map[int]int)
	rt.disconnected = make(map[int]map[string]struct{})
	rt.forbiddenIPs = make(map[int]map[string]struct{})
	rt.forbiddenPort = make(map[int][]portRange)
	rt.access.Unlock()
	logInfo("SSPanel INFO: inbound disabled, node_id=", rt.nodeID, " reason=", reason)
	return nil
}

func (rt *nodeRuntime) collectTraffic(node panelNode, users []panelUser) (map[int]struct{}, trafficReportStats, error) {
	defer rt.app.observeDBOperation("report_traffic", rt.nodeID, time.Now())
	a := rt.app
	if a.statsManager == nil {
		return nil, trafficReportStats{}, nil
	}
	now := time.Now().Unix()
	totalU := int64(0)
	totalD := int64(0)
	updated := make(map[int]trafficPair, len(users))
	deltas := make([]trafficDelta, 0, 128)
	var activeTraffic map[int]struct{}
	trackRetiringTraffic := len(rt.retiringUsers) > 0

	for _, user := range users {
		current := trafficPair{
			Uplink:   counterValue(a.statsManager, user.UplinkCounterName),
			Downlink: counterValue(a.statsManager, user.DownlinkCounterName),
		}
		last := rt.lastTraffic[user.ID]
		deltaU := current.Uplink - last.Uplink
		deltaD := current.Downlink - last.Downlink
		if deltaU < 0 || deltaD < 0 {
			deltaU = 0
			deltaD = 0
		}
		updated[user.ID] = current
		if deltaU == 0 && deltaD == 0 {
			continue
		}
		if trackRetiringTraffic {
			if activeTraffic == nil {
				activeTraffic = make(map[int]struct{})
			}
			activeTraffic[user.ID] = struct{}{}
		}
		ratedU := int64(math.Round(float64(deltaU) * node.TrafficRate))
		ratedD := int64(math.Round(float64(deltaD) * node.TrafficRate))
		deltas = append(deltas, trafficDelta{
			UserID: user.ID,
			U:      deltaU,
			D:      deltaD,
			RatedU: ratedU,
			RatedD: ratedD,
			Rate:   node.TrafficRate,
		})
		totalU += deltaU
		totalD += deltaD
	}

	if len(deltas) == 0 {
		for userID, traffic := range updated {
			rt.lastTraffic[userID] = traffic
		}
		return activeTraffic, trafficReportStats{}, nil
	}

	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, trafficReportStats{}, err
	}
	defer tx.Rollback()

	for start := 0; start < len(deltas); start += reportBatchSize {
		end := start + reportBatchSize
		if end > len(deltas) {
			end = len(deltas)
		}
		chunk := deltas[start:end]
		if err := updateUserTrafficBatch(ctx, tx, now, chunk); err != nil {
			return nil, trafficReportStats{}, err
		}
		if err := insertTrafficLogBatch(ctx, tx, node.ID, now, chunk); err != nil {
			return nil, trafficReportStats{}, err
		}
	}

	if totalU+totalD > 0 {
		if _, err := tx.ExecContext(ctx, "UPDATE ss_node SET node_bandwidth = node_bandwidth + ?, node_heartbeat = ? WHERE id = ?", totalU+totalD, now, node.ID); err != nil {
			return nil, trafficReportStats{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, trafficReportStats{}, err
	}

	for userID, traffic := range updated {
		rt.lastTraffic[userID] = traffic
	}
	return activeTraffic, trafficReportStats{
		Users:              len(deltas),
		RawU:               totalU,
		RawD:               totalD,
		NodeBandwidthDelta: totalU + totalD,
	}, nil
}

func (rt *nodeRuntime) drainAliveIP() map[int]map[string]struct{} {
	rt.access.Lock()
	if len(rt.aliveIPs) == 0 {
		rt.access.Unlock()
		return nil
	}
	alive := rt.aliveIPs
	rt.aliveIPs = make(map[int]map[string]struct{}, len(alive))
	rt.aliveIPRecords = 0
	rt.access.Unlock()
	return alive
}

func (rt *nodeRuntime) restoreAliveIP(alive map[int]map[string]struct{}) {
	if len(alive) == 0 {
		return
	}
	rt.access.Lock()
	if rt.aliveIPs == nil {
		rt.aliveIPs = make(map[int]map[string]struct{}, len(alive))
	}
	for userID, ips := range alive {
		if _, ok := rt.aliveIPs[userID]; !ok {
			rt.aliveIPs[userID] = make(map[string]struct{}, len(ips))
		}
		for ip := range ips {
			if _, found := rt.aliveIPs[userID][ip]; found {
				continue
			}
			rt.aliveIPs[userID][ip] = struct{}{}
			rt.aliveIPRecords++
		}
	}
	rt.access.Unlock()
}

func (rt *nodeRuntime) aliveUserCount() int {
	rt.access.RLock()
	count := len(rt.aliveIPs)
	rt.access.RUnlock()
	return count
}

func (rt *nodeRuntime) aliveIPPendingCounts() (int, int) {
	rt.access.RLock()
	defer rt.access.RUnlock()
	return len(rt.aliveIPs), rt.aliveIPRecords
}

type nodeRuntimeMetrics struct {
	RetiringUsers        int
	TrafficCursors       int
	DisconnectedUsers    int
	BlockedIPs           int
	ActiveUsers          int
	ActiveConnections    int
	AccountedConnections int
	PeakConnections      int
	ConnectionRejected   uint64
	NodeRejected         uint64
}

func (rt *nodeRuntime) runtimeMapCounts() nodeRuntimeMetrics {
	rt.access.RLock()
	defer rt.access.RUnlock()
	activeUsers := 0
	activeConnections := 0
	for _, count := range rt.activeConns {
		if count > 0 {
			activeUsers++
			activeConnections += count
		}
	}
	return nodeRuntimeMetrics{
		RetiringUsers:        len(rt.retiringUsers),
		TrafficCursors:       len(rt.lastTraffic),
		DisconnectedUsers:    len(rt.disconnected),
		BlockedIPs:           len(rt.blockedIPs),
		ActiveUsers:          activeUsers,
		ActiveConnections:    activeConnections,
		AccountedConnections: rt.activeTotal,
		PeakConnections:      rt.activePeak,
		ConnectionRejected:   rt.connectionRejected,
		NodeRejected:         rt.nodeRejected,
	}
}

func (rt *nodeRuntime) uploadAliveIP(alive map[int]map[string]struct{}) (int, error) {
	defer rt.app.observeDBOperation("report_alive_ip", rt.nodeID, time.Now())
	a := rt.app
	if len(alive) == 0 {
		return 0, nil
	}
	now := time.Now().Unix()
	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	records := make([]aliveIPRecord, 0, reportBatchSize)
	totalRecords := 0
	for userID, ips := range alive {
		for ip := range ips {
			records = append(records, aliveIPRecord{UserID: userID, IP: ip})
			totalRecords++
			if len(records) == reportBatchSize {
				if err := insertAliveIPBatch(ctx, tx, rt.nodeID, now, records); err != nil {
					return 0, err
				}
				records = records[:0]
			}
		}
	}
	if len(records) > 0 {
		if err := insertAliveIPBatch(ctx, tx, rt.nodeID, now, records); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return totalRecords, nil
}

func (a *App) syncUnblockIPs(now time.Time) error {
	defer a.observeDBOperation("sync_unblock_ip", 0, time.Now())
	nowUnix := now.Unix()
	a.policyAccess.RLock()
	since := a.lastUnblockIPSync
	a.policyAccess.RUnlock()
	if since == 0 {
		since = nowUnix - blockIPRetentionSeconds
		if since < 0 {
			since = 0
		}
	}
	querySince := since
	if querySince > blockIPSyncOverlapSeconds {
		querySince -= blockIPSyncOverlapSeconds
	} else {
		querySince = 0
	}

	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()
	rows, err := a.db.QueryContext(ctx, "SELECT ip, datetime FROM unblockip WHERE datetime > ? ORDER BY datetime DESC LIMIT ?", querySince, blockIPQueryLimit)
	if err != nil {
		return err
	}
	events := make(map[string]int64, 16)
	rowCount := 0
	maxSeen := nowUnix
	for rows.Next() {
		rowCount++
		var ip string
		var ts int64
		if err := rows.Scan(&ip, &ts); err != nil {
			rows.Close()
			return err
		}
		ip = normalizeRuleToken(ip)
		if ip != "" {
			if previous, found := events[ip]; !found || ts > previous {
				events[ip] = ts
			}
		}
		if ts > maxSeen {
			maxSeen = ts
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if rowCount >= blockIPQueryLimit {
		logInfo("SSPanel INFO: shared unblock ip query hit limit, limit=", blockIPQueryLimit)
	}

	a.policyAccess.Lock()
	if a.unblockedIPs == nil {
		a.unblockedIPs = make(map[string]int64, len(events))
	}
	for ip, ts := range events {
		if previous, found := a.unblockedIPs[ip]; !found || ts > previous {
			a.unblockedIPs[ip] = ts
		}
	}
	cutoff := nowUnix - blockIPRetentionSeconds
	for ip, ts := range a.unblockedIPs {
		if ts > 0 && ts < cutoff {
			delete(a.unblockedIPs, ip)
		}
	}
	if overflow := len(a.unblockedIPs) - blockIPMaxEntries; overflow > 0 {
		items := make([]blockIPItem, 0, len(a.unblockedIPs))
		for ip, ts := range a.unblockedIPs {
			items = append(items, blockIPItem{IP: ip, Timestamp: ts})
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Timestamp < items[j].Timestamp })
		for index := 0; index < overflow; index++ {
			delete(a.unblockedIPs, items[index].IP)
		}
	}
	a.lastUnblockIPSync = maxSeen
	cacheCount := len(a.unblockedIPs)
	a.policyAccess.Unlock()

	removed := 0
	if len(events) > 0 {
		for _, nodeID := range a.nodeOrder {
			rt := a.nodes[nodeID]
			if rt == nil {
				continue
			}
			rt.access.Lock()
			_, nodeRemoved := applyBlockIPEvents(rt.blockedIPs, nil, events)
			rt.access.Unlock()
			removed += nodeRemoved
		}
	}
	if len(events) > 0 || removed > 0 {
		logInfo("SSPanel INFO: shared unblock ip sync completed, events=", len(events), " removed=", removed, " cached_unblock_ips=", cacheCount, " query_since=", querySince)
	}
	return nil
}

func (a *App) unblockEventsFor(blockEvents map[string]int64) map[string]int64 {
	if len(blockEvents) == 0 {
		return nil
	}
	a.policyAccess.RLock()
	defer a.policyAccess.RUnlock()
	result := make(map[string]int64)
	for ip := range blockEvents {
		if ts, found := a.unblockedIPs[ip]; found {
			result[ip] = ts
		}
	}
	return result
}

func (rt *nodeRuntime) syncBlockIPs(now time.Time) error {
	defer rt.app.observeDBOperation("sync_block_ip", rt.nodeID, time.Now())
	a := rt.app
	since := rt.lastBlockIPSync
	nowUnix := now.Unix()
	if since == 0 {
		since = nowUnix - blockIPRetentionSeconds
		if since < 0 {
			since = 0
		}
	}
	querySince := since
	if querySince > blockIPSyncOverlapSeconds {
		querySince -= blockIPSyncOverlapSeconds
	} else {
		querySince = 0
	}
	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()

	rows, err := a.db.QueryContext(ctx, "SELECT ip, datetime FROM blockip WHERE nodeid = ? AND datetime > ? ORDER BY datetime DESC LIMIT ?", rt.nodeID, querySince, blockIPQueryLimit)
	if err != nil {
		return err
	}
	blockEvents := make(map[string]int64, 16)
	blockRows := 0
	maxSeen := nowUnix
	for rows.Next() {
		blockRows++
		var ip string
		var ts int64
		if err := rows.Scan(&ip, &ts); err != nil {
			rows.Close()
			return err
		}
		ip = normalizeRuleToken(ip)
		if ip != "" {
			if previous, found := blockEvents[ip]; !found || ts > previous {
				blockEvents[ip] = ts
			}
		}
		if ts > maxSeen {
			maxSeen = ts
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if blockRows >= blockIPQueryLimit {
		logInfo("SSPanel INFO: block ip query hit limit, node_id=", rt.nodeID, " limit=", blockIPQueryLimit)
	}

	unblockEvents := a.unblockEventsFor(blockEvents)

	rt.access.Lock()
	if rt.blockedIPs == nil {
		rt.blockedIPs = make(map[string]int64, len(blockEvents))
	}
	added, removed := applyBlockIPEvents(rt.blockedIPs, blockEvents, unblockEvents)
	expired, capped := rt.pruneBlockedIPsLocked(nowUnix)
	rt.lastBlockIPSync = maxSeen
	blockedCount := len(rt.blockedIPs)
	rt.access.Unlock()

	if added > 0 || removed > 0 || expired > 0 || capped > 0 {
		logInfo("SSPanel INFO: block ip sync completed, node_id=", rt.nodeID, " added=", added, " removed=", removed, " expired=", expired, " capped=", capped, " blocked_ips=", blockedCount, " sync_time=", nowUnix, " query_since=", querySince)
	}
	return nil
}

func applyBlockIPEvents(blocked map[string]int64, blockEvents map[string]int64, unblockEvents map[string]int64) (int, int) {
	added := 0
	removed := 0
	for ip, blockTime := range blockEvents {
		previous, wasBlocked := blocked[ip]
		effectiveBlockTime := blockTime
		if previous > effectiveBlockTime {
			effectiveBlockTime = previous
		}
		unblockTime, hasUnblock := unblockEvents[ip]
		if hasUnblock && unblockTime > effectiveBlockTime {
			if wasBlocked {
				delete(blocked, ip)
				removed++
			}
			delete(unblockEvents, ip)
			continue
		}
		if !wasBlocked || blockTime > previous {
			blocked[ip] = blockTime
			added++
		}
		delete(unblockEvents, ip)
	}
	for ip, unblockTime := range unblockEvents {
		if blockTime, found := blocked[ip]; found && unblockTime > blockTime {
			delete(blocked, ip)
			removed++
		}
	}
	return added, removed
}

func (rt *nodeRuntime) pruneBlockedIPsLocked(now int64) (int, int) {
	expired := 0
	cutoff := now - blockIPRetentionSeconds
	for ip, ts := range rt.blockedIPs {
		if ts > 0 && ts < cutoff {
			delete(rt.blockedIPs, ip)
			expired++
		}
	}
	overflow := len(rt.blockedIPs) - blockIPMaxEntries
	if overflow <= 0 {
		return expired, 0
	}
	items := make([]blockIPItem, 0, len(rt.blockedIPs))
	for ip, ts := range rt.blockedIPs {
		items = append(items, blockIPItem{IP: ip, Timestamp: ts})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].Timestamp < items[j].Timestamp
	})
	capped := 0
	for _, item := range items {
		if capped >= overflow {
			break
		}
		delete(rt.blockedIPs, item.IP)
		capped++
	}
	return expired, capped
}

func (a *App) syncDetectRules() error {
	defer a.observeDBOperation("sync_detect_rules", 0, time.Now())
	signature, err := a.loadDetectRuleSignature(0)
	if err != nil {
		return err
	}
	a.policyAccess.RLock()
	unchanged := signature == a.detectSignature
	a.policyAccess.RUnlock()
	if unchanged {
		return nil
	}

	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()
	rows, err := a.db.QueryContext(ctx, "SELECT id, COALESCE(regex, '') FROM detect_list ORDER BY id ASC")
	if err != nil {
		return err
	}
	defer rows.Close()

	maxRuleCount := int(a.config.GetDetectRuleMaxCount())
	maxRuleLength := int(a.config.GetDetectRuleMaxLength())
	skippedByCount := 0
	skippedByLength := 0
	rules := make([]detectRule, 0, 32)
	for rows.Next() {
		var rule detectRule
		if err := rows.Scan(&rule.ID, &rule.Regexp); err != nil {
			return err
		}
		pattern := strings.TrimSpace(rule.Regexp)
		if pattern == "" {
			continue
		}
		if maxRuleLength > 0 && len(pattern) > maxRuleLength {
			skippedByLength++
			continue
		}
		if maxRuleCount > 0 && len(rules) >= maxRuleCount {
			skippedByCount++
			continue
		}
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			logWarning("SSPanel WARNING: invalid shared detect rule skipped, rule_id="+strconv.Itoa(rule.ID), err)
			continue
		}
		rule.Pattern = compiled
		rules = append(rules, rule)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	a.policyAccess.Lock()
	a.detectRules = rules
	a.detectSignature = signature
	a.policyAccess.Unlock()
	logInfo("SSPanel INFO: shared detect rules synced, rules=", len(rules), " skipped_by_count=", skippedByCount, " skipped_by_length=", skippedByLength)
	return nil
}

func (a *App) loadDetectRuleSignature(nodeID int) (string, error) {
	defer a.observeDBOperation("load_detect_signature", nodeID, time.Now())
	var count, idSum, crcSum string
	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()
	err := a.db.QueryRowContext(ctx, "SELECT CAST(COUNT(*) AS CHAR), CAST(COALESCE(SUM(id), 0) AS CHAR), CAST(COALESCE(SUM(CRC32(CONCAT_WS('#', id, COALESCE(regex, ''), COALESCE(type, 0)))), 0) AS CHAR) FROM detect_list").Scan(&count, &idSum, &crcSum)
	if err != nil {
		return "", err
	}
	return count + ":" + idSum + ":" + crcSum, nil
}

func (a *App) sharedPolicyCounts() (int, int) {
	a.policyAccess.RLock()
	defer a.policyAccess.RUnlock()
	return len(a.detectRules), len(a.unblockedIPs)
}

func (rt *nodeRuntime) uploadDetectLogs() error {
	defer rt.app.observeDBOperation("report_detect_logs", rt.nodeID, time.Now())
	rt.access.Lock()
	if len(rt.detectLogs) == 0 {
		rt.access.Unlock()
		return nil
	}
	logs := make([]detectLogKey, 0, len(rt.detectLogs))
	for key := range rt.detectLogs {
		logs = append(logs, key)
	}
	rt.detectLogs = make(map[detectLogKey]struct{}, len(logs))
	rt.access.Unlock()

	now := time.Now().Unix()
	ctx, cancel := context.WithTimeout(rt.app.ctx, dbOperationTimeout)
	defer cancel()
	tx, err := rt.app.db.BeginTx(ctx, nil)
	if err != nil {
		rt.restoreDetectLogs(logs)
		return err
	}
	defer tx.Rollback()

	for start := 0; start < len(logs); start += reportBatchSize {
		end := start + reportBatchSize
		if end > len(logs) {
			end = len(logs)
		}
		if err := insertDetectLogBatch(ctx, tx, rt.nodeID, now, logs[start:end]); err != nil {
			rt.restoreDetectLogs(logs)
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		rt.restoreDetectLogs(logs)
		return err
	}
	logInfo("SSPanel INFO: detect logs uploaded, node_id=", rt.nodeID, " logs=", len(logs))
	return nil
}

func (rt *nodeRuntime) restoreDetectLogs(logs []detectLogKey) {
	if len(logs) == 0 {
		return
	}
	rt.access.Lock()
	if rt.detectLogs == nil {
		rt.detectLogs = make(map[detectLogKey]struct{}, len(logs))
	}
	for _, key := range logs {
		if len(rt.detectLogs) >= detectLogMaxPending {
			break
		}
		rt.detectLogs[key] = struct{}{}
	}
	rt.access.Unlock()
}

func (a *App) uploadOnlineLog(nodeID int, onlineUsers int) error {
	defer a.observeDBOperation("report_online", nodeID, time.Now())
	now := time.Now().Unix()
	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()
	_, err := a.db.ExecContext(ctx, "INSERT INTO ss_node_online_log (node_id, online_user, log_time) VALUES (?, ?, ?)", nodeID, onlineUsers, now)
	return err
}

func (a *App) uploadNodeInfo(nodeID int, onlineUsers int) error {
	defer a.observeDBOperation("report_node_info", nodeID, time.Now())
	load := readLoadAverage()
	uptime := readUptime()
	now := time.Now().Unix()
	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()
	_, err := a.db.ExecContext(ctx,
		"INSERT INTO ss_node_info (node_id, uptime, `load`, log_time) VALUES (?, ?, ?, ?)",
		nodeID, uptime, load, now,
	)
	return err
}

func (a *App) uploadNodeHeartbeat(nodeID int, now time.Time) error {
	defer a.observeDBOperation("update_heartbeat", nodeID, time.Now())
	ctx, cancel := context.WithTimeout(a.ctx, dbOperationTimeout)
	defer cancel()
	_, err := a.db.ExecContext(ctx, "UPDATE ss_node SET node_heartbeat = ? WHERE id = ?", now.Unix(), nodeID)
	return err
}

func (rt *nodeRuntime) storeUsers(users []panelUser) {
	userMap := make(map[int]panelUser, len(users))
	admissionUsers := make(map[int]struct{}, len(users))
	disconnected := make(map[int]map[string]struct{})
	forbiddenIPs := make(map[int]map[string]struct{})
	forbiddenPorts := make(map[int][]portRange)
	for _, user := range users {
		userMap[user.ID] = compactTrafficUser(user)
		admissionUsers[user.ID] = struct{}{}
		blocked := parseIPList(user.DisconnectIP)
		if len(blocked) > 0 {
			disconnected[user.ID] = blocked
		}
		blockedTargets := parseIPList(user.ForbiddenIP)
		if len(blockedTargets) > 0 {
			forbiddenIPs[user.ID] = blockedTargets
		}
		blockedPorts := parsePortRanges(user.ForbiddenPort)
		if len(blockedPorts) > 0 {
			forbiddenPorts[user.ID] = blockedPorts
		}
	}
	rt.access.Lock()
	for userID, user := range rt.users {
		if _, ok := userMap[userID]; !ok {
			_, hasTrafficCursor := rt.lastTraffic[userID]
			hasActiveConnection := rt.activeConns[userID] > 0
			if hasTrafficCursor || hasActiveConnection || rt.hasTrafficCounter(user) {
				rt.retiringUsers[userID] = user
				if _, ok := rt.retiringIdle[userID]; !ok {
					rt.retiringIdle[userID] = 0
				}
			}
		}
	}
	for userID := range userMap {
		delete(rt.retiringUsers, userID)
		delete(rt.retiringIdle, userID)
	}
	for userID := range rt.lastTraffic {
		if _, ok := userMap[userID]; ok {
			continue
		}
		if _, ok := rt.retiringUsers[userID]; ok {
			continue
		}
		delete(rt.lastTraffic, userID)
	}
	if len(disconnected) == 0 {
		disconnected = nil
	}
	if len(forbiddenIPs) == 0 {
		forbiddenIPs = nil
	}
	if len(forbiddenPorts) == 0 {
		forbiddenPorts = nil
	}
	rt.users = userMap
	rt.admissionUsers = admissionUsers
	rt.admissionPaused = false
	rt.disconnected = disconnected
	rt.forbiddenIPs = forbiddenIPs
	rt.forbiddenPort = forbiddenPorts
	rt.access.Unlock()
}

func (rt *nodeRuntime) hasTrafficCounter(user panelUser) bool {
	if rt.app == nil || rt.app.statsManager == nil {
		return false
	}
	for _, name := range []string{user.UplinkCounterName, user.DownlinkCounterName} {
		if name != "" && rt.app.statsManager.GetCounter(name) != nil {
			return true
		}
	}
	return false
}

func compactTrafficUser(user panelUser) panelUser {
	return panelUser{
		ID:                  user.ID,
		UplinkCounterName:   user.UplinkCounterName,
		DownlinkCounterName: user.DownlinkCounterName,
	}
}

func (rt *nodeRuntime) compactCachedUsers() {
	for i := range rt.cachedUsers {
		rt.cachedUsers[i].Passwd = ""
		rt.cachedUsers[i].DisconnectIP = ""
		rt.cachedUsers[i].ForbiddenIP = ""
		rt.cachedUsers[i].ForbiddenPort = ""
	}
}

func (rt *nodeRuntime) trafficUsers(users []panelUser) []panelUser {
	if len(rt.retiringUsers) == 0 {
		return users
	}
	byID := make(map[int]panelUser, len(users)+len(rt.retiringUsers))
	for _, user := range users {
		byID[user.ID] = user
	}
	for userID, user := range rt.retiringUsers {
		if _, ok := byID[userID]; !ok {
			byID[userID] = user
		}
	}
	merged := make([]panelUser, 0, len(byID))
	for _, user := range byID {
		merged = append(merged, user)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].ID < merged[j].ID })
	return merged
}

func (rt *nodeRuntime) pruneRetiringUsers(activeTraffic map[int]struct{}) int {
	unregistered := 0
	for userID := range rt.retiringUsers {
		if _, active := activeTraffic[userID]; active {
			rt.retiringIdle[userID] = 0
			continue
		}
		rt.retiringIdle[userID]++
		if rt.retiringIdle[userID] < retiringTrafficGraceReports {
			continue
		}
		if rt.activeConnectionCount(userID) > 0 {
			rt.retiringIdle[userID] = retiringTrafficGraceReports
			continue
		}
		unregistered += rt.unregisterTrafficCounters(rt.retiringUsers[userID])
		delete(rt.retiringUsers, userID)
		delete(rt.retiringIdle, userID)
		delete(rt.lastTraffic, userID)
	}
	return unregistered
}

func (rt *nodeRuntime) activeConnectionCount(userID int) int {
	rt.access.RLock()
	count := rt.activeConns[userID]
	rt.access.RUnlock()
	return count
}

func (rt *nodeRuntime) unregisterTrafficCounters(user panelUser) int {
	if rt.app.statsManager == nil {
		return 0
	}
	removed := 0
	for _, name := range []string{user.UplinkCounterName, user.DownlinkCounterName} {
		if name == "" || rt.app.statsManager.GetCounter(name) == nil {
			continue
		}
		if err := rt.app.statsManager.UnregisterCounter(name); err == nil {
			removed++
		}
	}
	return removed
}

func parseVMessNodeServer(server string) (vmessNodeSettings, error) {
	parts := strings.Split(server, ";")
	for len(parts) < 6 {
		parts = append(parts, "")
	}
	port := 443
	if strings.TrimSpace(parts[1]) != "" && strings.TrimSpace(parts[1]) != "0" {
		parsed, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil {
			return vmessNodeSettings{}, err
		}
		port = parsed
	}
	alterID := uint32(0)
	if strings.TrimSpace(parts[2]) != "" {
		parsed, err := strconv.ParseUint(strings.TrimSpace(parts[2]), 10, 32)
		if err != nil {
			return vmessNodeSettings{}, err
		}
		alterID = uint32(parsed)
	}
	settings := vmessNodeSettings{
		Host:       strings.TrimSpace(parts[0]),
		Port:       port,
		AlterID:    alterID,
		Network:    strings.ToLower(strings.TrimSpace(parts[3])),
		Header:     strings.TrimSpace(parts[4]),
		RawOptions: strings.Split(parts[5], "|"),
	}
	if settings.Network == "" {
		settings.Network = "tcp"
	}
	for _, option := range settings.RawOptions {
		pair := strings.SplitN(option, "=", 2)
		if len(pair) == 2 && strings.TrimSpace(pair[0]) == "outside_port" {
			parsed, err := strconv.Atoi(strings.TrimSpace(pair[1]))
			if err != nil {
				return vmessNodeSettings{}, err
			}
			settings.Port = parsed
		}
	}
	if settings.Network != "tcp" {
		return settings, newError("SSPanel ERROR: only the VMess TCP carrier/listener is implemented in this build, got network=", settings.Network).AtError()
	}
	return settings, nil
}

func inboundFingerprint(settings vmessNodeSettings, users []panelUser) string {
	hash := fnv.New64a()
	_, _ = fmt.Fprintf(hash, "port=%d;alterID=%d;network=%s;", settings.Port, settings.AlterID, settings.Network)
	for _, user := range users {
		_, _ = fmt.Fprintf(hash, "%d:%s;", user.ID, user.VmessUUID)
	}
	return strconv.FormatUint(hash.Sum64(), 16)
}

func inboundTag(nodeID int) string {
	return mainInboundTagPrefix + strconv.Itoa(nodeID)
}

func sameInboundSettings(a vmessNodeSettings, b vmessNodeSettings) bool {
	return a.Port == b.Port && a.AlterID == b.AlterID && a.Network == b.Network
}

func (u *panelUser) prepareRuntimeFields(nodeID int, multiNode bool) {
	u.VmessEmail = userEmail(nodeID, u.ID, multiNode)
	u.VmessUUID = userUUID(u.ID, u.Passwd)
	u.UplinkCounterName = "user>>>" + u.VmessEmail + ">>>traffic>>>uplink"
	u.DownlinkCounterName = "user>>>" + u.VmessEmail + ">>>traffic>>>downlink"
	u.Passwd = ""
}

func userEmail(nodeID int, userID int, multiNode bool) string {
	if multiNode {
		return "sspanel-node-" + strconv.Itoa(nodeID) + "-user-" + strconv.Itoa(userID)
	}
	return "sspanel-user-" + strconv.Itoa(userID)
}

func userRefFromEmail(email string) (nodeID int, userID int, hasNode bool, ok bool) {
	if strings.HasPrefix(email, "sspanel-node-") {
		rest := strings.TrimPrefix(email, "sspanel-node-")
		parts := strings.SplitN(rest, "-user-", 2)
		if len(parts) != 2 {
			return 0, 0, false, false
		}
		parsedNodeID, err := strconv.Atoi(parts[0])
		if err != nil {
			return 0, 0, false, false
		}
		parsedUserID, err := strconv.Atoi(parts[1])
		if err != nil {
			return 0, 0, false, false
		}
		return parsedNodeID, parsedUserID, true, true
	}
	if strings.HasPrefix(email, "sspanel-user-") {
		parsedUserID, err := strconv.Atoi(strings.TrimPrefix(email, "sspanel-user-"))
		if err != nil {
			return 0, 0, false, false
		}
		return 0, parsedUserID, false, true
	}
	return 0, 0, false, false
}

func counterValue(manager featureStats.Manager, name string) int64 {
	counter := manager.GetCounter(name)
	if counter == nil {
		return 0
	}
	return counter.Value()
}

type statsCounterVisitor interface {
	VisitCounters(func(string, featureStats.Counter) bool)
}

func (a *App) statsCounterCounts() (int, int) {
	visitor, ok := a.statsManager.(statsCounterVisitor)
	if !ok {
		return -1, -1
	}
	total := 0
	userCounters := 0
	visitor.VisitCounters(func(name string, _ featureStats.Counter) bool {
		total++
		if strings.HasPrefix(name, "user>>>") {
			userCounters++
		}
		return true
	})
	return total, userCounters
}

type procStatusMemory struct {
	VmRSS     int64
	VmHWM     int64
	VmSize    int64
	VmData    int64
	VmSwap    int64
	Threads   int64
	Available bool
}

type procFDStatus struct {
	Open         int
	SoftLimit    int64
	HardLimit    int64
	UsagePercent float64
	Available    bool
}

func readProcStatusMemory() procStatusMemory {
	data, err := ioutil.ReadFile("/proc/self/status")
	if err != nil {
		return procStatusMemory{}
	}
	result := procStatusMemory{Available: true}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSuffix(fields[0], ":") {
		case "VmRSS":
			result.VmRSS = value
		case "VmHWM":
			result.VmHWM = value
		case "VmSize":
			result.VmSize = value
		case "VmData":
			result.VmData = value
		case "VmSwap":
			result.VmSwap = value
		case "Threads":
			result.Threads = value
		}
	}
	return result
}

func readProcFDStatus() procFDStatus {
	limits, err := ioutil.ReadFile("/proc/self/limits")
	if err != nil {
		return procFDStatus{}
	}
	soft, hard, ok := parseProcOpenFileLimits(string(limits))
	if !ok {
		return procFDStatus{}
	}
	openFDs, err := countOpenFileDescriptors("/proc/self/fd")
	if err != nil {
		return procFDStatus{}
	}
	result := procFDStatus{Open: openFDs, SoftLimit: soft, HardLimit: hard, Available: true}
	if soft > 0 {
		result.UsagePercent = float64(openFDs) * 100 / float64(soft)
	}
	return result
}

func parseProcOpenFileLimits(raw string) (int64, int64, bool) {
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[0] != "Max" || fields[1] != "open" || fields[2] != "files" {
			continue
		}
		soft, softOK := parseProcLimitValue(fields[3])
		hard, hardOK := parseProcLimitValue(fields[4])
		return soft, hard, softOK && hardOK
	}
	return 0, 0, false
}

func parseProcLimitValue(raw string) (int64, bool) {
	if raw == "unlimited" {
		return -1, true
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	return value, err == nil && value >= 0
}

func countOpenFileDescriptors(path string) (int, error) {
	directory, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer directory.Close()
	count := 0
	for {
		names, readErr := directory.Readdirnames(256)
		count += len(names)
		if readErr == io.EOF {
			return count, nil
		}
		if readErr != nil {
			return 0, readErr
		}
	}
}

func fdPressureLevel(status procFDStatus) uint8 {
	if !status.Available || status.SoftLimit <= 0 {
		return 0
	}
	switch {
	case status.UsagePercent >= 95:
		return 3
	case status.UsagePercent >= 85:
		return 2
	case status.UsagePercent >= 70:
		return 1
	default:
		return 0
	}
}

func (a *App) reportFDPressure(status procFDStatus) {
	if !status.Available {
		return
	}
	level := fdPressureLevel(status)
	if level == a.fdPressureLevel {
		return
	}
	previous := a.fdPressureLevel
	a.fdPressureLevel = level
	details := " open_fds=" + strconv.Itoa(status.Open) +
		" soft_limit=" + strconv.FormatInt(status.SoftLimit, 10) +
		" hard_limit=" + strconv.FormatInt(status.HardLimit, 10) +
		" usage_percent=" + strconv.FormatFloat(status.UsagePercent, 'f', 2, 64)
	switch level {
	case 0:
		if previous > 0 {
			logInfo("SSPanel INFO: file descriptor pressure recovered", details)
		}
	case 1:
		logInfo("SSPanel INFO: file descriptor usage above 70 percent", details)
	case 2:
		logWarning("SSPanel WARNING: file descriptor usage above 85 percent"+details, nil)
	case 3:
		newError("SSPanel ERROR: file descriptor usage above 95 percent", details).AtError().WriteToLog()
	}
}

func (a *App) logMemoryDiagnostics(now time.Time) {
	if !reportDue(a.lastMemoryReport, a.config.GetMemoryReportInterval(), now) {
		return
	}
	a.lastMemoryReport = now

	if a.config.GetForceMemoryRelease() {
		debug.FreeOSMemory()
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	procMem := readProcStatusMemory()
	procFD := readProcFDStatus()
	a.reportFDPressure(procFD)
	statsCounters, statsUserCounters := a.statsCounterCounts()
	sharedDetectRules, sharedUnblockIPs := a.sharedPolicyCounts()
	dbStatsAvailable := a.db != nil
	var dbStats sql.DBStats
	if dbStatsAvailable {
		dbStats = a.db.Stats()
	}

	totalAliveUsers := 0
	totalAliveRecords := 0
	totalRetiringUsers := 0
	totalTrafficCursors := 0
	totalDisconnectedUsers := 0
	totalBlockedIPs := 0
	totalActiveUsers := 0
	totalActiveConnections := 0
	totalConnectionRejected := uint64(0)
	totalNodeRejected := uint64(0)
	totalCachedUsers := 0
	totalInboundUsers := 0
	totalInboundRebuilds := int64(0)
	totalInboundUserUpdates := int64(0)
	totalInboundUsersAdded := int64(0)
	totalInboundUsersRemoved := int64(0)
	totalInboundUsersChanged := int64(0)

	for _, nodeID := range a.nodeOrder {
		rt := a.nodes[nodeID]
		if rt == nil {
			continue
		}
		aliveUsers, aliveRecords := rt.aliveIPPendingCounts()
		metrics := rt.runtimeMapCounts()
		totalAliveUsers += aliveUsers
		totalAliveRecords += aliveRecords
		totalRetiringUsers += metrics.RetiringUsers
		totalTrafficCursors += metrics.TrafficCursors
		totalDisconnectedUsers += metrics.DisconnectedUsers
		totalBlockedIPs += metrics.BlockedIPs
		totalActiveUsers += metrics.ActiveUsers
		totalActiveConnections += metrics.ActiveConnections
		totalConnectionRejected += metrics.ConnectionRejected
		totalNodeRejected += metrics.NodeRejected
		totalCachedUsers += len(rt.cachedUsers)
		totalInboundUsers += len(rt.inboundUsers)
		totalInboundRebuilds += rt.inboundRebuilds
		totalInboundUserUpdates += rt.inboundUserUpdates
		totalInboundUsersAdded += rt.inboundUsersAdded
		totalInboundUsersRemoved += rt.inboundUsersRemoved
		totalInboundUsersChanged += rt.inboundUsersChanged
		logInfo("SSPanel INFO: node connection diagnostics",
			" node_id=", nodeID,
			" active_users=", metrics.ActiveUsers,
			" active_connections=", metrics.ActiveConnections,
			" accounted_connections=", metrics.AccountedConnections,
			" peak_connections=", metrics.PeakConnections,
			" connection_limit=", rt.maxConnections,
			" connection_limit_rejected=", metrics.ConnectionRejected,
			" node_connection_limit_rejected=", metrics.NodeRejected)
	}

	logInfo("SSPanel INFO: memory diagnostics",
		" alloc=", mem.Alloc,
		" heap_alloc=", mem.HeapAlloc,
		" heap_inuse=", mem.HeapInuse,
		" heap_idle=", mem.HeapIdle,
		" heap_released=", mem.HeapReleased,
		" sys=", mem.Sys,
		" num_gc=", mem.NumGC,
		" goroutines=", runtime.NumGoroutine(),
		" proc_status_available=", procMem.Available,
		" vm_rss_kb=", procMem.VmRSS,
		" vm_hwm_kb=", procMem.VmHWM,
		" vm_size_kb=", procMem.VmSize,
		" vm_data_kb=", procMem.VmData,
		" vm_swap_kb=", procMem.VmSwap,
		" proc_threads=", procMem.Threads,
		" proc_fd_status_available=", procFD.Available,
		" open_file_descriptors=", procFD.Open,
		" nofile_soft_limit=", procFD.SoftLimit,
		" nofile_hard_limit=", procFD.HardLimit,
		" fd_usage_percent=", strconv.FormatFloat(procFD.UsagePercent, 'f', 2, 64),
		" db_stats_available=", dbStatsAvailable,
		" db_max_open_connections=", dbStats.MaxOpenConnections,
		" db_open_connections=", dbStats.OpenConnections,
		" db_in_use=", dbStats.InUse,
		" db_idle=", dbStats.Idle,
		" db_wait_count=", dbStats.WaitCount,
		" db_wait_duration_ms=", dbStats.WaitDuration.Milliseconds(),
		" db_max_idle_closed=", dbStats.MaxIdleClosed,
		" db_max_lifetime_closed=", dbStats.MaxLifetimeClosed,
		" stats_counters_total=", statsCounters,
		" stats_user_counters=", statsUserCounters,
		" shared_detect_rules=", sharedDetectRules,
		" shared_unblock_ips=", sharedUnblockIPs,
		" alive_ip_pending_users=", totalAliveUsers,
		" alive_ip_pending_records=", totalAliveRecords,
		" retiring_users=", totalRetiringUsers,
		" last_traffic_cursors=", totalTrafficCursors,
		" disconnected_users=", totalDisconnectedUsers,
		" blocked_ips=", totalBlockedIPs,
		" active_users=", totalActiveUsers,
		" active_connections=", totalActiveConnections,
		" connection_limit_rejected=", totalConnectionRejected,
		" node_connection_limit_rejected=", totalNodeRejected,
		" global_active_connections=", atomic.LoadInt64(&a.activeTotalConns),
		" global_peak_connections=", atomic.LoadInt64(&a.peakTotalConns),
		" global_connection_limit=", a.maxTotalConns,
		" global_connection_limit_rejected=", atomic.LoadUint64(&a.globalRejected),
		" cached_users=", totalCachedUsers,
		" inbound_users=", totalInboundUsers,
		" inbound_rebuilds=", totalInboundRebuilds,
		" inbound_user_updates=", totalInboundUserUpdates,
		" inbound_users_added=", totalInboundUsersAdded,
		" inbound_users_removed=", totalInboundUsersRemoved,
		" inbound_users_changed=", totalInboundUsersChanged)
}

func parseIPList(raw string) map[string]struct{} {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var result map[string]struct{}
	for _, item := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == '\t' || r == ' '
	}) {
		item = normalizeRuleToken(item)
		if item != "" {
			if result == nil {
				result = make(map[string]struct{})
			}
			result[item] = struct{}{}
		}
	}
	return result
}

func parsePortRanges(raw string) []portRange {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var result []portRange
	for _, item := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == '\t' || r == ' '
	}) {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parts := strings.SplitN(item, "-", 2)
		from, err := strconv.ParseUint(strings.TrimSpace(parts[0]), 10, 16)
		if err != nil {
			continue
		}
		to := from
		if len(parts) == 2 {
			parsedTo, err := strconv.ParseUint(strings.TrimSpace(parts[1]), 10, 16)
			if err != nil {
				continue
			}
			to = parsedTo
		}
		if from > to {
			from, to = to, from
		}
		result = append(result, portRange{From: uint16(from), To: uint16(to)})
	}
	return result
}

func normalizeRuleToken(raw string) string {
	token := strings.TrimSpace(raw)
	token = strings.Trim(token, "[]")
	return strings.ToLower(token)
}

func parseDecimalInt(value sql.NullString) (int, error) {
	if !value.Valid {
		return 0, nil
	}
	raw := strings.TrimSpace(value.String)
	if raw == "" {
		return 0, nil
	}
	parsed, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, err
	}
	return int(math.Round(parsed)), nil
}

func updateUserTrafficBatch(ctx context.Context, tx *sql.Tx, now int64, deltas []trafficDelta) error {
	if len(deltas) == 0 {
		return nil
	}
	args := make([]interface{}, 0, 1+len(deltas)*5)
	args = append(args, now)
	var query strings.Builder
	query.Grow(128 + len(deltas)*48)
	query.WriteString("UPDATE `user` SET t = ?, u = u + CASE id ")
	for _, delta := range deltas {
		query.WriteString("WHEN ? THEN ? ")
		args = append(args, delta.UserID, delta.RatedU)
	}
	query.WriteString("ELSE 0 END, d = d + CASE id ")
	for _, delta := range deltas {
		query.WriteString("WHEN ? THEN ? ")
		args = append(args, delta.UserID, delta.RatedD)
	}
	query.WriteString("ELSE 0 END WHERE id IN (")
	for i, delta := range deltas {
		if i > 0 {
			query.WriteByte(',')
		}
		query.WriteByte('?')
		args = append(args, delta.UserID)
	}
	query.WriteByte(')')
	_, err := tx.ExecContext(ctx, query.String(), args...)
	return err
}

func insertTrafficLogBatch(ctx context.Context, tx *sql.Tx, nodeID int, now int64, deltas []trafficDelta) error {
	if len(deltas) == 0 {
		return nil
	}
	args := make([]interface{}, 0, len(deltas)*7)
	var query strings.Builder
	query.Grow(96 + len(deltas)*24)
	query.WriteString("INSERT INTO user_traffic_log (user_id, u, d, node_id, rate, traffic, log_time) VALUES ")
	for i, delta := range deltas {
		if i > 0 {
			query.WriteByte(',')
		}
		query.WriteString("(?, ?, ?, ?, ?, ?, ?)")
		args = append(args, delta.UserID, delta.U, delta.D, nodeID, delta.Rate, formatTraffic(float64(delta.U+delta.D)*delta.Rate), now)
	}
	_, err := tx.ExecContext(ctx, query.String(), args...)
	return err
}

func insertAliveIPBatch(ctx context.Context, tx *sql.Tx, nodeID int, now int64, records []aliveIPRecord) error {
	if len(records) == 0 {
		return nil
	}
	args := make([]interface{}, 0, len(records)*4)
	var query strings.Builder
	query.Grow(64 + len(records)*16)
	query.WriteString("INSERT INTO alive_ip (nodeid, userid, ip, datetime) VALUES ")
	for i, record := range records {
		if i > 0 {
			query.WriteByte(',')
		}
		query.WriteString("(?, ?, ?, ?)")
		args = append(args, nodeID, record.UserID, record.IP, now)
	}
	_, err := tx.ExecContext(ctx, query.String(), args...)
	return err
}

func insertDetectLogBatch(ctx context.Context, tx *sql.Tx, nodeID int, now int64, logs []detectLogKey) error {
	if len(logs) == 0 {
		return nil
	}
	args := make([]interface{}, 0, len(logs)*4)
	var query strings.Builder
	query.Grow(64 + len(logs)*16)
	query.WriteString("INSERT INTO detect_log (user_id, list_id, datetime, node_id) VALUES ")
	for i, item := range logs {
		if i > 0 {
			query.WriteByte(',')
		}
		query.WriteString("(?, ?, ?, ?)")
		args = append(args, item.UserID, item.ListID, now, nodeID)
	}
	_, err := tx.ExecContext(ctx, query.String(), args...)
	return err
}

func reportDue(last time.Time, intervalSeconds uint32, now time.Time) bool {
	interval := time.Duration(intervalSeconds) * time.Second
	return last.IsZero() || now.Sub(last) >= interval
}

func markReportSuccess(last *time.Time, now time.Time) {
	*last = now
}

func markReportFailure(last *time.Time, intervalSeconds uint32, now time.Time) {
	retry := time.Duration(reportFailureRetrySeconds) * time.Second
	interval := time.Duration(intervalSeconds) * time.Second
	if retry > interval {
		retry = interval
	}
	*last = now.Add(-interval + retry)
}

func (a *App) observeDBOperation(operation string, nodeID int, started time.Time) {
	if a.dbSlowThreshold <= 0 {
		return
	}
	elapsed := time.Since(started)
	if elapsed < a.dbSlowThreshold {
		return
	}
	logWarning("SSPanel WARNING: slow database operation, operation="+operation+" node_id="+strconv.Itoa(nodeID)+" elapsed_ms="+strconv.FormatInt(elapsed.Milliseconds(), 10)+" threshold_ms="+strconv.FormatInt(a.dbSlowThreshold.Milliseconds(), 10), nil)
}

func isDatabaseFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, driver.ErrBadConn) {
		return true
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"connection reset", "broken pipe", "bad connection", "connection refused", "i/o timeout", "server has gone away", "lost connection"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

func durationFromEnvMilliseconds(name string, fallback int64, minimum int64, maximum int64) time.Duration {
	return durationFromEnv(name, fallback, minimum, maximum, time.Millisecond)
}

func durationFromEnvSeconds(name string, fallback int64, minimum int64, maximum int64) time.Duration {
	return durationFromEnv(name, fallback, minimum, maximum, time.Second)
}

func durationFromEnv(name string, fallback int64, minimum int64, maximum int64, unit time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return time.Duration(fallback) * unit
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < minimum || value > maximum {
		logWarning("SSPanel WARNING: invalid environment setting name="+name+" value="+raw+" fallback="+strconv.FormatInt(fallback, 10), err)
		return time.Duration(fallback) * unit
	}
	return time.Duration(value) * unit
}

func integerFromEnv(name string, fallback int, minimum int, maximum int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum {
		logWarning("SSPanel WARNING: invalid environment setting name="+name+" value="+raw+" fallback="+strconv.Itoa(fallback), err)
		return fallback
	}
	return value
}

func formatTraffic(bytes float64) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	value := bytes
	unit := units[0]
	for _, u := range units {
		unit = u
		if value < 1024 || u == units[len(units)-1] {
			break
		}
		value /= 1024
	}
	return fmt.Sprintf("%.2f %s", value, unit)
}

func readLoadAverage() string {
	data, err := ioutil.ReadFile("/proc/loadavg")
	if err != nil {
		return "0 0 0"
	}
	fields := strings.Fields(string(data))
	if len(fields) >= 3 {
		return strings.Join(fields[:3], " ")
	}
	return strings.TrimSpace(string(data))
}

func readUptime() float64 {
	data, err := ioutil.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0
	}
	uptime, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	return uptime
}

func logInfo(values ...interface{}) {
	newError(values...).AtInfo().WriteToLog()
}

func logWarning(message string, err error) {
	newError(message).Base(err).AtWarning().WriteToLog()
}

func init() {
	common.Must(common.RegisterConfig((*Config)(nil), func(ctx context.Context, config interface{}) (interface{}, error) {
		return New(ctx, config.(*Config))
	}))
}
