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
	s.duration = 240 * time.Millisecond
	s.secondDelay = 120 * time.Millisecond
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

func parentHeader(height, hash, parent uint64, stamp time.Time) reply {
	block := header(height, hash, parent, stamp)
	block.method = "eth_getBlockByHash"
	block.params = fmt.Sprintf(`["0x%064x",false]`, hash)
	return block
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
	s, count := scripted(t,
		identity(), initial, header(106, 106, 105, base.Add(36*time.Second)), responder("node-5-0"),
		header(107, 107, 106, base.Add(42*time.Second)), header(108, 108, 107, base.Add(48*time.Second)), responder("node-5-0"),
	)
	directory := t.TempDir()
	if err := s.restoreNodeHistory(directory); err != nil {
		t.Fatal(err)
	}
	runSampler(t, s)
	deadline := time.Now().Add(time.Second)
	for !s.Snapshot().Observing {
		if time.Now().After(deadline) {
			t.Fatal("startup observation did not begin")
		}
		time.Sleep(3 * time.Millisecond)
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

	var firstSample *time.Time
	for time.Now().Before(deadline) {
		snapshot := s.Snapshot()
		if snapshot.Block != nil && snapshot.Block.Height == 100 {
			firstSample = snapshot.LastSuccessfulAt
			break
		}
		time.Sleep(3 * time.Millisecond)
	}
	first := finished(t, s, nil)
	if first.Block == nil || first.Block.Height != 106 || first.Progress != "advanced" ||
		first.AverageBlockSeconds == nil || *first.AverageBlockSeconds != 6 || first.BlockTimeIntervals != 6 ||
		len(first.KnownNodes) != 1 || count.Load() != 4 {
		t.Fatalf("unexpected startup result: %+v, upstream calls: %d", first, count.Load())
	}
	if firstSample == nil || first.LastSuccessfulAt.Sub(*firstSample) < s.secondDelay-5*time.Millisecond {
		t.Fatal("the second block read did not wait for the first block response")
	}

	time.Sleep(s.duration + 30*time.Millisecond)
	if count.Load() != 4 || s.Snapshot().Observing {
		t.Fatal("the sampler continued querying after the startup window")
	}
	if s.Request() != 0 {
		t.Fatal("an idle sampler should accept an explicit observation")
	}
	second := finished(t, s, first.LastAttemptAt)
	if second.Block.Height != 108 || second.DataStatus != "valid" ||
		second.AverageBlockSeconds == nil || *second.AverageBlockSeconds != 6 || second.BlockTimeIntervals != 1 ||
		len(second.KnownNodes) != 1 || count.Load() != 7 {
		t.Fatalf("the second observation did not reuse the chain ID: %+v, upstream calls: %d", second, count.Load())
	}
	reopened := newSampler(false, s.endpoint, s.client)
	if err := reopened.restoreNodeHistory(directory); err != nil {
		t.Fatal(err)
	}
	saved := reopened.Snapshot().KnownNodes
	if len(saved) != 1 || saved[0].Label != "node-5-0" ||
		!saved[0].FirstSeen.Equal(first.KnownNodes[0].FirstSeen) ||
		!saved[0].LastSeen.After(first.KnownNodes[0].LastSeen) {
		t.Fatalf("node history did not survive refresh and reload: %+v", saved)
	}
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
		{"genesis", header(0, 1, 0, base), "head_regressed"},
		{"regressed head", header(99, 99, 98, base), "head_regressed"},
		{"conflicting parent", header(101, 101, 50, base.Add(6*time.Second)), "head_inconsistent"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			block := header(100, 100, 99, base)
			client := reply{method: "web3_clientVersion", result: "Geth/v1.17.3-stable/linux-amd64/go1.26.4"}
			nextBlock := header(101, 101, 100, base.Add(6*time.Second))
			s, count := scripted(t, identity(), block, nextBlock, client, tt.bad, tt.bad)
			runSampler(t, s)
			before := finished(t, s, nil)
			time.Sleep(s.rpcWait(publicRPCPerMinute))
			s.Request()
			after := finished(t, s, before.LastAttemptAt)
			if before.Block == nil || before.Progress != "advanced" || before.AverageBlockSeconds == nil ||
				after.Block != before.Block || after.LastSuccessfulAt != before.LastSuccessfulAt ||
				after.DataStatus != tt.status || len(after.KnownNodes) != 0 || count.Load() != 6 {
				t.Fatalf("the last valid sample was lost or failure misclassified: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestWrongChainAndRateLimitDoNotProbeAgain(t *testing.T) {
	t.Run("wrong chain", func(t *testing.T) {
		s, count := scripted(t, reply{method: "eth_chainId", result: "0x1"})
		runSampler(t, s)
		got := finished(t, s, nil)
		if got.ChainID != 0 || got.Block != nil || got.DataStatus != "wrong_chain" || count.Load() != 1 {
			t.Fatalf("unexpected chain was accepted: %+v", got)
		}
	})
	t.Run("rate limit", func(t *testing.T) {
		s, count := scripted(t, identity(), reply{method: "eth_getBlockByNumber", status: 429, header: "90"})
		runSampler(t, s)
		got := finished(t, s, nil)
		delay := s.Request()
		if got.DataStatus != "rate_limited" || got.RPC.HTTPStatus != 429 || count.Load() != 2 || delay < 89*time.Second || delay > 90*time.Second {
			t.Fatalf("rate limit did not stop the round and set a cooldown: status=%q calls=%d wait=%v", got.DataStatus, count.Load(), delay)
		}
	})
	t.Run("rate limit on node label", func(t *testing.T) {
		base := time.Now().Add(-10 * time.Second)
		s, count := scripted(t, identity(), header(100, 100, 99, base), header(101, 101, 100, base.Add(6*time.Second)),
			reply{method: "web3_clientVersion", status: 429, header: "90"})
		runSampler(t, s)
		got := finished(t, s, nil)
		if got.DataStatus != "valid" || got.Block == nil || count.Load() != 4 || s.Request() < 89*time.Second {
			t.Fatalf("node label failure did not preserve the block and end the round: result=%+v calls=%d", got, count.Load())
		}
	})
}

func TestTimedOutSecondHeadUsesVerifiedParent(t *testing.T) {
	base := time.Now().Add(-10 * time.Second)
	first := header(100, 100, 99, base)
	parent := parentHeader(99, 99, 98, base.Add(-6*time.Second))
	parent.delay = 45 * time.Millisecond
	s, count := scripted(t, identity(), first,
		reply{method: "eth_getBlockByNumber", wait: true}, parent)
	s.duration = 400 * time.Millisecond
	runSampler(t, s)
	got := finished(t, s, nil)
	if got.DataStatus != "valid" || got.Block == nil || got.Block.Height != 100 ||
		got.AverageBlockSeconds == nil || *got.AverageBlockSeconds != 6 || got.BlockTimeIntervals != 1 ||
		got.RPC.HTTPStatus != 200 || got.RPC.ResponseTimeMS == nil || *got.RPC.ResponseTimeMS < parent.delay.Milliseconds() ||
		len(got.KnownNodes) != 0 || count.Load() != 4 {
		t.Fatalf("the parent lookup lost the valid result: snapshot=%+v rpc=%+v calls=%d", got, got.RPC, count.Load())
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
			runSampler(t, s)
			got := finished(t, s, nil)
			wait := s.RequestWithReason()
			if got.DataStatus != tt.status || count.Load() != 2 || !wait.Upstream ||
				wait.Duration < tt.wait-time.Second || wait.Duration > tt.wait {
				t.Fatalf("status=%s calls=%d wait=%+v", got.DataStatus, count.Load(), wait)
			}
		})
	}
}

func TestParentTimeoutClearsPreviousRPCReading(t *testing.T) {
	head := header(100, 100, 99, time.Now().Add(-10*time.Second))
	s, count := scripted(t, identity(), head, head, reply{method: "eth_getBlockByHash", wait: true})
	s.duration = time.Second
	runSampler(t, s)
	got := finished(t, s, nil)
	if count.Load() != 4 || got.BlockTimeIssue != "timeout" || got.RPC.Issue != "timeout" ||
		got.RPC.HTTPStatus != 0 || got.RPC.ResponseTimeMS != nil {
		t.Fatalf("timeout retained the previous RPC reading: %+v", got.RPC)
	}
}

func TestRefreshReusesVerifiedParent(t *testing.T) {
	base := time.Now().Add(-20 * time.Second).Truncate(time.Second)
	previous := header(100, 100, 99, base)
	head := header(101, 101, 100, base.Add(6*time.Second))
	parent := parentHeader(100, 100, 99, base)
	for _, tt := range []struct {
		name    string
		initial []reply
	}{
		{"previous head", []reply{identity(), previous, head, responder("node-1-0")}},
		{"previous parent lookup", []reply{identity(), head, head, parent}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, count := scripted(t, append(tt.initial, head, head)...)
			s.secondDelay = 20 * time.Millisecond
			runSampler(t, s)
			first := finished(t, s, nil)
			if first.AverageBlockSeconds == nil || *first.AverageBlockSeconds != 6 || count.Load() != 4 {
				t.Fatalf("unexpected initial observation: %+v, calls=%d", first, count.Load())
			}
			time.Sleep(s.rpcWait(publicRPCPerMinute))
			if s.Request() != 0 {
				t.Fatal("refresh was denied")
			}
			got := finished(t, s, first.LastAttemptAt)
			if got.AverageBlockSeconds == nil || *got.AverageBlockSeconds != 6 || got.BlockTimeIntervals != 1 ||
				got.BlockTimeIssue != "" || got.Progress != "unchanged" || count.Load() != 6 {
				t.Fatalf("refresh did not reuse the parent: %+v, calls=%d", got, count.Load())
			}
		})
	}
}

func TestParentCacheRequiresMatchingHashAndHeight(t *testing.T) {
	base := time.Now().Add(-10 * time.Second)
	head := header(101, 101, 100, base)
	parent := parentHeader(100, 100, 99, base.Add(-6*time.Second))
	for _, tt := range []struct {
		name   string
		cached Block
	}{
		{"different hash", Block{Height: 100, Hash: fmt.Sprintf("0x%064x", 98), Timestamp: base.Add(-3 * time.Second)}},
		{"different height", Block{Height: 99, Hash: fmt.Sprintf("0x%064x", 100), Timestamp: base.Add(-3 * time.Second)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, count := scripted(t, identity(), head, head, parent)
			s.lastParent = &tt.cached
			runSampler(t, s)
			got := finished(t, s, nil)
			if got.AverageBlockSeconds == nil || *got.AverageBlockSeconds != 6 || count.Load() != 4 {
				t.Fatalf("expected a fresh lookup for a mismatched parent: %+v, calls=%d", got, count.Load())
			}
		})
	}
}

func TestParentLookupRejectsDifferentHash(t *testing.T) {
	base := time.Now().Add(-10 * time.Second)
	head := header(100, 100, 99, base)
	parent := parentHeader(99, 99, 98, base.Add(-6*time.Second))
	parent.result.(map[string]string)["hash"] = fmt.Sprintf("0x%064x", 123)
	s, count := scripted(t, identity(), head, head, parent)
	runSampler(t, s)
	got := finished(t, s, nil)
	if got.AverageBlockSeconds != nil || got.BlockTimeIssue != "head_inconsistent" ||
		got.Block == nil || got.Block.Height != 100 || count.Load() != 4 {
		t.Fatalf("unexpected result with an unrelated parent: %+v", got)
	}
}
