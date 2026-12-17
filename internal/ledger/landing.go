package ledger

import "context"

type landing struct {
	s *service
}

func newLanding(s *service) *landing {
	return &landing{s: s}
}

func (l *landing) start(ctx context.Context) error {
	return nil
}

func (l *landing) stop() {}

func (l *landing) wake() {}

func (l *landing) idle() bool {
	return true
}
