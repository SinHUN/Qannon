package network

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"time"
)

const rpcURL = "https://rpc-testnet.qanplatform.com"
const maxResponseBytes = 1 << 20

const (
	chainAndBlockTimeout = 8 * time.Second
	monitorTimeout       = 12 * time.Second
)

type failure struct {
	status string
}

func (s *Sampler) call(parent context.Context, reading *RPCReading, timeout time.Duration, method string, params []any, result any) *failure {
	if failed := s.admitRPC(parent); failed != nil {
		return failed
	}
	defer func() {
		if parent.Err() == nil && (reading.Issue == "timeout" || reading.Issue == "unavailable") {
			s.pauseRPC(0)
		}
	}()
	s.requestID++
	payload, err := json.Marshal(struct {
		Version string `json:"jsonrpc"`
		ID      uint64 `json:"id"`
		Method  string `json:"method"`
		Params  []any  `json:"params"`
	}{"2.0", s.requestID, method, params})
	if err != nil {
		return &failure{status: "invalid_response"}
	}

	blockRequest := method == "eth_getBlockByNumber"
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	start := time.Now()
	trace := &rpcTrace{start: start, timing: rpcTiming{Phase: "connection"}}
	ctx = httptrace.WithClientTrace(ctx, trace.hooks())
	defer func() {
		reading.Timing = trace.finish()
		if reading.Issue == "timeout" {
			log.Printf("RPC %s timeout during %s after %d ms", method, reading.Timing.Phase, reading.Timing.Elapsed)
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(payload))
	if err != nil {
		return &failure{status: "unavailable"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		failed := transportFailure(err)
		reading.Issue = failed.status
		return failed
	}
	defer resp.Body.Close()
	reading.HTTPStatus = resp.StatusCode
	trace.begin("body")

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err == nil && len(data) <= maxResponseBytes {
		trace.begin("complete")
		defer func() {
			milliseconds := time.Since(start).Milliseconds()
			reading.ResponseTimeMS = &milliseconds
		}()
	}
	if resp.StatusCode != http.StatusOK {
		status := "unavailable"
		if resp.StatusCode == http.StatusTooManyRequests {
			status = "rate_limited"
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			s.pauseRPC(retryAfter(resp.Header.Get("Retry-After"), s.now()))
		}
		return &failure{status: status}
	}
	if err != nil {
		failed := transportFailure(err)
		reading.Issue = failed.status
		return failed
	}
	if len(data) > maxResponseBytes {
		return &failure{status: "invalid_response"}
	}
	var envelope struct {
		Version string          `json:"jsonrpc"`
		ID      uint64          `json:"id"`
		Error   json.RawMessage `json:"error"`
		Result  json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Version != "2.0" ||
		envelope.ID != s.requestID || (len(envelope.Error) == 0) == (len(envelope.Result) == 0) {
		return &failure{status: "invalid_response"}
	}
	if len(envelope.Error) != 0 {
		var rpcError struct {
			Code    *int   `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(envelope.Error, &rpcError); err != nil || rpcError.Code == nil || rpcError.Message == "" {
			return &failure{status: "invalid_response"}
		}
		message := strings.ToLower(rpcError.Message)
		status := "rpc_error"
		switch {
		case *rpcError.Code == 429 || strings.Contains(message, "rate limit") ||
			strings.Contains(message, "too many requests") || strings.Contains(message, "request rate exceeded"):
			status = "rate_limited"
		case *rpcError.Code == -32005:
			// A generic limit can also refer to the size of the result.
			status = "limit_exceeded"
		case *rpcError.Code == -32002:
			status = "unavailable"
		}
		if status != "rpc_error" {
			s.pauseRPC(retryAfter(resp.Header.Get("Retry-After"), s.now()))
		}
		reading.Issue = status
		return &failure{status: status}
	}
	if bytes.Equal(envelope.Result, []byte("null")) {
		if blockRequest {
			return &failure{status: "missing_block"}
		}
		return &failure{status: "invalid_response"}
	}
	if err := json.Unmarshal(envelope.Result, result); err != nil {
		return &failure{status: "invalid_response"}
	}
	return nil
}

func transportFailure(err error) *failure {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &failure{status: "timeout"}
	}
	return &failure{status: "unavailable"}
}

func retryAfter(value string, now time.Time) time.Duration {
	const maxDuration = time.Duration(1<<63 - 1)
	if seconds, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64); err == nil {
		if seconds > uint64(maxDuration/time.Second) {
			return maxDuration
		}
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return max(0, date.Sub(now))
	}
	return 0
}

func quantity(value string) (uint64, error) {
	digits, ok := strings.CutPrefix(value, "0x")
	if !ok || digits == "" || (len(digits) > 1 && digits[0] == '0') {
		return 0, strconv.ErrSyntax
	}
	return strconv.ParseUint(digits, 16, 64)
}
