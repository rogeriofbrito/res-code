package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rogeriofbrito/res-code/internal/store"
)

type fakeStore struct {
	saveErr error
	record  *store.Record
}

func newFakeStore() *fakeStore {
	return &fakeStore{}
}

func (f *fakeStore) Save(_ context.Context, id, name string, spec []byte) (store.Record, error) {
	if f.saveErr != nil {
		return store.Record{}, f.saveErr
	}
	if f.record != nil {
		rec := *f.record
		rec.Name = name
		rec.Status = store.StatusPending
		rec.Spec = append([]byte(nil), spec...)
		return rec, nil
	}
	return store.Record{
		ID:        id,
		Name:      name,
		Status:    store.StatusPending,
		CreatedAt: time.Now().UTC(),
		Spec:      append([]byte(nil), spec...),
	}, nil
}

func testHandler(st Store) *Handler {
	return NewHandler(st, map[string]struct{}{"pod-delete": {}},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func exampleBody(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile("../../spec/examples/pod-delete/res-code-definition.json")
	if err != nil {
		t.Fatalf("read example: %v", err)
	}
	return body
}

func do(t *testing.T, handler *Handler, method, path string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	handler.Register(mux)
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if _, ok := headers["Content-Type"]; !ok {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestCreateExperiment(t *testing.T) {
	handler := testHandler(newFakeStore())
	rec := do(t, handler, http.MethodPost, "/experiments", exampleBody(t), nil)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("content type = %q", got)
	}
	if rec.Header().Get("Idempotent-Replayed") != "" {
		t.Error("unexpected Idempotent-Replayed header")
	}

	body := decodeBody(t, rec)
	if body["status"] != "PENDING" {
		t.Errorf("status = %v", body["status"])
	}
	id, _ := body["id"].(string)
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) {
		t.Errorf("id = %q is not a UUIDv4", id)
	}
	if _, err := time.Parse(time.RFC3339Nano, body["created_at"].(string)); err != nil {
		t.Errorf("created_at = %v: %v", body["created_at"], err)
	}
}

func TestContentType(t *testing.T) {
	handler := testHandler(newFakeStore())

	rec := do(t, handler, http.MethodPost, "/experiments", exampleBody(t), map[string]string{"Content-Type": "text/plain"})
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain status = %d", rec.Code)
	}

	req := httptest.NewRequest(http.MethodPost, "/experiments", bytes.NewReader(exampleBody(t)))
	req.Header.Del("Content-Type")
	mux := http.NewServeMux()
	handler.Register(mux)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("missing content type status = %d", rec.Code)
	}

	rec = do(t, handler, http.MethodPost, "/experiments", exampleBody(t),
		map[string]string{"Content-Type": "application/json; charset=utf-8"})
	if rec.Code != http.StatusAccepted {
		t.Errorf("json with charset status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestDecodeErrors(t *testing.T) {
	tests := []struct {
		name   string
		body   []byte
		status int
		field  string
	}{
		{name: "unknown field", body: []byte(`{"name":"x","unknown":true}`), status: 400},
		{name: "malformed", body: []byte(`{"name":`), status: 400},
		{name: "trailing object", body: append(exampleBody(t), []byte(`{}`)...), status: 400},
		{name: "wrong type", body: []byte(`{"name":123}`), status: 400, field: "name"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rec := do(t, testHandler(newFakeStore()), http.MethodPost, "/experiments", test.body, nil)
			if rec.Code != test.status {
				t.Errorf("status = %d, want %d (%s)", rec.Code, test.status, rec.Body.String())
			}
			if test.field != "" {
				body := decodeBody(t, rec)
				if body["field"] != test.field {
					t.Errorf("field = %v, want %q", body["field"], test.field)
				}
			}
		})
	}
}

func TestBodyTooLarge(t *testing.T) {
	body := []byte(`{"name":"` + strings.Repeat("a", maxBodyBytes) + `"}`)
	rec := do(t, testHandler(newFakeStore()), http.MethodPost, "/experiments", body, nil)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if body := decodeBody(t, rec); body["error"] != "request body exceeds 1 MiB" {
		t.Errorf("error = %v", body["error"])
	}
}

func TestValidationFailure(t *testing.T) {
	body := []byte(`{
		"name": "INVALID",
		"target": {"namespace": "busybox", "labelSelector": [{"name": "app", "value": "busybox"}]},
		"chaos": {"experiment": "pod-delete", "duration": "60s"}
	}`)
	rec := do(t, testHandler(newFakeStore()), http.MethodPost, "/experiments", body, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
	response := decodeBody(t, rec)
	if response["field"] != "name" {
		t.Errorf("field = %v", response["field"])
	}
	if response["error"] == "" {
		t.Error("expected an error message")
	}
}

func TestStorageErrors(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
	}{
		{name: "unavailable", err: errors.New("dial tcp 127.0.0.1:5432: connection refused"), status: http.StatusServiceUnavailable},
		{name: "unexpected", err: &pgconn.PgError{Code: "23514"}, status: http.StatusInternalServerError},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := newFakeStore()
			store.saveErr = test.err
			rec := do(t, testHandler(store), http.MethodPost, "/experiments", exampleBody(t), nil)
			if rec.Code != test.status {
				t.Errorf("status = %d, want %d", rec.Code, test.status)
			}
		})
	}
}

func TestSavePending(t *testing.T) {
	st := newFakeStore()
	st.saveErr = store.ErrPending
	rec := do(t, testHandler(st), http.MethodPost, "/experiments", exampleBody(t), nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	if body["error"] != "experiment is pending" || body["field"] != "name" {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestSaveLocked(t *testing.T) {
	st := newFakeStore()
	st.saveErr = store.ErrLocked
	rec := do(t, testHandler(st), http.MethodPost, "/experiments", exampleBody(t), nil)
	if rec.Code != http.StatusLocked {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	if body["error"] != "experiment is locked" || body["field"] != "name" {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestSaveUpdatesTerminalRow(t *testing.T) {
	createdAt := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	st := newFakeStore()
	st.record = &store.Record{
		ID:        "11111111-1111-4111-8111-111111111111",
		Status:    store.StatusReconciled,
		CreatedAt: createdAt,
	}
	rec := do(t, testHandler(st), http.MethodPost, "/experiments", exampleBody(t), nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := decodeBody(t, rec)
	if body["id"] != st.record.ID {
		t.Errorf("id = %v, want existing id", body["id"])
	}
	if body["status"] != store.StatusPending {
		t.Errorf("status = %v", body["status"])
	}
	if body["created_at"] != createdAt.Format(time.RFC3339Nano) {
		t.Errorf("created_at = %v", body["created_at"])
	}
}

func TestRouting(t *testing.T) {
	handler := testHandler(newFakeStore())

	rec := do(t, handler, http.MethodGet, "/experiments", nil, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d", rec.Code)
	}
	rec = do(t, handler, http.MethodPost, "/other", exampleBody(t), nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown path status = %d", rec.Code)
	}
}
