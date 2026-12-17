package ledger

import "gorm.io/gorm"

func decideTool() tool { return tool{} }

func (s *service) Decisions(tx *gorm.DB, f Filter) ([]Decision, error) {
	return nil, notImplemented("Decisions")
}

func (s *service) AddDecision(tx *gorm.DB, d Decision) (DecisionID, error) {
	return 0, notImplemented("AddDecision")
}
