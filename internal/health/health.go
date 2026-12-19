// Package health serves the health endpoint.
package health

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// Build information, set with -ldflags at build time.
type Build struct {
	Version string
	Commit  string
	Date    string
}

// GatewayState reports the gateway status; nil or "" reports "off".
type GatewayState func() string

// Body is the health document. Status is "ok" when the gateway is Ready and
// "degraded" otherwise, so an orchestrator can choose how strict to be.
type Body struct {
	Status        string `json:"status"`
	Version       string `json:"version"`
	Commit        string `json:"commit"`
	UptimeSeconds int64  `json:"uptime_seconds"`
	Gateway       string `json:"gateway"`
}

// Server answers GET /healthz on Addr.
type Server struct {
	Addr    string
	Build   Build
	State   GatewayState
	Log     *slog.Logger
	http    *http.Server
	started time.Time
}

// New creates the server; uptime counts from here.
func New(addr string, build Build, state GatewayState, log *slog.Logger) *Server {
	return &Server{Addr: addr, Build: build, State: state, Log: log, started: time.Now()}
}

// Start binds the address and serves in the background. The returned channel
// receives the server's exit error.
func (s *Server) Start(ctx context.Context) (<-chan error, error) {
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", s.Addr)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handle)
	s.Addr = listener.Addr().String()
	s.http = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- s.http.Serve(listener) }()
	return done, nil
}

// Stop shuts the server down.
func (s *Server) Stop(ctx context.Context) error {
	if s.http == nil {
		return errors.New("health server was not started")
	}
	return s.http.Shutdown(ctx)
}

func (s *Server) handle(w http.ResponseWriter, _ *http.Request) {
	gateway := "off"
	if s.State != nil {
		if st := s.State(); st != "" {
			gateway = st
		}
	}
	status := "degraded"
	if gateway == "Ready" {
		status = "ok"
	}
	w.Header().Set("Content-Type", "application/json")
	body := Body{
		Status:        status,
		Version:       s.Build.Version,
		Commit:        s.Build.Commit,
		UptimeSeconds: int64(time.Since(s.started).Seconds()),
		Gateway:       gateway,
	}
	if err := json.NewEncoder(w).Encode(body); err != nil {
		s.Log.Warn("health: write response", "err", err.Error())
	}
}
