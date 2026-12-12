package drain

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"cp-reminders/sender/internal/outbox"
)

func TestPresenceIsAnnouncedAfterTheTargetCheckAndBeforeTheFirstSend(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.d.Presence = true
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	order := []string{"claim claim-1", "sleep 30s", "dial", "group " + target, "online",
		"send " + target + " first", "record k1", "close", "ack"}
	if !slices.Equal(h.rec.events, order) {
		t.Errorf("events:\n got %v\nwant %v", h.rec.events, order)
	}
	if h.sess.onlineCalls != 1 {
		t.Errorf("Online calls: got %d, want 1", h.sess.onlineCalls)
	}
}

func TestPresenceIsAnnouncedOncePerRun(t *testing.T) {
	h := newHarness(item("k1", "first"), item("k2", "second"), item("k3", "third"))
	h.d.Presence = true
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if h.sess.onlineCalls != 1 {
		t.Errorf("Online calls: got %d, want 1", h.sess.onlineCalls)
	}
	if !slices.Equal(h.sess.sent, []string{"first", "second", "third"}) {
		t.Errorf("sent: %v", h.sess.sent)
	}
}

func TestPresenceIsOffByDefault(t *testing.T) {
	h := newHarness(item("k1", "first"))
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if h.sess.onlineCalls != 0 || h.rec.index("online") >= 0 {
		t.Errorf("announced presence without the flag: %v", h.rec.events)
	}
}

func TestDryRunNeverAnnouncesPresence(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.d.Presence = true
	h.d.DryRun = true
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if h.rec.index("group "+target) < 0 {
		t.Errorf("dry run did not reach the target check: %v", h.rec.events)
	}
	if h.sess.onlineCalls != 0 {
		t.Errorf("dry run announced presence: %v", h.rec.events)
	}
}

func TestEmptyOutboxNeverAnnouncesPresence(t *testing.T) {
	h := newHarness()
	h.d.Presence = true
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if h.rec.index("dial") >= 0 || h.sess.onlineCalls != 0 {
		t.Errorf("events: %v", h.rec.events)
	}
}

func TestDailyLimitReachedNeverAnnouncesPresence(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.d.Presence = true
	h.sentEarlier(MaxSentPerDay, 23*time.Hour)
	if err := h.d.Run(context.Background()); !errors.Is(err, ErrDailyLimit) {
		t.Fatalf("Run: got %v, want ErrDailyLimit", err)
	}
	if h.rec.index("dial") >= 0 || h.sess.onlineCalls != 0 {
		t.Errorf("events: %v", h.rec.events)
	}
}

func TestRefusedTargetNeverAnnouncesPresence(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.d.Presence = true
	h.sess.group.IsAdmin = false
	if err := h.d.Run(context.Background()); !errors.Is(err, ErrNotAdmin) {
		t.Fatalf("Run: got %v, want ErrNotAdmin", err)
	}
	if h.sess.onlineCalls != 0 {
		t.Errorf("announced presence before the target was verified: %v", h.rec.events)
	}
}

func TestPresenceFailureIsLoggedAndChangesNothing(t *testing.T) {
	h := newHarness(item("k1", "first"), item("k2", "second"))
	h.d.Presence = true
	h.sess.onlineErr = errors.New("can't send presence without PushName set")
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.Equal(h.sess.sent, []string{"first", "second"}) {
		t.Errorf("sent: %v", h.sess.sent)
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "MSG1"},
		outbox.Result{Key: "k2", Status: outbox.StatusSent, MessageID: "MSG2"})
	if !strings.Contains(h.out.String(), "presence skipped: can't send presence without PushName set") {
		t.Errorf("output:\n%s", h.out.String())
	}
	if h.sess.onlineCalls != 1 {
		t.Errorf("Online calls: got %d, want 1", h.sess.onlineCalls)
	}
	if h.summary.Len() != 0 {
		t.Errorf("summary written for a presence failure: %s", h.summary.String())
	}
}
