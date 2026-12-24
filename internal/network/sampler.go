package network

import (
	"context"
	"encoding/hex"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	expectedChainID    = 1121
	observationWindow  = 60 * time.Second
	secondSampleDelay  = 24 * time.Second
	staleAge           = 45 * time.Second
	monitoringStaleAge = time.Minute
)

var responderPattern = regexp.MustCompile(`(?:^|/)QAN-NODE-(node-[0-9]{1,8}-[0-9]{1,8})(?:/|$)`)

type Snapshot struct {
	Enabled             bool                `json:"enabled"`
	Name                string              `json:"name"`
	ChainID             uint64              `json:"chainId,omitempty"`
	RPC                 *RPCReading         `json:"rpc,omitempty"`
	KnownNodes          []ObservedNode      `json:"knownNodes,omitempty"`
	NodeHistoryError    bool                `json:"nodeHistoryError,omitempty"`
	DataStatus          string              `json:"dataStatus"`
	Progress            string              `json:"progress"`
	Observing           bool                `json:"observing"`
	Monitoring          bool                `json:"monitoring"`
	MonitoringSchedule  *MonitoringSchedule `json:"monitoringSchedule,omitempty"`
	ObservationElapsed  int                 `json:"observationElapsed"`
	Block               *Block              `json:"block,omitempty"`
	BlockAgeSeconds     *int64              `json:"blockAgeSeconds,omitempty"`
	BlockStale          bool                `json:"blockStale"`
	AverageBlockSeconds *float64            `json:"averageBlockSeconds,omitempty"`
	BlockTimeIntervals  uint64              `json:"blockTimeIntervals,omitempty"`
	BlockTimeIssue      string              `json:"blockTimeIssue,omitempty"`
	BlockTimeStale      bool                `json:"blockTimeStale,omitempty"`
	LastSuccessfulAt    *time.Time          `json:"lastSuccessfulAt,omitempty"`
	LastAttemptAt       *time.Time          `json:"lastAttemptAt,omitempty"`
	observationStart    time.Time
	averageSampledAt    time.Time
	lowerHead           *Block
}

type MonitoringSchedule struct {
	RemainingMS int64 `json:"remainingMs"`
	TotalMS     int64 `json:"totalMs"`
}

type RPCReading struct {
	Issue          string `json:"issue,omitempty"`
	HTTPStatus     int    `json:"httpStatus,omitempty"`
	ResponseTimeMS *int64 `json:"responseTimeMs,omitempty"`
}

type Block struct {
	Height     uint64    `json:"height,string"`
	Hash       string    `json:"hash"`
	Timestamp  time.Time `json:"timestamp"`
	Explorer   string    `json:"explorer"`
	parentHash string
}

func (b Block) hasParent(parent *Block) bool {
	return parent != nil && b.Height > 0 && parent.Height == b.Height-1 && parent.Hash == b.parentHash
}

type Sampler struct {
	latest      atomic.Pointer[Snapshot]
	client      *http.Client
	endpoint    string
	now         func() time.Time
	duration    time.Duration
	secondDelay time.Duration
	rpcSpacing  time.Duration
	requestID   uint64
	history     nodeHistory
	lastParent  *Block

	mu               sync.Mutex
	requests         chan struct{}
	retryUntil       time.Time
	throttleFailures int
	recentRPC        []time.Time
	rpcWindow        time.Duration
	monitoring       bool
	monitorWake      chan struct{}
	monitorCancel    context.CancelFunc
	monitorRequests  int
	monitorInterval  time.Duration
	nextMonitorAt    time.Time
	monitorWaitFrom  time.Time
	monitorFailures  int
}

func NewSampler(enabled bool, stateDirectory string) *Sampler {
	s := newSampler(enabled, rpcURL, &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	})
	if err := s.restoreNodeHistory(stateDirectory); err != nil {
		log.Printf("RPC node history: %v", err)
	}
	return s
}

func (s *Sampler) restoreNodeHistory(directory string) error {
	history, err := loadNodeHistory(directory)
	s.history = history
	next := *s.latest.Load()
	next.KnownNodes = slices.Clone(history.nodes)
	next.NodeHistoryError = err != nil
	s.latest.Store(&next)
	return err
}

func newSampler(enabled bool, endpoint string, client *http.Client) *Sampler {
	s := &Sampler{
		endpoint: endpoint, client: client, now: time.Now,
		duration: observationWindow, secondDelay: secondSampleDelay, requests: make(chan struct{}, 1),
		rpcSpacing: time.Second,
		rpcWindow:  time.Minute, monitorInterval: 45 * time.Second, monitorWake: make(chan struct{}, 1),
	}
	s.latest.Store(&Snapshot{
		Enabled: enabled, Name: "QAN TestNet", DataStatus: "pending", Progress: "unobserved",
	})
	return s
}

func (s *Sampler) Run(ctx context.Context) {
	if !s.latest.Load().Enabled {
		return
	}
	s.Request()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		var monitor <-chan time.Time
		if delay, enabled := s.monitorDelay(); enabled {
			timer.Reset(delay)
			monitor = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-s.requests:
			if ctx.Err() == nil {
				s.observe(ctx)
			}
		case <-s.monitorWake:
		case <-monitor:
			s.monitorOnce(ctx)
		}
		timer.Stop()
	}
}

// Request returns the delay before a new observation can start.
func (s *Sampler) Request() time.Duration {
	return s.RequestWithReason().Duration
}

// RequestWithReason starts a round or joins the active round, including an in-flight monitoring read.
func (s *Sampler) RequestWithReason() RefreshWait {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := *s.latest.Load()
	if !next.Enabled || next.Observing {
		return RefreshWait{}
	}
	now := s.now()
	needed := 2
	if next.ChainID == 0 {
		needed++
	}
	if s.monitorCancel != nil {
		needed -= s.monitorRequests
	}
	if delay := s.rpcWaitLocked(now, needed); delay > 0 {
		return RefreshWait{Duration: delay, Upstream: now.Before(s.retryUntil)}
	}
	next.Observing = true
	next.observationStart = now
	next.DataStatus = "pending"
	next.Progress = "unobserved"
	next.RPC = nil
	next.AverageBlockSeconds = nil
	next.BlockTimeIntervals = 0
	next.BlockTimeIssue = ""
	next.lowerHead = nil
	s.latest.Store(&next)
	s.requests <- struct{}{}
	return RefreshWait{}
}

func (s *Sampler) Snapshot() Snapshot {
	s.mu.Lock()
	now := s.now()
	result := *s.latest.Load()
	result.Monitoring = s.monitoring
	if result.Monitoring && !result.Observing && s.monitorCancel == nil {
		delay, _ := s.monitorDelayLocked(now)
		total := max(delay, now.Add(delay).Sub(s.monitorWaitFrom))
		result.MonitoringSchedule = &MonitoringSchedule{RemainingMS: delay.Milliseconds(), TotalMS: total.Milliseconds()}
	}
	s.mu.Unlock()
	if result.Observing {
		elapsed := max(0, min(s.duration, now.Sub(result.observationStart)))
		result.ObservationElapsed = int(elapsed / time.Second)
	}
	if result.Block != nil {
		at := *result.LastSuccessfulAt
		limit := staleAge
		if result.Monitoring {
			at = now
			limit = monitoringStaleAge
		}
		age := max(0, at.Sub(result.Block.Timestamp))
		seconds := int64(age / time.Second)
		result.BlockAgeSeconds = &seconds
		result.BlockStale = age >= limit
	}
	result.BlockTimeStale = result.Monitoring && result.AverageBlockSeconds != nil &&
		(now.Sub(result.averageSampledAt) > observationWindow || result.BlockTimeIssue != "")
	return result
}

func (s *Sampler) observe(parent context.Context) {
	next := *s.latest.Load()
	ctx, cancel := context.WithDeadline(parent, next.observationStart.Add(s.duration))
	defer cancel()
	var first *Block

	record := func(failed *failure) {
		if failed != nil {
			if first == nil {
				next.DataStatus = failed.status
			}
		} else {
			now := s.now().UTC()
			next.DataStatus = "valid"
			next.LastSuccessfulAt = &now
			if first == nil {
				first = next.Block
			} else {
				measureBlockTime(&next, *first, *next.Block, now)
			}
		}
		s.publish(next)
	}
	sample := func() time.Time {
		_, failed := s.sample(ctx, &next, first)
		completedAt := s.now()
		if failed != nil {
			next.BlockTimeIssue = failed.status
		}
		record(failed)
		return completedAt
	}
	sampleResponder := func() {
		var version string
		if failed := s.call(ctx, &next, "web3_clientVersion", []any{}, &version); failed == nil {
			if match := responderPattern.FindStringSubmatch(version); match != nil {
				if err := s.history.remember(match[1], s.now()); err != nil {
					log.Printf("RPC node history: %v", err)
					next.NodeHistoryError = true
				} else if s.history.path != "" {
					next.NodeHistoryError = false
				}
				next.KnownNodes = slices.Clone(s.history.nodes)
			}
		}
		s.publish(next)
	}

	firstCompletedAt := s.now()
	if next.RPC != nil {
		// Monitoring already completed the first attempt for this observation.
		if next.DataStatus == "valid" {
			first = next.Block
			firstCompletedAt = *next.LastSuccessfulAt
		}
	} else {
		next.RPC = &RPCReading{}
		if failed := s.verifyChain(ctx, &next); failed != nil {
			record(failed)
		} else {
			firstCompletedAt = sample()
		}
	}
	if next.ChainID != 0 && next.RPC.Issue != "rpc_error" && s.waitForRPC(ctx, firstCompletedAt.Add(s.secondDelay)) {
		secondCompletedAt := sample()
		if first != nil && next.RPC.Issue != "rpc_error" {
			if next.AverageBlockSeconds == nil {
				s.sampleParent(ctx, &next)
			} else if s.waitForRPC(ctx, secondCompletedAt.Add(s.rpcSpacing)) {
				sampleResponder()
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next.Observing = false
	s.monitorWaitFrom = s.now()
	if next.DataStatus == "valid" {
		s.resetBackoffLocked(s.monitorWaitFrom)
	}
	if due := s.monitorWaitFrom.Add(s.monitorInterval); s.monitoring && due.After(s.nextMonitorAt) {
		s.nextMonitorAt = due
	}
	now := s.monitorWaitFrom.UTC()
	next.LastAttemptAt = &now
	s.publish(next)
}

func (s *Sampler) waitForRPC(ctx context.Context, at time.Time) bool {
	if ctx.Err() != nil || s.rpcWait(1) > 0 {
		return false
	}
	timer := time.NewTimer(max(0, at.Sub(s.now())))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func (s *Sampler) sampleParent(ctx context.Context, next *Snapshot) {
	head := *next.Block
	if head.hasParent(s.lastParent) {
		measureBlockTime(next, *s.lastParent, head, s.now())
		s.publish(*next)
		return
	}
	if !s.waitForRPC(ctx, s.now().Add(s.rpcSpacing)) {
		return
	}
	parent, failed := s.readBlock(ctx, next, "eth_getBlockByHash", []any{head.parentHash, false})
	switch {
	case failed != nil:
		next.BlockTimeIssue = failed.status
	case !head.hasParent(&parent):
		next.BlockTimeIssue = "head_inconsistent"
	default:
		s.lastParent = &parent
		measureBlockTime(next, parent, head, s.now())
	}
	s.publish(*next)
}

func (s *Sampler) verifyChain(ctx context.Context, next *Snapshot) *failure {
	if next.ChainID != 0 {
		return nil
	}
	var identity string
	if failed := s.call(ctx, next, "eth_chainId", []any{}, &identity); failed != nil {
		return failed
	}
	actual, err := quantity(identity)
	if err != nil {
		return &failure{status: "invalid_response"}
	}
	if actual != expectedChainID {
		return &failure{status: "wrong_chain"}
	}
	next.ChainID = actual
	if !s.waitForRPC(ctx, s.now().Add(s.rpcSpacing)) {
		if ctx.Err() != nil {
			return transportFailure(ctx.Err())
		}
		return &failure{status: "budget_wait"}
	}
	return nil
}

func (s *Sampler) publish(next Snapshot) {
	rpc := *next.RPC
	next.RPC = &rpc
	s.latest.Store(&next)
}

func (s *Sampler) sample(ctx context.Context, next *Snapshot, first *Block) (Block, *failure) {
	block, failed := s.readBlock(ctx, next, "eth_getBlockByNumber", []any{"latest", false})
	if failed != nil {
		return Block{}, failed
	}
	height := block.Height
	previous := next.Block
	if height == 0 || (previous != nil && height < previous.Height) {
		return block, &failure{status: "head_regressed"}
	}
	if previous != nil {
		switch {
		case height == previous.Height:
			if block.Hash != previous.Hash || !block.Timestamp.Equal(previous.Timestamp) || block.parentHash != previous.parentHash {
				return block, &failure{status: "head_inconsistent"}
			}
		case !block.Timestamp.After(previous.Timestamp):
			return block, &failure{status: "invalid_block"}
		case height == previous.Height+1 && block.parentHash != previous.Hash:
			return block, &failure{status: "head_inconsistent"}
		}
		if block.hasParent(previous) {
			s.lastParent = previous
		}
	}
	switch {
	case first == nil:
		next.Progress = "observed"
	case height == first.Height:
		next.Progress = "unchanged"
	default:
		next.Progress = "advanced"
	}
	next.Block = &block
	return block, nil
}

func (s *Sampler) readBlock(ctx context.Context, next *Snapshot, method string, params []any) (Block, *failure) {
	var raw struct {
		Number     string `json:"number"`
		Hash       string `json:"hash"`
		ParentHash string `json:"parentHash"`
		Timestamp  string `json:"timestamp"`
	}
	if failed := s.call(ctx, next, method, params, &raw); failed != nil {
		return Block{}, failed
	}
	height, numberErr := quantity(raw.Number)
	epoch, timeErr := quantity(raw.Timestamp)
	if numberErr != nil || timeErr != nil || epoch == 0 || epoch > uint64(s.now().Add(10*time.Second).Unix()) ||
		!validHash(raw.Hash) || !validHash(raw.ParentHash) {
		return Block{}, &failure{status: "invalid_block"}
	}
	return Block{
		Height: height, Hash: strings.ToLower(raw.Hash), Timestamp: time.Unix(int64(epoch), 0).UTC(),
		Explorer: "https://testnet.qanscan.com/block/" + strconv.FormatUint(height, 10), parentHash: strings.ToLower(raw.ParentHash),
	}, nil
}

func measureBlockTime(next *Snapshot, first, last Block, sampledAt time.Time) {
	elapsed := last.Timestamp.Sub(first.Timestamp)
	if last.Height <= first.Height || elapsed <= 0 || elapsed > observationWindow {
		next.BlockTimeIssue = "incomparable_blocks"
		return
	}
	intervals := last.Height - first.Height
	average := elapsed.Seconds() / float64(intervals)
	next.AverageBlockSeconds = &average
	next.averageSampledAt = sampledAt
	next.BlockTimeIntervals = intervals
	next.BlockTimeIssue = ""
}

func validHash(value string) bool {
	if len(value) != 66 || !strings.HasPrefix(value, "0x") {
		return false
	}
	_, err := hex.DecodeString(value[2:])
	return err == nil
}
