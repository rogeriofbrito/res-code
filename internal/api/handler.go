// Package api implements the single HTTP route exposed by res-code
// (spec §4).
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rogeriofbrito/res-code/internal/model"
	"github.com/rogeriofbrito/res-code/internal/store"
)

// maxBodyBytes is the request body limit from spec §4.1.
const maxBodyBytes = 1 << 20

// Store is the persistence subset used by the HTTP handler.
type Store interface {
	Save(ctx context.Context, id, name string, spec []byte) (store.Record, error)
}

// Handler serves POST /experiments.
type Handler struct {
	store     Store
	allowlist map[string]struct{}
	log       *slog.Logger
}

// NewHandler builds the HTTP handler.
func NewHandler(st Store, allowlist map[string]struct{}, logger *slog.Logger) *Handler {
	return &Handler{store: st, allowlist: allowlist, log: logger}
}

// Register mounts the handler on mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("POST /experiments", h)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	requestID := newRequestID()

	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		h.reject(w, r, requestID, http.StatusUnsupportedMediaType,
			"content type must be application/json", "")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	var experiment model.Experiment
	if err := decoder.Decode(&experiment); err != nil {
		h.rejectDecode(w, r, requestID, err)
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		h.reject(w, r, requestID, http.StatusBadRequest,
			"request body must contain a single JSON object", "")
		return
	}

	experiment.ApplyDefaults()
	if err := experiment.Validate(h.allowlist); err != nil {
		var validationErr *model.ValidationError
		if errors.As(err, &validationErr) {
			h.reject(w, r, requestID, http.StatusBadRequest, validationErr.Message, validationErr.Field)
			return
		}
		h.reject(w, r, requestID, http.StatusBadRequest, err.Error(), "")
		return
	}

	spec, err := experiment.CanonicalJSON()
	if err != nil {
		h.internal(w, r, requestID, fmt.Errorf("encode experiment: %w", err))
		return
	}

	id, err := newUUID()
	if err != nil {
		h.internal(w, r, requestID, fmt.Errorf("generate experiment id: %w", err))
		return
	}

	record, err := h.store.Save(r.Context(), id, experiment.Name, spec)
	switch {
	case err == nil:
		h.log.InfoContext(r.Context(), "request.received",
			"request_id", requestID, "experiment_id", record.ID)
		writeRecord(w, record)
		return
	case errors.Is(err, store.ErrPending):
		h.reject(w, r, requestID, http.StatusConflict, "experiment is pending", "name")
		return
	case errors.Is(err, store.ErrLocked):
		h.reject(w, r, requestID, http.StatusLocked, "experiment is locked", "name")
		return
	case isStorageUnavailable(err):
		h.log.ErrorContext(r.Context(), "request.rejected",
			"request_id", requestID, "reason", err.Error())
		writeError(w, http.StatusServiceUnavailable, "storage unavailable", "")
		return
	default:
		h.internal(w, r, requestID, err)
		return
	}
}

func (h *Handler) rejectDecode(w http.ResponseWriter, r *http.Request, requestID string, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		h.reject(w, r, requestID, http.StatusRequestEntityTooLarge,
			"request body exceeds 1 MiB", "")
		return
	}
	var validationErr *model.ValidationError
	if errors.As(err, &validationErr) {
		h.reject(w, r, requestID, http.StatusBadRequest, validationErr.Message, validationErr.Field)
		return
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		h.reject(w, r, requestID, http.StatusBadRequest, "invalid JSON value", typeErr.Field)
		return
	}
	h.reject(w, r, requestID, http.StatusBadRequest, "malformed JSON: "+err.Error(), "")
}

func (h *Handler) reject(w http.ResponseWriter, r *http.Request, requestID string, status int, message, field string) {
	h.log.WarnContext(r.Context(), "request.rejected",
		"request_id", requestID, "reason", message, "field", field)
	writeError(w, status, message, field)
}

func (h *Handler) internal(w http.ResponseWriter, r *http.Request, requestID string, err error) {
	h.log.ErrorContext(r.Context(), "request.failed", "request_id", requestID, "error", err)
	writeError(w, http.StatusInternalServerError, "internal error", "")
}

func writeRecord(w http.ResponseWriter, record store.Record) {
	writeJSON(w, http.StatusAccepted, map[string]string{
		"id":         record.ID,
		"status":     record.Status,
		"created_at": record.CreatedAt.UTC().Format(time.RFC3339Nano),
	})
}

type errorResponse struct {
	Error string `json:"error"`
	Field string `json:"field,omitempty"`
}

func writeError(w http.ResponseWriter, status int, message, field string) {
	writeJSON(w, status, errorResponse{Error: message, Field: field})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// isStorageUnavailable maps connection and server-side resource errors to 503.
func isStorageUnavailable(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && len(pgErr.Code) >= 2 {
		switch pgErr.Code[:2] {
		case "08", "53", "57", "58":
			return true
		}
		return false
	}
	return true
}

func newRequestID() string {
	var value [8]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "unknown"
	}
	return hex.EncodeToString(value[:])
}

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
