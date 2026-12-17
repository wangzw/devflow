package ledger

import "gorm.io/gorm"

func showTool() tool { return tool{} }

func (s *service) Summary(tx *gorm.DB, id ItemID) (string, error) {
	return "", notImplemented("Summary")
}
