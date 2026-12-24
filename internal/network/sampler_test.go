package network

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type reply struct {
	method string
	params string
	result any
	status int
	header string
	body   string
	wait   bool
	delay  time.Duration
}

func scripted(t *testing.T, replies ...reply) (*Sampler, *atomic.Int32) {
	t.Helper()
	var count atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := int(count.Add(1)) - 1
		if index >= len(replies) {
			t.Errorf("unexpected upstream request %d", index+1)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		expected := replies[index]
		var request struct {
			Method string          `json:"method"`
			ID     uint64          `json:"id"`
			Params json.RawMessage `json:"params"`
		}
		err := json.NewDecoder(r.Body).Decode(&request)
		if err != nil || r.Method != http.MethodPost || request.Method != expected.method ||
			(expected.params != "" && string(request.Params) != expected.params) {
			t.Errorf("request %d: method=%q params=%s error=%v", index+1, request.Method, request.Params, err)
		}
		if expected.wait {
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
				t.Error("timed-out request was not canceled")
			}
			return
		}
		if expected.header != "" {
			w.Header().Set("Retry-After", expected.header)
		}
		w.Header().Set("Content-Type", "application/json")
		if expected.status != 0 {
			w.WriteHeader(expected.status)
		}
		if expected.delay > 0 {
			w.(http.Flusher).Flush()
			select {
			case <-time.After(expected.delay):
			case <-r.Context().Done():
				return
			}
		}
		if expected.body != "" {
			fmt.Fprint(w, expected.body)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": expected.result})
	}))
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 100 * time.Millisecond
	s := newSampler(true, server.URL, client)
	s.rpcSpacing = 0
	s.rpcWindow = 90 * time.Millisecond
	return s, &count
}

func identity() reply { return reply{method: "eth_chainId", params: "[]", result: "0x461"} }

func responder(label string) reply {
	return reply{
		method: "web3_clientVersion", params: "[]",
		result: "Geth/QAN-NODE-" + label + "/v1.17.3-stable/linux-amd64/go1.26.4",
	}
}

func header(height, hash, parent uint64, stamp time.Time) reply {
	return reply{
		method: "eth_getBlockByNumber", params: `["latest",false]`,
		result: map[string]string{
			"number": fmt.Sprintf("0x%x", height), "hash": fmt.Sprintf("0x%064x", hash),
			"parentHash": fmt.Sprintf("0x%064x", parent), "timestamp": fmt.Sprintf("0x%x", stamp.Unix()),
		},
	}
}

func runSampler(t *testing.T, s *Sampler) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.Run(ctx)
}

func finished(t *testing.T, s *Sampler, previous *time.Time) Snapshot {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got := s.Snapshot()
		if !got.Observing && got.LastAttemptAt != nil && got.LastAttemptAt != previous {
			return got
		}
		time.Sleep(3 * time.Millisecond)
	}
	t.Fatal("observation did not finish")
	return Snapshot{}
}

func TestObservationStartsOnceAndRefreshesOnlyOnRequest(t *testing.T) {
	base := time.Now().Add(-45 * time.Second).Truncate(time.Second)
	initial := header(100, 100, 99, base)
	initial.delay = 45 * time.Millisecond
	s, count := scripted(t, responder("node-1-0"), identity(), initial, header(106, 106, 105, base.Add(36*time.Second)))
	runSampler(t, s)
	deadline := time.Now().Add(time.Second)
	for s.Snapshot().NodeCheckedAt == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	startup := s.Snapshot()
	if startup.NodeLabel != "node-1-0" || startup.Block != nil || startup.ChainID != 0 || count.Load() != 1 {
		t.Fatalf("unexpected startup: %+v, calls=%d", startup, count.Load())
	}
	if s.Request() != 0 {
		t.Fatal("block request rejected")
	}
	var readers sync.WaitGroup
	for range 24 {
		readers.Go(func() {
			for range 10 {
				s.Snapshot()
				if s.Request() != 0 {
					t.Error("an active observation must be shared")
				}
			}
		})
	}
	readers.Wait()
	first := finished(t, s, nil)
	if first.Block == nil || first.Block.Height != 100 || first.AverageBlockSeconds != nil ||
		first.NodeRPC != startup.NodeRPC || count.Load() != 3 {
		t.Fatalf("unexpected first block: %+v, calls=%d", first, count.Load())
	}
	if s.Request() != 0 {
		t.Fatal("an idle sampler should accept an explicit observation")
	}
	second := finished(t, s, first.LastAttemptAt)
	if second.Block.Height != 106 || second.DataStatus != "valid" ||
		second.AverageBlockSeconds == nil || *second.AverageBlockSeconds != 6 || second.BlockTimeIntervals != 6 ||
		second.AverageSampledAt == nil || !second.AverageSampledAt.Equal(*second.LastSuccessfulAt) ||
		second.NodeRPC != startup.NodeRPC || count.Load() != 4 {
		t.Fatalf("expected a single head refresh and a locally measured average: %+v, calls=%d", second, count.Load())
	}
}

func checkBlock(t *testing.T, s *Sampler) Snapshot {
	t.Helper()
	if s.Request() != 0 {
		t.Fatal("block request rejected")
	}
	<-s.requests
	s.sampleBlock(context.Background(), false)
	return s.Snapshot()
}

func TestInvalidResponsesKeepLastSuccessfulSnapshot(t *testing.T) {
	base := time.Now().Add(-60 * time.Second).Truncate(time.Second)
	tests := []struct {
		name   string
		bad    reply
		status string
	}{
		{"broken JSON", reply{method: "eth_getBlockByNumber", body: "{"}, "invalid_response"},
		{"wrong envelope ID", reply{method: "eth_getBlockByNumber", body: `{"jsonrpc":"2.0","id":999,"result":{}}`}, "invalid_response"},
		{"oversized body", reply{method: "eth_getBlockByNumber", body: strings.Repeat("x", maxResponseBytes+1)}, "invalid_response"},
		{"null block", reply{method: "eth_getBlockByNumber", params: `["latest",false]`}, "missing_block"},
		{"genesis", header(0, 1, 0, base), "invalid_block"},
		{"regressed head", header(99, 99, 98, base), "head_regressed"},
		{"conflicting parent", header(101, 101, 50, base.Add(6*time.Second)), "head_inconsistent"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			block := header(100, 100, 99, base)
			s, count := scripted(t, identity(), block, tt.bad)
			before := checkBlock(t, s)
			after := checkBlock(t, s)
			if before.Block == nil || before.Progress != "observed" || before.AverageBlockSeconds != nil ||
				after.Block != before.Block || after.LastSuccessfulAt != before.LastSuccessfulAt ||
				after.DataStatus != tt.status || len(after.KnownNodes) != 0 || count.Load() != 3 {
				t.Fatalf("the last valid sample was lost or failure misclassified: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestWrongChainAndRateLimitDoNotProbeAgain(t *testing.T) {
	t.Run("wrong chain", func(t *testing.T) {
		s, count := scripted(t, reply{method: "eth_chainId", result: "0x1"})
		got := checkBlock(t, s)
		if got.ChainID != 0 || got.Block != nil || got.DataStatus != "wrong_chain" || count.Load() != 1 {
			t.Fatalf("unexpected chain was accepted: %+v", got)
		}
	})
	t.Run("rate limit", func(t *testing.T) {
		s, count := scripted(t, identity(), reply{method: "eth_getBlockByNumber", status: 429, header: "90"})
		got := checkBlock(t, s)
		delay := s.Request()
		if got.DataStatus != "rate_limited" || got.RPC.HTTPStatus != 429 || count.Load() != 2 || delay < 89*time.Second || delay > 90*time.Second {
			t.Fatalf("rate limit did not stop the round and set a cooldown: status=%q calls=%d wait=%v", got.DataStatus, count.Load(), delay)
		}
	})
}

func TestTimeoutStopsRoundAndBlocksManualRefresh(t *testing.T) {
	for _, tt := range []struct {
		name    string
		replies []reply
	}{
		{"chain", []reply{{method: "eth_chainId", wait: true}}},
		{"head", []reply{identity(), {method: "eth_getBlockByNumber", wait: true}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, count := scripted(t, tt.replies...)
			got := checkBlock(t, s)
			wait := s.RequestWithReason()
			reading := got.RPC
			if tt.name == "chain" {
				reading = got.ChainRPC
			}
			if reading == nil || reading.Timing == nil || reading.Timing.Phase != "first_byte" || reading.Timing.FirstByte != nil ||
				got.DataStatus != "timeout" || got.Block != nil || int(count.Load()) != len(tt.replies) ||
				(got.RPC == nil) != (tt.name == "chain") || !wait.Upstream || wait.Duration < 59*time.Second || wait.Duration > time.Minute {
				t.Fatalf("unexpected timeout: %+v, calls=%d, wait=%+v", got, count.Load(), wait)
			}
			s.SetMonitoring(true)
			if delay, enabled := s.monitorDelay(); !enabled || delay < 59*time.Second {
				t.Fatalf("monitoring ignored the timeout: %s", delay)
			}
		})
	}
}

func TestOverloadStopsRoundWithoutFurtherProbes(t *testing.T) {
	for _, tt := range []struct {
		name   string
		bad    reply
		status string
		wait   time.Duration
	}{
		{"503 without Retry-After", reply{method: "eth_getBlockByNumber", status: 503}, "unavailable", time.Minute},
		{"RPC rate limit", reply{method: "eth_getBlockByNumber", header: "120", body: `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"Too many requests"}}`}, "rate_limited", 120 * time.Second},
		{"RPC limit", reply{method: "eth_getBlockByNumber", body: `{"jsonrpc":"2.0","id":2,"error":{"code":-32005,"message":"Limit exceeded"}}`}, "limit_exceeded", time.Minute},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, count := scripted(t, identity(), tt.bad)
			s.rpcWindow = time.Minute
			got := checkBlock(t, s)
			wait := s.RequestWithReason()
			if got.DataStatus != tt.status || count.Load() != 2 || !wait.Upstream ||
				wait.Duration < tt.wait-time.Second || wait.Duration > tt.wait {
				t.Fatalf("status=%s calls=%d wait=%+v", got.DataStatus, count.Load(), wait)
			}
		})
	}
}
