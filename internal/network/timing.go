package network

import (
	"crypto/tls"
	"net/http/httptrace"
	"sync"
	"time"
)

type rpcTiming struct {
	Phase     string `json:"phase"`
	DNS       *int64 `json:"dnsMs,omitempty"`
	TCP       *int64 `json:"tcpMs,omitempty"`
	TLS       *int64 `json:"tlsMs,omitempty"`
	FirstByte *int64 `json:"firstByteMs,omitempty"`
	Elapsed   int64  `json:"elapsedMs"`
	Reused    bool   `json:"reused"`
}

// Transport callbacks may run concurrently or finish after a canceled request.
type rpcTrace struct {
	mu         sync.Mutex
	start      time.Time
	phaseStart time.Time
	timing     rpcTiming
}

func (t *rpcTrace) begin(phase string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.phaseStart = time.Now()
	t.timing.Phase = phase
}

func (t *rpcTrace) end(phase string, duration **int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timing.Phase == phase {
		ms := time.Since(t.phaseStart).Milliseconds()
		*duration = &ms
	}
}

func (t *rpcTrace) hooks() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { t.begin("dns") },
		DNSDone:           func(httptrace.DNSDoneInfo) { t.end("dns", &t.timing.DNS) },
		ConnectStart:      func(string, string) { t.begin("tcp") },
		ConnectDone:       func(string, string, error) { t.end("tcp", &t.timing.TCP) },
		TLSHandshakeStart: func() { t.begin("tls") },
		TLSHandshakeDone:  func(tls.ConnectionState, error) { t.end("tls", &t.timing.TLS) },
		GotConn: func(info httptrace.GotConnInfo) {
			t.mu.Lock()
			defer t.mu.Unlock()
			t.timing.Reused = info.Reused
			t.timing.Phase = "request"
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			t.mu.Lock()
			defer t.mu.Unlock()
			if info.Err == nil && t.timing.FirstByte == nil {
				t.timing.Phase = "first_byte"
			}
		},
		GotFirstResponseByte: func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			ms := time.Since(t.start).Milliseconds()
			t.timing.FirstByte = &ms
			t.timing.Phase = "headers"
		},
	}
}

func (t *rpcTrace) finish() *rpcTiming {
	t.mu.Lock()
	defer t.mu.Unlock()
	result := t.timing
	result.Elapsed = time.Since(t.start).Milliseconds()
	return &result
}
