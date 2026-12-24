package notify

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/train"
	"github.com/wangzw/devflow/internal/worker"
)

const (
	processorWorkerName  = "notify-changes"
	processorEvery       = time.Minute
	processorMinBackoff  = time.Second
	processorMaxBackoff  = time.Minute
	processorShelveAfter = 10 * time.Minute

	streamLedger   = "ledger"
	streamExternal = "external"
)

type changeKey struct {
	stream string
	seq    int64
}

type nextChange struct {
	key      changeKey
	at       time.Time
	ledger   ledger.Change
	external external.Change
	train    train.SourceEvent

	warnTrainGap  bool
	trainPosition int64
	oldest        int64
}

type processor struct {
	m         *module
	h         handler
	loop      *worker.Loop
	retryLoop *worker.Loop
	execMu    sync.Mutex
	sources   map[string]shelvedSource

	mu             sync.Mutex
	startCalled    bool
	started        bool
	stopped        bool
	cancel         context.CancelFunc
	failed         *changeKey
	firstFailedAt  time.Time
	warnedTrainGap *changeKey
	wg             sync.WaitGroup
}

var _ background = (*processor)(nil)

func newProcessor(m *module, h handler) *processor {
	p := &processor{m: m, h: h}
	p.loop = worker.New(m.clock, worker.Options{
		Name:       processorWorkerName,
		Every:      processorEvery,
		MinBackoff: processorMinBackoff,
		MaxBackoff: processorMaxBackoff,
	}, p.run)
	p.retryLoop = worker.New(m.clock, worker.Options{
		Name:  shelvedRetryWorkerName,
		Every: shelvedRetryEvery,
	}, p.runShelvedRetries)
	p.registerShelvedSource(streamLedger, ledgerShelvedSource{svc: m.ledger})
	p.registerShelvedSource(streamExternal, externalShelvedSource{svc: m.external})
	if source := p.trainSource(); source.enabled() {
		p.registerShelvedSource(streamTrain, newTrainShelvedSource(source))
	}
	return p
}

func (p *processor) trainSource() trainSource {
	return newTrainSource(p.m.train)
}

func (p *processor) Start(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.startCalled {
		panic("notify: processor Start called more than once")
	}
	p.startCalled = true
	if p.stopped {
		return
	}
	p.started = true
	runCtx, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	ledgerSignals := p.m.ledger.Subscribe()
	externalSignals := p.m.external.Subscribe()
	source := p.trainSource()
	if source.enabled() {
		trainSignals := source.subscribe()
		p.wg.Add(3)
		go p.watch(runCtx, ledgerSignals)
		go p.watch(runCtx, externalSignals)
		go p.watch(runCtx, trainSignals)
	} else {
		p.wg.Add(2)
		go p.watch(runCtx, ledgerSignals)
		go p.watch(runCtx, externalSignals)
	}
	p.loop.Start(runCtx)
	p.retryLoop.Start(runCtx)
}

func (p *processor) Stop() {
	p.mu.Lock()
	p.stopped = true
	cancel := p.cancel
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	p.loop.Stop()
	p.retryLoop.Stop()
	p.wg.Wait()
}

func (p *processor) watch(ctx context.Context, signals <-chan struct{}) {
	defer p.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-signals:
			if !ok {
				return
			}
			p.loop.Wake()
		}
	}
}

func (p *processor) run(ctx context.Context) error {
	p.execMu.Lock()
	defer p.execMu.Unlock()
	for {
		if ctx.Err() != nil {
			return nil
		}
		next, ok, err := p.next(ctx)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		if ctx.Err() != nil {
			return nil
		}
		p.clearOtherFailure(next.key)
		if err := p.applyChecked(ctx, next); err != nil {
			return err
		}
		if p.clearFailure() {
			p.loop.Wake()
			return nil
		}
	}
}

func (p *processor) applyChecked(ctx context.Context, next nextChange) (err error) {
	defer func() {
		if r := recover(); r != nil {
			failure := changePanicError(next.key, r)
			if project, shelved := p.failChange(ctx, next, panicMessage(r)); shelved {
				p.logShelvedPanic(next, project, failure)
				err = nil
				return
			}
			panic(failure)
		}
	}()
	if applyErr := p.apply(ctx, next); applyErr != nil {
		wrapped := fmt.Errorf("notify: %s change %d: %w", next.key.stream, next.key.seq, applyErr)
		if project, shelved := p.failChange(ctx, next, applyErr.Error()); shelved {
			p.logShelved(next, project, conciseFailure(applyErr.Error()))
			return nil
		}
		return wrapped
	}
	return nil
}

func changePanicError(key changeKey, r any) error {
	if original, ok := r.(error); ok {
		return fmt.Errorf("notify: %s change %d: %w", key.stream, key.seq, original)
	}
	return fmt.Errorf("notify: %s change %d: %v", key.stream, key.seq, r)
}

func panicMessage(r any) string {
	if err, ok := r.(error); ok {
		return conciseFailure(err.Error())
	}
	return conciseFailure(fmt.Sprint(r))
}

func (p *processor) failChange(ctx context.Context, next nextChange, message string) (external.ProjectID, bool) {
	now := p.m.clock.Now()
	shelvable, firstFailedAt := p.noteFailure(next.key, now)
	if !shelvable {
		return 0, false
	}
	project, err := p.shelveChange(ctx, next, conciseFailure(message), firstFailedAt, now)
	if err != nil {
		return 0, false
	}
	return project, true
}

func (p *processor) logShelvedPanic(next nextChange, project external.ProjectID, failure error) {
	p.shelvedLogger().Error("notify: shelved change after panic",
		"stream", next.key.stream,
		"seq", next.key.seq,
		"project", int64(project),
		"panic", failure,
		"stack", string(debug.Stack()))
}

func (p *processor) apply(ctx context.Context, next nextChange) error {
	if next.warnTrainGap {
		p.warnTrainGapOnce(next)
	}
	return dbtx.Write(ctx, p.m.db, func(tx *gorm.DB) error {
		before, err := maxNumber(tx)
		if err != nil {
			return err
		}
		if err := p.handleChange(tx, next); err != nil {
			return err
		}
		after, err := maxNumber(tx)
		if err != nil {
			return err
		}
		if err := writePosition(tx, next.key.stream, next.key.seq); err != nil {
			return err
		}
		if after > before {
			p.m.publishAfterCommit(tx)
		}
		return nil
	})
}

func (p *processor) warnTrainGapOnce(next nextChange) {
	p.mu.Lock()
	if p.warnedTrainGap != nil && *p.warnedTrainGap == next.key {
		p.mu.Unlock()
		return
	}
	key := next.key
	p.warnedTrainGap = &key
	p.mu.Unlock()
	p.shelvedLogger().Warn("notify: train position behind retained events",
		"stream", streamTrain,
		"position", next.trainPosition,
		"oldest", next.oldest)
}

func (p *processor) handleChange(tx *gorm.DB, next nextChange) error {
	delayed, err := changeIsShelved(tx, next.key)
	if err != nil {
		return err
	}
	setStoredMetadata(tx, storedMetadata{Delayed: delayed})
	switch next.key.stream {
	case streamLedger:
		return p.h.ledgerChange(tx, next.ledger)
	case streamExternal:
		return p.h.externalChange(tx, next.external)
	case streamTrain:
		return p.h.trainChange(tx, next.train)
	default:
		return fmt.Errorf("notify: unknown stream %q", next.key.stream)
	}
}

func changeIsShelved(tx *gorm.DB, key changeKey) (bool, error) {
	var count int
	if err := tx.Raw(
		`SELECT count(*) FROM notify_shelved WHERE stream = ? AND seq = ?`,
		key.stream, key.seq,
	).Scan(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func (p *processor) next(ctx context.Context) (nextChange, bool, error) {
	var chosen nextChange
	var ok bool
	err := dbtx.Read(ctx, p.m.db, func(tx *gorm.DB) error {
		positions, err := readPositions(tx)
		if err != nil {
			return err
		}
		ledgerChanges, err := p.m.ledger.Changes(tx, positions[streamLedger], 1)
		if err != nil {
			return err
		}
		externalChanges, err := p.m.external.Changes(tx, positions[streamExternal], 1)
		if err != nil {
			return err
		}
		var trainEvents []train.SourceEvent
		var oldest int64
		source := p.trainSource()
		if source.enabled() {
			trainEvents, err = source.events(tx, positions[streamTrain], 1)
			if err != nil {
				return err
			}
			oldest, _, err = source.bounds(tx)
			if err != nil {
				return err
			}
		}
		chosen, ok = pickNext(ledgerChanges, externalChanges, trainEvents)
		if ok && chosen.key.stream == streamTrain && source.enabled() {
			position := positions[streamTrain]
			if position != 0 && position+1 < oldest {
				chosen.warnTrainGap = true
				chosen.trainPosition = position
				chosen.oldest = oldest
			}
		}
		return nil
	})
	if err != nil {
		return nextChange{}, false, err
	}
	return chosen, ok, nil
}

func (p *processor) noteFailure(key changeKey, at time.Time) (bool, time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failed == nil || *p.failed != key {
		k := key
		p.failed = &k
		p.firstFailedAt = at
	}
	return at.Sub(p.firstFailedAt) > processorShelveAfter, p.firstFailedAt
}

func (p *processor) clearFailure() bool {
	p.mu.Lock()
	hadFailure := p.failed != nil
	p.failed = nil
	p.firstFailedAt = time.Time{}
	p.mu.Unlock()
	return hadFailure
}

func (p *processor) clearOtherFailure(key changeKey) {
	p.mu.Lock()
	if p.failed != nil && *p.failed != key {
		p.failed = nil
		p.firstFailedAt = time.Time{}
	}
	p.mu.Unlock()
}

func (p *processor) Idle() bool {
	p.mu.Lock()
	started, stopped := p.started, p.stopped
	failed := p.failed
	p.mu.Unlock()
	if !started || stopped {
		return p.loop.Idle() && p.retryLoop.Idle()
	}
	if !p.retryLoop.Idle() {
		return false
	}
	// Read the position before asking Loop.Idle. Reversing the two checks can
	// report idle while work started between them is still running.
	next, ok, err := p.next(context.Background())
	if err != nil {
		return false
	}
	if ok && (failed == nil || next.key != *failed) {
		return false
	}
	return p.loop.Idle() && p.retryLoop.Idle()
}

func readPositions(tx *gorm.DB) (map[string]int64, error) {
	var rows []struct {
		Stream string `gorm:"column:stream"`
		Seq    int64  `gorm:"column:seq"`
	}
	if err := tx.Raw("SELECT stream, seq FROM notify_positions").Scan(&rows).Error; err != nil {
		return nil, err
	}
	positions := make(map[string]int64, len(rows))
	for _, row := range rows {
		positions[row.Stream] = row.Seq
	}
	return positions, nil
}

func writePosition(tx *gorm.DB, stream string, seq int64) error {
	return tx.Exec(
		`INSERT INTO notify_positions (stream, seq) VALUES (?, ?) ON CONFLICT(stream) DO UPDATE SET seq = excluded.seq`,
		stream, seq,
	).Error
}

func pickNext(ledgerChanges []ledger.Change, externalChanges []external.Change, trainEvents []train.SourceEvent) (nextChange, bool) {
	var chosen nextChange
	found := false
	consider := func(candidate nextChange) {
		if !found || candidate.at.Before(chosen.at) {
			chosen = candidate
			found = true
		}
	}
	if len(ledgerChanges) > 0 {
		c := ledgerChanges[0]
		consider(nextChange{key: changeKey{stream: streamLedger, seq: c.Seq}, at: c.At, ledger: c})
	}
	if len(externalChanges) > 0 {
		c := externalChanges[0]
		consider(nextChange{key: changeKey{stream: streamExternal, seq: c.Seq}, at: c.At, external: c})
	}
	if len(trainEvents) > 0 {
		ev := trainEvents[0]
		consider(nextChange{key: changeKey{stream: streamTrain, seq: ev.ID}, at: ev.At, train: ev})
	}
	if !found {
		return nextChange{}, false
	}
	return chosen, true
}
