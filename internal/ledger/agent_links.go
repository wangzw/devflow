package ledger

import "gorm.io/gorm"

// AgentLinks returns the agent links matching f ordered by ID.
func (s *service) AgentLinks(tx *gorm.DB, f LinkFilter) ([]AgentLink, error) {
	return loadAgentLinks(tx, f)
}
