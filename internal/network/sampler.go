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
	blockInterval      = 10 * time.Minute
	unchangedHeadLimit = 2
)

var responderPattern = regexp.MustCompile(`(?:^|/)QAN-NODE-(node-[0-9]{1,8}-[0-9]{1,8})(?:/|$)`)

type Snapshot struct {
	Enabled                bool                `json:"enabled"`
	Name                   string              `json:"name"`
	ChainID                uint64              `json:"chainId,omitempty"`
	RPC                    *RPCReading         `json:"rpc,omitempty"`
	NodeRPC                *RPCReading         `json:"nodeRpc,omitempty"`
	NodeCheckedAt          *time.Time          `json:"nodeCheckedAt,omitempty"`
	NodeSuccessAgeSeconds  *int64              `json:"nodeSuccessAgeSeconds,omitempty"`
	RepeatedNodeTimeout    bool                `json:"repeatedNodeTimeout,omitempty"`
	NodeLabel              string              `json:"nodeLabel,omitempty"`
	ChainRPC               *RPCReading         `json:"chainRpc,omitempty"`
	KnownNodes             []ObservedNode      `json:"knownNodes,omitempty"`
	NodeHistoryError       bool                `json:"nodeHistoryError,omitempty"`
	DataStatus             string              `json:"dataStatus"`
	Progress               string              `json:"progress"`
	Observing              bool                `json:"observing"`
	Monitoring             bool                `json:"monitoring"`
	MonitoringSchedule     *MonitoringSchedule `json:"monitoringSchedule,omitempty"`
	ObservationElapsed     int                 `json:"observationElapsed"`
	Block                  *Block              `json:"block,omitempty"`
	BlockAgeSeconds        *int64              `json:"blockAgeSeconds,omitempty"`
	BlockStale             bool                `json:"blockStale"`
	HeadIssue              string              `json:"headIssue,omitempty"`
	RepeatedHeadRegression bool                `json:"repeatedHeadRegression,omitempty"`
	SampleAgeSeconds       *int64              `json:"sampleAgeSeconds,omitempty"`
	AverageBlockSeconds    *float64            `json:"averageBlockSeconds,omitempty"`
	AverageSampledAt       *time.Time          `json:"averageSampledAt,omitempty"`
	BlockTimeIntervals     uint64              `json:"blockTimeIntervals,omitempty"`
	BlockTimeIssue         string              `json:"blockTimeIssue,omitempty"`
	BlockTimeStale         bool                `json:"blockTimeStale,omitempty"`
	LastSuccessfulAt       *time.Time          `json:"lastSuccessfulAt,omitempty"`
	LastAttemptAt          *time.Time          `json:"lastAttemptAt,omitempty"`
	observationStart       time.Time
	lastNodeSuccess        time.Time
	lowerHead              *Block
	unchangedReads         int
}

type MonitoringSchedule struct {
	RemainingMS int64 `json:"remainingMs"`
	TotalMS     int64 `json:"totalMs"`
}

type RPCReading struct {
	Timing         *rpcTiming `json:"timing,omitempty"`
	Issue          string     `json:"issue,omitempty"`
	HTTPStatus     int        `json:"httpStatus,omitempty"`
	ResponseTimeMS *int64     `json:"responseTimeMs,omitempty"`
}

type Block struct {
	Height     uint64    `json:"height,string"`
	Hash       string    `json:"hash"`
	Timestamp  time.Time `json:"timestamp"`
	Explorer   string    `json:"explorer"`
	parentHash string
}

type Sampler struct {
	latest     atomic.Pointer[Snapshot]
	client     *http.Client
	endpoint   string
	now        func() time.Time
	rpcSpacing time.Duration
	requestID  uint64
	history    nodeHistory

	mu               sync.Mutex
	requests         chan struct{}
	retryUntil       time.Time
	throttleFailures int
	recentRPC        []time.Time
	rpcWindow        time.Duration
	monitoring       bool
	monitorWake      chan struct{}
	monitorCancel    context.CancelFunc
	monitorInterval  time.Duration
	nextMonitorAt    time.Time
	nextBlockAt      time.Time
	blockSlot        time.Time
	monitorWaitFrom  time.Time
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
		requests:   make(chan struct{}, 1),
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
	s.sampleNode(ctx, true)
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
				s.sampleBlock(ctx, false)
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

// RequestWithReason queues a block check or joins the active block check.
func (s *Sampler) RequestWithReason() RefreshWait {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := *s.latest.Load()
	if !next.Enabled || next.Observing {
		return RefreshWait{}
	}
	now := s.now()
	needed := 1
	if next.ChainID == 0 {
		needed++
	}
	if delay := s.rpcWaitLocked(now, needed); delay > 0 {
		return RefreshWait{Duration: delay, Upstream: now.Before(s.retryUntil)}
	}
	next.Observing = true
	next.observationStart = now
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
		elapsed := max(0, min(observationWindow, now.Sub(result.observationStart)))
		result.ObservationElapsed = int(elapsed / time.Second)
	}
	if !result.lastNodeSuccess.IsZero() {
		seconds := int64(max(0, now.Sub(result.lastNodeSuccess)) / time.Second)
		result.NodeSuccessAgeSeconds = &seconds
	}
	if result.LastSuccessfulAt != nil {
		seconds := int64(max(0, now.Sub(*result.LastSuccessfulAt)) / time.Second)
		result.SampleAgeSeconds = &seconds
	}
	if result.Block != nil && result.LastSuccessfulAt != nil {
		at := *result.LastSuccessfulAt
		age := max(0, at.Sub(result.Block.Timestamp))
		seconds := int64(age / time.Second)
		result.BlockAgeSeconds = &seconds
		result.BlockStale = result.HeadIssue != "" || result.unchangedReads >= unchangedHeadLimit
	}
	result.BlockTimeStale = result.AverageSampledAt != nil &&
		(result.HeadIssue != "" || result.LastSuccessfulAt == nil || !result.AverageSampledAt.Equal(*result.LastSuccessfulAt) ||
			now.Sub(*result.AverageSampledAt) > observationWindow)
	return result
}

// Count completed head reads, independently of browser polling and optional RPC calls.
func (next *Snapshot) recordHead(previous *Block, failed *failure, now time.Time) {
	next.RepeatedHeadRegression = previous != nil && failed != nil &&
		failed.status == "head_regressed" && next.HeadIssue == "head_regressed"
	if failed != nil {
		next.HeadIssue = failed.status
		next.unchangedReads = 0
		return
	}
	next.HeadIssue = ""
	next.LastSuccessfulAt = &now
	if previous != nil && previous.Height == next.Block.Height {
		next.unchangedReads++
	} else {
		next.unchangedReads = 0
	}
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

func (s *Sampler) verifyChain(ctx context.Context, next *Snapshot) *failure {
	if next.ChainID != 0 {
		return nil
	}
	var identity string
	next.ChainRPC = &RPCReading{}
	if failed := s.call(ctx, next.ChainRPC, chainAndBlockTimeout, "eth_chainId", []any{}, &identity); failed != nil {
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
	return nil
}

func (s *Sampler) sample(ctx context.Context, next *Snapshot) (Block, *failure) {
	block, failed := s.readBlock(ctx, next)
	if failed != nil {
		return Block{}, failed
	}
	height := block.Height
	previous := next.Block
	if height == 0 {
		return block, &failure{status: "invalid_block"}
	}
	if previous != nil && height < previous.Height {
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
	}
	switch {
	case previous == nil:
		next.Progress = "observed"
	case height == previous.Height:
		next.Progress = "unchanged"
	default:
		next.Progress = "advanced"
	}
	next.Block = &block
	return block, nil
}

func (s *Sampler) readBlock(ctx context.Context, next *Snapshot) (Block, *failure) {
	var raw struct {
		Number     string `json:"number"`
		Hash       string `json:"hash"`
		ParentHash string `json:"parentHash"`
		Timestamp  string `json:"timestamp"`
	}

	next.RPC = &RPCReading{}
	if failed := s.call(ctx, next.RPC, chainAndBlockTimeout, "eth_getBlockByNumber", []any{"latest", false}, &raw); failed != nil {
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
	next.AverageSampledAt = &sampledAt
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
