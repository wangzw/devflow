package telemetry

import (
	"fmt"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

const (
	tokenTypeInput         = "input"
	tokenTypeOutput        = "output"
	tokenTypeCacheRead     = "cache_read"
	tokenTypeCacheCreation = "cache_creation"
)

type tokenTypeValue struct {
	name  string
	value int64
}

func tokenTypeValues(tokens Tokens) []tokenTypeValue {
	return []tokenTypeValue{
		{name: tokenTypeInput, value: tokens.Input},
		{name: tokenTypeOutput, value: tokens.Output},
		{name: tokenTypeCacheRead, value: tokens.CacheRead},
		{name: tokenTypeCacheCreation, value: tokens.CacheCreation},
	}
}

// applyAttributionDelta moves one request with tokens from the old attribution
// to the new attribution in telemetry_link_tokens and telemetry_daily_split.
// Requests are counted only in the input row, other type rows carry tokens only,
// and a row is deleted when both its tokens and requests reach zero.
func applyAttributionDelta(tx *gorm.DB, sessionID session.SessionID, day string, old, new attribution, tokens Tokens) error {
	for _, delta := range attributionDeltas(old, new) {
		attr := delta.attribution
		for _, token := range tokenTypeValues(tokens) {
			tokenDelta := delta.sign * token.value
			var requestDelta int64
			if token.name == tokenTypeInput {
				requestDelta = delta.sign
			}
			if err := adjustDailySplitRow(tx, sessionID, day, attr.attributed, token.name, tokenDelta, requestDelta); err != nil {
				return err
			}
			if attr.attributed == link && attr.linkID != 0 {
				if err := adjustLinkTokenRow(tx, attr.linkID, sessionID, day, token.name, tokenDelta, requestDelta); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func adjustLinkTokenRow(tx *gorm.DB, linkID ledger.LinkID, sessionID session.SessionID, day, tokenType string, tokenDelta, requestDelta int64) error {
	rows := make([]linkTokenRow, 0, 1)
	if err := tx.Table("telemetry_link_tokens").
		Where(`link_id = ? AND session_id = ? AND day = ? AND "type" = ?`, int64(linkID), int64(sessionID), day, tokenType).
		Limit(1).Find(&rows).Error; err != nil {
		return fmt.Errorf("telemetry: loading link token row: %w", err)
	}
	var tokens, requests int64
	if len(rows) == 1 {
		tokens = rows[0].Tokens
		requests = rows[0].Requests
	}
	tokens += tokenDelta
	requests += requestDelta
	if tokens == 0 && requests == 0 {
		if len(rows) == 0 {
			return nil
		}
		if err := tx.Exec(
			`DELETE FROM telemetry_link_tokens WHERE link_id = ? AND session_id = ? AND day = ? AND "type" = ?`,
			int64(linkID), int64(sessionID), day, tokenType,
		).Error; err != nil {
			return fmt.Errorf("telemetry: deleting link token row: %w", err)
		}
		return nil
	}
	if len(rows) == 0 {
		if err := tx.Exec(
			`INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
			int64(linkID), int64(sessionID), day, tokenType, tokens, requests,
		).Error; err != nil {
			return fmt.Errorf("telemetry: inserting link token row: %w", err)
		}
		return nil
	}
	if err := tx.Exec(
		`UPDATE telemetry_link_tokens SET tokens = ?, requests = ? WHERE link_id = ? AND session_id = ? AND day = ? AND "type" = ?`,
		tokens, requests, int64(linkID), int64(sessionID), day, tokenType,
	).Error; err != nil {
		return fmt.Errorf("telemetry: updating link token row: %w", err)
	}
	return nil
}

func adjustDailySplitRow(tx *gorm.DB, sessionID session.SessionID, day, attributed, tokenType string, tokenDelta, requestDelta int64) error {
	rows := make([]dailySplitRow, 0, 1)
	if err := tx.Table("telemetry_daily_split").
		Where(`session_id = ? AND day = ? AND attributed = ? AND "type" = ?`, int64(sessionID), day, attributed, tokenType).
		Limit(1).Find(&rows).Error; err != nil {
		return fmt.Errorf("telemetry: loading daily split row: %w", err)
	}
	var tokens, requests int64
	if len(rows) == 1 {
		tokens = rows[0].Tokens
		requests = rows[0].Requests
	}
	tokens += tokenDelta
	requests += requestDelta
	if tokens == 0 && requests == 0 {
		if len(rows) == 0 {
			return nil
		}
		if err := tx.Exec(
			`DELETE FROM telemetry_daily_split WHERE session_id = ? AND day = ? AND attributed = ? AND "type" = ?`,
			int64(sessionID), day, attributed, tokenType,
		).Error; err != nil {
			return fmt.Errorf("telemetry: deleting daily split row: %w", err)
		}
		return nil
	}
	if len(rows) == 0 {
		if err := tx.Exec(
			`INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests) VALUES (?, ?, ?, ?, ?, ?)`,
			int64(sessionID), day, attributed, tokenType, tokens, requests,
		).Error; err != nil {
			return fmt.Errorf("telemetry: inserting daily split row: %w", err)
		}
		return nil
	}
	if err := tx.Exec(
		`UPDATE telemetry_daily_split SET tokens = ?, requests = ? WHERE session_id = ? AND day = ? AND attributed = ? AND "type" = ?`,
		tokens, requests, int64(sessionID), day, attributed, tokenType,
	).Error; err != nil {
		return fmt.Errorf("telemetry: updating daily split row: %w", err)
	}
	return nil
}
