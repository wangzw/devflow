package notify

import (
	"errors"
	"log/slog"
	"slices"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/session"
)

const (
	deliveryMetricName           = "devflow_notification_delivery_seconds"
	deliveryChannelSubscription  = "subscription"
	deliveryChannelPollAfterWake = "poll_after_wake"
	deliveryChannelPoll          = "poll"
)

// deliverySample is computed inside the write transaction and is the only
// information recorded after commit.
type deliverySample struct {
	Channel     string
	Project     string
	CreatedAt   time.Time
	DeliveredAt time.Time
}

// queryDeliveryChannel returns the delivery channel for a query.
func queryDeliveryChannel(in notifyEventsInput) string {
	if in.Woken != nil || in.Pushed != nil {
		return deliveryChannelPollAfterWake
	}
	return deliveryChannelPoll
}

// writeFirstDelivery sets delivered_at to at for the caller's recipient rows
// among numbers whose delivered_at is still NULL, and resolves the current
// project name inside the same transaction. The returned samples include only
// rows actually written and whose notification belongs to a project.
func (m *module) writeFirstDelivery(
	tx *gorm.DB, sid session.SessionID, numbers []int64, at time.Time, channel string,
) ([]deliverySample, error) {
	if len(numbers) == 0 {
		return nil, nil
	}
	uniqueNumbers := make([]int64, 0, len(numbers))
	seen := make(map[int64]struct{}, len(numbers))
	for _, number := range numbers {
		if _, ok := seen[number]; ok {
			continue
		}
		seen[number] = struct{}{}
		uniqueNumbers = append(uniqueNumbers, number)
	}
	slices.Sort(uniqueNumbers)
	at = at.UTC()

	var written []struct {
		Number int64 `gorm:"column:number"`
	}
	if err := tx.Raw(
		`UPDATE notification_recipients
		SET delivered_at = ?
		WHERE session_id = ? AND number IN ? AND delivered_at IS NULL
		RETURNING number`,
		at, int64(sid), uniqueNumbers,
	).Scan(&written).Error; err != nil {
		return nil, err
	}
	if len(written) == 0 {
		return nil, nil
	}
	writtenNumbers := make([]int64, 0, len(written))
	for _, row := range written {
		writtenNumbers = append(writtenNumbers, row.Number)
	}
	slices.Sort(writtenNumbers)

	var notices []struct {
		Number    int64     `gorm:"column:number"`
		ProjectID int64     `gorm:"column:project_id"`
		CreatedAt time.Time `gorm:"column:created_at"`
	}
	if err := tx.Raw(
		`SELECT number, project_id, created_at FROM notifications WHERE number IN ?`,
		writtenNumbers,
	).Scan(&notices).Error; err != nil {
		return nil, err
	}
	type deliveryNotice struct {
		projectID int64
		createdAt time.Time
	}
	byNumber := make(map[int64]deliveryNotice, len(notices))
	projectIDs := make([]int64, 0)
	projectSeen := make(map[int64]struct{})
	for _, notice := range notices {
		byNumber[notice.Number] = deliveryNotice{
			projectID: notice.ProjectID,
			createdAt: notice.CreatedAt.UTC(),
		}
		if notice.ProjectID == 0 {
			continue
		}
		if _, ok := projectSeen[notice.ProjectID]; ok {
			continue
		}
		projectSeen[notice.ProjectID] = struct{}{}
		projectIDs = append(projectIDs, notice.ProjectID)
	}
	slices.Sort(projectIDs)

	projectNames := make(map[int64]string, len(projectIDs))
	for _, id := range projectIDs {
		name, err := m.deliveryProjectName(tx, external.ProjectID(id))
		if err != nil {
			m.warnDeliveryProject(external.ProjectID(id), err)
			continue
		}
		projectNames[id] = name
	}

	samples := make([]deliverySample, 0, len(writtenNumbers))
	for _, number := range writtenNumbers {
		notice, ok := byNumber[number]
		if !ok || notice.projectID == 0 {
			continue
		}
		name, ok := projectNames[notice.projectID]
		if !ok {
			continue
		}
		samples = append(samples, deliverySample{
			Channel:     channel,
			Project:     name,
			CreatedAt:   notice.createdAt,
			DeliveredAt: at,
		})
	}
	return samples, nil
}

func (m *module) deliveryProjectName(tx *gorm.DB, id external.ProjectID) (string, error) {
	if m.external == nil {
		return "", errors.New("external service is not available")
	}
	project, err := m.external.Get(tx, id)
	if err != nil {
		return "", err
	}
	if project.Name == "" {
		return "", errors.New("project name is empty")
	}
	return project.Name, nil
}

func (m *module) warnDeliveryProject(id external.ProjectID, err error) {
	logger := m.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn("notify: resolve project for delivery sample failed", "project_id", int64(id), "error", err)
}

// recordDeliverySamples records one sample per first-delivered recipient after
// the write transaction has committed. A nil recorder discards all samples.
func (m *module) recordDeliverySamples(samples []deliverySample) {
	if m == nil || m.recorder == nil || len(samples) == 0 {
		return
	}
	for _, sample := range samples {
		if sample.Channel == "" || sample.Project == "" {
			continue
		}
		seconds := sample.DeliveredAt.Sub(sample.CreatedAt).Seconds()
		if seconds < 0 {
			seconds = 0
		}
		m.recorder.RecordHistogram(deliveryMetricName, metrics.Labels{
			"project": sample.Project,
			"channel": sample.Channel,
		}, seconds)
	}
}
