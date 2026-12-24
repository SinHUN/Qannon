package network

import (
	"context"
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
	}
	if !enabled && s.monitorCancel != nil && !next.Observing {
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
	needed := 1
	if next.ChainID == 0 {
		needed++
	}
	return max(0, s.nextMonitorAt.Sub(now), s.rpcWaitLocked(now, needed)), true
}

func (s *Sampler) monitorOnce(parent context.Context) {
	s.mu.Lock()
	if delay, enabled := s.monitorDelayLocked(s.now()); !enabled || delay > 0 || parent.Err() != nil {
		s.mu.Unlock()
		return
	}
	next := *s.latest.Load()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	s.monitorCancel = cancel
	s.monitorRequests = 0
	s.mu.Unlock()

	previous := next.Block
	previousAt := next.LastSuccessfulAt
	candidate := next.lowerHead
	next.lowerHead = nil
	next.RPC = &RPCReading{}
	failed := s.verifyChain(ctx, &next)
	var block Block
	if failed == nil {
		block, failed = s.sample(ctx, &next, previous)
	}
	completedAt := s.now()
	now := completedAt.UTC()

	// A lower head is provisional until the next regular sample shows progress on it.
	if failed != nil && failed.status == "head_regressed" && block.Height > 0 &&
		previous != nil && block.Timestamp.After(previous.Timestamp) {
		if candidate != nil && next.LastAttemptAt != nil && now.Sub(*next.LastAttemptAt) <= observationWindow &&
			block.Height > candidate.Height && block.Timestamp.After(candidate.Timestamp) &&
			(block.Height-candidate.Height != 1 || block.parentHash == candidate.Hash) {
			previous, previousAt = candidate, next.LastAttemptAt
			if block.hasParent(candidate) {
				s.lastParent = candidate
			}
			next.Block = &block
			next.Progress = "recovered"
			next.AverageBlockSeconds = nil
			next.BlockTimeIntervals = 0
			next.BlockTimeIssue = ""
			failed = nil
		} else {
			next.lowerHead = &block
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.monitorCancel = nil
	s.monitorWaitFrom = completedAt
	if ctx.Err() != nil {
		s.nextMonitorAt = completedAt.Add(s.monitorInterval)
		return
	}
	shared := *s.latest.Load()
	if shared.Observing {
		// The queued observation owns this attempt, even if monitoring was stopped meanwhile.
		shared.ChainID = next.ChainID
		shared.RPC = next.RPC
		if failed != nil {
			shared.DataStatus = failed.status
			shared.BlockTimeIssue = failed.status
		} else {
			shared.Block = next.Block
			shared.LastSuccessfulAt = &now
			shared.DataStatus = "valid"
			shared.Progress = "observed"
		}
		s.publish(shared)
		return
	}
	next.LastAttemptAt = &now
	previousFailures := s.monitorFailures
	s.monitorFailures = 0
	if failed != nil {
		next.DataStatus = failed.status
		switch failed.status {
		case "timeout", "unavailable", "rate_limited":
			s.monitorFailures = min(previousFailures+1, 3)
		}
	} else {
		s.resetBackoffLocked(completedAt)
		next.DataStatus = "valid"
		next.LastSuccessfulAt = &now
		if previous != nil && next.Block.Height > previous.Height {
			if now.Sub(*previousAt) <= observationWindow {
				measureBlockTime(&next, *previous, *next.Block, now)
			}
		}
	}
	s.nextMonitorAt = completedAt.Add(s.monitorInterval << max(0, s.monitorFailures-1))
	s.publish(next)
}
