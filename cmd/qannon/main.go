package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"qannon/internal/httpapi"
	"qannon/internal/network"
	"qannon/internal/system"
)

const version = "0.1.0"

var restartRequested = errors.New("container restart requested")

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, restartRequested) {
			os.Exit(75)
		}
		log.Fatal(err)
	}
}

func run(args []string) error {
	if len(args) == 1 && args[0] == "healthcheck" {
		return checkHealth()
	}

	flags := flag.NewFlagSet("qannon", flag.ContinueOnError)
	address := flags.String("listen", "127.0.0.1:8080", "HTTP listen address")
	webDirectory := flags.String("web-dir", "web/dist", "Built frontend directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}

	web, err := os.OpenRoot(*webDirectory)
	if err != nil {
		return err
	}
	defer web.Close()

	actions := make(chan httpapi.Action, 1)
	var lifecycle *httpapi.Lifecycle
	if token := os.Getenv("QANNON_CONTROL_TOKEN"); token != "" {
		if decoded, err := hex.DecodeString(token); err != nil || len(decoded) != 32 {
			return errors.New("QANNON_CONTROL_TOKEN must encode 32 random bytes as hexadecimal")
		}
		var requested atomic.Bool
		lifecycle = &httpapi.Lifecycle{
			Token: token,
			Request: func(action httpapi.Action) bool {
				if !requested.CompareAndSwap(false, true) {
					return false
				}
				actions <- action
				return true
			},
		}
	}

	sampler := system.NewSampler()
	stateDirectory := os.Getenv("QANNON_STATE_DIR")
	if stateDirectory == "" {
		stateDirectory = ".local/state"
	}
	networkSampler := network.NewSampler(os.Getenv("QANNON_NETWORK_ENABLED") != "false", stateDirectory)
	networkRoutes := httpapi.NetworkRoutes{
		Snapshot: networkSampler.Snapshot, Refresh: networkSampler.RequestWithReason, SetMonitoring: networkSampler.SetMonitoring,
	}
	server, err := httpapi.New(*address, os.Getenv("QANNON_ALLOWED_HOST"), version, web.FS(), sampler.Snapshot, networkRoutes, lifecycle)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go sampler.Run(ctx)
	go networkSampler.Run(ctx)

	served := make(chan error, 1)
	go func() {
		log.Printf("Qannon %s listening on %s", version, server.Addr)
		served <- server.ListenAndServe()
	}()
	var action httpapi.Action
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	case action = <-actions:
		log.Printf("Container %s requested", action)
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		// A stalled client must not change the exit status of an operator action.
		_ = server.Close()
		if action == "" {
			return err
		}
		log.Printf("HTTP shutdown: %v", err)
	}
	if action == httpapi.Restart {
		return restartRequested
	}
	return nil
}

func checkHealth() error {
	client := &http.Client{Timeout: 2 * time.Second}
	response, err := client.Get("http://127.0.0.1:8080/healthz")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("health endpoint returned HTTP %d", response.StatusCode)
	}
	return nil
}
