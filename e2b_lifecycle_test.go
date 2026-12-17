package sindoq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type e2bTestTransport func(*http.Request) (*http.Response, error)

func (f e2bTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestE2BSandboxLifecycle(t *testing.T) {
	for _, finalDelete := range []int{http.StatusNoContent, http.StatusNotFound} {
		t.Run(http.StatusText(finalDelete), func(t *testing.T) {
			requests := []struct {
				method, path string
				status       int
				body         string
			}{
				{"POST", "/v2/sandboxes", 201, `{"sandboxID":"test-id"}`},
				{"GET", "/sandboxes/test-id", 200, `{"state":"running"}`},
				{"GET", "/sandboxes/test-id", 200, `{"state":"paused"}`},
				{"DELETE", "/sandboxes/test-id", 503, ""},
				{"DELETE", "/sandboxes/test-id", finalDelete, ""},
			}
			original := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = original })
			http.DefaultTransport = e2bTestTransport(func(r *http.Request) (*http.Response, error) {
				if len(requests) == 0 {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				want := requests[0]
				requests = requests[1:]
				if r.Method != want.method || r.URL.Host != "api.e2b.app" || r.URL.Path != want.path || r.Header.Get("X-API-Key") != "fixture" {
					t.Fatalf("unexpected control-plane request: %s %s", r.Method, r.URL)
				}
				if r.Method == "POST" {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					if body["templateID"] != "custom" || body["timeout"] != float64(45) || body["allow_internet_access"] != false || body["secure"] != true {
						t.Fatalf("unexpected create options: %v", body)
					}
				}
				return &http.Response{StatusCode: want.status, Status: http.StatusText(want.status), Body: io.NopCloser(strings.NewReader(want.body))}, nil
			})
			ctx := context.Background()
			sb, err := Create(ctx, WithE2BConfig(E2BConfig{APIKey: "fixture", Template: "custom", Timeout: 45 * time.Second}))
			if err != nil {
				t.Fatal(err)
			}
			if sb.ID() != "test-id" {
				t.Fatalf("unexpected id: %q", sb.ID())
			}
			for _, want := range []string{"running", "paused"} {
				got, err := sb.Status(ctx)
				if err != nil || string(got) != want {
					t.Fatalf("status = %s, %v; want %s", got, err, want)
				}
			}
			if err := sb.Stop(ctx); err == nil {
				t.Fatal("stop accepted a failed delete")
			}
			if err := sb.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			if err := sb.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			if len(requests) != 0 {
				t.Fatalf("%d expected requests missing", len(requests))
			}
		})
	}
}

func TestCleanupWaitsRespectContext(t *testing.T) {
	for _, target := range []string{"sdk", "provider"} {
		t.Run(target, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			deletes := 0
			original := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = original })
			http.DefaultTransport = e2bTestTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost {
					return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader(`{"sandboxID":"test-id"}`))}, nil
				}
				if r.Method != http.MethodDelete {
					return nil, fmt.Errorf("unexpected request %s", r.Method)
				}
				deletes++
				close(entered)
				<-release
				return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
			})
			ctx := context.Background()
			sb, err := Create(ctx, WithE2BConfig(E2BConfig{APIKey: "fixture"}))
			if err != nil {
				t.Fatal(err)
			}
			stop, status := sb.Stop, sb.Status
			if target == "provider" {
				instance := sb.(*sandbox).instance
				stop, status = instance.Stop, instance.Status
			}
			leader := make(chan error, 1)
			go func() { leader <- stop(ctx) }()
			<-entered
			t.Cleanup(func() {
				close(release)
				if err := <-leader; err != nil {
					t.Errorf("initial stop: %v", err)
				}
				if deletes != 1 {
					t.Errorf("sent %d DELETE requests, want one", deletes)
				}
			})
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			done := make(chan error, 2)
			go func() { done <- stop(canceled) }()
			go func() { _, err := status(canceled); done <- err }()
			deadline := time.After(time.Second)
			for range 2 {
				select {
				case err := <-done:
					if !errors.Is(err, context.Canceled) {
						t.Errorf("waiting caller got %v, want cancellation", err)
					}
				case <-deadline:
					t.Fatal("canceled caller waited for DELETE to finish")
				}
			}
		})
	}
}
