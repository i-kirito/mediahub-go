package plugins_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/platform/throttle"
	"mediahub-go/internal/web"
)

type hhkanTimeoutTransport struct {
	t *testing.T
}

func (tr hhkanTimeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	deadline, hasDeadline := req.Context().Deadline()
	if remaining := time.Until(deadline); !hasDeadline || remaining > 25*time.Second || remaining < 20*time.Second {
		tr.t.Errorf("offline HTTP request should have a fresh 25s budget, got %s (%v)", remaining, hasDeadline)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func TestHHKanGapOfflineSharedBatchThrottle(t *testing.T) {
	for _, tc := range []struct {
		name             string
		prefill, submits int
		rateLimited      bool
	}{
		{name: "three tasks from an empty batch", submits: 3},
		{name: "three tasks after 60s cooldown", prefill: 5, submits: 3},
		{name: "rate limit trips once", submits: 1, rateLimited: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			var signRequests, addRequests atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Query().Get("ac") == "space":
					signRequests.Add(1)
					_, _ = w.Write([]byte(`{"state":true,"sign":"fixture","time":123}`))
				case r.Method == http.MethodPost && r.URL.Query().Get("ac") == "add_task_url":
					addRequests.Add(1)
					if r.FormValue("wp_path_id") != "987" {
						t.Error("wrong HHKan target")
					}
					if tc.rateLimited {
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
					_, _ = w.Write([]byte(`{"state":true}`))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(api.Close)
			now := time.Now()
			var waits []time.Duration
			batch := throttle.NewBatchThrottle(throttle.Config{
				BatchSize: 5, BatchCooldown: 60 * time.Second,
				NowFunc: func() time.Time { return now },
				SleepFunc: func(waitCtx context.Context, d time.Duration) error {
					if waitCtx != ctx {
						t.Error("batch wait must use the inspection context")
					}
					waits = append(waits, d)
					now = now.Add(d)
					return waitCtx.Err()
				},
			})
			for i := 0; i < tc.prefill; i++ {
				if err := batch.Acquire(ctx); err != nil {
					t.Fatal(err)
				}
			}
			gateway, err := cloud115.NewClientWithOptions(cloud115.Options{
				Cookie: "UID=fixture; CID=fixture", OfflineBaseURL: api.URL, Throttle: batch,
				HTTPClient: &http.Client{Transport: hhkanTimeoutTransport{t}},
			})
			if err != nil {
				t.Fatal(err)
			}
			svc := plugins.NewService(plugins.WithDryRun(false), plugins.WithThrottle(batch),
				plugins.WithCloud115Client(web.NewCloud115PluginAdapter(gateway, false)))
			t.Cleanup(svc.CloseAiying)
			if _, err := svc.EnablePlugin(ctx, "cloud115"); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false}, "test"); err != nil {
				t.Fatal(err)
			}
			svc.SetHHKanConfigProvider(func(context.Context) (plugins.HHKanRuntimeConfig, error) {
				return plugins.HHKanRuntimeConfig{
					Enabled:          true,
					DefaultLimit:     20,
					ProbeMax:         5,
					TimeoutSeconds:   30,
					OfflineTargetCID: "987",
					OfflineDryRun:    false,
				}, nil
			})
			for i := 1; i <= tc.submits; i++ {
				result, err := svc.TransferHHKanGap(ctx, fmt.Sprintf("magnet:?xt=urn:btih:%040x", i))
				if tc.rateLimited {
					if resources.Reason(err) != resources.RateLimited || !errors.Is(err, resources.ErrTransferRejected) {
						t.Fatalf("expected explicit 115 rejection, got %+v %v", result, err)
					}
				} else if err != nil || result["submitted"] != true {
					t.Fatalf("submit %d: %+v %v", i, result, err)
				}
			}
			stats := batch.Snapshot()
			if stats.TotalAcquired != int64(tc.prefill+tc.submits) ||
				signRequests.Load() != int32(tc.submits) || addRequests.Load() != int32(tc.submits) {
				t.Fatalf("incorrect offline requests/slots: GET=%d POST=%d stats=%+v", signRequests.Load(), addRequests.Load(), stats)
			}
			if tc.rateLimited {
				if stats.ConsecutiveRateLimits != 1 || stats.TotalTrips != 1 {
					t.Fatalf("the same 115 response tripped twice: %+v", stats)
				}
			} else if stats.ConsecutiveRateLimits != 0 {
				t.Fatalf("unexpected risk trip: %+v", stats)
			}
			if tc.prefill == 0 && len(waits) != 0 ||
				tc.prefill > 0 && (len(waits) != 1 || waits[0] != 60*time.Second) {
				t.Fatalf("unexpected batch waits %v", waits)
			}
		})
	}
}
