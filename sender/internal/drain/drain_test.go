package drain

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"cp-reminders/sender/internal/outbox"
	"cp-reminders/sender/internal/state"
)

const target = "120363000000000001@g.us"

var errLoggedOut = errors.New("whatsapp: logged out")

type recorder struct {
	mu     sync.Mutex
	events []string
}

func (r *recorder) add(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, fmt.Sprintf(format, args...))
}

func (r *recorder) index(event string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Index(r.events, event)
}

type fakeOutbox struct {
	rec         *recorder
	items       []outbox.Item
	claimErr    error
	claimStates []outbox.State
	ackErr      error
	acks        []outbox.AckRequest
	ackCtxErr   error
}

func (f *fakeOutbox) Claim(ctx context.Context, claimID string, st outbox.State) ([]outbox.Item, error) {
	f.rec.add("claim %s", claimID)
	f.claimStates = append(f.claimStates, st)
	return f.items, f.claimErr
}

func (f *fakeOutbox) Ack(ctx context.Context, req outbox.AckRequest) error {
	f.rec.add("ack")
	f.ackCtxErr = ctx.Err()
	f.acks = append(f.acks, req)
	return f.ackErr
}

type fakeSession struct {
	rec        *recorder
	group      Group
	groupErr   error
	sendErr    map[string]error
	sendID     map[string]string
	sent       []string
	closeErr   error
	releaseErr error
	nextID     int

	onlineErr   error
	onlineCalls int
	onSend      func()
}

func (s *fakeSession) Online(ctx context.Context) error {
	s.rec.add("online")
	s.onlineCalls++
	return s.onlineErr
}

func (s *fakeSession) Group(ctx context.Context, jid string) (Group, error) {
	s.rec.add("group %s", jid)
	return s.group, s.groupErr
}

func (s *fakeSession) SendText(ctx context.Context, jid, text string) (string, error) {
	body := contestName(text)
	s.rec.add("send %s %s", jid, body)
	if s.onSend != nil {
		s.onSend()
	}
	if err := s.sendErr[body]; err != nil {
		return s.sendID[body], err
	}
	s.sent = append(s.sent, body)
	s.nextID++
	return fmt.Sprintf("MSG%d", s.nextID), nil
}

func (s *fakeSession) Close() error {
	s.rec.add("close")
	return s.closeErr
}

func (s *fakeSession) Release() error {
	s.rec.add("release")
	return s.releaseErr
}

type fakeLedger struct {
	rec       *recorder
	entries   map[string]state.Entry
	recordErr error
}

func (l *fakeLedger) Lookup(key string) (state.Entry, bool) {
	e, ok := l.entries[key]
	return e, ok
}

func (l *fakeLedger) SentSince(t time.Time) int {
	n := 0
	for _, e := range l.entries {
		if e.SentAt.After(t) {
			n++
		}
	}
	return n
}

func (l *fakeLedger) Record(e state.Entry) error {
	l.rec.add("record %s", e.Key)
	if l.recordErr != nil {
		return l.recordErr
	}
	l.entries[e.Key] = e
	return nil
}

type harness struct {
	rec     *recorder
	ob      *fakeOutbox
	sess    *fakeSession
	ledger  *fakeLedger
	dialErr error
	saves   []state.Fence
	saveErr error
	out     strings.Builder
	summary strings.Builder
	d       *Drainer
}

var (
	fixedNow   = time.Date(2026, 11, 7, 13, 20, 0, 0, time.UTC)
	testFence  = state.Fence{Session: "session-1", Generation: 5}
	nextFence  = outbox.State{Session: "session-1", Generation: 6}
	staleError = &outbox.StaleStateError{Generation: 9}
)

func newHarness(items ...outbox.Item) *harness {
	rec := &recorder{}
	h := &harness{
		rec:    rec,
		ob:     &fakeOutbox{rec: rec, items: items},
		sess:   &fakeSession{rec: rec, group: Group{IsAnnouncements: true, IsAdmin: true}},
		ledger: &fakeLedger{rec: rec, entries: map[string]state.Entry{}},
	}
	h.d = &Drainer{
		Outbox: h.ob,
		Dial: func(ctx context.Context) (Session, error) {
			rec.add("dial")
			if h.dialErr != nil {
				return nil, h.dialErr
			}
			return h.sess, nil
		},
		Ledger: h.ledger,
		Fence:  testFence,
		SaveFence: func(f state.Fence) error {
			rec.add("save %d", f.Generation)
			if h.saveErr != nil {
				return h.saveErr
			}
			h.saves = append(h.saves, f)
			return nil
		},
		Target:       target,
		Jitter:       90 * time.Second,
		Out:          &h.out,
		Summary:      &h.summary,
		Now:          func() time.Time { return fixedNow },
		Sleep:        func(ctx context.Context, d time.Duration) error { rec.add("sleep %v", d); return nil },
		RandDuration: func(max time.Duration) time.Duration { return max / 3 },
		NewClaimID:   func() string { return "claim-1" },
	}
	return h
}

func (h *harness) ack(t *testing.T) outbox.AckRequest {
	t.Helper()
	if len(h.ob.acks) != 1 {
		t.Fatalf("acks: got %d, want 1", len(h.ob.acks))
	}
	return h.ob.acks[0]
}

func wantResults(t *testing.T, got []outbox.Result, want ...outbox.Result) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("results: got %+v, want %+v", got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Key != w.Key || g.Status != w.Status || g.MessageID != w.MessageID {
			t.Errorf("result %d: got %+v, want %+v", i, g, w)
		}
		if w.Error != "" && !strings.Contains(g.Error, w.Error) {
			t.Errorf("result %d error: got %q, want it to contain %q", i, g.Error, w.Error)
		}
		if g.Status == outbox.StatusSent && g.Error != "" {
			t.Errorf("result %d: sent with error %q", i, g.Error)
		}
	}
}

func TestEmptyClaimDoesNotDial(t *testing.T) {
	h := newHarness()
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.Equal(h.rec.events, []string{"claim claim-1"}) {
		t.Errorf("events: %v", h.rec.events)
	}
	if h.summary.Len() != 0 {
		t.Errorf("summary written on success: %s", h.summary.String())
	}
}

func TestInvalidTargetFailsBeforeClaim(t *testing.T) {
	h := newHarness(item("k", "hi"))
	h.d.Target = "919999999999@s.whatsapp.net"
	err := h.d.Run(context.Background())
	if !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("Run: got %v, want ErrInvalidTarget", err)
	}
	if len(h.rec.events) != 0 {
		t.Errorf("events: %v", h.rec.events)
	}
}

func TestClaimFailureWritesSummary(t *testing.T) {
	h := newHarness()
	h.ob.claimErr = errors.New("outbox claim: HTTP 503: down")
	if err := h.d.Run(context.Background()); err == nil {
		t.Fatal("Run succeeded")
	}
	if !strings.Contains(h.summary.String(), "HTTP 503") {
		t.Errorf("summary: %s", h.summary.String())
	}
	if h.rec.index("dial") >= 0 {
		t.Error("dialled after claim failure")
	}
}

func TestSendsPendingItemsThenClosesThenAcks(t *testing.T) {
	h := newHarness(item("k1", "first"), item("k2", "second"))
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	order := []string{"claim claim-1", "sleep 30s", "dial", "group " + target, "online",
		"send " + target + " first", "record k1", "send " + target + " second", "record k2", "close", "save 6", "ack", "release"}
	if !slices.Equal(h.rec.events, order) {
		t.Errorf("events:\n got %v\nwant %v", h.rec.events, order)
	}
	ack := h.ack(t)
	if ack.ClaimID != "claim-1" {
		t.Errorf("ack claimId: %q", ack.ClaimID)
	}
	wantResults(t, ack.Results,
		outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "MSG1"},
		outbox.Result{Key: "k2", Status: outbox.StatusSent, MessageID: "MSG2"})
	if e := h.ledger.entries["k2"]; e.MessageID != "MSG2" || !e.SentAt.Equal(fixedNow) {
		t.Errorf("ledger entry: %+v", e)
	}
	if strings.Contains(h.out.String(), "first") {
		t.Errorf("message text printed to log:\n%s", h.out.String())
	}
	if h.summary.Len() != 0 {
		t.Errorf("summary written on success: %s", h.summary.String())
	}
}

func TestAllItemsAlreadySentSkipsWhatsApp(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.ledger.entries["k1"] = state.Entry{Key: "k1", MessageID: "PREV1"}
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if h.rec.index("dial") >= 0 || h.rec.index("sleep 30s") >= 0 {
		t.Errorf("connected although nothing was pending: %v", h.rec.events)
	}
	wantResults(t, h.ack(t).Results, outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "PREV1"})
}

func TestLedgerHitIsNotResent(t *testing.T) {
	h := newHarness(item("k1", "first"), item("k2", "second"))
	h.ledger.entries["k1"] = state.Entry{Key: "k1", MessageID: "PREV1"}
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !slices.Equal(h.sess.sent, []string{"second"}) {
		t.Errorf("sent: %v", h.sess.sent)
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "PREV1"},
		outbox.Result{Key: "k2", Status: outbox.StatusSent, MessageID: "MSG1"})
}

func TestInvalidItemsAreRejectedOthersSent(t *testing.T) {
	h := newHarness(rawItem("k1", ""), item("k2", "ok"))
	err := h.d.Run(context.Background())
	if err == nil {
		t.Fatal("Run succeeded with an invalid item")
	}
	if !slices.Equal(h.sess.sent, []string{"ok"}) {
		t.Errorf("sent: %v", h.sess.sent)
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusRejected, Error: "layout"},
		outbox.Result{Key: "k2", Status: outbox.StatusSent, MessageID: "MSG1"})
}

func TestTooManyItemsSendsNothing(t *testing.T) {
	var items []outbox.Item
	for i := range MaxItems + 1 {
		items = append(items, item(fmt.Sprint(i), "x"))
	}
	h := newHarness(items...)
	if err := h.d.Run(context.Background()); err == nil {
		t.Fatal("Run succeeded")
	}
	if h.rec.index("dial") >= 0 {
		t.Error("dialled for an oversized claim")
	}
	for _, r := range h.ack(t).Results {
		if r.Status != outbox.StatusRejected {
			t.Errorf("result %+v", r)
		}
	}
}

func TestDialFailureAcksFailedAndWritesSummary(t *testing.T) {
	h := newHarness(item("k1", "first text"), item("k2", "second text"))
	h.dialErr = fmt.Errorf("connect: %w", errLoggedOut)
	err := h.d.Run(context.Background())
	if !errors.Is(err, errLoggedOut) {
		t.Fatalf("Run: got %v, want errLoggedOut", err)
	}
	if h.rec.index("close") >= 0 {
		t.Error("closed a session that was never opened")
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusFailed, Error: "logged out"},
		outbox.Result{Key: "k2", Status: outbox.StatusFailed, Error: "logged out"})
	s := h.summary.String()
	for _, want := range []string{"first text", "second text", "logged out"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary missing %q:\n%s", want, s)
		}
	}
}

func TestRefusesNonAnnouncementGroup(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.sess.group.IsAnnouncements = false
	err := h.d.Run(context.Background())
	if !errors.Is(err, ErrNotAnnouncements) {
		t.Fatalf("Run: got %v, want ErrNotAnnouncements", err)
	}
	if len(h.sess.sent) != 0 {
		t.Errorf("sent: %v", h.sess.sent)
	}
	if h.rec.index("close") < 0 {
		t.Error("session not closed")
	}
	wantResults(t, h.ack(t).Results, outbox.Result{Key: "k1", Status: outbox.StatusFailed, Error: "announcement"})
}

func TestRefusesWhenNotAdmin(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.sess.group.IsAdmin = false
	if err := h.d.Run(context.Background()); !errors.Is(err, ErrNotAdmin) {
		t.Fatalf("Run: got %v, want ErrNotAdmin", err)
	}
	if len(h.sess.sent) != 0 {
		t.Errorf("sent: %v", h.sess.sent)
	}
}

func TestGroupLookupFailure(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.sess.groupErr = errors.New("item-not-found")
	if err := h.d.Run(context.Background()); err == nil {
		t.Fatal("Run succeeded")
	}
	if h.rec.index("close") < 0 {
		t.Error("session not closed")
	}
	wantResults(t, h.ack(t).Results, outbox.Result{Key: "k1", Status: outbox.StatusFailed, Error: "item-not-found"})
}

func TestSendErrorStopsAndReportsPartialSuccess(t *testing.T) {
	h := newHarness(item("k1", "first"), item("k2", "second"), item("k3", "third"))
	h.sess.sendErr = map[string]error{"second": fmt.Errorf("send: %w", errLoggedOut)}
	err := h.d.Run(context.Background())
	if !errors.Is(err, errLoggedOut) {
		t.Fatalf("Run: got %v, want errLoggedOut", err)
	}
	if h.rec.index("send "+target+" third") >= 0 {
		t.Error("kept sending after a failure")
	}
	if _, ok := h.ledger.entries["k2"]; ok {
		t.Error("failed item recorded in ledger")
	}
	if h.rec.index("close") > h.rec.index("ack") {
		t.Errorf("ack before close: %v", h.rec.events)
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "MSG1"},
		outbox.Result{Key: "k2", Status: outbox.StatusFailed, Error: "logged out"},
		outbox.Result{Key: "k3", Status: outbox.StatusFailed, Error: "not attempted"})
	s := h.summary.String()
	if !strings.Contains(s, "second") || !strings.Contains(s, "third") || strings.Contains(s, "```\nfirst\n```") {
		t.Errorf("summary:\n%s", s)
	}
}

func TestUnconfirmedSendIsRecordedAsSentAndStopsFurtherSends(t *testing.T) {
	h := newHarness(item("k1", "first"), item("k2", "second"))
	h.sess.sendErr = map[string]error{"first": fmt.Errorf("send message: %w", ErrUnconfirmed)}
	h.sess.sendID = map[string]string{"first": "MSGX"}
	err := h.d.Run(context.Background())
	if !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("Run: got %v, want ErrUnconfirmed", err)
	}
	if h.rec.index("send "+target+" second") >= 0 {
		t.Error("kept sending after an unconfirmed send")
	}
	if e := h.ledger.entries["k1"]; e.MessageID != "MSGX" || !e.SentAt.Equal(fixedNow) {
		t.Errorf("ledger entry: %+v", e)
	}
	if _, ok := h.ledger.entries["k2"]; ok {
		t.Error("unattempted item recorded in ledger")
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "MSGX"},
		outbox.Result{Key: "k2", Status: outbox.StatusFailed, Error: "not attempted"})
	if !strings.Contains(h.out.String(), "delivery unconfirmed k1 (message MSGX)") {
		t.Errorf("log:\n%s", h.out.String())
	}
	s := h.summary.String()
	for _, want := range []string{
		"1 reminder(s) not delivered, 1 not confirmed",
		"Delivery not confirmed; check the Announcements group",
		"```\n" + h.ob.items[0].Text + "\n```", "MSGX",
		"```\n" + h.ob.items[1].Text + "\n```",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("summary missing %q:\n%s", want, s)
		}
	}
}

func TestUnconfirmedSendWithoutIDIsAckedFailed(t *testing.T) {
	h := newHarness(item("k1", "first"), item("k2", "second"))
	h.sess.sendErr = map[string]error{"first": fmt.Errorf("send message: %w", ErrUnconfirmed)}
	err := h.d.Run(context.Background())
	if !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("Run: got %v, want ErrUnconfirmed", err)
	}
	if len(h.ledger.entries) != 0 || h.rec.index("record k1") >= 0 {
		t.Errorf("an item without a message ID was recorded: %v", h.ledger.entries)
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusFailed, Error: "send k1"},
		outbox.Result{Key: "k2", Status: outbox.StatusFailed, Error: "not attempted"})
	if s := h.summary.String(); strings.Contains(s, "Delivery not confirmed") || !strings.Contains(s, "2 reminder(s) not delivered") {
		t.Errorf("summary:\n%s", s)
	}
}

func TestPlainSendErrorWithIDIsAckedFailed(t *testing.T) {
	h := newHarness(item("k1", "first"), item("k2", "second"))
	h.sess.sendErr = map[string]error{"first": errors.New("send message: server rejected")}
	h.sess.sendID = map[string]string{"first": "MSGX"}
	if err := h.d.Run(context.Background()); err == nil || errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("Run: got %v, want a plain error", err)
	}
	if len(h.ledger.entries) != 0 || h.rec.index("record k1") >= 0 {
		t.Errorf("a rejected item was recorded: %v", h.ledger.entries)
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusFailed, Error: "server rejected"},
		outbox.Result{Key: "k2", Status: outbox.StatusFailed, Error: "not attempted"})
	if s := h.summary.String(); strings.Contains(s, "Delivery not confirmed") || !strings.Contains(s, "2 reminder(s) not delivered") {
		t.Errorf("summary:\n%s", s)
	}
}

func TestLedgerWriteFailureAfterUnconfirmedSendBehavesAsAfterConfirmedSend(t *testing.T) {
	h := newHarness(item("k1", "first"), item("k2", "second"))
	h.sess.sendErr = map[string]error{"first": fmt.Errorf("send message: %w", ErrUnconfirmed)}
	h.sess.sendID = map[string]string{"first": "MSGX"}
	h.ledger.recordErr = errors.New("disk full")
	err := h.d.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "after sending k1") || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Run: got %v", err)
	}
	if !errors.Is(err, ErrUnconfirmed) {
		t.Errorf("Run: got %v, want it to wrap ErrUnconfirmed", err)
	}
	if h.rec.index("send "+target+" second") >= 0 {
		t.Error("kept sending after a ledger write failure")
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "MSGX"},
		outbox.Result{Key: "k2", Status: outbox.StatusFailed, Error: "not attempted"})
	if s := h.summary.String(); !strings.Contains(s, "Delivery not confirmed") || !strings.Contains(s, "MSGX") {
		t.Errorf("summary:\n%s", s)
	}
}

func TestContextDoneBeforeSendAcksFailedWithoutSending(t *testing.T) {
	h := newHarness(item("k1", "first"), item("k2", "second"))
	ctx, cancel := context.WithCancel(context.Background())
	h.d.Dial = func(context.Context) (Session, error) {
		cancel()
		return h.sess, nil
	}
	if err := h.d.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: got %v, want context.Canceled", err)
	}
	if len(h.sess.sent) != 0 || h.rec.index("send "+target+" first") >= 0 {
		t.Errorf("sent with a done context: %v", h.rec.events)
	}
	if len(h.ledger.entries) != 0 {
		t.Errorf("ledger: %v", h.ledger.entries)
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusFailed, Error: "context canceled"},
		outbox.Result{Key: "k2", Status: outbox.StatusFailed, Error: "not attempted"})
}

func TestItemPastItsDeadlineIsAckedFailedWithoutSendingAndOthersAreSent(t *testing.T) {
	h := newHarness(withDeadline(item("k1", "first"), "2026-11-07T13:19:59Z"), item("k2", "second"))
	err := h.d.Run(context.Background())
	if !errors.Is(err, ErrDeadlinePassed) {
		t.Fatalf("Run: got %v, want ErrDeadlinePassed", err)
	}
	if h.sess.sent[0] != "second" || len(h.sess.sent) != 1 || h.rec.index("send "+target+" first") >= 0 {
		t.Errorf("sent: %v", h.rec.events)
	}
	if _, ok := h.ledger.entries["k1"]; ok {
		t.Error("late item recorded in ledger")
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusFailed, Error: "deadline passed"},
		outbox.Result{Key: "k2", Status: outbox.StatusSent, MessageID: "MSG1"})
	if !strings.Contains(h.out.String(), "deadline passed k1") {
		t.Errorf("log:\n%s", h.out.String())
	}
	s := h.summary.String()
	for _, want := range []string{"1 reminder(s) not delivered", "### `k1`", "Reason: `deadline passed`", "```\n" + h.ob.items[0].Text + "\n```"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary missing %q:\n%s", want, s)
		}
	}
}

func TestItemPastItsDeadlineDoesNotHideALaterSendError(t *testing.T) {
	h := newHarness(withDeadline(item("k1", "first"), "2026-11-07T13:19:59Z"), item("k2", "second"), item("k3", "third"))
	h.sess.sendErr = map[string]error{"second": fmt.Errorf("send: %w", errLoggedOut)}
	err := h.d.Run(context.Background())
	if !errors.Is(err, ErrDeadlinePassed) || !errors.Is(err, errLoggedOut) {
		t.Fatalf("Run: got %v, want ErrDeadlinePassed and errLoggedOut", err)
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusFailed, Error: "deadline passed"},
		outbox.Result{Key: "k2", Status: outbox.StatusFailed, Error: "logged out"},
		outbox.Result{Key: "k3", Status: outbox.StatusFailed, Error: "not attempted"})
}

func TestContextDoneBeforeALateItemGivesTheContextFailure(t *testing.T) {
	h := newHarness(withDeadline(item("k1", "first"), "2026-11-07T13:19:59Z"))
	ctx, cancel := context.WithCancel(context.Background())
	h.d.Dial = func(context.Context) (Session, error) {
		cancel()
		return h.sess, nil
	}
	err := h.d.Run(ctx)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrDeadlinePassed) {
		t.Fatalf("Run: got %v, want context.Canceled only", err)
	}
	wantResults(t, h.ack(t).Results, outbox.Result{Key: "k1", Status: outbox.StatusFailed, Error: "context canceled"})
}

func TestItemAtItsDeadlineIsSent(t *testing.T) {
	h := newHarness(withDeadline(item("k1", "first"), "2026-11-07T13:20:00Z"))
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	wantResults(t, h.ack(t).Results, outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "MSG1"})
}

func TestDeadlineIsCheckedAtEachSend(t *testing.T) {
	h := newHarness(withDeadline(item("k1", "first"), "2026-11-07T13:20:30Z"), withDeadline(item("k2", "second"), "2026-11-07T13:20:30Z"))
	now := fixedNow
	h.d.Now = func() time.Time { return now }
	h.sess.onSend = func() { now = now.Add(time.Minute) }
	if err := h.d.Run(context.Background()); !errors.Is(err, ErrDeadlinePassed) {
		t.Fatalf("Run: got %v, want ErrDeadlinePassed", err)
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "MSG1"},
		outbox.Result{Key: "k2", Status: outbox.StatusFailed, Error: "deadline passed"})
}

func TestLedgerWriteFailureStopsFurtherSends(t *testing.T) {
	h := newHarness(item("k1", "first"), item("k2", "second"))
	h.ledger.recordErr = errors.New("disk full")
	err := h.d.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Run: got %v", err)
	}
	if !slices.Equal(h.sess.sent, []string{"first"}) {
		t.Errorf("sent: %v", h.sess.sent)
	}
	wantResults(t, h.ack(t).Results,
		outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "MSG1"},
		outbox.Result{Key: "k2", Status: outbox.StatusFailed, Error: "not attempted"})
}

func TestAckFailureFailsRun(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.ob.ackErr = errors.New("outbox ack: HTTP 502")
	err := h.d.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("Run: got %v", err)
	}
	if _, ok := h.ledger.entries["k1"]; !ok {
		t.Error("delivered item missing from ledger")
	}
	if s := h.summary.String(); !strings.Contains(s, "not acknowledged") || !strings.Contains(s, "k1") {
		t.Errorf("summary:\n%s", s)
	}
}

func TestCloseFailureFailsRun(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.sess.closeErr = errors.New("commit session: seal: disk full")
	err := h.d.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "seal") {
		t.Fatalf("Run: got %v", err)
	}
	wantResults(t, h.ack(t).Results, outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "MSG1"})
}

func TestSessionIsReleasedOnceAfterCloseWhateverTheOutcome(t *testing.T) {
	tests := []struct {
		name  string
		setup func(h *harness)
		want  []string
	}{
		{"success", func(h *harness) {}, []string{"close", "save 6", "ack", "release"}},
		{"send failure", func(h *harness) {
			h.sess.sendErr = map[string]error{"first": errLoggedOut}
		}, []string{"close", "save 6", "ack", "release"}},
		{"target check failure", func(h *harness) {
			h.sess.group.IsAdmin = false
		}, []string{"close", "save 6", "ack", "release"}},
		{"ack failure", func(h *harness) {
			h.ob.ackErr = errors.New("outbox ack: HTTP 502")
		}, []string{"close", "save 6", "ack", "release"}},
		{"unconfirmed send", func(h *harness) {
			h.sess.sendErr = map[string]error{"first": ErrUnconfirmed}
			h.sess.sendID = map[string]string{"first": "MSGX"}
		}, []string{"close", "save 6", "ack", "release"}},
		{"ledger failure", func(h *harness) {
			h.ledger.recordErr = errors.New("disk full")
		}, []string{"close", "save 6", "ack", "release"}},
		{"deadline skip", func(h *harness) {
			h.ob.items[0] = withDeadline(h.ob.items[0], "2026-11-07T13:19:59Z")
		}, []string{"close", "save 6", "ack", "release"}},
		{"close failure", func(h *harness) {
			h.sess.closeErr = errors.New("save session: disk full")
		}, []string{"close", "save 6", "ack", "release"}},
		{"dry run", func(h *harness) {
			h.d.DryRun = true
		}, []string{"close", "release"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(item("k1", "first"))
			tt.setup(h)
			_ = h.d.Run(context.Background())
			i := h.rec.index("close")
			if i < 0 {
				t.Fatalf("session not closed: %v", h.rec.events)
			}
			if got := h.rec.events[i:]; !slices.Equal(got, tt.want) {
				t.Errorf("events after dial: got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSessionIsNotReleasedWhenDialFails(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.dialErr = errLoggedOut
	_ = h.d.Run(context.Background())
	if h.rec.index("release") >= 0 {
		t.Errorf("released a session that was never opened: %v", h.rec.events)
	}
}

func TestSessionIsReleasedAfterCloseAndAckWhenTheRunContextIsDoneAfterDial(t *testing.T) {
	h := newHarness(item("k1", "first"))
	ctx, cancel := context.WithCancel(context.Background())
	h.d.Dial = func(context.Context) (Session, error) {
		h.rec.add("dial")
		cancel()
		return h.sess, nil
	}
	if err := h.d.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: got %v, want context.Canceled", err)
	}
	if got, want := h.rec.events[h.rec.index("dial"):], []string{"dial", "group " + target, "online", "close", "save 6", "ack", "release"}; !slices.Equal(got, want) {
		t.Errorf("events from dial: got %v, want %v", got, want)
	}
}

func TestSessionReturnedWithADialErrorIsReleased(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.d.Dial = func(context.Context) (Session, error) {
		h.rec.add("dial")
		return h.sess, errLoggedOut
	}
	if err := h.d.Run(context.Background()); !errors.Is(err, errLoggedOut) {
		t.Fatalf("Run: got %v, want errLoggedOut", err)
	}
	if got, want := h.rec.events[h.rec.index("dial"):], []string{"dial", "save 6", "ack", "release"}; !slices.Equal(got, want) {
		t.Errorf("events from dial: got %v, want %v", got, want)
	}
}

func TestSessionIsReleasedWhenSendingPanics(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.sess.onSend = func() { panic("send blew up") }
	var got any
	func() {
		defer func() { got = recover() }()
		_ = h.d.Run(context.Background())
	}()
	if got != "send blew up" {
		t.Errorf("recovered %v, want the panic to propagate", got)
	}
	if got, want := h.rec.events[h.rec.index("close"):], []string{"close", "release"}; !slices.Equal(got, want) {
		t.Errorf("events from close: got %v, want %v", got, want)
	}
}

func TestReleaseFailureOnAFailedRunIsReturnedWithTheRunFailure(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.sess.sendErr = map[string]error{"first": errLoggedOut}
	releaseErr := errors.New("release session: disk full")
	h.sess.releaseErr = releaseErr
	err := h.d.Run(context.Background())
	if !errors.Is(err, errLoggedOut) || !errors.Is(err, releaseErr) {
		t.Fatalf("Run: got %v, want both the send and the release failure", err)
	}
}

func TestReleaseFailureFailsRunAfterTheAckWithoutASummary(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.sess.releaseErr = errors.New("release session: disk full")
	err := h.d.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Run: got %v", err)
	}
	wantResults(t, h.ack(t).Results, outbox.Result{Key: "k1", Status: outbox.StatusSent, MessageID: "MSG1"})
	if h.summary.Len() != 0 {
		t.Errorf("summary written for a release failure:\n%s", h.summary.String())
	}
}

func TestAckRunsEvenWhenRunContextIsDone(t *testing.T) {
	h := newHarness(item("k1", "first"))
	ctx, cancel := context.WithCancel(context.Background())
	h.d.Dial = func(context.Context) (Session, error) {
		cancel()
		return nil, context.Canceled
	}
	if err := h.d.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: got %v", err)
	}
	h.ack(t)
	if h.ob.ackCtxErr != nil {
		t.Errorf("ack context already done: %v", h.ob.ackCtxErr)
	}
}

func TestJitterFailureAcksFailed(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.d.Sleep = func(context.Context, time.Duration) error { return context.DeadlineExceeded }
	if err := h.d.Run(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run: got %v", err)
	}
	if h.rec.index("dial") >= 0 {
		t.Error("dialled after jitter failed")
	}
	wantResults(t, h.ack(t).Results, outbox.Result{Key: "k1", Status: outbox.StatusFailed})
}

func TestDryRunConnectsAndVerifiesButDoesNotSendRecordOrAck(t *testing.T) {
	h := newHarness(item("k1", "first text"))
	h.d.DryRun = true
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if h.rec.index("group "+target) < 0 || h.rec.index("close") < 0 {
		t.Errorf("events: %v", h.rec.events)
	}
	if len(h.sess.sent) != 0 || len(h.ledger.entries) != 0 || len(h.ob.acks) != 0 {
		t.Errorf("dry run had side effects: sent=%v ledger=%v acks=%v", h.sess.sent, h.ledger.entries, h.ob.acks)
	}
	if !strings.Contains(h.out.String(), "first text") {
		t.Errorf("dry run did not print text:\n%s", h.out.String())
	}
}

func TestDryRunStillRefusesNonAnnouncementGroup(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.d.DryRun = true
	h.sess.group.IsAnnouncements = false
	if err := h.d.Run(context.Background()); !errors.Is(err, ErrNotAnnouncements) {
		t.Fatalf("Run: got %v", err)
	}
	if len(h.ob.acks) != 0 {
		t.Error("dry run acked")
	}
}

func TestZeroJitterDoesNotSleep(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.d.Jitter = 0
	if err := h.d.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, e := range h.rec.events {
		if strings.HasPrefix(e, "sleep") {
			t.Errorf("slept with zero jitter: %v", h.rec.events)
		}
	}
}

func TestNilSummaryWriterIsAllowed(t *testing.T) {
	h := newHarness(item("k1", "first"))
	h.d.Summary = nil
	h.dialErr = errLoggedOut
	if err := h.d.Run(context.Background()); !errors.Is(err, errLoggedOut) {
		t.Fatalf("Run: got %v", err)
	}
}
