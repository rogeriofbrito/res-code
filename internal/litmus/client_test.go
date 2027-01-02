package litmus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testClient(endpoint string) *Client {
	return NewClient(ClientConfig{
		Endpoint:    endpoint,
		AuthMode:    "static_token",
		AccessToken: "test-token",
		ProjectID:   "project-id",
		InfraID:     "infra-id",
		Timeout:     2 * time.Second,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func TestSaveChaosExperimentRequest(t *testing.T) {
	var authorization string
	var payload map[string]any
	var rawBody []byte

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("content type = %q", got)
		}
		authorization = r.Header.Get("Authorization")
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read payload: %v", err)
		}
		rawBody = body
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"saveChaosExperiment":true}}`)
	}))
	defer server.Close()

	client := testClient(server.URL)
	err := client.SaveChaosExperiment(context.Background(), SaveRequest{
		ID:          "experiment-id",
		Name:        "busybox-pod-delete",
		Description: "description",
		Tags:        []string{"team=payments"},
		Manifest:    `{"kind":"Workflow"}`,
	})
	if err != nil {
		t.Fatalf("SaveChaosExperiment: %v", err)
	}

	if authorization != "Bearer test-token" {
		t.Errorf("Authorization = %q", authorization)
	}
	if payload["operationName"] != "saveChaosExperiment" {
		t.Errorf("operationName = %v", payload["operationName"])
	}
	if query, _ := payload["query"].(string); !strings.Contains(query, "saveChaosExperiment") {
		t.Errorf("query = %v", payload["query"])
	}

	variables := payload["variables"].(map[string]any)
	if variables["projectID"] != "project-id" {
		t.Errorf("projectID = %v", variables["projectID"])
	}
	request := variables["request"].(map[string]any)
	for field, want := range map[string]any{
		"id":          "experiment-id",
		"name":        "busybox-pod-delete",
		"description": "description",
		"infraID":     "infra-id",
		"manifest":    `{"kind":"Workflow"}`,
	} {
		if request[field] != want {
			t.Errorf("request.%s = %v, want %v", field, request[field], want)
		}
	}
	tags := request["tags"].([]any)
	if len(tags) != 1 || tags[0] != "team=payments" {
		t.Errorf("tags = %v", tags)
	}

	// The manifest is a JSON string inside the GraphQL payload, so its quotes
	// are escaped exactly once on the wire (\" as in the reference request).
	if !strings.Contains(string(rawBody), `"manifest":"{\"kind\":\"Workflow\"}"`) {
		t.Errorf("manifest is not encoded once on the wire: %s", rawBody)
	}
}

func TestSaveFailures(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantKind   FailureKind
		wantLevel  slog.Level
		wantStatus int
	}{
		{
			name:       "server error",
			status:     http.StatusInternalServerError,
			body:       "boom",
			wantKind:   KindHTTP,
			wantLevel:  slog.LevelWarn,
			wantStatus: 500,
		},
		{
			name:       "rate limited",
			status:     http.StatusTooManyRequests,
			body:       "slow down",
			wantKind:   KindHTTP,
			wantLevel:  slog.LevelWarn,
			wantStatus: 429,
		},
		{
			name:       "bad request",
			status:     http.StatusBadRequest,
			body:       "invalid",
			wantKind:   KindHTTP,
			wantLevel:  slog.LevelError,
			wantStatus: 400,
		},
		{
			name:       "unauthorized static token",
			status:     http.StatusUnauthorized,
			body:       "no",
			wantKind:   KindHTTP,
			wantLevel:  slog.LevelError,
			wantStatus: 401,
		},
		{
			name:      "graphql errors",
			status:    http.StatusOK,
			body:      `{"errors":[{"message":"validation failed"}]}`,
			wantKind:  KindGraphQL,
			wantLevel: slog.LevelError,
		},
		{
			name:      "malformed success body",
			status:    http.StatusOK,
			body:      `not-json`,
			wantKind:  KindInvalidResponse,
			wantLevel: slog.LevelError,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()

			err := testClient(server.URL).SaveChaosExperiment(context.Background(), SaveRequest{ID: "id", Manifest: "{}"})
			if err == nil {
				t.Fatal("expected an error")
			}
			var failure *Failure
			if !errors.As(err, &failure) {
				t.Fatalf("error type = %T, want *Failure", err)
			}
			if failure.Kind != test.wantKind {
				t.Errorf("kind = %q, want %q", failure.Kind, test.wantKind)
			}
			if failure.Severity() != test.wantLevel {
				t.Errorf("severity = %v, want %v", failure.Severity(), test.wantLevel)
			}
			if test.wantStatus != 0 && failure.HTTPStatus != test.wantStatus {
				t.Errorf("status = %d, want %d", failure.HTTPStatus, test.wantStatus)
			}
		})
	}
}

func TestSaveEmptySuccessBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	if err := testClient(server.URL).SaveChaosExperiment(context.Background(), SaveRequest{ID: "id", Manifest: "{}"}); err != nil {
		t.Fatalf("empty 204 should succeed: %v", err)
	}
}

func TestPasswordLoginRetry(t *testing.T) {
	var saveCalls, loginCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth":
			n := loginCalls.Add(1)
			_, _ = fmt.Fprintf(w, `{"data":{"login":"token-%d"}}`, n)
		case "/api/query":
			saveCalls.Add(1)
			if r.Header.Get("Authorization") == "Bearer token-1" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"saveChaosExperiment":true}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	client := NewClient(ClientConfig{
		Endpoint:     server.URL + "/api/query",
		AuthMode:     "password",
		AuthEndpoint: server.URL + "/auth",
		Username:     "admin",
		Password:     "secret",
		ProjectID:    "project",
		InfraID:      "infra",
		Timeout:      2 * time.Second,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	if err := client.SaveChaosExperiment(context.Background(), SaveRequest{ID: "id", Manifest: "{}"}); err != nil {
		t.Fatalf("SaveChaosExperiment: %v", err)
	}
	if saveCalls.Load() != 2 {
		t.Errorf("save calls = %d, want 2", saveCalls.Load())
	}
	if loginCalls.Load() != 2 {
		t.Errorf("login calls = %d, want 2", loginCalls.Load())
	}
}

func TestTimeoutFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, `{"data":{}}`)
	}))
	defer server.Close()

	client := NewClient(ClientConfig{
		Endpoint:    server.URL,
		AuthMode:    "static_token",
		AccessToken: "token",
		ProjectID:   "project",
		InfraID:     "infra",
		Timeout:     30 * time.Millisecond,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	err := client.SaveChaosExperiment(context.Background(), SaveRequest{ID: "id", Manifest: "{}"})
	var failure *Failure
	if !errors.As(err, &failure) || failure.Kind != KindTimeout {
		t.Fatalf("error = %v, want timeout failure", err)
	}
	if failure.Severity() != slog.LevelWarn {
		t.Errorf("severity = %v", failure.Severity())
	}
}

func TestFindExperimentByName(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		wantID    string
		wantFound bool
		wantKind  FailureKind
	}{
		{
			name:      "exact name",
			status:    http.StatusOK,
			body:      `{"data":{"listExperiment":{"experiments":[{"experimentID":"litmus-id","name":"busybox-pod-delete"},{"experimentID":"other","name":"busybox-pod-delete-extra"}]}}}`,
			wantID:    "litmus-id",
			wantFound: true,
		},
		{
			name:      "absent",
			status:    http.StatusOK,
			body:      `{"data":{"listExperiment":{"experiments":[]}}}`,
			wantFound: false,
		},
		{
			name:     "duplicate name",
			status:   http.StatusOK,
			body:     `{"data":{"listExperiment":{"experiments":[{"experimentID":"a","name":"busybox-pod-delete"},{"experimentID":"b","name":"busybox-pod-delete"}]}}}`,
			wantKind: KindInternal,
		},
		{
			name:     "http error",
			status:   http.StatusInternalServerError,
			body:     "boom",
			wantKind: KindHTTP,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var sawFilter bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read request: %v", err)
				}
				if strings.Contains(string(body), `"experimentName":"^busybox-pod-delete$"`) {
					sawFilter = true
				}
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer server.Close()

			id, found, err := testClient(server.URL).FindExperimentByName(context.Background(), "busybox-pod-delete")
			if tt.wantKind != "" {
				var failure *Failure
				if !errors.As(err, &failure) || failure.Kind != tt.wantKind {
					t.Fatalf("error = %v, want kind %s", err, tt.wantKind)
				}
				return
			}
			if err != nil {
				t.Fatalf("FindExperimentByName: %v", err)
			}
			if found != tt.wantFound || id != tt.wantID {
				t.Errorf("id=%q found=%v, want id=%q found=%v", id, found, tt.wantID, tt.wantFound)
			}
			if !sawFilter {
				t.Error("listExperiment filter was not anchored to the exact name")
			}
		})
	}
}
