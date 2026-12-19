package health_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/neroka-app/neroka/internal/health"
)

func stateOf(state string) health.GatewayState {
	if state == "" {
		return nil
	}
	return func() string { return state }
}

func TestHealthz(t *testing.T) {
	for _, tc := range []struct {
		name     string
		state    string
		status   string
		gateway  string
		httpCode int
	}{
		{"ready", "Ready", "ok", "Ready", http.StatusOK},
		{"connecting", "Connecting", "degraded", "Connecting", http.StatusOK},
		{"no gateway", "", "degraded", "off", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := health.New("127.0.0.1:0", health.Build{Version: "1.2.3", Commit: "abc", Date: "today"}, stateOf(tc.state), slog.New(slog.DiscardHandler))
			if _, err := srv.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := srv.Stop(ctx); err != nil {
					t.Error(err)
				}
			}()

			resp, err := http.Get("http://" + srv.Addr + "/healthz")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if closeErr := resp.Body.Close(); closeErr != nil {
					t.Error(closeErr)
				}
			})
			if resp.StatusCode != tc.httpCode {
				t.Errorf("status code: %d", resp.StatusCode)
			}
			var body health.Body
			if err = json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.Status != tc.status || body.Gateway != tc.gateway {
				t.Errorf("body: %+v", body)
			}
			if body.Version != "1.2.3" || body.Commit != "abc" || body.UptimeSeconds < 0 {
				t.Errorf("body: %+v", body)
			}
		})
	}
}
