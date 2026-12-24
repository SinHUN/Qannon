package httpapi

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"qannon/internal/network"
	"qannon/internal/system"
)

type NetworkRoutes struct {
	Snapshot      func() network.Snapshot
	Refresh       func() network.RefreshWait
	SetMonitoring func(bool) bool
}

type runtimeReading struct {
	Version           string `json:"version"`
	ContainerControls bool   `json:"containerControls"`
	system.Snapshot
}

func New(address, allowedHost, version string, web fs.FS, readSnapshot func() system.Snapshot, networkRoutes NetworkRoutes, lifecycle *Lifecycle) (*http.Server, error) {
	index, err := fs.ReadFile(web, "index.html")
	if err != nil {
		return nil, err
	}
	if len(index) == 0 {
		return nil, errors.New("web index is empty")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, struct {
			Status string `json:"status"`
		}{Status: "ok"})
	})
	readRuntime := func(r *http.Request) runtimeReading {
		return runtimeReading{Version: version, ContainerControls: lifecycle != nil && loopbackHost(r.Host), Snapshot: readSnapshot()}
	}
	mux.HandleFunc("GET /api/v1/runtime", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, readRuntime(r))
	})
	mux.HandleFunc("GET /api/v1/overview", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, struct {
			Runtime runtimeReading   `json:"runtime"`
			Network network.Snapshot `json:"network"`
		}{Runtime: readRuntime(r), Network: networkRoutes.Snapshot()})
	})
	mux.HandleFunc("GET /api/v1/network", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, networkRoutes.Snapshot())
	})
	networkAction := func(handle http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if r.Header.Get("Origin") == "" {
				http.Error(w, "A same-origin request is required", http.StatusForbidden)
				return
			}
			if !networkRoutes.Snapshot().Enabled {
				http.NotFound(w, r)
				return
			}
			handle(w, r)
		}
	}
	mux.HandleFunc("POST /api/v1/network/refresh", networkAction(func(w http.ResponseWriter, _ *http.Request) {
		if wait := networkRoutes.Refresh(); wait.Duration > 0 {
			seconds := int64(1 + (wait.Duration-1)/time.Second)
			w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
			reason := "local_budget"
			if wait.Upstream {
				reason = "rpc_cooldown"
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]string{"reason": reason})
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	mux.HandleFunc("POST /api/v1/network/monitoring/{action}", networkAction(func(w http.ResponseWriter, r *http.Request) {
		action := r.PathValue("action")
		if action != "start" && action != "stop" {
			http.NotFound(w, r)
			return
		}
		if !networkRoutes.SetMonitoring(action == "start") {
			http.Error(w, "A TestNet observation is already running", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	if lifecycle != nil {
		mux.HandleFunc("POST /api/v1/container/{action}", lifecycle.handle(readSnapshot))
	}

	html := string(index)
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, "index.html", time.Time{}, strings.NewReader(html))
	}
	mux.HandleFunc("GET /{$}", page)
	mux.HandleFunc("GET /system", page)
	mux.HandleFunc("GET /settings", page)
	mux.Handle("GET /about", http.RedirectHandler("/settings", http.StatusPermanentRedirect))

	assets := http.FileServerFS(web)
	mux.HandleFunc("GET /assets/{asset}", func(w http.ResponseWriter, r *http.Request) {
		name := "assets/" + r.PathValue("asset")
		if !fs.ValidPath(name) {
			http.NotFound(w, r)
			return
		}
		info, err := fs.Stat(web, name)
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		assets.ServeHTTP(w, r)
	})

	return &http.Server{
		Addr: address, Handler: protect(mux, allowedHost),
		ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second,
		MaxHeaderBytes: 16 << 10,
	}, nil
}

func protect(next http.Handler, allowedHost string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Cross-Origin-Resource-Policy", "same-origin")

		if !validHost(r.Host, allowedHost) {
			http.Error(w, "Unrecognized request host", http.StatusBadRequest)
			return
		}
		if len(r.RequestURI) > 2048 {
			http.Error(w, "Request URI too long", http.StatusRequestURITooLong)
			return
		}
		if r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
			w.Header().Set("Connection", "close")
			http.Error(w, "Request bodies are unsupported", http.StatusRequestEntityTooLarge)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && !sameOrigin(r) {
			http.Error(w, "Cross-origin request", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}
}

func validHost(authority, allowed string) bool {
	host := requestHostname(authority)
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Zone() == "" && !addr.IsUnspecified() && !addr.IsMulticast()
	}
	return strings.EqualFold(host, "localhost") || (allowed != "" && strings.EqualFold(host, allowed))
}

func requestHostname(authority string) string {
	host, _, err := net.SplitHostPort(authority)
	if err != nil {
		return strings.TrimSuffix(strings.TrimPrefix(authority, "["), "]")
	}
	return host
}

func sameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "none", "same-origin":
	default:
		return false
	}
	value := r.Header.Get("Origin")
	if value == "" {
		return true
	}
	origin, err := url.Parse(value)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return err == nil && origin.Scheme == scheme &&
		origin.User == nil && origin.Path == "" && origin.RawQuery == "" &&
		origin.Fragment == "" && strings.EqualFold(origin.Host, r.Host)
}

func writeJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(data)
}
