package testkit

import (
	"fmt"
	"strings"
	"time"
)

// WaitNotify polls s.Notifications(after) until match returns true and returns
// that response. It does not pass woken, change FakeSession state or advance
// the clock. It fails the test on nil arguments or timeout.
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
	for {
		list := s.Notifications(after)
		if match(list) {
			return list
		}
		if !time.Now().Before(deadline) {
			h.t.Fatalf("testkit: timed out after %s waiting for %s; last notify.events after=%d: %s",
				limit, what, after, notificationListSummary(list))
			return NotificationList{}
		}
		time.Sleep(harnessPollInterval)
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
	addresses := make([]string, 0, shown+1)
	for i, message := range sent {
		if i == shown {
			addresses = append(addresses, fmt.Sprintf("...(%d total)", len(sent)))
			break
		}
		addresses = append(addresses, message.Address)
	}
	return strings.Join(addresses, ", ")
}
