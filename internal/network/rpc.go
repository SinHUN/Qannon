package network

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const rpcURL = "https://rpc-testnet.qanplatform.com"
const maxResponseBytes = 1 << 20

const (
	labelTimeout         = 3 * time.Second
	chainAndBlockTimeout = 8 * time.Second
	monitorHeadTimeout   = 12 * time.Second
)

type failure struct {
	status string
}

func (s *Sampler) call(ctx context.Context, next *Snapshot, method string, params []any, result any) *failure {
	if failed := s.admitRPC(ctx); failed != nil {
		return failed
	}
	*next.RPC = RPCReading{}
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

	blockRequest := method == "eth_getBlockByNumber" || method == "eth_getBlockByHash"
	timeout := labelTimeout
	if blockRequest || method == "eth_chainId" {
		timeout = chainAndBlockTimeout
	}
	if method == "eth_getBlockByNumber" && !next.Observing {
		timeout = monitorHeadTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(payload))
	if err != nil {
		return &failure{status: "unavailable"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		failed := transportFailure(err)
		next.RPC.Issue = failed.status
		return failed
	}
	defer resp.Body.Close()
	next.RPC.HTTPStatus = resp.StatusCode

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err == nil && len(data) <= maxResponseBytes {
		defer func() {
			milliseconds := time.Since(start).Milliseconds()
			next.RPC.ResponseTimeMS = &milliseconds
		}()
	}
	if resp.StatusCode != http.StatusOK {
		status := "unavailable"
		if resp.StatusCode == http.StatusTooManyRequests {
			status = "rate_limited"
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
			s.pauseRPC(retryAfter(resp.Header.Get("Retry-After"), s.now()))
		}
		return &failure{status: status}
	}
	if err != nil {
		failed := transportFailure(err)
		next.RPC.Issue = failed.status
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
		next.RPC.Issue = status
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
