package network

import (
	"context"
	"log"
	"slices"
	"time"
)

// SetMonitoring reports whether the requested state was accepted.
func (s *Sampler) SetMonitoring(enabled bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.latest.Load()
	if !next.Enabled {
		return false
	}
	if s.monitoring == enabled {
		return true
	}
	if enabled && next.Observing {
		return false
	}
	s.monitoring = enabled
	if enabled {
		s.monitorWaitFrom = s.now()
		if s.nextBlockAt.IsZero() {
			s.nextBlockAt = s.monitorWaitFrom.Add(blockInterval)
		}
	} else {
		s.blockSlot = time.Time{}
	}
	if !enabled && s.monitorCancel != nil {
		s.monitorCancel()
		s.monitorCancel = nil
	}
	select {
	case s.monitorWake <- struct{}{}:
	default:
	}
	return true
}

func (s *Sampler) monitorDelay() (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.monitorDelayLocked(s.now())
}

func (s *Sampler) monitorDelayLocked(now time.Time) (time.Duration, bool) {
	next := s.latest.Load()
	if !s.monitoring || next.Observing {
		return 0, false
	}
	due := s.nextMonitorAt
	if !s.blockSlot.IsZero() && now.Before(due) {
		due = s.blockSlot
	}
	return max(0, due.Sub(now), s.rpcWaitLocked(now, 1)), true
}

// Use a single slot between two node checks for either chain verification or a block.
func (s *Sampler) monitorOnce(parent context.Context) {
	s.mu.Lock()
	now := s.now()
	if delay, enabled := s.monitorDelayLocked(now); !enabled || delay > 0 || parent.Err() != nil {
		s.mu.Unlock()
		return
	}
	if s.blockSlot.IsZero() || !now.Before(s.nextMonitorAt) {
		s.mu.Unlock()
		s.sampleNode(parent, false)
		return
	}
	s.blockSlot = time.Time{}
	if s.rpcWaitLocked(now, 2) > 0 || s.nextMonitorAt.Sub(now) < chainAndBlockTimeout {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	s.monitorCancel = cancel
	next := *s.latest.Load()
	next.Observing = true
	next.observationStart = now
	s.latest.Store(&next)
	s.mu.Unlock()
	s.sampleBlock(ctx, true)
}

// Startup and continuous monitoring use one responder request each.
func (s *Sampler) sampleNode(parent context.Context, startup bool) {
	s.mu.Lock()
	if !startup {
		if delay, enabled := s.monitorDelayLocked(s.now()); !enabled || delay > 0 {
			s.mu.Unlock()
			return
		}
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	s.monitorCancel = cancel
	s.mu.Unlock()

	var version string
	reading := &RPCReading{}
	failed := s.call(ctx, reading, monitorTimeout, "web3_clientVersion", []any{}, &version)
	completed := s.now()
	now := completed.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.monitorCancel = nil
	if ctx.Err() != nil {
		return
	}
	// A block request may have been queued while the node was responding.
	next := *s.latest.Load()
	next.RepeatedNodeTimeout = failed != nil && failed.status == "timeout" &&
		next.NodeRPC != nil && next.NodeRPC.Issue == "timeout"
	next.NodeRPC = reading
	next.NodeCheckedAt = &now
	next.NodeLabel = ""
	if failed != nil {
		reading.Issue = failed.status
	} else {
		next.lastNodeSuccess = now
		s.resetBackoffLocked(completed)
		if match := responderPattern.FindStringSubmatch(version); match != nil {
			next.NodeLabel = match[1]
			if err := s.history.remember(next.NodeLabel, now); err != nil {
				log.Printf("RPC node history: %v", err)
				next.NodeHistoryError = true
			} else {
				next.NodeHistoryError = false
			}
			next.KnownNodes = slices.Clone(s.history.nodes)
		}
	}
	s.monitorWaitFrom = completed
	s.nextMonitorAt = completed.Add(s.monitorInterval)
	s.blockSlot = time.Time{}
	slot := completed.Add(s.monitorInterval / 2)
	if s.monitoring && failed == nil && !next.Observing && !slot.Before(s.nextBlockAt) && s.rpcWaitLocked(completed, 2) == 0 {
		s.blockSlot = slot
	}
	s.latest.Store(&next)
}

func (s *Sampler) sampleBlock(ctx context.Context, automatic bool) {
	next := *s.latest.Load()
	previous, previousAt := next.Block, next.LastSuccessfulAt
	candidate := next.lowerHead
	next.lowerHead = nil
	needsChain := next.ChainID == 0
	failed := s.verifyChain(ctx, &next)
	chainOnly := automatic && needsChain && failed == nil
	if !automatic && needsChain && failed == nil && !s.waitForRPC(ctx, s.now().Add(s.rpcSpacing)) {
		failed = &failure{status: "budget_wait"}
	}
	var block Block
	if failed == nil && !chainOnly {
		block, failed = s.sample(ctx, &next)
	}
	completedAt := s.now()
	now := completedAt.UTC()

	// A lower head is provisional until the next block check shows progress on it.
	if failed != nil && failed.status == "head_regressed" && block.Height > 0 &&
		previous != nil && block.Timestamp.After(previous.Timestamp) {
		if candidate != nil && next.LastAttemptAt != nil && now.Sub(*next.LastAttemptAt) <= observationWindow &&
			block.Height > candidate.Height && block.Timestamp.After(candidate.Timestamp) &&
			(block.Height-candidate.Height != 1 || block.parentHash == candidate.Hash) {
			previous, previousAt = candidate, next.LastAttemptAt
			next.Block = &block
			next.Progress = "recovered"
			next.AverageBlockSeconds = nil
			next.AverageSampledAt = nil
			next.BlockTimeIntervals = 0
			next.BlockTimeIssue = ""
			failed = nil
		} else {
			next.lowerHead = &block
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	next.Observing = false
	s.blockSlot = time.Time{}
	if automatic {
		s.monitorCancel = nil
		if ctx.Err() != nil {
			previous := *s.latest.Load()
			previous.Observing = false
			s.latest.Store(&previous)
			return
		}
	}
	if chainOnly {
		next.DataStatus = "pending"
		s.latest.Store(&next)
		return
	}
	s.nextBlockAt = completedAt.Add(blockInterval)
	next.LastAttemptAt = &now
	if next.ChainID != 0 {
		next.recordHead(previous, failed, now)
	}
	if failed != nil {
		next.DataStatus = failed.status
	} else {
		s.resetBackoffLocked(completedAt)
		next.DataStatus = "valid"
		if previous != nil && next.Block.Height > previous.Height && now.Sub(*previousAt) <= observationWindow {
			measureBlockTime(&next, *previous, *next.Block, now)
		}
	}
	s.latest.Store(&next)
}
