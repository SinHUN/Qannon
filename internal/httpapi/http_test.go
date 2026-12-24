package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"qannon/internal/network"
	"qannon/internal/system"
)

func testServer(t *testing.T, lifecycle *Lifecycle, startedAt time.Time) *http.Server {
	t.Helper()
	refreshes := 0
	monitoring := false
	web := fstest.MapFS{
		"index.html":    {Data: []byte("<html>Qannon</html>")},
		"assets/app.js": {Data: []byte("console.log('test')")},
		"assets/sub/n":  {Data: []byte("test")},
	}
	srv, err := New("127.0.0.1:8080", "ops.test", "0.1.0", web, func() system.Snapshot {
		return system.Snapshot{OS: "sample", UptimeSeconds: 42, StartedAt: startedAt}
	}, NetworkRoutes{
		Snapshot: func() network.Snapshot {
			return network.Snapshot{
				Enabled: true, Name: "Network sample", ChainID: 1121, DataStatus: "pending",
				Monitoring: monitoring, Observing: refreshes > 0,
			}
		},
		Refresh: func() network.RefreshWait {
			refreshes++
			if refreshes == 1 {
				return network.RefreshWait{}
			}
			return network.RefreshWait{Duration: 1500 * time.Millisecond, Upstream: refreshes > 2}
		},
		SetMonitoring: func(enabled bool) bool {
			if enabled && refreshes > 0 {
				return false
			}
			monitoring = enabled
			return true
		},
	}, lifecycle)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func TestRoutes(t *testing.T) {
	server := testServer(t, nil, time.Time{})
	tests := []struct {
		method, route, body string
		status              int
	}{
		{"GET", "/", "Qannon", 200},
		{"GET", "/system", "Qannon", 200},
		{"GET", "/settings", "Qannon", 200},
		{"GET", "/about", "/settings", 308},
		{"GET", "/healthz", `"status":"ok"`, 200},
		{"GET", "/api/v1/network", `"dataStatus":"pending"`, 200},
		{"POST", "/api/v1/network", "", 405},
		{"GET", "/assets/app.js", "console.log", 200},
		{"GET", "/assets/sub", "", 404},
		{"GET", "/assets/missing.js", "", 404},
		{"GET", "/api/v1/missing", "", 404},
		{"POST", "/api/v1/container/stop", "", 404},
		{"GET", "/missing", "", 404},
		{"POST", "/healthz", "", 405},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.route, func(t *testing.T) {
			response := httptest.NewRecorder()
			request := httptest.NewRequest(tt.method, "http://127.0.0.1"+tt.route, nil)
			server.Handler.ServeHTTP(response, request)
			if response.Code != tt.status || !strings.Contains(response.Body.String(), tt.body) {
				t.Fatalf("unexpected response: %d %q", response.Code, response.Body.String())
			}
			if response.Header().Get("Content-Security-Policy") == "" {
				t.Fatal("missing Content-Security-Policy")
			}
		})
	}
}

func TestRuntimeContract(t *testing.T) {
	response := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "http://localhost/api/v1/runtime", nil)
	testServer(t, nil, time.Time{}).Handler.ServeHTTP(response, request)
	var body struct {
		Version string `json:"version"`
		system.Snapshot
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if response.Code != 200 || body.Version != "0.1.0" || body.OS != "sample" || body.UptimeSeconds != 42 {
		t.Fatalf("unexpected runtime response: %d %+v", response.Code, body)
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("runtime data must be uncached")
	}
}

func TestNetworkRefreshRequiresSameOriginAndReportsCooldown(t *testing.T) {
	server := testServer(t, nil, time.Time{})
	tests := []struct {
		origin string
		status int
		retry  string
		reason string
	}{
		{"", http.StatusForbidden, "", ""},
		{"http://other.test", http.StatusForbidden, "", ""},
		{"http://localhost", http.StatusAccepted, "", ""},
		{"http://localhost", http.StatusTooManyRequests, "2", "local_budget"},
		{"http://localhost", http.StatusTooManyRequests, "2", "rpc_cooldown"},
	}
	for _, tt := range tests {
		request := httptest.NewRequest("POST", "http://localhost/api/v1/network/refresh", nil)
		request.Header.Set("Origin", tt.origin)
		response := httptest.NewRecorder()
		server.Handler.ServeHTTP(response, request)
		if response.Code != tt.status || response.Header().Get("Retry-After") != tt.retry {
			t.Errorf("origin %q: unexpected status %d and Retry-After %q", tt.origin, response.Code, response.Header().Get("Retry-After"))
		}
		if tt.reason != "" {
			var body map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body["reason"] != tt.reason {
				t.Errorf("unexpected refresh reason: %s", response.Body.String())
			}
		}
	}
}

func TestOverviewAndMonitoring(t *testing.T) {
	server := testServer(t, nil, time.Time{})
	checkOverview := func(monitoring bool) {
		t.Helper()
		response := httptest.NewRecorder()
		server.Handler.ServeHTTP(response, httptest.NewRequest("GET", "http://localhost/api/v1/overview", nil))
		var body struct {
			Runtime runtimeReading
			Network network.Snapshot
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if response.Code != 200 || response.Header().Get("Cache-Control") != "no-store" ||
			body.Runtime.Version != "0.1.0" || body.Runtime.OS != "sample" ||
			body.Network.ChainID != 1121 || body.Network.Monitoring != monitoring {
			t.Fatalf("unexpected overview response: %s", response.Body.String())
		}
	}
	checkOverview(false)
	for _, step := range []struct {
		action, origin string
		status         int
		monitoring     bool
	}{
		{"start", "", 403, false},
		{"start", "http://other.test", 403, false},
		{"start", "http://localhost", 202, true},
		{"unknown", "http://localhost", 404, true},
		{"stop", "http://localhost", 202, false},
	} {
		request := httptest.NewRequest("POST", "http://localhost/api/v1/network/monitoring/"+step.action, nil)
		request.Header.Set("Origin", step.origin)
		response := httptest.NewRecorder()
		server.Handler.ServeHTTP(response, request)
		if response.Code != step.status {
			t.Fatalf("action %q origin %q returned %d, want %d", step.action, step.origin, response.Code, step.status)
		}
		checkOverview(step.monitoring)
	}
	for _, step := range []struct {
		path   string
		status int
	}{
		{"refresh", http.StatusAccepted},
		{"monitoring/start", http.StatusConflict},
	} {
		request := httptest.NewRequest("POST", "http://localhost/api/v1/network/"+step.path, nil)
		request.Header.Set("Origin", "http://localhost")
		response := httptest.NewRecorder()
		server.Handler.ServeHTTP(response, request)
		if response.Code != step.status {
			t.Fatalf("%s returned %d, want %d", step.path, response.Code, step.status)
		}
	}
	checkOverview(false)
}

func TestRequestBoundaries(t *testing.T) {
	server := testServer(t, nil, time.Time{})
	tests := []struct {
		host, origin, site, uriSuffix, body string
		status                              int
	}{
		{"rebind.test", "", "", "", "", 400},
		{"ops.test", "http://ops.test", "same-origin", "", "", 200},
		{"[::1]:8080", "", "", "", "", 200},
		{"localhost", "", "same-site", "", "", 403},
		{"localhost", "https://another.test", "", "", "", 403},
		{"localhost", "https://localhost", "", "", "", 403},
		{"localhost", "", "", "?q=" + strings.Repeat("a", 2048), "", 414},
		{"localhost", "", "", "", "unexpected body", 413},
	}
	for _, tt := range tests {
		request := httptest.NewRequest("GET", "http://"+tt.host+"/api/v1/runtime"+tt.uriSuffix, strings.NewReader(tt.body))
		request.Header.Set("Origin", tt.origin)
		request.Header.Set("Sec-Fetch-Site", tt.site)
		response := httptest.NewRecorder()
		server.Handler.ServeHTTP(response, request)
		if response.Code != tt.status {
			t.Errorf("host %q fetch site %q: got %d, want %d", tt.host, tt.site, response.Code, tt.status)
		}
		if response.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Error("runtime API unexpectedly grants cross-origin access")
		}
	}
}

func TestContainerControlAuthorization(t *testing.T) {
	token := strings.Repeat("a", 64)
	var called Action
	control := &Lifecycle{Token: token, Request: func(action Action) bool {
		if called != "" {
			return false
		}
		called = action
		return true
	}}
	server := testServer(t, control, time.Now().Add(-time.Minute))
	tests := []struct {
		host, origin, authorization, action string
		status                              int
	}{
		{"127.0.0.1:8080", "", "Bearer " + token, "restart", 403},
		{"127.0.0.1:8080", "http://other.test", "Bearer " + token, "restart", 403},
		{"127.0.0.1:8080", "http://127.0.0.1:8080", "Bearer " + strings.Repeat("b", 64), "restart", 403},
		{"ops.test", "http://ops.test", "Bearer " + token, "restart", 404},
		{"127.0.0.1:8080", "http://127.0.0.1:8080", "Bearer " + token, "unknown", 404},
		{"127.0.0.1:8080", "http://127.0.0.1:8080", "Bearer " + token, "restart", 202},
		{"127.0.0.1:8080", "http://127.0.0.1:8080", "Bearer " + token, "stop", 409},
	}
	for _, tt := range tests {
		request := httptest.NewRequest("POST", "http://"+tt.host+"/api/v1/container/"+tt.action, nil)
		request.Header.Set("Origin", tt.origin)
		request.Header.Set("Authorization", tt.authorization)
		response := httptest.NewRecorder()
		server.Handler.ServeHTTP(response, request)
		if response.Code != tt.status {
			t.Errorf("%s %s: got %d, want %d", tt.host, tt.action, response.Code, tt.status)
		}
	}
	if called != Restart {
		t.Errorf("dispatched action %q, want %q", called, Restart)
	}
}

func TestContainerRestartWaitsForStartup(t *testing.T) {
	token := strings.Repeat("a", 64)
	control := &Lifecycle{Token: token, Request: func(_ Action) bool {
		t.Fatal("restart dispatched before startup")
		return false
	}}
	request := httptest.NewRequest("POST", "http://localhost/api/v1/container/restart", nil)
	request.Header.Set("Origin", "http://localhost")
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	testServer(t, control, time.Now()).Handler.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("got %d, want %d", response.Code, http.StatusConflict)
	}
}
