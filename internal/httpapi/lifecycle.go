package httpapi

import (
	"crypto/subtle"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"qannon/internal/system"
)

type Action string

const (
	Restart Action = "restart"
	Stop    Action = "stop"
)

type Lifecycle struct {
	Token   string
	Request func(Action) bool
}

func (l *Lifecycle) handle(readSnapshot func() system.Snapshot) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		action := Action(r.PathValue("action"))
		if !loopbackHost(r.Host) || (action != Restart && action != Stop) {
			http.NotFound(w, r)
			return
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.Header.Get("Origin") == "" || !ok || subtle.ConstantTimeCompare([]byte(token), []byte(l.Token)) != 1 {
			http.Error(w, "Container control request denied", http.StatusForbidden)
			return
		}
		// Docker documents a minimum successful run before restart policies apply.
		if action == Restart && time.Since(readSnapshot().StartedAt) < 10*time.Second {
			http.Error(w, "Wait until the container has run for 10 seconds", http.StatusConflict)
			return
		}
		if !l.Request(action) {
			http.Error(w, "A container action is already in progress", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}
}

func loopbackHost(authority string) bool {
	host := requestHostname(authority)
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}
