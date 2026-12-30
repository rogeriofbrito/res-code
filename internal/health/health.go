// Package health serves the HTTP health check shared by the server and
// conciliator.
package health

import "net/http"

// Path is the health check route exposed by both processes.
const Path = "/healthz"

// Register mounts the health check on mux.
func Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+Path, Handle)
}

// Handle reports that the process is up.
func Handle(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}` + "\n"))
}
