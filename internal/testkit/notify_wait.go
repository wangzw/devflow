package testkit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// WaitNotify polls notify.events with s using after until match returns true
// and returns that response. Polls are interrupted at the harness timeout
// deadline. It does not pass woken, change FakeSession state or advance the
// clock. It fails the test on nil arguments or timeout.
func (h *Harness) WaitNotify(what string, s *FakeSession, after int64, match func(NotificationList) bool) NotificationList {
	h.t.Helper()
	if s == nil {
		h.t.Fatalf("testkit: WaitNotify requires a session")
		return NotificationList{}
	}
	if match == nil {
		h.t.Fatalf("testkit: WaitNotify requires a match function")
		return NotificationList{}
	}
	limit := h.waitLimit(waitForTimeout)
	deadline := time.Now().Add(limit)
	var last NotificationList
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			h.t.Fatalf("testkit: timed out after %s waiting for %s; last notify.events after=%d: %s",
				limit, what, after, notificationListSummary(last))
			return NotificationList{}
		}
		list, err := s.notificationsWithTimeout(after, remaining)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || !time.Now().Before(deadline) {
				h.t.Fatalf("testkit: timed out after %s waiting for %s; last notify.events after=%d: %s (poll error: %v)",
					limit, what, after, notificationListSummary(last), err)
				return NotificationList{}
			}
			s.t.Fatalf("testkit: %v", err)
			return NotificationList{}
		}
		last = list
		if match(list) {
			return list
		}
		remaining = time.Until(deadline)
		if remaining <= 0 {
			h.t.Fatalf("testkit: timed out after %s waiting for %s; last notify.events after=%d: %s",
				limit, what, after, notificationListSummary(last))
			return NotificationList{}
		}
		sleep := harnessPollInterval
		if sleep > remaining {
			sleep = remaining
		}
		time.Sleep(sleep)
	}
}

// WaitPeersMessage polls p.Sent() snapshots until the first matching message
// and returns it. It does not change FakePeers state or advance the clock. It
// fails the test on nil arguments or timeout.
func (h *Harness) WaitPeersMessage(what string, p *FakePeers, match func(PeersMessage) bool) PeersMessage {
	h.t.Helper()
	if p == nil {
		h.t.Fatalf("testkit: WaitPeersMessage requires a peers fake")
		return PeersMessage{}
	}
	if match == nil {
		h.t.Fatalf("testkit: WaitPeersMessage requires a match function")
		return PeersMessage{}
	}
	limit := h.waitLimit(waitForTimeout)
	deadline := time.Now().Add(limit)
	for {
		sent := p.Sent()
		for _, message := range sent {
			if match(message) {
				return message
			}
		}
		if !time.Now().Before(deadline) {
			h.t.Fatalf("testkit: timed out after %s waiting for %s; last peers sent: %s",
				limit, what, peersMessagesSummary(sent))
			return PeersMessage{}
		}
		time.Sleep(harnessPollInterval)
	}
}

func notificationListSummary(list NotificationList) string {
	return fmt.Sprintf("%d notifications, last=%d, more=%v, wake=%v, report_peers_address=%v",
		len(list.Notifications), list.Last, list.More, list.Wake, list.ReportPeersAddress)
}

func peersMessagesSummary(sent []PeersMessage) string {
	if len(sent) == 0 {
		return "none"
	}
	const shown = 4
	start := len(sent) - shown
	if start < 0 {
		start = 0
	}
	parts := make([]string, 0, shown+1)
	if start > 0 {
		parts = append(parts, fmt.Sprintf("...(%d earlier)", start))
	}
	for _, message := range sent[start:] {
		parts = append(parts, fmt.Sprintf("%s %q at %s", message.Address, message.Text, message.SentAt.Format(time.RFC3339Nano)))
	}
	return strings.Join(parts, "; ")
}
