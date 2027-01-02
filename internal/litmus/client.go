package litmus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const saveExperimentQuery = `mutation saveChaosExperiment($projectID: ID!, $request: SaveChaosExperimentRequest!) {
  saveChaosExperiment(request: $request, projectID: $projectID)
}`

const listExperimentQuery = `query listExperiment($projectID: ID!, $request: ListExperimentRequest!) {
  listExperiment(projectID: $projectID, request: $request) {
    experiments { experimentID name }
  }
}`

const loginQuery = `mutation login($username: String!, $password: String!) {
  login(username: $username, password: $password)
}`

const maxResponseBytes = 1 << 20

// ClientConfig configures the Litmus GraphQL client (spec §7).
type ClientConfig struct {
	Endpoint     string
	AuthMode     string
	AccessToken  string
	AuthEndpoint string
	Username     string
	Password     string
	ProjectID    string
	InfraID      string
	Timeout      time.Duration
	Logger       *slog.Logger
}

// SaveRequest carries the per-experiment values of saveChaosExperiment.
type SaveRequest struct {
	ID          string
	Name        string
	Description string
	Tags        []string
	Manifest    string
}

// Client calls the Litmus portal GraphQL API.
type Client struct {
	cfg   ClientConfig
	http  *http.Client
	mu    sync.Mutex
	token string
}

// NewClient builds a Litmus client.
func NewClient(cfg ClientConfig) *Client {
	c := &Client{
		cfg:  cfg,
		http: &http.Client{Timeout: cfg.Timeout},
	}
	if cfg.AuthMode == "static_token" {
		c.token = cfg.AccessToken
	}
	return c
}

// SaveChaosExperiment calls the saveChaosExperiment mutation. A single
// re-login/retry is attempted when password authentication is used and Litmus
// rejects the token.
func (c *Client) SaveChaosExperiment(ctx context.Context, req SaveRequest) error {
	token, err := c.accessToken(ctx)
	if err != nil {
		return err
	}

	err = c.save(ctx, token, req)
	if err == nil {
		return nil
	}

	var failure *Failure
	if !errors.As(err, &failure) || !failure.Auth || c.cfg.AuthMode != "password" {
		return err
	}

	c.invalidateToken()
	token, err = c.accessToken(ctx)
	if err != nil {
		return fmt.Errorf("refresh Litmus token: %w", err)
	}
	return c.save(ctx, token, req)
}

// FindExperimentByName returns the id of the non-removed Litmus experiment
// with that exact name. found is false when Litmus has none. More than one
// exact match is an error. A removed experiment is not returned by
// listExperiment, so a deleted name is not found.
func (c *Client) FindExperimentByName(ctx context.Context, name string) (string, bool, error) {
	token, err := c.accessToken(ctx)
	if err != nil {
		return "", false, err
	}

	id, found, err := c.findByName(ctx, token, name)
	if err == nil {
		return id, found, nil
	}

	var failure *Failure
	if !errors.As(err, &failure) || !failure.Auth || c.cfg.AuthMode != "password" {
		return "", false, err
	}

	c.invalidateToken()
	token, err = c.accessToken(ctx)
	if err != nil {
		return "", false, fmt.Errorf("refresh Litmus token: %w", err)
	}
	return c.findByName(ctx, token, name)
}

func (c *Client) findByName(ctx context.Context, token, name string) (string, bool, error) {
	payload := graphQLRequest{
		OperationName: "listExperiment",
		Variables: map[string]any{
			"projectID": c.cfg.ProjectID,
			"request": map[string]any{
				"filter": map[string]any{
					// listExperiment treats experimentName as a regex and
					// defaults to 15 rows. Anchor it and still exact-match below.
					"experimentName": "^" + regexp.QuoteMeta(name) + "$",
				},
				"pagination": map[string]any{
					"page":  0,
					"limit": 100,
				},
			},
		},
		Query: listExperimentQuery,
	}

	status, body, err := c.post(ctx, c.cfg.Endpoint, token, payload, "")
	if err != nil {
		return "", false, err
	}
	if status < 200 || status >= 300 {
		return "", false, &Failure{
			Kind:       KindHTTP,
			HTTPStatus: status,
			Auth:       status == http.StatusUnauthorized || status == http.StatusForbidden,
			Err:        fmt.Errorf("Litmus returned HTTP %d: %s", status, bodyExcerpt(body)),
		}
	}

	var response struct {
		Data struct {
			ListExperiment *struct {
				Experiments []struct {
					ExperimentID string `json:"experimentID"`
					Name         string `json:"name"`
				} `json:"experiments"`
			} `json:"listExperiment"`
		} `json:"data"`
		Errors []graphQLError `json:"errors"`
	}
	if len(bytes.TrimSpace(body)) == 0 || json.Unmarshal(body, &response) != nil {
		return "", false, &Failure{
			Kind:       KindInvalidResponse,
			HTTPStatus: status,
			Err:        fmt.Errorf("decode Litmus listExperiment response: %s", bodyExcerpt(body)),
		}
	}
	if len(response.Errors) > 0 {
		message := joinErrors(response.Errors)
		return "", false, &Failure{
			Kind:       KindGraphQL,
			HTTPStatus: status,
			Auth:       isAuthMessage(message),
			Err:        fmt.Errorf("Litmus GraphQL error: %s", message),
		}
	}
	if response.Data.ListExperiment == nil {
		return "", false, &Failure{
			Kind:       KindInvalidResponse,
			HTTPStatus: status,
			Err:        fmt.Errorf("Litmus listExperiment response has no listExperiment: %s", bodyExcerpt(body)),
		}
	}

	var matches []string
	for _, experiment := range response.Data.ListExperiment.Experiments {
		if experiment.Name == name && experiment.ExperimentID != "" {
			matches = append(matches, experiment.ExperimentID)
		}
	}
	switch len(matches) {
	case 0:
		return "", false, nil
	case 1:
		return matches[0], true, nil
	default:
		return "", false, &Failure{
			Kind: KindInternal,
			Err:  fmt.Errorf("Litmus returned %d experiments named %q", len(matches), name),
		}
	}
}

func (c *Client) save(ctx context.Context, token string, req SaveRequest) error {
	tags := req.Tags
	if tags == nil {
		tags = []string{}
	}
	payload := graphQLRequest{
		OperationName: "saveChaosExperiment",
		Variables: map[string]any{
			"projectID": c.cfg.ProjectID,
			"request": map[string]any{
				"id":          req.ID,
				"name":        req.Name,
				"description": req.Description,
				"tags":        tags,
				"infraID":     c.cfg.InfraID,
				"manifest":    req.Manifest,
			},
		},
		Query: saveExperimentQuery,
	}

	status, body, err := c.post(ctx, c.cfg.Endpoint, token, payload, req.ID)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return &Failure{
			Kind:       KindHTTP,
			HTTPStatus: status,
			Auth:       status == http.StatusUnauthorized || status == http.StatusForbidden,
			Err:        fmt.Errorf("Litmus returned HTTP %d: %s", status, bodyExcerpt(body)),
		}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}

	var response graphQLResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return &Failure{
			Kind:       KindInvalidResponse,
			HTTPStatus: status,
			Err:        fmt.Errorf("decode Litmus response: %w", err),
		}
	}
	if len(response.Errors) > 0 {
		message := joinErrors(response.Errors)
		return &Failure{
			Kind:       KindGraphQL,
			HTTPStatus: status,
			Auth:       isAuthMessage(message),
			Err:        fmt.Errorf("Litmus GraphQL error: %s", message),
		}
	}
	return nil
}

func (c *Client) accessToken(ctx context.Context) (string, error) {
	if c.cfg.AuthMode == "static_token" {
		return c.cfg.AccessToken, nil
	}

	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	if token != "" {
		return token, nil
	}

	token, err := c.login(ctx)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.token = token
	c.mu.Unlock()
	return token, nil
}

func (c *Client) invalidateToken() {
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
}

func (c *Client) login(ctx context.Context) (string, error) {
	payload := graphQLRequest{
		OperationName: "login",
		Variables: map[string]any{
			"username": c.cfg.Username,
			"password": c.cfg.Password,
		},
		Query: loginQuery,
	}
	status, body, err := c.post(ctx, c.cfg.AuthEndpoint, "", payload, "")
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", &Failure{
			Kind:       KindHTTP,
			HTTPStatus: status,
			Err:        fmt.Errorf("Litmus login returned HTTP %d: %s", status, bodyExcerpt(body)),
		}
	}

	var response struct {
		Data struct {
			Login string `json:"login"`
		} `json:"data"`
		Errors []graphQLError `json:"errors"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return "", &Failure{
			Kind:       KindInvalidResponse,
			HTTPStatus: status,
			Err:        fmt.Errorf("decode Litmus login response: %w", err),
		}
	}
	if len(response.Errors) > 0 {
		return "", &Failure{
			Kind:       KindGraphQL,
			HTTPStatus: status,
			Auth:       true,
			Err:        fmt.Errorf("Litmus login error: %s", joinErrors(response.Errors)),
		}
	}
	if response.Data.Login == "" {
		return "", &Failure{
			Kind:       KindAuth,
			HTTPStatus: status,
			Auth:       true,
			Err:        errors.New("Litmus login returned an empty token"),
		}
	}
	return response.Data.Login, nil
}

func (c *Client) post(ctx context.Context, endpoint, token string, payload graphQLRequest, experimentID string) (int, []byte, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, &Failure{Kind: KindInternal, Err: fmt.Errorf("encode GraphQL request: %w", err)}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return 0, nil, &Failure{Kind: KindInternal, Err: fmt.Errorf("build Litmus request: %w", err)}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	start := time.Now()
	resp, err := c.http.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		kind := KindNetwork
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
			kind = KindTimeout
		}
		c.logRequest(ctx, experimentID, endpoint, elapsed, 0)
		return 0, nil, &Failure{Kind: kind, Err: err}
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	c.logRequest(ctx, experimentID, endpoint, elapsed, resp.StatusCode)
	if readErr != nil {
		return resp.StatusCode, nil, &Failure{
			Kind:       KindNetwork,
			HTTPStatus: resp.StatusCode,
			Err:        fmt.Errorf("read Litmus response: %w", readErr),
		}
	}
	return resp.StatusCode, body, nil
}

func (c *Client) logRequest(ctx context.Context, experimentID, endpoint string, elapsed time.Duration, status int) {
	if c.cfg.Logger == nil {
		return
	}
	attrs := []any{
		"endpoint", endpoint,
		"duration_ms", elapsed.Milliseconds(),
		"http_status", status,
	}
	if experimentID != "" {
		attrs = append(attrs, "experiment_id", experimentID)
	}
	c.cfg.Logger.DebugContext(ctx, "litmus.request", attrs...)
}

// FailureKind classifies a Litmus call failure.
type FailureKind string

const (
	KindNetwork         FailureKind = "network"
	KindTimeout         FailureKind = "timeout"
	KindHTTP            FailureKind = "http"
	KindGraphQL         FailureKind = "graphql"
	KindInvalidResponse FailureKind = "invalid_response"
	KindAuth            FailureKind = "auth"
	KindInternal        FailureKind = "internal"
)

// Failure is a classified Litmus error.
type Failure struct {
	Kind       FailureKind
	HTTPStatus int
	Auth       bool
	Err        error
}

func (f *Failure) Error() string {
	if f.HTTPStatus != 0 {
		return fmt.Sprintf("%s (HTTP %d): %v", f.Kind, f.HTTPStatus, f.Err)
	}
	return fmt.Sprintf("%s: %v", f.Kind, f.Err)
}

func (f *Failure) Unwrap() error { return f.Err }

// Severity maps the failure to the log level required by spec §6.4.
func (f *Failure) Severity() slog.Level {
	switch {
	case f.Kind == KindNetwork || f.Kind == KindTimeout:
		return slog.LevelWarn
	case f.HTTPStatus == http.StatusTooManyRequests || f.HTTPStatus >= 500:
		return slog.LevelWarn
	default:
		return slog.LevelError
	}
}

type graphQLRequest struct {
	OperationName string         `json:"operationName"`
	Variables     map[string]any `json:"variables"`
	Query         string         `json:"query"`
}

type graphQLError struct {
	Message string `json:"message"`
}

type graphQLResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []graphQLError  `json:"errors"`
}

func joinErrors(errs []graphQLError) string {
	messages := make([]string, 0, len(errs))
	for _, err := range errs {
		messages = append(messages, err.Message)
	}
	return strings.Join(messages, "; ")
}

func isAuthMessage(message string) bool {
	message = strings.ToLower(message)
	for _, marker := range []string{"unauthor", "unauthenticated", "invalid token", "token is expired", "token expired", "jwt"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

func bodyExcerpt(body []byte) string {
	const limit = 512
	text := strings.TrimSpace(string(body))
	if len(text) > limit {
		return text[:limit] + "..."
	}
	return text
}
