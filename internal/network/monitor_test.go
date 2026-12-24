package network

import (
	"context"
	"testing"
	"time"
)

func TestMonitoringReadsOnlyNodesAndPreservesBlock(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	s, count := scripted(t, identity(), header(100, 100, 99, now), responder("node-2-0"),
		reply{method: "web3_clientVersion", wait: true}, responder("node-5-0"))
	s.now = func() time.Time { return now }
	s.rpcWindow = time.Minute
	first := checkBlock(t, s)
	s.SetMonitoring(true)
	s.sampleNode(context.Background(), false)
	monitored := s.Snapshot()
	if monitored.NodeLabel != "node-2-0" || monitored.NodeRPC.ResponseTimeMS == nil ||
		monitored.Block != first.Block || monitored.RPC != first.RPC || count.Load() != 3 {
		t.Fatalf("unexpected continuous sample: %+v", monitored)
	}
	s.sampleNode(context.Background(), false)
	now = now.Add(s.monitorInterval)
	s.sampleNode(context.Background(), false)
	timeout := s.Snapshot()
	if timeout.NodeRPC.Issue != "timeout" || timeout.NodeRPC.Timing.Phase != "first_byte" ||
		timeout.RepeatedNodeTimeout || timeout.NodeSuccessAgeSeconds == nil || *timeout.NodeSuccessAgeSeconds != 45 ||
		timeout.NodeLabel != "" || timeout.Block != first.Block || timeout.RPC != first.RPC ||
		s.Request() != time.Minute || count.Load() != 4 {
		t.Fatalf("node timeout affected the block or cooldown: %+v", timeout)
	}
	now = now.Add(time.Minute)
	s.sampleNode(context.Background(), false)
	if got := s.Snapshot(); got.NodeLabel != "node-5-0" || len(got.KnownNodes) != 2 || count.Load() != 5 {
		t.Fatalf("unexpected recovery: %+v", got)
	}
}

func TestNodeTimeoutWarningRequiresConsecutiveTimeouts(t *testing.T) {
	timeout := reply{method: "web3_clientVersion", wait: true}
	s, _ := scripted(t, timeout, timeout, responder("node-2-0"), timeout)
	now := time.Now()
	s.now = func() time.Time { return now }
	s.SetMonitoring(true)
	for i, repeated := range []bool{false, true, false, false} {
		s.sampleNode(context.Background(), false)
		got := s.Snapshot()
		if got.RepeatedNodeTimeout != repeated || (i < 2 && got.NodeSuccessAgeSeconds != nil) ||
			(i != 2 && got.NodeRPC.Issue != "timeout") || (i == 2 && got.NodeRPC.Issue != "") {
			t.Fatalf("check %d: %+v", i, got)
		}
		now = now.Add(2 * time.Minute)
	}
	if age := s.Snapshot().NodeSuccessAgeSeconds; age == nil || *age != 240 {
		t.Fatalf("expected age since recovery, got %v", age)
	}
}

func TestMonitoringConfirmsProgressOnALowerHead(t *testing.T) {
	stamp := time.Now().Truncate(time.Second)
	lower := header(105, 105, 104, stamp.Add(-24*time.Second))
	s, count := scripted(t, identity(), header(110, 110, 109, stamp.Add(-36*time.Second)),
		header(104, 104, 103, stamp.Add(-42*time.Second)), lower, lower,
		header(106, 306, 305, stamp.Add(-18*time.Second)), header(107, 307, 306, stamp.Add(-12*time.Second)))
	now := stamp
	s.now = func() time.Time { return now }
	s.rpcWindow = time.Minute
	first := checkBlock(t, s)
	for i := range 4 {
		now = now.Add(30 * time.Second)
		pending := checkBlock(t, s)
		if pending.DataStatus != "head_regressed" || pending.RPC.HTTPStatus != 200 ||
			pending.RepeatedHeadRegression != (i > 0) ||
			pending.Block != first.Block || pending.LastSuccessfulAt != first.LastSuccessfulAt {
			t.Fatalf("an unconfirmed lower head replaced a valid sample: %+v", pending)
		}
	}
	now = now.Add(30 * time.Second)
	recovered := checkBlock(t, s)
	if recovered.DataStatus != "valid" || recovered.RepeatedHeadRegression || recovered.Progress != "recovered" || recovered.Block.Height != 107 ||
		recovered.AverageBlockSeconds == nil || *recovered.AverageBlockSeconds != 6 ||
		recovered.BlockTimeIntervals != 1 || count.Load() != 7 {
		t.Fatalf("monitoring did not recover through regular head reads: %+v, requests=%d", recovered, count.Load())
	}
	s.SetMonitoring(false)
}

func TestHeadFreshnessUsesSuccessfulReadsInsteadOfBlockAge(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	head := header(100, 100, 99, now.Add(-65*time.Second))
	s, count := scripted(t, head, head, head, header(101, 101, 100, now.Add(130*time.Second)))
	s.now = func() time.Time { return now }
	s.rpcWindow = time.Minute
	s.latest.Store(&Snapshot{Enabled: true, ChainID: expectedChainID})
	s.SetMonitoring(true)
	for _, stale := range []bool{false, false, true, false} {
		checkBlock(t, s)
		got := s.Snapshot()
		if got.BlockStale != stale || got.DataStatus != "valid" || got.SampleAgeSeconds == nil || *got.SampleAgeSeconds != 0 {
			t.Fatalf("unexpected freshness after %d requests: %+v", count.Load(), got)
		}
		now = now.Add(s.monitorInterval)
		if s.Snapshot().BlockStale != stale {
			t.Fatal("reading the snapshot changed the warning")
		}
	}
	if count.Load() != 4 {
		t.Fatalf("unexpected request count: %d", count.Load())
	}
}

func TestFailedHeadRemainsVisibleAfterMonitoringStops(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	s, count := scripted(t, header(100, 100, 99, now.Add(-2*time.Second)),
		reply{method: "eth_getBlockByNumber", wait: true})
	s.now = func() time.Time { return now }
	s.latest.Store(&Snapshot{Enabled: true, ChainID: expectedChainID})
	s.SetMonitoring(true)
	checkBlock(t, s)
	now = now.Add(s.monitorInterval)
	checkBlock(t, s)
	now = now.Add(20 * time.Second)
	active := s.Snapshot()
	s.SetMonitoring(false)
	stopped := s.Snapshot()
	if count.Load() != 2 || !active.BlockStale || !stopped.BlockStale || stopped.HeadIssue != "timeout" ||
		*active.BlockAgeSeconds != 2 || *stopped.BlockAgeSeconds != 2 ||
		*active.SampleAgeSeconds != 65 || *stopped.SampleAgeSeconds != 65 {
		t.Fatalf("unexpected freshness after stopping: active=%+v stopped=%+v", active, stopped)
	}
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
	checkBlock(t, s)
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
	if got := s.RequestWithReason(); got.Duration != 56*time.Second || got.Upstream {
		t.Fatalf("manual round did not reserve the minimum number of requests: %+v", got)
	}
	s.SetMonitoring(true)
	if wait, ok := s.monitorDelay(); !ok || wait != 55*time.Second {
		t.Fatalf("monitoring did not share the budget: wait=%s enabled=%t", wait, ok)
	}
	now = now.Add(10 * time.Second)
	schedule := s.Snapshot().MonitoringSchedule
	if schedule == nil || schedule.RemainingMS != 45000 || schedule.TotalMS != 55000 {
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

func TestBlockRequestDuringNodeCheckIsQueued(t *testing.T) {
	node := responder("node-5-0")
	node.delay = 50 * time.Millisecond
	s, count := scripted(t, node, identity(), header(100, 100, 99, time.Now()))
	s.client.Timeout = time.Second
	s.SetMonitoring(true)
	done := make(chan struct{})
	go func() {
		s.sampleNode(context.Background(), false)
		close(done)
	}()
	deadline := time.Now().Add(time.Second)
	for count.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if count.Load() != 1 || s.Request() != 0 {
		t.Fatal("expected a queued block request")
	}
	<-done
	if !s.Snapshot().Observing || len(s.requests) != 1 {
		t.Fatal("the node check lost the requested block")
	}
	<-s.requests
	s.sampleBlock(context.Background(), false)
	got := s.Snapshot()
	if got.Observing || got.Block == nil || got.Block.Height != 100 || got.NodeLabel != "node-5-0" || count.Load() != 3 {
		t.Fatalf("unexpected block result: %+v", got)
	}
}

func TestAutomaticBlockChecksUseSeparateSlots(t *testing.T) {
	start := time.Now().Truncate(time.Second)
	now := start
	node := responder("node-2-0")
	s, count := scripted(t, node, node, identity(), node, header(100, 100, 99, start.Add(11*time.Minute)), node)
	s.now = func() time.Time { return now }
	s.rpcWindow = time.Minute
	s.SetMonitoring(true)
	ctx := context.Background()
	s.monitorOnce(ctx)
	now = start.Add(blockInterval)
	s.monitorOnce(ctx)
	if count.Load() != 2 || s.Snapshot().MonitoringSchedule.RemainingMS != 22500 {
		t.Fatal("expected a separate slot halfway to the next node")
	}
	now = now.Add(s.monitorInterval / 2)
	s.monitorOnce(ctx)
	if got := s.Snapshot(); got.ChainID != expectedChainID || got.Block != nil || count.Load() != 3 {
		t.Fatalf("chain verification must use its own slot: %+v", got)
	}
	now = now.Add(s.monitorInterval / 2)
	s.monitorOnce(ctx)
	now = now.Add(s.monitorInterval / 2)
	s.monitorOnce(ctx)
	if got := s.Snapshot(); got.Block == nil || got.Block.Height != 100 || !got.Monitoring ||
		got.NodeLabel != "node-2-0" || count.Load() != 5 || got.MonitoringSchedule.RemainingMS != 22500 {
		t.Fatalf("unexpected block result or changed node cadence: %+v", got)
	}
	now = now.Add(s.monitorInterval / 2)
	s.monitorOnce(ctx)
	if count.Load() != 6 || s.Snapshot().MonitoringSchedule.RemainingMS != 45000 {
		t.Fatal("the next block check should be deferred")
	}
}

func TestAutomaticBlockChecksSkipUnhealthyOrBusySlots(t *testing.T) {
	for _, busy := range []bool{false, true} {
		now := time.Now()
		node := reply{method: "web3_clientVersion", wait: true}
		if busy {
			node = responder("node-1-0")
		}
		s, count := scripted(t, node)
		s.now = func() time.Time { return now }
		s.rpcWindow = time.Minute
		s.SetMonitoring(true)
		now = now.Add(blockInterval)
		if busy {
			for range publicRPCPerMinute - 2 {
				if failed := s.admitRPC(context.Background()); failed != nil {
					t.Fatal(failed)
				}
			}
		}
		s.monitorOnce(context.Background())
		now = now.Add(s.monitorInterval / 2)
		s.monitorOnce(context.Background())
		if count.Load() != 1 || !s.blockSlot.IsZero() {
			t.Fatal("the block check should have been skipped")
		}
	}
}

func TestRepeatedUpstreamCooldowns(t *testing.T) {
	s := newSampler(true, "", nil)
	now := time.Now()
	s.now = func() time.Time { return now }
	for _, delay := range []time.Duration{time.Minute, 120 * time.Second, 240 * time.Second, 240 * time.Second} {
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

func TestNodeHistoryAndResponseBodyTimeout(t *testing.T) {
	s, count := scripted(t, responder("node-1-0"), reply{method: "web3_clientVersion", delay: time.Second})
	directory := t.TempDir()
	if err := s.restoreNodeHistory(directory); err != nil {
		t.Fatal(err)
	}
	s.sampleNode(context.Background(), true)
	got := s.Snapshot()
	if got.NodeRPC.Timing.FirstByte == nil || got.NodeRPC.Timing.TLS == nil || got.NodeRPC.Timing.TCP == nil ||
		got.NodeRPC.Timing.Phase != "complete" || got.NodeLabel != "node-1-0" {
		t.Fatalf("missing node timings: %+v", got.NodeRPC)
	}
	s.sampleNode(context.Background(), true)
	timeout := s.Snapshot()
	if timeout.NodeRPC.Issue != "timeout" || timeout.NodeRPC.Timing.Phase != "body" ||
		timeout.NodeRPC.HTTPStatus != 200 || timeout.NodeRPC.Timing.FirstByte == nil || count.Load() != 2 {
		t.Fatalf("expected a response body timeout: %+v", timeout.NodeRPC)
	}
	reopened := newSampler(false, s.endpoint, s.client)
	if err := reopened.restoreNodeHistory(directory); err != nil {
		t.Fatal(err)
	}
	saved := reopened.Snapshot().KnownNodes
	if len(saved) != 1 || saved[0] != got.KnownNodes[0] {
		t.Fatalf("node history did not survive reload: %+v", saved)
	}
}
