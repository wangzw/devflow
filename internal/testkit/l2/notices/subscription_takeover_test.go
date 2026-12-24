package notices

import (
	"fmt"
	"testing"
)

func TestNotifyEventTakeoverStopsMatching(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)
	const name = "engineer-takeover-name"
	old := h.Session(project, name)

	oldSub, _ := subscribe(t, old, notifyStreamRequest(cursorString("0")))
	oldReader := newSubscriptionReader(t, oldSub)
	oldActive := oldReader.requireActive(t, subscriptionReadTimeout)
	if oldActive.Cursor != "0" || oldActive.Truncated {
		t.Fatalf("old Active = %+v, want cursor 0 not truncated", oldActive)
	}

	replacement := h.Session(project, name)
	number := publishDirect(t, h, directNotice{
		Event:      "dependency-met",
		Text:       "notice after takeover",
		Recipients: []string{name},
	})
	obs := oldReader.observe(t, subscriptionNoEventWait)
	requireNoEvents(t, "old subscription after takeover", obs)

	page := listNotifications(t, replacement, nil)
	if len(page.Notifications) != 1 || page.Notifications[0].Number != number {
		t.Fatalf("replacement notify.events = %+v, want one notification %d", page, number)
	}

	newSub, _ := subscribe(t, replacement, notifyStreamRequest(cursorString("0")))
	newReader := newSubscriptionReader(t, newSub)
	newActive := newReader.requireActive(t, subscriptionReadTimeout)
	if newActive.Cursor != "0" || newActive.Truncated {
		t.Fatalf("replacement Active = %+v, want cursor 0 not truncated", newActive)
	}
	event := newReader.awaitEvent(t, subscriptionReadTimeout)
	requireEventCursor(t, event, fmt.Sprintf("%d", number))
	notice := decodeEventNotice(t, event)
	if notice.Number != number || notice.Text != "notice after takeover" {
		t.Fatalf("replacement event = %+v, want notification %d", notice, number)
	}
}

func TestNotifyEventReclaimedKeyReceivesPush(t *testing.T) {
	h, _, _ := setupNotificationHarness(t)
	const (
		oldName = "engineer-reclaimed-old"
		newName = "engineer-reclaimed-new"
	)
	old := h.Session(project, oldName)
	oldSub, _ := subscribe(t, old, notifyStreamRequest(cursorString("0")))
	oldReader := newSubscriptionReader(t, oldSub)
	oldActive := oldReader.requireActive(t, subscriptionReadTimeout)
	if oldActive.Cursor != "0" || oldActive.Truncated {
		t.Fatalf("old Active = %+v, want cursor 0 not truncated", oldActive)
	}

	// Another session takes over oldName and displaces old's key while old's
	// subscription stays open.
	_ = h.Session(project, oldName)

	// The displaced key registers under a name with no record using the normal
	// session flow, reclaiming the key for a new session row.
	old.Do(t, "session.register", map[string]any{
		"name":      newName,
		"project":   project,
		"directory": h.Repo(project).Path(),
	}, nil)

	newSub, _ := subscribe(t, old, notifyStreamRequest(cursorString("0")))
	newReader := newSubscriptionReader(t, newSub)
	newActive := newReader.requireActive(t, subscriptionReadTimeout)
	if newActive.Cursor != "0" || newActive.Truncated {
		t.Fatalf("reclaimed-key Active = %+v, want cursor 0 not truncated", newActive)
	}

	number := publishDirect(t, h, directNotice{
		Event:      "dependency-met",
		Text:       "notice for reclaimed name",
		Recipients: []string{newName},
	})
	event := newReader.awaitEvent(t, subscriptionReadTimeout)
	requireEventCursor(t, event, fmt.Sprintf("%d", number))
	notice := decodeEventNotice(t, event)
	if notice.Number != number || notice.Text != "notice for reclaimed name" {
		t.Fatalf("reclaimed-key event = %+v, want notification %d", notice, number)
	}
	if len(notice.Recipients) != 1 || notice.Recipients[0] != newName {
		t.Fatalf("reclaimed-key event recipients = %v, want [%s]", notice.Recipients, newName)
	}

	obs := oldReader.observe(t, subscriptionNoEventWait)
	requireNoEvents(t, "old subscription after reclaimed key push", obs)
}
