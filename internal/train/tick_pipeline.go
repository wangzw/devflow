package train

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	github "github.com/wangzw/devflow/internal/external/github/rest"
)

type pipelineDeps struct {
	svc            *Service
	arb            failureArbiterRuntime
	act            actionRuntime
	failureTimeout time.Duration
}

// ExtendTick runs the post-commit tick stages for one target in their fixed order.
func (d *pipelineDeps) ExtendTick(ctx context.Context, a *targetActor, st *tickState) error {
	if d == nil || d.svc == nil || a == nil || st == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := st.At.UTC()
	if st.At.IsZero() {
		now = d.svc.clockNow()
	}
	stages := d.svc.stages()
	if stages != nil {
		if err := stages.pollChecks(ctx, d.svc, d.arb, d.act, a, st, now); err != nil {
			return err
		}
	}
	landErr := stageLanding(ctx, d.svc, d.arb, d.act, a, st)
	var scheduleErr error
	if stages != nil {
		scheduleErr = stages.schedule(ctx, d.svc, d.arb, d.act, a, st, now)
	}
	if landErr != nil || scheduleErr != nil {
		if landErr != nil && scheduleErr != nil {
			return errors.Join(landErr, scheduleErr)
		}
		if landErr != nil {
			return landErr
		}
		return scheduleErr
	}
	return nil
}

type capacityPoller struct {
	svc      *Service
	arb      failureArbiterRuntime
	clk      clock.Clock
	interval time.Duration

	controlMu sync.Mutex
	roundMu   sync.Mutex
	mu        sync.Mutex
	started   bool
	cancel    context.CancelFunc
	done      chan struct{}
	roundDone chan struct{}
}

func newCapacityPoller(s *Service, arb failureArbiterRuntime) *capacityPoller {
	if s == nil || arb == nil {
		return nil
	}
	if len(s.cfg.SelfHostedLabels) == 0 && s.cfg.MaxConcurrentJobs == nil {
		return nil
	}
	p := &capacityPoller{
		svc:      s,
		arb:      arb,
		clk:      clock.Real(),
		interval: defaultPollInterval,
	}
	if s.clock != nil {
		p.clk = s.clock
	}
	if s.cfg.PollInterval > 0 {
		p.interval = s.cfg.PollInterval
	}
	return p
}

func newCapacityPollerSeam(s *Service, arb failureArbiterRuntime) backgroundService {
	p := newCapacityPoller(s, arb)
	if p == nil {
		return nil
	}
	return p
}

// Start launches the capacity refresh loop.
func (p *capacityPoller) Start(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.controlMu.Lock()
	defer p.controlMu.Unlock()

	p.mu.Lock()
	if p.started {
		p.mu.Unlock()
		return nil
	}
	if p.svc == nil || p.arb == nil {
		p.mu.Unlock()
		return errors.New("train: capacity poller is not configured")
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	p.started = true
	p.cancel = cancel
	p.done = done
	p.mu.Unlock()

	go func() {
		defer close(done)
		p.loop(runCtx)
	}()
	return nil
}

// Stop cancels the capacity refresh loop and waits for it to exit.
func (p *capacityPoller) Stop(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.controlMu.Lock()
	defer p.controlMu.Unlock()

	p.mu.Lock()
	if !p.started {
		p.mu.Unlock()
		return nil
	}
	cancel := p.cancel
	done := p.done
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	p.mu.Lock()
	if p.done == done {
		p.started = false
		p.cancel = nil
		p.done = nil
	}
	p.mu.Unlock()
	return nil
}

// WaitIdle waits for an in-flight refresh and for the arbiter queue to drain.
func (p *capacityPoller) WaitIdle(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		roundDone := p.roundDone
		p.mu.Unlock()
		if roundDone != nil {
			select {
			case <-roundDone:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if p.arb != nil && p.arb.queuedCount() > 0 {
			timer := time.NewTimer(time.Millisecond)
			select {
			case <-timer.C:
				continue
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
		return nil
	}
}

func (p *capacityPoller) loop(ctx context.Context) {
	for {
		interval := p.interval
		if interval <= 0 {
			interval = defaultPollInterval
		}
		select {
		case <-ctx.Done():
			return
		case <-p.clk.After(interval):
		}
		if ctx.Err() != nil {
			return
		}
		_ = p.refreshOnce(ctx)
		if ctx.Err() != nil {
			return
		}
	}
}

func (p *capacityPoller) refreshOnce(ctx context.Context) error {
	if p == nil || p.arb == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.roundMu.Lock()
	defer p.roundMu.Unlock()

	done := make(chan struct{})
	p.mu.Lock()
	p.roundDone = done
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.roundDone == done {
			p.roundDone = nil
		}
		p.mu.Unlock()
		close(done)
	}()

	now := p.clk.Now().UTC()
	var firstErr error
	if p.svc != nil {
		gh := p.svc.githubFor(p.svc.cfg.DefaultTarget)
		if gh == nil {
			p.svc.logWarn("train capacity snapshot unavailable", "error", "GitHub client is not configured")
		} else {
			snapshot, err := fetchCapacitySnapshot(ctx, gh, p.svc.cfg.SelfHostedLabels, p.svc.cfg.MaxConcurrentJobs, now)
			if err != nil {
				if ctx.Err() == nil {
					p.svc.logWarn("train capacity snapshot failed", "error", err)
				}
				firstErr = err
			} else {
				p.arb.UpdateSnapshot(snapshot)
			}
		}
	}
	expired := p.arb.ExpirePending(now, p.interval)
	if err := p.handBackExpired(ctx, expired); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (p *capacityPoller) handBackExpired(ctx context.Context, expired []segmentCandidate) error {
	if len(expired) == 0 || p.svc == nil {
		return nil
	}
	targets := make([]string, 0)
	seen := make(map[string]bool, len(expired))
	for _, candidate := range expired {
		if candidate.Target == "" || seen[candidate.Target] {
			continue
		}
		seen[candidate.Target] = true
		targets = append(targets, candidate.Target)
	}
	sort.Strings(targets)
	var firstErr error
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return err
		}
		actor, err := p.svc.ensureActor(target)
		if err != nil {
			if ctx.Err() == nil {
				p.svc.logWarn("train expired segment handoff failed", "target", target, "error", err)
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if _, err := actor.tryTick(ctx); err != nil && ctx.Err() == nil && !errors.Is(err, errServiceStopping) {
			p.svc.logWarn("train expired segment reconcile failed", "target", target, "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func bootstrapRuntimeService(s *Service, ctx context.Context) {
	if s == nil {
		return
	}
	arb := s.failureArbiter()
	if arb == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.clockNow()
	snapshot := capacitySnapshot{
		SelfHosted:        make(map[string]runnerCapacity),
		MaxConcurrentJobs: cloneInt(s.cfg.MaxConcurrentJobs),
		PoolConflicts:     make(map[string]bool),
		ObservedAt:        now,
	}
	gh := s.githubFor(s.cfg.DefaultTarget)
	if gh == nil {
		s.logWarn("train startup capacity snapshot unavailable", "error", "GitHub client is not configured")
	} else if fetched, err := fetchCapacitySnapshot(ctx, gh, s.cfg.SelfHostedLabels, s.cfg.MaxConcurrentJobs, now); err != nil {
		if ctx.Err() == nil {
			s.logWarn("train startup capacity snapshot failed", "error", err)
		}
	} else {
		snapshot = fetched
	}
	seeds, err := s.reservationSeeds(ctx, now)
	if err != nil {
		s.logWarn("train startup reservation rebuild failed", "error", err)
		seeds = nil
	}
	arb.Rebuild(seeds, snapshot)
	if act := s.failureActionExecutor(); act != nil {
		if err := act.ReconcilePending(ctx); err != nil && ctx.Err() == nil {
			s.logWarn("train startup action reconciliation failed", "error", err)
		}
	}
}

func (s *Service) reservationSeeds(ctx context.Context, now time.Time) ([]reservationSeed, error) {
	seeds := make([]reservationSeed, 0)
	if s == nil || s.store == nil || s.db == nil {
		return seeds, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	repo := s.repoKey()
	targets, err := s.store.listTargets(s.db, repo)
	if err != nil {
		return nil, err
	}
	estimate := estimateCapacityPools(s)
	for _, row := range targets {
		if row.Repo != repo || row.InvalidAt != nil {
			continue
		}
		segments, err := s.store.openSegments(s.db, row.Repo, row.Target)
		if err != nil {
			return nil, err
		}
		for _, seg := range segments {
			if seg.State != "checking" || seg.Ended != nil {
				continue
			}
			pools := latestSegmentDemand(s.store, s.db, row.Repo, seg.ID)
			if len(pools) == 0 {
				pools = estimate
			}
			runID := int64(0)
			if runs, err := s.store.runsForSegment(s.db, row.Repo, seg.ID); err != nil {
				return nil, err
			} else {
				for i := len(runs) - 1; i >= 0; i-- {
					if runs[i].GitHubRunID > 0 {
						runID = runs[i].GitHubRunID
						break
					}
				}
			}
			var jobs []github.Job
			if runID > 0 {
				if gh := s.githubFor(row.Target); gh != nil {
					fetched, err := gh.RunJobs(ctx, runID)
					if err != nil {
						if ctx.Err() == nil {
							s.logWarn("train startup job snapshot failed", "target", row.Target, "segment_id", seg.ID, "run_id", runID, "error", err)
						}
					} else {
						jobs = fetched
					}
				}
			}
			for _, pool := range arbiterSortedPoolNames(pools) {
				if pool == "" || pools[pool] <= 0 {
					continue
				}
				seeds = append(seeds, reservationSeed{
					Target:    row.Target,
					SegmentID: int(seg.ID),
					Pool:      pool,
					Demand:    pools[pool],
					State:     arbiterPendingState,
					RunID:     runID,
					CreatedAt: now.UTC(),
					Jobs:      jobs,
				})
			}
		}
	}
	return seeds, nil
}

func estimateCapacityPools(s *Service) map[string]int {
	pools := make(map[string]int)
	if s == nil {
		return pools
	}
	if s.cfg.MaxConcurrentJobs != nil {
		pools[arbiterHostedPool] = 1
	}
	seen := make(map[string]bool, len(s.cfg.SelfHostedLabels))
	for _, label := range s.cfg.SelfHostedLabels {
		if label == "" || seen[label] {
			continue
		}
		seen[label] = true
		pools[label] = 1
	}
	return pools
}

func newPipelineDeps(s *Service, arb failureArbiterRuntime, act actionRuntime) tickExtension {
	if s == nil {
		return nil
	}
	return &pipelineDeps{
		svc:            s,
		arb:            arb,
		act:            act,
		failureTimeout: s.cfg.FailureTimeout,
	}
}

func registerTickPipelineSeams() {
	runtimeSeams.newTickExtension = newPipelineDeps
	runtimeSeams.newCapacityPoller = newCapacityPollerSeam
	runtimeSeams.bootstrapRuntime = bootstrapRuntimeService
}

func init() {
	registerTickPipelineSeams()
}

var _ backgroundService = (*capacityPoller)(nil)
