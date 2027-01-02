// Package reconcile runs the conciliator loop (spec §6).
package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/rogeriofbrito/res-code/internal/litmus"
	"github.com/rogeriofbrito/res-code/internal/model"
	"github.com/rogeriofbrito/res-code/internal/store"
)

// Store is the persistence subset used by the conciliator.
type Store interface {
	Claim(ctx context.Context) (store.Tx, *store.Claimed, error)
	SetStatus(ctx context.Context, tx store.Tx, id, status string) error
}

// Conciliator polls the experiments table and calls Litmus for one row at a
// time inside a single transaction.
type Conciliator struct {
	store            Store
	renderer         *litmus.Renderer
	client           *litmus.Client
	log              *slog.Logger
	pollInterval     time.Duration
	reconcileTimeout time.Duration

	mu       sync.Mutex
	inflight context.CancelFunc
}

// New builds a conciliator.
func New(st Store, renderer *litmus.Renderer, client *litmus.Client, logger *slog.Logger,
	pollInterval, reconcileTimeout time.Duration) *Conciliator {
	return &Conciliator{
		store:            st,
		renderer:         renderer,
		client:           client,
		log:              logger,
		pollInterval:     pollInterval,
		reconcileTimeout: reconcileTimeout,
	}
}

// Run processes rows until ctx is canceled. An in-flight transaction is
// allowed to finish; CancelInflight aborts it when the shutdown grace expires.
func (c *Conciliator) Run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		processed, err := c.processOne()
		if err != nil {
			c.log.ErrorContext(ctx, "reconcile.iteration.failed", "error", err)
		}
		if processed {
			continue
		}
		if !sleep(ctx, jitter(c.pollInterval)) {
			return nil
		}
	}
}

// CancelInflight cancels the Litmus call and transaction currently in flight.
func (c *Conciliator) CancelInflight() {
	c.mu.Lock()
	cancel := c.inflight
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *Conciliator) processOne() (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.reconcileTimeout)
	c.setInflight(cancel)
	defer func() {
		c.setInflight(nil)
		cancel()
	}()

	tx, row, err := c.store.Claim(ctx)
	if errors.Is(err, store.ErrNoClaimable) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	c.log.InfoContext(ctx, "experiment.claimed", "experiment_id", row.ID)
	start := time.Now()

	handleErr := c.handle(ctx, row)
	if handleErr != nil {
		if ctx.Err() != nil {
			// Shutdown or RECONCILE_TIMEOUT: leave the row PENDING.
			store.Rollback(tx)
			return true, fmt.Errorf("reconcile aborted: %w", handleErr)
		}
		if err := c.store.SetStatus(ctx, tx, row.ID, store.StatusFailed); err != nil {
			store.Rollback(tx)
			return true, err
		}
		if err := tx.Commit(ctx); err != nil {
			return true, fmt.Errorf("commit FAILED status: %w", err)
		}
		c.logFailure(ctx, row.ID, handleErr)
		return true, nil
	}

	if err := c.store.SetStatus(ctx, tx, row.ID, store.StatusReconciled); err != nil {
		store.Rollback(tx)
		return true, err
	}
	if err := tx.Commit(ctx); err != nil {
		return true, fmt.Errorf("commit RECONCILED status: %w", err)
	}
	c.log.InfoContext(ctx, "experiment.reconciled",
		"experiment_id", row.ID,
		"duration_ms", time.Since(start).Milliseconds())
	return true, nil
}

func (c *Conciliator) handle(ctx context.Context, row *store.Claimed) error {
	var experiment model.Experiment
	if err := json.Unmarshal(row.Spec, &experiment); err != nil {
		return fmt.Errorf("decode stored experiment: %w", err)
	}

	delay, hasDelay, err := model.ReconcileDelay(experiment.Labels)
	if err != nil {
		return fmt.Errorf("reconcile delay: %w", err)
	}
	if hasDelay {
		if delay >= c.reconcileTimeout {
			return fmt.Errorf("reconcile delay %s does not fit in RECONCILE_TIMEOUT %s", delay, c.reconcileTimeout)
		}
		if !sleep(ctx, delay) {
			return ctx.Err()
		}
	}

	name := litmus.ResourceName(experiment.Name)
	// The manifest label res-code.io/experiment-id stays the row id. The id
	// sent to Litmus is a separate experiment id.
	manifest, err := c.renderer.Render(&experiment, row.ID)
	if err != nil {
		return fmt.Errorf("render manifest: %w", err)
	}
	// The rendered manifest is never persisted (spec §6.2); debug logging is
	// the only copy kept.
	litmusID, found, err := c.client.FindExperimentByName(ctx, name)
	if err != nil {
		return fmt.Errorf("find Litmus experiment: %w", err)
	}
	if !found {
		// A deleted Litmus experiment keeps its old id and saveChaosExperiment
		// fails if that id is reused. Create with a new id instead.
		litmusID = uuid.NewString()
	}
	// The rendered manifest is never persisted (spec §6.2); debug logging is
	// the only copy kept. litmus_experiment_id is the id sent to Litmus, which
	// is not the row id.
	c.log.DebugContext(ctx, "manifest.rendered",
		"experiment_id", row.ID,
		"litmus_experiment_id", litmusID,
		"manifest", manifest)

	return c.client.SaveChaosExperiment(ctx, litmus.SaveRequest{
		ID: litmusID,
		// Litmus requires request.name to match the manifest's
		// metadata.name, which is the experiment name with no id suffix.
		Name:        name,
		Description: experiment.Description,
		Tags:        tags(experiment.Labels),
		Manifest:    manifest,
	})
}

func (c *Conciliator) logFailure(ctx context.Context, experimentID string, err error) {
	level := slog.LevelError
	var failure *litmus.Failure
	if errors.As(err, &failure) {
		level = failure.Severity()
	}
	c.log.Log(ctx, level, "experiment.failed", "experiment_id", experimentID, "error", err.Error())
}

func (c *Conciliator) setInflight(cancel context.CancelFunc) {
	c.mu.Lock()
	c.inflight = cancel
	c.mu.Unlock()
}

func tags(labels map[string]string) []string {
	result := make([]string, 0, len(labels))
	for key, value := range labels {
		if key == model.ReconcileDelayLabel {
			continue
		}
		result = append(result, key+"="+value)
	}
	sort.Strings(result)
	return result
}

func jitter(interval time.Duration) time.Duration {
	if interval <= 0 {
		return 0
	}
	spread := int64(interval) / 5
	if spread <= 0 {
		return interval
	}
	return interval - time.Duration(spread) + time.Duration(rand.Int64N(2*spread+1))
}

func sleep(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
