package drain

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"cp-reminders/sender/internal/outbox"
	"cp-reminders/sender/internal/state"
)

func TestClaimCarriesTheFence(t *testing.T) {
	h := newHarness()
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []outbox.State{{Session: "session-1", Generation: 5}}
	if !slices.Equal(h.ob.claimStates, want) {
		t.Errorf("claim states: got %v, want %v", h.ob.claimStates, want)
	}
	if len(h.saves) != 0 {
		t.Errorf("saved the fence after an empty claim: %v", h.saves)
	}
}

func TestStaleClaimFailsBeforeConnectingAndExplainsInTheSummary(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.ob.claimErr = staleError
	err := h.d.Run(context.Background())
	if _, ok := errors.AsType[*outbox.StaleStateError](err); !ok {
		t.Fatalf("Run: got %v, want a StaleStateError", err)
	}
	if want := []string{"claim claim-1"}; !slices.Equal(h.rec.events, want) {
		t.Errorf("events: got %v, want %v", h.rec.events, want)
	}
	s := h.summary.String()
	for _, want := range []string{
		"## WhatsApp sender stopped: branch `state` is older than the state the last run reported\n",
		"generation 9",
		"generation 5",
		"No reminders were claimed in this run.",
		"docs/sender.md",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("summary missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "Check the Worker's `/health`") {
		t.Errorf("summary blames the Worker:\n%s", s)
	}
}

func TestStaleClaimWithAnUnknownGenerationStillExplains(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.ob.claimErr = &outbox.StaleStateError{Generation: outbox.UnknownGeneration}
	if err := h.d.Run(context.Background()); !errors.As(err, new(*outbox.StaleStateError)) {
		t.Fatalf("Run: got %v, want a StaleStateError", err)
	}
	s := h.summary.String()
	for _, want := range []string{"older than the state the last run reported", "a newer generation", "generation 5"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "generation -1") {
		t.Errorf("summary shows the unknown generation as a number:\n%s", s)
	}
}

func TestDialedRunSavesTheNextGenerationBeforeTheAckAndSendsIt(t *testing.T) {
	h := newHarness(item("k1", "first"))
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []state.Fence{{Session: "session-1", Generation: 6}}; !slices.Equal(h.saves, want) {
		t.Errorf("saves: got %v, want %v", h.saves, want)
	}
	if h.rec.index("close") > h.rec.index("save 6") || h.rec.index("save 6") > h.rec.index("ack") || h.rec.index("ack") > h.rec.index("release") {
		t.Errorf("want close, save, ack, release in that order: %v", h.rec.events)
	}
	if got := h.ack(t).State; got == nil || *got != nextFence {
		t.Errorf("ack state: got %v, want %v", got, nextFence)
	}
}

func TestFailedSendStillAdvancesTheGeneration(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.sess.sendErr = map[string]error{"first": errLoggedOut}
	if err := h.d.Run(context.Background()); !errors.Is(err, errLoggedOut) {
		t.Fatalf("Run: got %v", err)
	}
	if got := h.ack(t).State; got == nil || *got != nextFence {
		t.Errorf("ack state: got %v, want %v", got, nextFence)
	}
}

func TestSessionReturnedWithADialErrorAdvancesTheGeneration(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.d.Dial = func(context.Context) (Session, error) { return h.sess, errLoggedOut }
	if err := h.d.Run(context.Background()); !errors.Is(err, errLoggedOut) {
		t.Fatalf("Run: got %v", err)
	}
	if got := h.ack(t).State; got == nil || *got != nextFence {
		t.Errorf("ack state: got %v, want %v", got, nextFence)
	}
	if len(h.saves) != 1 {
		t.Errorf("saves: %v", h.saves)
	}
}

func TestFenceSaveFailureFailsTheRunAndKeepsStateOutOfTheAck(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.saveErr = errors.New("disk full")
	err := h.d.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Run: got %v, want the save failure", err)
	}
	ack := h.ack(t)
	if ack.State != nil {
		t.Errorf("ack carries state %v after a failed save", ack.State)
	}
	wantResults(t, ack.Results, outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "MSG1"})
	if h.rec.index("release") < 0 {
		t.Errorf("session not released: %v", h.rec.events)
	}
	if !strings.Contains(h.summary.String(), "disk full") {
		t.Errorf("summary:\n%s", h.summary.String())
	}
}

func TestDryRunNeverSavesOrSendsState(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.d.DryRun = true
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if h.rec.index("dial") < 0 {
		t.Fatalf("dry run did not connect: %v", h.rec.events)
	}
	if len(h.saves) != 0 || h.rec.index("save 6") >= 0 || len(h.ob.acks) != 0 {
		t.Errorf("dry run saved or acked: saves=%v acks=%v", h.saves, h.ob.acks)
	}
	if want := []outbox.State{{Session: "session-1", Generation: 5}}; !slices.Equal(h.ob.claimStates, want) {
		t.Errorf("claim states: got %v, want %v", h.ob.claimStates, want)
	}
}

func TestRunsThatDoNotDialAckWithoutStateAndDoNotSave(t *testing.T) {
	tests := []struct {
		name  string
		setup func(h *harness)
	}{
		{"only invalid items", func(h *harness) { h.ob.items = []outbox.Item{rawItem("k1", "")} }},
		{"everything already sent", func(h *harness) {
			h.ledger.entries["k1"] = state.Entry{Key: "k1", MessageID: "PREV1"}
		}},
		{"dial returns no session", func(h *harness) { h.dialErr = errLoggedOut }},
		{"jitter fails", func(h *harness) {
			h.d.Sleep = func(context.Context, time.Duration) error { return context.DeadlineExceeded }
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(item("k1", "first"))
			tt.setup(h)
			_ = h.d.Run(context.Background())
			if got := h.ack(t).State; got != nil {
				t.Errorf("ack carries state %v without a session", got)
			}
			if len(h.saves) != 0 || h.rec.index("save 6") >= 0 {
				t.Errorf("saved the fence without a session: %v", h.rec.events)
			}
		})
	}
}

func TestEveryGenerationStartsFromTheLoadedFence(t *testing.T) {
	for _, generation := range []int64{0, 41} {
		t.Run(fmt.Sprint(generation), func(t *testing.T) {
			h := newHarness(item("k1", "first"))
			h.d.Fence = state.Fence{Session: "other", Generation: generation}
			if err := h.d.Run(context.Background()); err != nil {
				t.Fatalf("Run: %v", err)
			}
			want := outbox.State{Session: "other", Generation: generation + 1}
			if got := h.ack(t).State; got == nil || *got != want {
				t.Errorf("ack state: got %v, want %v", got, want)
			}
			if want := []state.Fence{{Session: "other", Generation: generation + 1}}; !slices.Equal(h.saves, want) {
				t.Errorf("saves: got %v, want %v", h.saves, want)
			}
		})
	}
}
