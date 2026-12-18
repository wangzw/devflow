package reconcile

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
)

type contentWindowEntry struct {
	valid    bool
	seq      int64
	baseline ledger.EventID
	since    time.Time
	at       time.Time
	hasAt    bool
	window   string
}

// ContentQualityFingerprint returns the cache fingerprint for the projects and
// time window. It reads the inputs ContentQuality depends on without loading
// candidate items, events, or findings.
func (s *service) ContentQualityFingerprint(tx *gorm.DB, projects []external.ProjectID, since time.Time) (string, error) {
	seq, err := s.ledger.LastSeq(tx)
	if err != nil {
		return "", err
	}
	r := s.activeRulesSnapshot()
	contentEnabled := r != nil && r.Content != nil
	var baseline ledger.EventID
	hasBaseline := false
	if contentEnabled {
		baseline, hasBaseline, err = readContentBaseline(tx)
		if err != nil {
			return "", err
		}
	}
	window := "none"
	if contentEnabled && hasBaseline && len(projects) > 0 {
		window, err = s.earliestContentEventAt(tx, seq, baseline, since)
		if err != nil {
			return "", err
		}
	}
	sizeVersions := map[external.ProjectID]string{}
	if contentEnabled && hasBaseline && window != "none" && len(projects) > 0 {
		sizeVersions, err = s.ledger.SizeFingerprints(tx, projects, baseline)
		if err != nil {
			return "", err
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "seq=%d;rules=%s;baseline=%d:%t;window=%s;", seq, contentRulesFingerprint(r), baseline, hasBaseline, window)
	for _, project := range projects {
		corrected, err := s.ledger.Corrections(tx, project, since)
		if err != nil {
			return "", err
		}
		var sizes string
		if contentEnabled && hasBaseline && window != "none" {
			sizes = sizeVersions[project]
		}

		fmt.Fprintf(&b, "p%d=%d:%s;", project, corrected, sizes)
	}
	return b.String(), nil
}

// ContentQualityRulesVersion returns the active rules part of the content
// quality fingerprint. A caller reading in one transaction can recheck it after
// computing stats without repeating the ledger queries, whose snapshot cannot
// change within that transaction.
func (s *service) ContentQualityRulesVersion() string {
	return contentRulesFingerprint(s.activeRulesSnapshot())
}

// contentRulesFingerprint hashes the full active rules snapshot, mapping a nil
// rules value and absent content section to the same value because both leave
// only corrections in ContentQuality.
func contentRulesFingerprint(r *rules.Rules) string {
	if r == nil || r.Content == nil {
		return "none"
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return "unhashable"
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// earliestContentEventAt returns the earliest registration time at or after
// since among non-deleted events after the baseline. Moving since past that
// boundary is the next point at which counted content findings can drop out.
// While the ledger sequence and baseline are unchanged and since still falls
// before the cached boundary, the boundary cannot have moved.
func (s *service) earliestContentEventAt(tx *gorm.DB, seq int64, baseline ledger.EventID, since time.Time) (string, error) {
	s.contentWindowMu.Lock()
	defer s.contentWindowMu.Unlock()
	cached := s.contentWindow
	if cached.valid && cached.seq == seq && cached.baseline == baseline &&
		!since.Before(cached.since) && (!cached.hasAt || !since.After(cached.at)) {
		return cached.window, nil
	}
	query := "SELECT MIN(at) FROM events WHERE id > ? AND deleted_at IS NULL"
	args := []any{int64(baseline)}
	if !since.IsZero() {
		query += " AND at >= ?"
		args = append(args, since.UTC())
	}
	var at sql.NullString
	if err := tx.Raw(query, args...).Row().Scan(&at); err != nil {
		return "", fmt.Errorf("reconcile: loading content window boundary: %w", err)
	}
	window := "none"
	entry := contentWindowEntry{valid: true, seq: seq, baseline: baseline, since: since}
	if at.Valid {
		window = at.String
		entry.window = window
		parsed, err := time.Parse("2006-01-02 15:04:05.999999999-07:00", at.String)
		if err != nil {
			// Leave the entry invalid so the next call reads the boundary again.
			return window, nil
		}
		entry.at = parsed
		entry.hasAt = true
	} else {
		entry.window = window
	}
	s.contentWindow = entry
	return window, nil
}
