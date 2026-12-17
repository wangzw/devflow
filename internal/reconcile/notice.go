package reconcile

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/session"
)

type noticeToPublish struct {
	Notice notify.Notice
	IDs    []AnomalyID
}

type noticeGroupKey struct {
	project    external.ProjectID
	kind       Kind
	recipients string
}

type noticeGroup struct {
	project    external.ProjectID
	recipients []session.SessionID
	anomalies  []Anomaly
}

var notifiers sync.Map // *service -> notify.Service

// setNotifier attaches the notify service used by check to publish notices.
// The module wiring calls it after resolving notify.Service.
func (s *service) setNotifier(n notify.Service) {
	if n == nil {
		notifiers.Delete(s)
		return
	}
	notifiers.Store(s, n)
}

func (s *service) notifier() notify.Service {
	n, ok := notifiers.Load(s)
	if !ok {
		return nil
	}
	svc, _ := n.(notify.Service)
	return svc
}

func (s *service) publishNotice(tx *gorm.DB, n notify.Notice) error {
	svc := s.notifier()
	if svc == nil {
		return errors.New("reconcile: no notify service is attached")
	}
	_, err := svc.Publish(tx, n)
	return err
}

func prepareNotices(now time.Time, anomalies []Anomaly) ([]noticeToPublish, error) {
	groups := make(map[noticeGroupKey]*noticeGroup)
	var order []noticeGroupKey
	for _, anomaly := range anomalies {
		recipients := canonicalRecipients(anomaly.Recipients)
		key := noticeGroupKey{
			project:    anomaly.Project,
			kind:       anomaly.Kind,
			recipients: recipientsKey(recipients),
		}
		group := groups[key]
		if group == nil {
			group = &noticeGroup{
				project:    anomaly.Project,
				recipients: recipients,
			}
			groups[key] = group
			order = append(order, key)
		}
		group.anomalies = append(group.anomalies, anomaly)
	}

	out := make([]noticeToPublish, 0, len(order))
	for _, key := range order {
		group := groups[key]
		if len(group.recipients) == 0 {
			continue
		}
		lines := make([]string, len(group.anomalies))
		ids := make([]int64, len(group.anomalies))
		anomalyIDs := make([]AnomalyID, len(group.anomalies))
		for i, anomaly := range group.anomalies {
			lines[i] = fmt.Sprintf("%d  %s", anomaly.ID, anomaly.Text)
			ids[i] = int64(anomaly.ID)
			anomalyIDs[i] = anomaly.ID
		}
		data, err := json.Marshal(struct {
			Anomalies []int64 `json:"anomalies"`
		}{Anomalies: ids})
		if err != nil {
			return nil, err
		}
		out = append(out, noticeToPublish{
			Notice: notify.Notice{
				Project:    group.project,
				Item:       noticeItem(group.anomalies),
				Event:      notify.EventAnomaly,
				Text:       strings.Join(lines, "\n"),
				Data:       data,
				Recipients: slices.Clone(group.recipients),
				At:         now,
			},
			IDs: anomalyIDs,
		})
	}
	return out, nil
}

func noticeItem(anomalies []Anomaly) ledger.ItemID {
	if len(anomalies) == 0 || anomalies[0].Item == nil {
		return 0
	}
	item := *anomalies[0].Item
	for _, anomaly := range anomalies[1:] {
		if anomaly.Item == nil || *anomaly.Item != item {
			return 0
		}
	}
	return item
}

func canonicalRecipients(ids []session.SessionID) []session.SessionID {
	out := make([]session.SessionID, 0, len(ids))
	seen := make(map[session.SessionID]struct{}, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func recipientsKey(ids []session.SessionID) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(int64(id), 10)
	}
	return strings.Join(parts, ",")
}
