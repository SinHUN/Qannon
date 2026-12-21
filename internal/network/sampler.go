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

type Sampler struct {
	latest      atomic.Pointer[Snapshot]
	client      *http.Client
	endpoint    string
	now         func() time.Time
	duration    time.Duration
	secondDelay time.Duration
	requestID   uint64
	history     nodeHistory

	mu              sync.Mutex
	requests        chan struct{}
	retryUntil      time.Time
	recentRPC       []time.Time
	rpcWindow       time.Duration
	monitoring      bool
	monitorWake     chan struct{}
	monitorCancel   context.CancelFunc
	monitorInterval time.Duration
	nextMonitorAt   time.Time
	monitorWaitFrom time.Time
	monitorFailures int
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
		rpcWindow: time.Minute, monitorInterval: 45 * time.Second, monitorWake: make(chan struct{}, 1),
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

// Request starts a round or joins the active round. A positive duration is a shared budget wait.
func (s *Sampler) Request() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := *s.latest.Load()
	if !next.Enabled || next.Observing {
		return 0
	}
	now := s.now()
	needed := 2
	if next.ChainID == 0 {
		needed++
	}
	if delay := s.rpcWaitLocked(now, needed); delay > 0 {
		return delay
	}
	if s.monitorCancel != nil {
		s.monitorCancel()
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
	return 0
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
	next.RPC = &RPCReading{}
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
		if ctx.Err() != nil || s.rpcWait(1) > 0 {
			return
		}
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

	if failed := s.verifyChain(ctx, &next); failed != nil {
		record(failed)
	} else {
		firstCompletedAt := sample()
		// Prefer a usable block interval over an early node label when the rolling budget is tight.
		if s.rpcWait(3) == 0 {
			sampleResponder()
		}
		if s.rpcWait(1) == 0 {
			timer := time.NewTimer(max(0, firstCompletedAt.Add(s.secondDelay).Sub(s.now())))
			select {
			case <-ctx.Done():
			case <-timer.C:
				if ctx.Err() == nil {
					sample()
					if first != nil && next.AverageBlockSeconds == nil && s.rpcWait(1) == 0 && ctx.Err() == nil {
						// Spend the final request on the exact parent when the two head reads could not produce an interval.
						head := *next.Block
						parentBlock, failed := s.readBlock(ctx, &next, "eth_getBlockByHash", []any{head.parentHash, false})
						switch {
						case failed != nil:
							next.BlockTimeIssue = failed.status
						case parentBlock.Height != head.Height-1 || parentBlock.Hash != head.parentHash:
							next.BlockTimeIssue = "head_inconsistent"
						default:
							measureBlockTime(&next, parentBlock, head, s.now())
						}
						s.publish(next)
					} else {
						sampleResponder()
					}
				}
			}
			timer.Stop()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next.Observing = false
	s.monitorWaitFrom = s.now()
	now := s.monitorWaitFrom.UTC()
	next.LastAttemptAt = &now
	s.publish(next)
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
