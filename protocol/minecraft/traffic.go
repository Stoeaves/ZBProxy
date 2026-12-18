package minecraft

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/layou233/zbproxy/v3/config"

	"github.com/phuslu/log"
)

// planUsageAPIURL receives periodic per-account traffic usage reports. The
// quota and bandwidth themselves are returned by uuidSystemAPIURL inside
// data.limits; this endpoint only adds the reported bytes to the current cycle.
const planUsageAPIURL = "https://stiper.im/api/v1/internal/plan-usage"

const (
	// defaultOverQuotaBytesPerSec is the cap applied after a plan's traffic
	// quota is exhausted: 8 KiB/s = 64 kbps, low enough to freeze the game
	// without dropping the TCP connection immediately.
	defaultOverQuotaBytesPerSec = 8 * 1024
	defaultTrafficReportInterval = 60 * time.Second
	defaultQuotaExceededMessage  = "您的套餐流量已用尽"

	// trafficBucketMinBurst is the minimum token bucket burst, so one read
	// chunk (at most 16 KiB in bufio.CopyBuffer) can always be released.
	trafficBucketMinBurst = 32 * 1024
)

// trafficLimits is the quota/bandwidth block returned by the UUID system API
// (data.limits) and echoed by the usage report API. Zero means unlimited.
type trafficLimits struct {
	BandwidthMbps     int   `json:"bandwidthMbps"`
	TrafficLimitBytes int64 `json:"trafficLimitBytes"`
	TrafficUsedBytes  int64 `json:"trafficUsedBytes"`
	CycleResetAt      int64 `json:"cycleResetAt"`
}

// planUsageRequest is the body of POST /internal/plan-usage.
type planUsageRequest struct {
	UUID       string `json:"uuid"`
	PlanID     string `json:"planId"`
	DeltaBytes int64  `json:"deltaBytes"`
}

// planUsageResponse is the JSON reply of POST /internal/plan-usage.
type planUsageResponse struct {
	Code  jsonCode       `json:"code"`
	Error string         `json:"error,omitempty"`
	Data  *trafficLimits `json:"data,omitempty"`
}

// trafficRuntimeConfig holds the resolved TrafficControl settings of one
// outbound configuration.
type trafficRuntimeConfig struct {
	token                string
	overQuotaBytesPerSec int64
	reportInterval       time.Duration
	quotaExceededMessage string
}

// resolveTrafficConfig merges Minecraft.TrafficControl with the built-in
// defaults. The enforcement itself is driven by the limits returned by the
// subscription API, not by this config.
func resolveTrafficConfig(c *config.Outbound) trafficRuntimeConfig {
	cfg := trafficRuntimeConfig{
		overQuotaBytesPerSec: defaultOverQuotaBytesPerSec,
		reportInterval:       defaultTrafficReportInterval,
		quotaExceededMessage: defaultQuotaExceededMessage,
	}
	if c == nil || c.Minecraft == nil {
		return cfg
	}
	cfg.token = resolveAPIToken(c.Minecraft.NameAccess.APIToken)
	if tc := c.Minecraft.TrafficControl; tc != nil {
		if tc.OverQuotaBytesPerSec > 0 {
			cfg.overQuotaBytesPerSec = tc.OverQuotaBytesPerSec
		}
		if tc.ReportIntervalSeconds > 0 {
			cfg.reportInterval = time.Duration(tc.ReportIntervalSeconds) * time.Second
		}
		if tc.QuotaExceededMessage != "" {
			cfg.quotaExceededMessage = tc.QuotaExceededMessage
		}
	}
	return cfg
}

// bandwidthBytesPerSec converts a plan bandwidth in Mbps (decimal, as used by
// network links) into bytes per second. 0 means unlimited.
func bandwidthBytesPerSec(mbps int) int64 {
	if mbps <= 0 {
		return 0
	}
	return int64(mbps) * 125000 // 1 Mbps = 1,000,000 bit/s = 125,000 B/s
}

// trafficBucket is a shared token bucket; one instance per account covers
// upload and download on every connection of that account. A rate of 0
// disables waiting.
type trafficBucket struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
}

func newTrafficBucket(bytesPerSec int64) *trafficBucket {
	b := &trafficBucket{last: time.Now()}
	if bytesPerSec > 0 {
		b.rate = float64(bytesPerSec)
		b.burst = math.Max(b.rate, trafficBucketMinBurst)
		b.tokens = b.burst
	}
	return b
}

// setRate changes the bucket rate, keeping the tokens accumulated so far
// (capped by the new burst).
func (b *trafficBucket) setRate(bytesPerSec int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if b.rate > 0 {
		b.tokens = math.Min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.rate)
	}
	b.last = now
	if bytesPerSec <= 0 {
		b.rate = 0
		b.burst = 0
		b.tokens = 0
		return
	}
	b.rate = float64(bytesPerSec)
	b.burst = math.Max(b.rate, trafficBucketMinBurst)
	if b.tokens > b.burst {
		b.tokens = b.burst
	}
}

// wait blocks until n bytes worth of tokens are available (or immediately when
// rate limiting is disabled).
func (b *trafficBucket) wait(n int) {
	if b == nil || n <= 0 {
		return
	}
	for {
		b.mu.Lock()
		if b.rate <= 0 {
			b.mu.Unlock()
			return
		}
		now := time.Now()
		if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
			b.tokens = math.Min(b.burst, b.tokens+elapsed*b.rate)
			b.last = now
		}
		if float64(n) > b.burst {
			// A single read must never starve forever if it is larger than
			// the configured burst; temporarily enlarge the burst to fit it.
			b.burst = float64(n)
		}
		if b.tokens >= float64(n) {
			b.tokens -= float64(n)
			b.mu.Unlock()
			return
		}
		need := (float64(n) - b.tokens) / b.rate
		b.mu.Unlock()
		if need > 0 {
			time.Sleep(time.Duration(need * float64(time.Second)))
		}
	}
}

// trafficAccount is the runtime state of one account (keyed by UUID), shared
// by all concurrent connections of that account on this ZBProxy process.
type trafficAccount struct {
	key          string
	planID       string
	playerName   string
	outboundName string
	logger       *log.Logger

	overQuotaRate atomic.Int64

	limitBytes    atomic.Int64
	baseUsedBytes atomic.Int64 // usage reported by the API when this runtime entry was created/updated
	cycleResetAt  atomic.Int64
	consumedBytes atomic.Int64 // bytes relayed locally since the entry was created

	bucket    *trafficBucket
	throttled atomic.Bool

	// refs is guarded by trafficAccounts.mu.
	refs int
}

var trafficAccounts = struct {
	mu       sync.Mutex
	accounts map[string]*trafficAccount
}{accounts: make(map[string]*trafficAccount)}

// acquireTrafficAccount returns the shared runtime state for key, creating it
// from the latest API limits on first use. The caller must call
// releaseTrafficAccount once the connection ends.
func acquireTrafficAccount(key, planID string, limits *trafficLimits, cfg trafficRuntimeConfig, logger *log.Logger, playerName, outboundName string) *trafficAccount {
	trafficAccounts.mu.Lock()
	defer trafficAccounts.mu.Unlock()

	account := trafficAccounts.accounts[key]
	if account == nil {
		account = &trafficAccount{
			key:          key,
			planID:       planID,
			playerName:   playerName,
			outboundName: outboundName,
			logger:       logger,
			bucket:       newTrafficBucket(bandwidthBytesPerSec(limits.BandwidthMbps)),
		}
		account.overQuotaRate.Store(cfg.overQuotaBytesPerSec)
		account.limitBytes.Store(limits.TrafficLimitBytes)
		account.baseUsedBytes.Store(limits.TrafficUsedBytes)
		account.cycleResetAt.Store(limits.CycleResetAt)
		trafficAccounts.accounts[key] = account
	} else {
		consumed := account.consumedBytes.Load()
		if account.cycleResetAt.Load() != limits.CycleResetAt {
			// A new 30-day cycle started; start counting from the API usage.
			account.consumedBytes.Store(0)
			account.baseUsedBytes.Store(limits.TrafficUsedBytes)
			account.cycleResetAt.Store(limits.CycleResetAt)
		} else if limits.TrafficUsedBytes > account.baseUsedBytes.Load()+consumed {
			// The API knows about bytes we have not counted locally yet
			// (for example a report already landed), keep the totals aligned.
			account.baseUsedBytes.Store(limits.TrafficUsedBytes - consumed)
		}
		account.limitBytes.Store(limits.TrafficLimitBytes)
	}
	account.refs++

	if account.exhausted() {
		account.switchOverQuota()
	} else {
		account.restoreBandwidth(bandwidthBytesPerSec(limits.BandwidthMbps))
	}
	return account
}

// releaseTrafficAccount drops one connection reference; the runtime entry is
// removed once no connection uses it, so the next login starts from the API's
// authoritative usage again.
func releaseTrafficAccount(account *trafficAccount) {
	if account == nil {
		return
	}
	trafficAccounts.mu.Lock()
	account.refs--
	if account.refs <= 0 {
		account.refs = 0
		delete(trafficAccounts.accounts, account.key)
	}
	trafficAccounts.mu.Unlock()
}

func (a *trafficAccount) exhausted() bool {
	limit := a.limitBytes.Load()
	return limit > 0 && a.baseUsedBytes.Load()+a.consumedBytes.Load() >= limit
}

func (a *trafficAccount) addTraffic(n int64) {
	if n <= 0 {
		return
	}
	used := a.consumedBytes.Add(n)
	limit := a.limitBytes.Load()
	if limit > 0 && a.baseUsedBytes.Load()+used >= limit {
		a.switchOverQuota()
	}
}

func (a *trafficAccount) wait(n int64) {
	if a.bucket != nil {
		a.bucket.wait(int(n))
	}
}

// switchOverQuota is called once when the account reaches its traffic quota.
// Active connections are kept alive but capped to the configured low rate.
func (a *trafficAccount) switchOverQuota() {
	if !a.throttled.CompareAndSwap(false, true) {
		return
	}
	if a.bucket != nil {
		a.bucket.setRate(a.overQuotaRate.Load())
	}
	if a.logger != nil {
		a.logger.Warn().Str("player", a.playerName).Str("outbound", a.outboundName).
			Str("planId", a.planID).Int64("limitBytes", a.limitBytes.Load()).
			Int64("usedBytes", a.baseUsedBytes.Load()+a.consumedBytes.Load()).
			Msg("Traffic quota exhausted, connection throttled")
	}
}

// restoreBandwidth lifts the over-quota throttle (used when the API reports a
// new cycle or an upgraded plan while the account entry is still alive).
func (a *trafficAccount) restoreBandwidth(bytesPerSec int64) {
	a.throttled.Store(false)
	if a.bucket != nil {
		a.bucket.setRate(bytesPerSec)
	}
}

// trafficSession reports the bytes relayed by one connection to the plan usage
// API periodically and once on close.
type trafficSession struct {
	account    *trafficAccount
	token      string
	uuid       string
	planID     string
	playerName string
	outbound   string
	logger     *log.Logger
	interval   time.Duration

	pending  atomic.Int64 // bytes not yet accepted by the API
	done     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

func newTrafficSession(account *trafficAccount, cfg trafficRuntimeConfig, uuid, planID, playerName, outbound string, logger *log.Logger) *trafficSession {
	return &trafficSession{
		account:    account,
		token:      cfg.token,
		uuid:       uuid,
		planID:     planID,
		playerName: playerName,
		outbound:   outbound,
		logger:     logger,
		interval:   cfg.reportInterval,
		done:       make(chan struct{}),
	}
}

func (s *trafficSession) addBytes(n int64) {
	if n > 0 {
		s.pending.Add(n)
	}
}

func (s *trafficSession) start() {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		for {
			select {
			case <-s.done:
				return
			case <-ticker.C:
				s.report()
			}
		}
	}()
}

func (s *trafficSession) report() {
	delta := s.pending.Swap(0)
	if delta <= 0 {
		return
	}
	if err := reportPlanUsage(s.token, s.uuid, s.planID, delta); err != nil {
		// Retry on the next tick / on close instead of losing the usage.
		s.pending.Add(delta)
		s.logger.Warn().Str("player", s.playerName).Str("outbound", s.outbound).
			Str("planId", s.planID).Int64("deltaBytes", delta).Err(err).
			Msg("Failed to report plan traffic usage")
	}
}

// close stops the reporter goroutine and performs a final synchronous report.
func (s *trafficSession) close() {
	s.stopOnce.Do(func() { close(s.done) })
	s.wg.Wait()
	s.report()
}

// reportPlanUsage adds deltaBytes to the account's current cycle usage.
func reportPlanUsage(token, uuid, planID string, deltaBytes int64) error {
	payload, err := json.Marshal(planUsageRequest{
		UUID:       uuid,
		PlanID:     planID,
		DeltaBytes: deltaBytes,
	})
	if err != nil {
		return fmt.Errorf("marshal request body: %w", err)
	}
	req, err := http.NewRequest(http.MethodPost, planUsageAPIURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("http post: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read body: %w", err)
	}

	var apiResp planUsageResponse
	if unmarshalErr := json.Unmarshal(body, &apiResp); unmarshalErr != nil {
		return fmt.Errorf("unmarshal json (HTTP %s): %w: %s", resp.Status, unmarshalErr, string(body))
	}
	if resp.StatusCode != http.StatusOK || int(apiResp.Code) != 200 {
		return fmt.Errorf("plan usage API returned HTTP %s code %d: %s", resp.Status, int(apiResp.Code), string(body))
	}
	return nil
}

// trafficConn counts every byte read from the wrapped connection (upload when
// wrapping the client conn, download when wrapping the server conn) towards the
// account's quota and shared bandwidth bucket, then waits for tokens.
type trafficConn struct {
	net.Conn
	account *trafficAccount
	session *trafficSession
}

func (c *trafficConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.account.addTraffic(int64(n))
		if c.session != nil {
			c.session.addBytes(int64(n))
		}
		c.account.wait(int64(n))
	}
	return n, err
}
