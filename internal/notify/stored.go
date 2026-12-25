package notify

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
)

const (
	maxTextBytes = 8 * 1024
	omissionMark = "..."
)

func truncateText(text string) string {
	if len(text) <= maxTextBytes {
		return text
	}
	lines := splitLines(text)
	if strings.HasSuffix(text, "\n") && len(text)-1 <= maxTextBytes {
		return text[:len(text)-1]
	}
	if len(lines) == 1 {
		return truncateLine(lines[0], maxTextBytes-len(omissionMark)) + omissionMark
	}
	sum := 0
	kept := 0
	for k := 1; k < len(lines); k++ {
		sum += len(lines[k-1])
		if sum+k+len(omissionLine(len(lines)-k)) <= maxTextBytes {
			kept = k
		}
	}
	if kept > 0 {
		return strings.Join(lines[:kept], "\n") + "\n" + omissionLine(len(lines)-kept)
	}
	tail := "\n" + omissionLine(len(lines)-1)
	budget := maxTextBytes - len(omissionMark) - len(tail)
	return truncateLine(lines[0], budget) + omissionMark + tail
}

func splitLines(text string) []string {
	lines := strings.Split(text, "\n")
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func truncateLine(line string, budget int) string {
	if len(line) <= budget {
		return line
	}
	if budget <= 0 {
		return ""
	}
	n := budget
	for n > 0 && !utf8.RuneStart(line[n]) {
		n--
	}
	return line[:n]
}

func omissionLine(count int) string {
	if count == 1 {
		return "1 more line omitted"
	}
	return fmt.Sprintf("%d more lines omitted", count)
}

func encodeStoredData(projectName string, item *ledger.Item, anomalies []int64, meta storedMetadata) (string, error) {
	data := storedData{
		Project:    projectName,
		Anomalies:  anomalies,
		Train:      meta.Train,
		Delayed:    meta.Delayed,
		HandedOver: meta.HandedOver,
	}
	if meta.Snapshot != nil {
		data.Project = meta.Snapshot.Project
		data.Item = meta.Snapshot.Item
	} else if item != nil {
		issue := ""
		if item.Issue != 0 {
			issue = fmt.Sprintf("%s#%d", projectName, item.Issue)
		}
		data.Item = &storedItem{
			Kind:   item.Kind,
			Title:  item.Title,
			Issue:  issue,
			Status: item.Status.Label(),
		}
	}
	body, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func insertStoredNotice(tx *gorm.DB, notice storedNotice) (int64, error) {
	var number int64
	err := tx.Raw(
		`INSERT INTO notifications (project_id, item_id, event, at, text, data, created_at) VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING number`,
		int64(notice.ProjectID), int64(notice.ItemID), notice.Event, notice.At, notice.Text, notice.Data, notice.CreatedAt,
	).Scan(&number).Error
	if err != nil {
		return 0, err
	}
	return number, nil
}

func insertStoredNoticeWithNumber(tx *gorm.DB, notice storedNotice) error {
	return tx.Exec(
		`INSERT INTO notifications (number, project_id, item_id, event, at, text, data, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		notice.Number, int64(notice.ProjectID), int64(notice.ItemID), notice.Event, notice.At, notice.Text, notice.Data, notice.CreatedAt,
	).Error
}

func insertNotificationRecipients(tx *gorm.DB, number int64, recipients []session.SessionID) error {
	for _, id := range recipients {
		if err := tx.Exec(
			`INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)`,
			int64(id), number,
		).Error; err != nil {
			return err
		}
	}
	return nil
}
