package reconcile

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rogeriofbrito/res-code/internal/litmus"
	"github.com/rogeriofbrito/res-code/internal/store"
)

type fakeTx struct {
	status     string
	committed  bool
	rolledBack bool
}

func (f *fakeTx) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (f *fakeTx) Commit(_ context.Context) error {
	f.committed = true
	return nil
}

func (f *fakeTx) Rollback(_ context.Context) error {
	f.rolledBack = true
	return nil
}

type fakeStore struct {
	row       *store.Claimed
	tx        *fakeTx
	claimErr  error
	statusErr error
}

func (f *fakeStore) Claim(_ context.Context) (store.Tx, *store.Claimed, error) {
	if f.claimErr != nil {
		return nil, nil, f.claimErr
	}
	if f.row == nil {
		return nil, nil, store.ErrNoClaimable
	}
	row := f.row
	f.row = nil
	f.tx = &fakeTx{}
	return f.tx, row, nil
}

func (f *fakeStore) SetStatus(_ context.Context, tx store.Tx, _ string, status string) error {
	if f.statusErr != nil {
		return f.statusErr
	}
	tx.(*fakeTx).status = status
	return nil
}

func exampleSpec(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile("../../spec/examples/pod-delete/res-code-definition.json")
	if err != nil {
		t.Fatalf("read example: %v", err)
	}
	return body
}

func newTestConciliator(t *testing.T, st Store, litmusURL string, logOutput io.Writer) *Conciliator {
	t.Helper()
	renderer, err := litmus.NewRenderer("infra-id", "litmus", "litmus-admin")
	if err != nil {
		t.Fatalf("new renderer: %v", err)
	}
	client := litmus.NewClient(litmus.ClientConfig{
		Endpoint:    litmusURL,
		AuthMode:    "static_token",
		AccessToken: "token",
		ProjectID:   "project",
		InfraID:     "infra-id",
		Timeout:     2 * time.Second,
		Logger:      slog.New(slog.NewTextHandler(logOutput, nil)),
	})
	logger := slog.New(slog.NewTextHandler(logOutput, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return New(st, renderer, client, logger, 10*time.Millisecond, 5*time.Second)
}

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func litmusServer(t *testing.T, listBody string, onSave func([]byte)) *httptest.Server {
	t.Helper()
	if listBody == "" {
		listBody = `{"data":{"listExperiment":{"experiments":[]}}}`
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read Litmus request: %v", err)
			return
		}
		var payload struct {
			OperationName string `json:"operationName"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("decode Litmus request: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch payload.OperationName {
		case "listExperiment":
			_, _ = io.WriteString(w, listBody)
		case "saveChaosExperiment":
			if onSave != nil {
				onSave(body)
			}
			_, _ = io.WriteString(w, `{"data":{"saveChaosExperiment":true}}`)
		default:
			t.Errorf("unexpected operation %q", payload.OperationName)
			http.Error(w, "unexpected operation", http.StatusInternalServerError)
		}
	}))
}

func TestProcessOneSuccess(t *testing.T) {
	var sent struct {
		Variables struct {
			Request struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				Manifest string `json:"manifest"`
			} `json:"request"`
		} `json:"variables"`
	}

	server := litmusServer(t, "", func(body []byte) {
		if err := json.Unmarshal(body, &sent); err != nil {
			t.Errorf("decode Litmus request: %v", err)
		}
	})
	defer server.Close()

	const experimentID = "11111111-1111-4111-8111-111111111111"
	st := &fakeStore{row: &store.Claimed{ID: experimentID, Spec: exampleSpec(t)}}
	conciliator := newTestConciliator(t, st, server.URL, io.Discard)

	processed, err := conciliator.processOne()
	if err != nil {
		t.Fatalf("processOne: %v", err)
	}
	if !processed {
		t.Fatal("expected the row to be processed")
	}
	if st.tx.status != store.StatusReconciled {
		t.Errorf("status = %q", st.tx.status)
	}
	if !st.tx.committed || st.tx.rolledBack {
		t.Errorf("committed = %v, rolledBack = %v", st.tx.committed, st.tx.rolledBack)
	}

	wantName := litmus.ResourceName("busybox-pod-delete")
	if sent.Variables.Request.Name != wantName {
		t.Errorf("request.name = %q, want %q", sent.Variables.Request.Name, wantName)
	}
	if sent.Variables.Request.ID == experimentID || !uuidV4.MatchString(sent.Variables.Request.ID) {
		t.Errorf("request.id = %q, want a new UUID", sent.Variables.Request.ID)
	}
	var manifest struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(sent.Variables.Request.Manifest), &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if manifest.Metadata.Name != wantName {
		t.Errorf("manifest metadata.name = %q, want %q", manifest.Metadata.Name, wantName)
	}
}

func TestProcessOneStripsReconcileDelay(t *testing.T) {
	var sent struct {
		Variables struct {
			Request struct {
				ID   string   `json:"id"`
				Tags []string `json:"tags"`
			} `json:"request"`
		} `json:"variables"`
	}
	var manifest string

	server := litmusServer(t, "", func(body []byte) {
		if err := json.Unmarshal(body, &sent); err != nil {
			t.Errorf("decode Litmus request: %v", err)
		}
		var payload struct {
			Variables struct {
				Request struct {
					Manifest string `json:"manifest"`
				} `json:"request"`
			} `json:"variables"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("decode manifest request: %v", err)
		}
		manifest = payload.Variables.Request.Manifest
	})
	defer server.Close()

	spec := exampleSpec(t)
	var document map[string]any
	if err := json.Unmarshal(spec, &document); err != nil {
		t.Fatalf("decode spec: %v", err)
	}
	labels, _ := document["labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
		document["labels"] = labels
	}
	labels["res-code.io/reconcile-delay"] = "1s"
	spec, err := json.Marshal(document)
	if err != nil {
		t.Fatalf("encode spec: %v", err)
	}

	const experimentID = "22222222-2222-4222-8222-222222222222"
	st := &fakeStore{row: &store.Claimed{ID: experimentID, Name: "busybox-pod-delete", Spec: spec}}
	conciliator := newTestConciliator(t, st, server.URL, io.Discard)

	started := time.Now()
	processed, err := conciliator.processOne()
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("processOne: %v", err)
	}
	if !processed {
		t.Fatal("expected the row to be processed")
	}
	if elapsed < time.Second {
		t.Errorf("reconcile delay was not applied; elapsed %s", elapsed)
	}
	if sent.Variables.Request.ID == experimentID || !uuidV4.MatchString(sent.Variables.Request.ID) {
		t.Errorf("request.id = %q, want a new UUID", sent.Variables.Request.ID)
	}
	for _, tag := range sent.Variables.Request.Tags {
		if strings.Contains(tag, "reconcile-delay") {
			t.Errorf("Litmus tag %q includes the reconcile delay", tag)
		}
	}
	if strings.Contains(manifest, "reconcile-delay") {
		t.Error("rendered manifest includes the reconcile delay label")
	}
}

func TestProcessOneUpdatesExistingLitmusExperiment(t *testing.T) {
	const existingLitmusID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	var sent struct {
		Variables struct {
			Request struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"request"`
		} `json:"variables"`
	}

	listBody := `{"data":{"listExperiment":{"experiments":[` +
		`{"experimentID":"` + existingLitmusID + `","name":"busybox-pod-delete"},` +
		`{"experimentID":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","name":"other"}` +
		`]}}}`
	server := litmusServer(t, listBody, func(body []byte) {
		if err := json.Unmarshal(body, &sent); err != nil {
			t.Errorf("decode Litmus request: %v", err)
		}
	})
	defer server.Close()

	const experimentID = "33333333-3333-4333-8333-333333333333"
	st := &fakeStore{row: &store.Claimed{ID: experimentID, Name: "busybox-pod-delete", Spec: exampleSpec(t)}}
	conciliator := newTestConciliator(t, st, server.URL, io.Discard)

	processed, err := conciliator.processOne()
	if err != nil {
		t.Fatalf("processOne: %v", err)
	}
	if !processed || st.tx.status != store.StatusReconciled || !st.tx.committed {
		t.Fatalf("processed=%v status=%q committed=%v", processed, st.tx.status, st.tx.committed)
	}
	if sent.Variables.Request.ID != existingLitmusID {
		t.Errorf("request.id = %q, want existing Litmus id %q", sent.Variables.Request.ID, existingLitmusID)
	}
	if sent.Variables.Request.Name != "busybox-pod-delete" {
		t.Errorf("request.name = %q", sent.Variables.Request.Name)
	}
}

func TestProcessOneLitmusFailureIsCommittedAsFailed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "boom")
	}))
	defer server.Close()

	var logs bytes.Buffer
	st := &fakeStore{row: &store.Claimed{ID: "11111111-1111-4111-8111-111111111111", Spec: exampleSpec(t)}}
	conciliator := newTestConciliator(t, st, server.URL, &logs)

	processed, err := conciliator.processOne()
	if err != nil {
		t.Fatalf("processOne: %v", err)
	}
	if !processed {
		t.Fatal("expected the row to be processed")
	}
	if st.tx.status != store.StatusFailed {
		t.Errorf("status = %q, want FAILED", st.tx.status)
	}
	if !st.tx.committed {
		t.Error("FAILED must be committed")
	}
	if !strings.Contains(logs.String(), "experiment.failed") {
		t.Errorf("missing experiment.failed log: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("HTTP 5xx should be logged at warn: %s", logs.String())
	}
}

func TestProcessOneInvalidStoredSpec(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"data":{}}`)
	}))
	defer server.Close()

	st := &fakeStore{row: &store.Claimed{ID: "11111111-1111-4111-8111-111111111111", Spec: []byte(`{not-json`)}}
	conciliator := newTestConciliator(t, st, server.URL, io.Discard)

	processed, err := conciliator.processOne()
	if err != nil {
		t.Fatalf("processOne: %v", err)
	}
	if !processed || st.tx.status != store.StatusFailed || !st.tx.committed {
		t.Errorf("processed=%v status=%q committed=%v", processed, st.tx.status, st.tx.committed)
	}
	if calls.Load() != 0 {
		t.Errorf("Litmus should not be called for an invalid spec, calls = %d", calls.Load())
	}
}

func TestProcessOneStatusUpdateFailureRollsBack(t *testing.T) {
	server := litmusServer(t, "", nil)
	defer server.Close()

	st := &fakeStore{
		row:       &store.Claimed{ID: "11111111-1111-4111-8111-111111111111", Spec: exampleSpec(t)},
		statusErr: errors.New("update failed"),
	}
	conciliator := newTestConciliator(t, st, server.URL, io.Discard)

	processed, err := conciliator.processOne()
	if err == nil {
		t.Fatal("expected an error")
	}
	if !processed {
		t.Fatal("expected the row to be processed")
	}
	if !st.tx.rolledBack {
		t.Error("transaction must be rolled back")
	}
	if st.tx.committed {
		t.Error("transaction must not be committed")
	}
}

func TestProcessOneNoRows(t *testing.T) {
	conciliator := newTestConciliator(t, &fakeStore{}, "http://127.0.0.1:1", io.Discard)
	processed, err := conciliator.processOne()
	if err != nil {
		t.Fatalf("processOne: %v", err)
	}
	if processed {
		t.Fatal("no row should not be processed")
	}
}
