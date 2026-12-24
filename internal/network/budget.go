package network

import (
	"context"
	"time"
)

const publicRPCPerMinute = 5

type RefreshWait struct {
	Duration time.Duration
	Upstream bool
}

func (s *Sampler) rpcWait(needed int) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rpcWaitLocked(s.now(), needed)
}

func (s *Sampler) rpcWaitLocked(now time.Time, needed int) time.Duration {
	for len(s.recentRPC) > 0 && !now.Before(s.recentRPC[0].Add(s.rpcWindow)) {
		s.recentRPC = s.recentRPC[1:]
	}
	wait := max(0, s.retryUntil.Sub(now))
	if excess := len(s.recentRPC) + needed - publicRPCPerMinute; excess > 0 {
		wait = max(wait, s.recentRPC[excess-1].Add(s.rpcWindow).Sub(now))
	}
	return wait
}

func (s *Sampler) admitRPC(ctx context.Context) *failure {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return transportFailure(err)
	}
	now := s.now()
	if s.rpcWaitLocked(now, 1) > 0 {
		return &failure{status: "budget_wait"}
	}
	s.recentRPC = append(s.recentRPC, now)
	if s.monitorCancel != nil {
		s.monitorRequests++
	}
	return nil
}

func (s *Sampler) pauseRPC(delay time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.throttleFailures = min(s.throttleFailures+1, 3)
	backoff := max(time.Minute, 45*time.Second<<(s.throttleFailures-1))
	until := s.now().Add(max(backoff, delay))
	if until.After(s.retryUntil) {
		s.retryUntil = until
	}
}

// A successful round clears the escalation only if no later RPC triggered a cooldown.
func (s *Sampler) resetBackoffLocked(now time.Time) {
	if !now.Before(s.retryUntil) {
		s.throttleFailures = 0
	}
}
