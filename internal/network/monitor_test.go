package network

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestMonitoringReadsOnlyHeadAndKeepsLastValidSample(t *testing.T) {
	base := time.Now().Add(-40 * time.Second)
	rateLimited := reply{method: "eth_getBlockByNumber", status: http.StatusTooManyRequests, header: "120"}
	s, count := scripted(t, identity(), header(100, 100, 99, base),
		header(102, 102, 101, base.Add(12*time.Second)), responder("node-2-0"),
		header(104, 104, 103, base.Add(24*time.Second)), reply{method: "eth_getBlockByNumber", wait: true}, rateLimited)
	s.monitorInterval = 180 * time.Millisecond
	runSampler(t, s)
	first := finished(t, s, nil)
	if first.Monitoring || count.Load() != 4 {
		t.Fatal("continuous monitoring must start off")
	}
	s.SetMonitoring(true)
	s.SetMonitoring(true)
	monitored := finished(t, s, first.LastAttemptAt)
	if !monitored.Monitoring || monitored.Block.Height != 104 || monitored.Progress != "advanced" ||
		monitored.AverageBlockSeconds == nil || *monitored.AverageBlockSeconds != 6 ||
		monitored.BlockTimeIntervals != 2 || len(monitored.KnownNodes) != 1 ||
		!monitored.KnownNodes[0].LastSeen.Equal(first.KnownNodes[0].LastSeen) {
		t.Fatalf("unexpected continuous sample: %+v", monitored)
	}
	timeout := finished(t, s, monitored.LastAttemptAt)
	if timeout.DataStatus != "timeout" || timeout.RPC.HTTPStatus != 0 || timeout.Block != monitored.Block ||
		timeout.LastSuccessfulAt != monitored.LastSuccessfulAt || timeout.AverageBlockSeconds != monitored.AverageBlockSeconds {
		t.Fatalf("timeout was misclassified or replaced the last valid data: %+v", timeout)
	}
	throttled := finished(t, s, timeout.LastAttemptAt)
	if throttled.DataStatus != "rate_limited" || throttled.Block != monitored.Block ||
		throttled.LastSuccessfulAt != monitored.LastSuccessfulAt || s.Request() < 119*time.Second {
		t.Fatalf("upstream cooldown did not preserve the sample and apply to manual refresh: %+v", throttled)
	}
	s.SetMonitoring(false)
	if s.Snapshot().Monitoring {
		t.Fatal("monitoring is still enabled after stopping")
	}
	s.SetMonitoring(true)
	s.SetMonitoring(false)
	time.Sleep(2 * s.monitorInterval)
	if count.Load() != 7 {
		t.Fatalf("unexpected calls after stop or during cooldown: %d", count.Load())
	}
}

func TestMonitoringConfirmsProgressOnALowerHead(t *testing.T) {
	stamp := time.Now().Truncate(time.Second)
	lower := header(105, 105, 104, stamp.Add(-24*time.Second))
	s, count := scripted(t, identity(), header(108, 108, 107, stamp.Add(-48*time.Second)),
		header(110, 110, 109, stamp.Add(-36*time.Second)), responder("node-2-0"),
		header(104, 104, 103, stamp.Add(-42*time.Second)), lower, lower,
		header(106, 306, 305, stamp.Add(-18*time.Second)), header(107, 307, 306, stamp.Add(-12*time.Second)))
	s.monitorInterval = 120 * time.Millisecond
	runSampler(t, s)
	first := finished(t, s, nil)
	if !s.SetMonitoring(true) {
		t.Fatal("monitoring was rejected after the observation finished")
	}
	attempt := first.LastAttemptAt
	for range 4 {
		pending := finished(t, s, attempt)
		if pending.DataStatus != "head_regressed" || pending.RPC.HTTPStatus != 200 ||
			pending.Block != first.Block || pending.LastSuccessfulAt != first.LastSuccessfulAt {
			t.Fatalf("an unconfirmed lower head replaced a valid sample: %+v", pending)
		}
		attempt = pending.LastAttemptAt
	}
	recovered := finished(t, s, attempt)
	if recovered.DataStatus != "valid" || recovered.Progress != "recovered" || recovered.Block.Height != 107 ||
		recovered.AverageBlockSeconds == nil || *recovered.AverageBlockSeconds != 6 ||
		recovered.BlockTimeIntervals != 1 || count.Load() != 9 {
		t.Fatalf("monitoring did not recover through regular head reads: %+v, requests=%d", recovered, count.Load())
	}
	s.SetMonitoring(false)
}

func TestMonitoringLabelsThePreviousAverageAfterASamplingGap(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	s, _ := scripted(t, header(125, 125, 124, now.Add(-time.Second)))
	s.now = func() time.Time { return now }
	next := *s.latest.Load()
	next.ChainID = expectedChainID
	old := now.Add(-2 * time.Minute)
	next.Block = &Block{Height: 100, Timestamp: old}
	next.LastSuccessfulAt = &old
	measureBlockTime(&next, Block{Height: 99, Timestamp: old.Add(-6 * time.Second)}, *next.Block, old)
	s.latest.Store(&next)
	s.SetMonitoring(true)
	s.monitorOnce(context.Background())
	got := s.Snapshot()
	if got.DataStatus != "valid" || got.Block.Height != 125 || got.LastSuccessfulAt.Equal(old) ||
		got.AverageBlockSeconds == nil || *got.AverageBlockSeconds != 6 || !got.BlockTimeStale {
		t.Fatalf("a successful head after a gap must retain and label the previous average: %+v", got)
	}
}

func TestObservationBlocksMonitoringStartButAllowsStop(t *testing.T) {
	s := newSampler(true, "", nil)
	if !s.SetMonitoring(true) || s.Request() != 0 {
		t.Fatal("could not start monitoring followed by an observation")
	}
	if !s.SetMonitoring(false) || s.Snapshot().Monitoring {
		t.Fatal("stopping monitoring during an observation should succeed")
	}
	if s.SetMonitoring(true) || s.Snapshot().Monitoring || !s.Snapshot().Observing {
		t.Fatal("an active observation must prevent starting monitoring")
	}
}

func TestSharedRPCRollingBudget(t *testing.T) {
	s := newSampler(true, "", nil)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	ctx := context.Background()
	for range publicRPCPerMinute {
		if failed := s.admitRPC(ctx); failed != nil {
			t.Fatalf("call within budget was denied: %+v", failed)
		}
		now = now.Add(time.Second)
	}
	if failed := s.admitRPC(ctx); failed == nil || failed.status != "budget_wait" {
		t.Fatalf("a sixth request was accepted: %+v", failed)
	}
	if got := s.RequestWithReason(); got.Duration != 57*time.Second || got.Upstream {
		t.Fatalf("manual round did not reserve the minimum number of requests: %+v", got)
	}
	s.SetMonitoring(true)
	if wait, ok := s.monitorDelay(); !ok || wait != 56*time.Second {
		t.Fatalf("monitoring did not share the budget: wait=%s enabled=%t", wait, ok)
	}
	now = now.Add(10 * time.Second)
	schedule := s.Snapshot().MonitoringSchedule
	if schedule == nil || schedule.RemainingMS != 46000 || schedule.TotalMS != 56000 {
		t.Fatalf("snapshot did not expose the remaining budget wait: %+v", schedule)
	}
	now = now.Add(45 * time.Second)
	if failed := s.admitRPC(ctx); failed != nil {
		t.Fatalf("rolling window did not reopen: %+v", failed)
	}
	s.pauseRPC(2 * time.Minute)
	if wait := s.RequestWithReason(); !wait.Upstream || wait.Duration != 2*time.Minute {
		t.Fatalf("manual refresh did not report the upstream cooldown: %+v", wait)
	}
	if wait, _ := s.monitorDelay(); wait != 2*time.Minute {
		t.Fatalf("upstream Retry-After lost to local budget: %s", wait)
	}
	schedule = s.Snapshot().MonitoringSchedule
	if schedule == nil || schedule.RemainingMS != 120000 || schedule.TotalMS != 175000 {
		t.Fatalf("snapshot did not include the upstream cooldown: %+v", schedule)
	}
	s.SetMonitoring(false)
	if s.Snapshot().MonitoringSchedule != nil {
		t.Fatal("snapshot still exposes a schedule after stopping")
	}
}

func TestRefreshSharesInFlightMonitorHead(t *testing.T) {
	stamp := time.Now().Add(-10 * time.Second)
	first := header(100, 100, 99, stamp)
	first.delay = 50 * time.Millisecond
	s, count := scripted(t, first, header(101, 101, 100, stamp.Add(6*time.Second)), responder("node-1-0"))
	s.rpcWindow = time.Minute
	s.duration = time.Second
	s.client.Timeout = time.Second
	s.latest.Store(&Snapshot{Enabled: true, ChainID: expectedChainID})
	for range 3 {
		if failed := s.admitRPC(context.Background()); failed != nil {
			t.Fatal(failed)
		}
	}
	s.SetMonitoring(true)
	done := make(chan struct{})
	go func() {
		s.monitorOnce(context.Background())
		close(done)
	}()
	deadline := time.Now().Add(time.Second)
	for count.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if count.Load() != 1 || s.Request() != 0 {
		t.Fatal("refresh should need only one additional request while the first head is in flight")
	}
	s.SetMonitoring(false)
	<-done
	<-s.requests
	s.observe(context.Background())
	got := s.Snapshot()
	if got.Observing || got.Monitoring || got.Block == nil || got.Block.Height != 101 ||
		got.AverageBlockSeconds == nil || *got.AverageBlockSeconds != 6 || count.Load() != 2 {
		t.Fatalf("the observation did not reuse the monitoring head: %+v, calls=%d", got, count.Load())
	}
}

func TestRepeatedUpstreamCooldowns(t *testing.T) {
	s := newSampler(true, "", nil)
	now := time.Now()
	s.now = func() time.Time { return now }
	for _, delay := range []time.Duration{time.Minute, 90 * time.Second, 180 * time.Second, 180 * time.Second} {
		s.pauseRPC(0)
		if wait := s.RequestWithReason(); !wait.Upstream || wait.Duration != delay {
			t.Fatalf("expected a shared cooldown of %s, got %+v", delay, wait)
		}
		now = now.Add(delay)
	}
	s.resetBackoffLocked(now)
	s.pauseRPC(0)
	if wait := s.Request(); wait != time.Minute {
		t.Fatalf("successful sampling should reset escalation: %+v", wait)
	}
}

func TestCachedParentNeedsNoRemainingRPCBudget(t *testing.T) {
	stamp := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	head := header(100, 100, 99, stamp)
	s, count := scripted(t, head, head)
	s.rpcWindow = time.Minute
	s.latest.Store(&Snapshot{Enabled: true, ChainID: expectedChainID})
	s.lastParent = &Block{Height: 99, Hash: head.result.(map[string]string)["parentHash"], Timestamp: stamp.Add(-6 * time.Second)}
	for range publicRPCPerMinute - 2 {
		if failed := s.admitRPC(context.Background()); failed != nil {
			t.Fatal(failed)
		}
	}
	runSampler(t, s)
	got := finished(t, s, nil)
	if got.AverageBlockSeconds == nil || *got.AverageBlockSeconds != 6 || count.Load() != 2 || s.rpcWait(1) == 0 {
		t.Fatalf("expected a local interval with no remaining RPC budget: %+v, calls=%d", got, count.Load())
	}
}

func TestManualObservationReservesParentLookupOverNodeLabel(t *testing.T) {
	stamp := time.Now().Add(-10 * time.Second)
	head := header(100, 100, 99, stamp)
	s, count := scripted(t, head, head, parentHeader(99, 99, 98, stamp.Add(-6*time.Second)))
	s.rpcWindow = time.Minute
	s.duration = 2 * time.Second
	next := *s.latest.Load()
	next.ChainID = expectedChainID
	s.latest.Store(&next)
	for range 2 {
		if failed := s.admitRPC(context.Background()); failed != nil {
			t.Fatalf("could not account for earlier head reads: %+v", failed)
		}
	}
	runSampler(t, s)
	observation := finished(t, s, nil)
	if observation.AverageBlockSeconds == nil || *observation.AverageBlockSeconds != 6 || count.Load() != 3 {
		t.Fatalf("remaining budget was not used for a block interval: %+v, calls=%d", observation, count.Load())
	}
	if observation.LastAttemptAt.Sub(observation.observationStart) >= s.duration {
		t.Fatal("the completed observation waited for its deadline")
	}
}
