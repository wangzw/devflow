package notices

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"github.com/vislake/speed/pkg/mcp/eventsclient"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

func TestNotifyEventCursorTruncationAndMaxAge(t *testing.T) {
	t.Run("retention-floor-truncation", func(t *testing.T) {
		h, _, _ := setupNotificationHarness(t, testkit.WithConfig(func(c *host.Config) {
			c.Notify.Retention = 10 * time.Millisecond
		}))
		const recipient = "engineer-cursor-floor"
		engineer := h.Session(project, recipient)
		for i := range 3 {
			number := publishDirect(t, h, directNotice{
				Event:      "dependency-met",
				Text:       fmt.Sprintf("retention notice %d", i+1),
				Recipients: []string{recipient},
			})
			if number != int64(i+1) {
				t.Fatalf("retention notice %d number = %d, want %d", i, number, i+1)
			}
		}

		time.Sleep(150 * time.Millisecond)
		h.Restart()
		h.Settle()

		page, err := h.ChangelogLog().Read(l2StreamServiceDB(t, h), subscriptionStreamName, 0, 10)
		if !errors.Is(err, changelog.ErrBeforeFloor) {
			t.Fatalf("stream read after retention cleanup = page %+v, err %v, want ErrBeforeFloor", page, err)
		}
		if page.Floor != 4 {
			t.Fatalf("stream floor after retention cleanup = %d, want 4", page.Floor)
		}

		sub, _ := subscribe(t, engineer, notifyStreamRequest(cursorString("1")))
		reader := newSubscriptionReader(t, sub)
		active := reader.requireActive(t, subscriptionReadTimeout)
		if !active.Truncated || active.Cursor != "3" {
			t.Fatalf("Active = %+v, want truncated at floor-1 cursor 3", active)
		}
		obs := reader.observe(t, subscriptionShortWait)
		requireNoEvents(t, "retention-truncated subscription", obs)
		requireNoDBConditionErrors(t, obs)

		next := publishDirect(t, h, directNotice{
			Event:      "dependency-met",
			Text:       "first notice at floor",
			Recipients: []string{recipient},
		})
		if next != 4 {
			t.Fatalf("first notice after cleanup number = %d, want 4", next)
		}
		last := publishDirect(t, h, directNotice{
			Event:      "dependency-met",
			Text:       "second notice after cleanup",
			Recipients: []string{recipient},
		})
		if last != 5 {
			t.Fatalf("second notice after cleanup number = %d, want 5", last)
		}
		events := reader.collectEvents(t, 2, subscriptionReadTimeout)
		numbers := requireEventNumberSequence(t, events, 4)
		if !slices.Equal(numbers, []int64{4, 5}) {
			t.Fatalf("events after truncation = %v, want [4 5]", numbers)
		}
	})

	t.Run("cursor-beyond-latest-and-malformed", func(t *testing.T) {
		h, _, _ := setupNotificationHarness(t)
		const recipient = "engineer-cursor-shape"
		engineer := h.Session(project, recipient)

		beyondSub, stopBeyond := subscribe(t, engineer, notifyStreamRequest(cursorString("999")))
		beyondReader := newSubscriptionReader(t, beyondSub)
		beyondActive := beyondReader.requireActive(t, subscriptionReadTimeout)
		if !beyondActive.Truncated || beyondActive.Cursor != "0" {
			t.Fatalf("cursor 999 Active = %+v, want truncated cursor 0 on empty stream", beyondActive)
		}
		firstNumber := publishDirect(t, h, directNotice{
			Event:      "dependency-met",
			Text:       "after cursor beyond latest",
			Recipients: []string{recipient},
		})
		firstEvent := beyondReader.awaitEvent(t, subscriptionReadTimeout)
		requireEventCursor(t, firstEvent, fmt.Sprintf("%d", firstNumber))
		if got := decodeEventNumber(t, firstEvent); got != firstNumber {
			t.Fatalf("cursor 999 event number = %d, want %d", got, firstNumber)
		}
		stopBeyond()

		malformedSub, stopMalformed := subscribe(t, engineer, notifyStreamRequest(cursorString("abc")))
		malformedReader := newSubscriptionReader(t, malformedSub)
		malformedActive := malformedReader.requireActive(t, subscriptionReadTimeout)
		if !malformedActive.Truncated || malformedActive.Cursor != "0" {
			t.Fatalf("cursor abc Active = %+v, want truncated cursor 0", malformedActive)
		}
		replay := malformedReader.awaitEvent(t, subscriptionReadTimeout)
		requireEventCursor(t, replay, fmt.Sprintf("%d", firstNumber))
		if got := decodeEventNumber(t, replay); got != firstNumber {
			t.Fatalf("cursor abc replay number = %d, want %d", got, firstNumber)
		}
		secondNumber := publishDirect(t, h, directNotice{
			Event:      "dependency-met",
			Text:       "after malformed cursor",
			Recipients: []string{recipient},
		})
		secondEvent := malformedReader.awaitEvent(t, subscriptionReadTimeout)
		requireEventCursor(t, secondEvent, fmt.Sprintf("%d", secondNumber))
		if got := decodeEventNumber(t, secondEvent); got != secondNumber {
			t.Fatalf("cursor abc next event number = %d, want %d", got, secondNumber)
		}
		stopMalformed()
	})

	t.Run("max-age-skips-expired", func(t *testing.T) {
		h, _, _ := setupNotificationHarness(t)
		const recipient = "engineer-cursor-max-age"
		engineer := h.Session(project, recipient)
		expiredNumber := publishDirect(t, h, directNotice{
			Event:      "dependency-met",
			Text:       "expired notice",
			Recipients: []string{recipient},
		})
		const maxAge = 80 * time.Millisecond
		time.Sleep(200 * time.Millisecond)

		cursor := "0"
		sub, _ := subscribe(t, engineer, eventsclient.StreamRequest{
			Name:   subscriptionEventName,
			Cursor: &cursor,
			MaxAge: maxAge,
		})
		reader := newSubscriptionReader(t, sub)
		active := reader.requireActive(t, subscriptionReadTimeout)
		if !active.Truncated || active.Cursor != fmt.Sprintf("%d", expiredNumber) {
			t.Fatalf("maxAge Active = %+v, want truncated at expired position %d", active, expiredNumber)
		}
		obs := reader.observe(t, subscriptionShortWait)
		requireNoEvents(t, "maxAge subscription", obs)
		requireNoDBConditionErrors(t, obs)

		freshNumber := publishDirect(t, h, directNotice{
			Event:      "dependency-met",
			Text:       "fresh notice after maxAge",
			Recipients: []string{recipient},
		})
		event := reader.awaitEvent(t, subscriptionReadTimeout)
		requireEventCursor(t, event, fmt.Sprintf("%d", freshNumber))
		notice := decodeEventNotice(t, event)
		if notice.Number != freshNumber || notice.Text != "fresh notice after maxAge" {
			t.Fatalf("maxAge event = %+v, want fresh notification %d only", notice, freshNumber)
		}
	})
}
