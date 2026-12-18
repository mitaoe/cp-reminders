package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"filippo.io/age"
	signallog "go.mau.fi/libsignal/logger"
	"go.mau.fi/whatsmeow/types"

	"cp-reminders/sender/internal/drain"
	"cp-reminders/sender/internal/outbox"
	"cp-reminders/sender/internal/reminder"
	"cp-reminders/sender/internal/state"
)

const testDeadline = "2999-01-01T00:00:00Z"

func testReminder(name string) string {
	return reminder.Reminder{
		Platform: "Codeforces",
		Name:     name,
		Timing:   "8:05 PM",
		Duration: "2:15 hours",
		Link:     "https://codeforces.com/contests/1",
	}.String()
}

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func testIdentity(t *testing.T) string {
	t.Helper()
	id, _, err := state.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRunRejectsUnknownOrMissingCommand(t *testing.T) {
	for _, args := range [][]string{nil, {"nope"}} {
		var out strings.Builder
		err := run(context.Background(), args, envMap(nil), &out)
		if !errors.Is(err, errUsage) {
			t.Errorf("run(%v): got %v, want errUsage", args, err)
		}
	}
}

func TestKeygenPrintsUsableIdentityAndRecipient(t *testing.T) {
	var out strings.Builder
	if err := run(context.Background(), []string{"keygen"}, envMap(nil), &out); err != nil {
		t.Fatalf("keygen: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3", len(lines))
	}
	var identity, recipient string
	for _, line := range lines {
		if line == "" {
			t.Errorf("empty line in output")
		}
		if r, ok := strings.CutPrefix(line, "# public key: "); ok {
			recipient = r
		}
		if strings.HasPrefix(line, "AGE-SECRET-KEY-PQ-1") {
			identity = line
		}
	}
	if !strings.HasPrefix(lines[0], "# created: ") {
		t.Errorf("first line: got %q", lines[0])
	}
	if !strings.HasPrefix(recipient, "age1pq1") {
		t.Errorf("recipient prefix: got %.10q", recipient)
	}
	v, err := state.NewVault(identity)
	if err != nil {
		t.Fatalf("printed identity does not parse: %v\n%s", err, out.String())
	}
	if v.Recipient() != recipient {
		t.Errorf("recipient %q does not match identity (%q)", recipient, v.Recipient())
	}
}

type fakeWorker struct {
	t        *testing.T
	items    []outbox.Item
	mu       sync.Mutex
	claims   int
	claimed  []outbox.ClaimRequest
	acks     []outbox.AckRequest
	conflict bool
	srv      *httptest.Server
}

func newFakeWorker(t *testing.T, items ...outbox.Item) *fakeWorker {
	f := &fakeWorker{t: t, items: items}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/outbox/claim":
			f.claims++
			var req outbox.ClaimRequest
			json.NewDecoder(r.Body).Decode(&req)
			f.claimed = append(f.claimed, req)
			if f.conflict {
				w.WriteHeader(http.StatusConflict)
				io.WriteString(w, `{"error":"stale state","generation":9}`)
				return
			}
			json.NewEncoder(w).Encode(outbox.ClaimResponse{Items: f.items})
		case "/outbox/ack":
			var req outbox.AckRequest
			json.NewDecoder(r.Body).Decode(&req)
			f.acks = append(f.acks, req)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeWorker) env(t *testing.T, extra map[string]string) func(string) string {
	m := map[string]string{
		envWorkerURL:   f.srv.URL,
		envSenderToken: "tok",
		envIdentity:    testIdentity(t),
		envAnnounceJID: "120363000000000001@g.us",
	}
	for k, v := range extra {
		m[k] = v
	}
	return envMap(m)
}

func TestDrainRequiresEnvironment(t *testing.T) {
	err := run(context.Background(), []string{"drain", "--state", t.TempDir()}, envMap(nil), io.Discard)
	if err == nil {
		t.Fatal("drain succeeded without environment")
	}
	for _, name := range []string{envWorkerURL, envSenderToken, envIdentity, envAnnounceJID} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not mention %s: %v", name, err)
		}
	}
}

func TestDrainRequiresStateFlag(t *testing.T) {
	f := newFakeWorker(t)
	err := run(context.Background(), []string{"drain"}, f.env(t, nil), io.Discard)
	if !errors.Is(err, errUsage) {
		t.Fatalf("got %v, want errUsage", err)
	}
	if f.claims != 0 {
		t.Error("claimed without --state")
	}
}

func TestDrainRejectsBadConfigBeforeClaim(t *testing.T) {
	classic, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		extra map[string]string
		want  string
	}{
		"bad jid":                   {map[string]string{envAnnounceJID: "919999999999@s.whatsapp.net"}, ""},
		"bad classic identity":      {map[string]string{envIdentity: "AGE-SECRET-KEY-1BOGUS"}, "post-quantum"},
		"valid classic identity":    {map[string]string{envIdentity: classic.String()}, "post-quantum"},
		"bad post-quantum identity": {map[string]string{envIdentity: "AGE-SECRET-KEY-PQ-1BOGUS"}, "invalid age identity"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeWorker(t)
			err := run(context.Background(), []string{"drain", "--state", t.TempDir()}, f.env(t, tc.extra), io.Discard)
			if err == nil {
				t.Fatal("drain succeeded")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not contain %q", err, tc.want)
			}
			for _, leak := range []string{"BOGUS", classic.String()[:24]} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error leaks identity: %v", err)
				}
			}
			if f.claims != 0 {
				t.Error("claimed despite bad config")
			}
		})
	}
}

func TestDrainEmptyOutboxDoesNotTouchState(t *testing.T) {
	f := newFakeWorker(t)
	dir := t.TempDir()
	var out strings.Builder
	if err := run(context.Background(), []string{"drain", "--state", dir}, f.env(t, nil), &out); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if f.claims != 1 || len(f.acks) != 0 {
		t.Errorf("claims=%d acks=%d", f.claims, len(f.acks))
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("state dir modified: %v", entries)
	}
	if !strings.Contains(out.String(), "outbox empty") {
		t.Errorf("output: %s", out.String())
	}
}

func TestDrainWithoutSessionAcksFailedAndWritesSummary(t *testing.T) {
	f := newFakeWorker(t, outbox.Item{Key: "k1", Text: testReminder("Codeforces Round starts in 75 min"), StartUTC: "2026-11-07T14:35:00Z", DeadlineUTC: testDeadline})
	summaryPath := filepath.Join(t.TempDir(), "summary.md")
	env := f.env(t, map[string]string{envStepSummary: summaryPath})
	err := run(context.Background(), []string{"drain", "--state", t.TempDir(), "--jitter", "0s"}, env, io.Discard)
	if !errors.Is(err, state.ErrNoSession) {
		t.Fatalf("drain: got %v, want ErrNoSession", err)
	}
	if len(f.acks) != 1 || len(f.acks[0].Results) != 1 || f.acks[0].Results[0].Status != outbox.StatusFailed {
		t.Fatalf("acks: %+v", f.acks)
	}
	data, rerr := os.ReadFile(summaryPath)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if !strings.Contains(string(data), "Codeforces Round starts in 75 min") {
		t.Errorf("summary:\n%s", data)
	}
}

type groupOnlySession struct {
	group drain.Group
	sent  []string
}

func (s *groupOnlySession) Group(context.Context, string) (drain.Group, error) { return s.group, nil }

func (s *groupOnlySession) SendText(_ context.Context, _, text string) (string, error) {
	s.sent = append(s.sent, text)
	return "MSG1", nil
}

func (s *groupOnlySession) Online(context.Context) error { return nil }

func (s *groupOnlySession) Close() error { return nil }

func (s *groupOnlySession) Release() error { return nil }

func TestDrainRefusesNonAnnouncementsTarget(t *testing.T) {
	f := newFakeWorker(t, outbox.Item{Key: "k1", Text: testReminder("hi"), StartUTC: "2026-11-07T14:35:00Z", DeadlineUTC: testDeadline})
	d, _, err := newDrainer([]string{"--state", t.TempDir(), "--jitter", "0s"}, f.env(t, nil), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	sess := &groupOnlySession{group: drain.Group{IsAdmin: true}}
	d.Dial = func(context.Context) (drain.Session, error) { return sess, nil }
	if err := d.Run(context.Background()); !errors.Is(err, drain.ErrNotAnnouncements) {
		t.Fatalf("Run: got %v, want ErrNotAnnouncements", err)
	}
	if len(sess.sent) != 0 {
		t.Errorf("sent to a non-announcements group: %v", sess.sent)
	}
}

func announcementsSession() *groupOnlySession {
	return &groupOnlySession{group: drain.Group{IsAnnouncements: true, IsAdmin: true}}
}

func TestDrainSendsTheStateFileWithTheClaimAndSavesTheNextGeneration(t *testing.T) {
	f := newFakeWorker(t, outbox.Item{Key: "k1", Text: testReminder("hi"), StartUTC: "2026-11-07T14:35:00Z", DeadlineUTC: testDeadline})
	dir := t.TempDir()
	path := filepath.Join(dir, state.FenceFile)
	if err := os.WriteFile(path, []byte(`{"session":"abc","generation":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d, _, err := newDrainer([]string{"--state", dir, "--jitter", "0s"}, f.env(t, nil), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	d.Dial = func(context.Context) (drain.Session, error) {
		if got, err := state.LoadFence(path); err != nil || got.Generation != 7 {
			t.Errorf("state.json while sending: %+v, %v", got, err)
		}
		return announcementsSession(), nil
	}
	if err := d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(f.claimed) != 1 || f.claimed[0].State == nil || *f.claimed[0].State != (outbox.State{Session: "abc", Generation: 7}) {
		t.Errorf("claims: %+v", f.claimed)
	}
	if len(f.acks) != 1 || f.acks[0].State == nil || *f.acks[0].State != (outbox.State{Session: "abc", Generation: 8}) {
		t.Errorf("acks: %+v", f.acks)
	}
	if got, err := state.LoadFence(path); err != nil || got != (state.Fence{Session: "abc", Generation: 8}) {
		t.Errorf("state.json: got %+v, %v", got, err)
	}
}

func TestDrainWithoutAStateFileStartsANewSession(t *testing.T) {
	f := newFakeWorker(t, outbox.Item{Key: "k1", Text: testReminder("hi"), StartUTC: "2026-11-07T14:35:00Z", DeadlineUTC: testDeadline})
	dir := t.TempDir()
	d, _, err := newDrainer([]string{"--state", dir, "--jitter", "0s"}, f.env(t, nil), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	d.Dial = func(context.Context) (drain.Session, error) { return announcementsSession(), nil }
	if err := d.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	first := f.claimed[0].State
	if first == nil || len(first.Session) != 26 || first.Generation != 0 {
		t.Fatalf("claim state: %+v", first)
	}
	if want := (outbox.State{Session: first.Session, Generation: 1}); f.acks[0].State == nil || *f.acks[0].State != want {
		t.Errorf("ack state: got %+v, want %+v", f.acks[0].State, want)
	}
	if got, err := state.LoadFence(filepath.Join(dir, state.FenceFile)); err != nil || got != (state.Fence{Session: first.Session, Generation: 1}) {
		t.Errorf("state.json: got %+v, %v", got, err)
	}
}

func TestDrainRejectsAMalformedStateFileBeforeClaim(t *testing.T) {
	f := newFakeWorker(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, state.FenceFile), []byte(`{"session":"","generation":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), []string{"drain", "--state", dir}, f.env(t, nil), io.Discard)
	if err == nil || !strings.Contains(err.Error(), state.FenceFile) {
		t.Fatalf("drain: got %v", err)
	}
	if f.claims != 0 {
		t.Error("claimed despite a malformed state file")
	}
}

func TestDrainRefusedAsStaleDoesNotConnectOrChangeTheStateFile(t *testing.T) {
	f := newFakeWorker(t, outbox.Item{Key: "k1", Text: testReminder("hi"), StartUTC: "2026-11-07T14:35:00Z", DeadlineUTC: testDeadline})
	f.conflict = true
	dir := t.TempDir()
	path := filepath.Join(dir, state.FenceFile)
	if err := state.WriteFence(path, state.Fence{Session: "abc", Generation: 7}); err != nil {
		t.Fatal(err)
	}
	summaryPath := filepath.Join(t.TempDir(), "summary.md")
	d, _, err := newDrainer([]string{"--state", dir, "--jitter", "0s"}, f.env(t, map[string]string{envStepSummary: summaryPath}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	d.Dial = func(context.Context) (drain.Session, error) {
		t.Error("connected although the state is stale")
		return nil, errors.New("unexpected dial")
	}
	if err := d.Run(context.Background()); !errors.As(err, new(*outbox.StaleStateError)) {
		t.Fatalf("Run: got %v, want a StaleStateError", err)
	}
	if len(f.acks) != 0 {
		t.Errorf("acked a refused claim: %+v", f.acks)
	}
	if got, err := state.LoadFence(path); err != nil || got != (state.Fence{Session: "abc", Generation: 7}) {
		t.Errorf("state.json: got %+v, %v", got, err)
	}
	data, err := os.ReadFile(summaryPath)
	if err != nil || !strings.Contains(string(data), "generation 9") || !strings.Contains(string(data), "generation 7") {
		t.Errorf("summary: %s, %v", data, err)
	}
}

func TestWriteNewFenceWritesAFreshSessionAtGenerationZeroEachTime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, state.FenceFile)
	if err := state.WriteFence(path, state.Fence{Session: "old", Generation: 12}); err != nil {
		t.Fatal(err)
	}
	var sessions []string
	for range 2 {
		if err := writeNewFence(dir); err != nil {
			t.Fatalf("writeNewFence: %v", err)
		}
		got, err := state.LoadFence(path)
		if err != nil || got.Generation != 0 || len(got.Session) != 26 || got.Session == "old" {
			t.Fatalf("state.json: got %+v, %v", got, err)
		}
		sessions = append(sessions, got.Session)
	}
	if sessions[0] == sessions[1] {
		t.Errorf("both calls wrote session %q", sessions[0])
	}
}

func TestPairRefusesExistingSessionWithoutForce(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, state.SessionFile), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := envMap(map[string]string{envIdentity: testIdentity(t)})
	err := run(context.Background(), []string{"pair", "--state", dir}, env, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("pair: got %v", err)
	}
}

func TestErrorLineRedactsWhatsAppIDs(t *testing.T) {
	got := errorLine(fmt.Errorf("connect: %w", errors.New("stream replaced for 919876543210:5@s.whatsapp.net")))
	want := "wa: connect: stream replaced for <id>@s.whatsapp.net"
	if got != want {
		t.Errorf("errorLine: got %q, want %q", got, want)
	}
}

func TestLoggerRedactsWhatsAppIDs(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = stdout })

	f := newFlags("drain", io.Discard, true)
	if err := f.parse([]string{"--state", t.TempDir(), "--log-level", "WARN"}); err != nil {
		t.Fatal(err)
	}
	f.logger().Sub("Client").Warnf("retry receipt from %s", "919876543210@s.whatsapp.net")
	signallog.Warning("no session found for user 123456789012345_1:5")
	signallog.Info("below the log level")
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[wa/Client WARN] retry receipt from <id>@s.whatsapp.net",
		"[wa/Signal WARN] main_test.go:",
		": no session found for user <number>:5",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output %q does not contain %q", out, want)
		}
	}
	for _, leak := range []string{"919876543210", "123456789012345", "below the log level"} {
		if strings.Contains(string(out), leak) {
			t.Errorf("output %q contains %q", out, leak)
		}
	}
}

func TestLoggerNeverPrintsSignalDebug(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	t.Cleanup(func() { os.Stdout = stdout })

	f := newFlags("drain", io.Discard, true)
	if err := f.parse([]string{"--state", t.TempDir(), "--log-level", "DEBUG"}); err != nil {
		t.Fatal(err)
	}
	f.logger().Debugf("whatsmeow debug line")
	signallog.Debug("Using cipherKey: [1 2 3 250]")
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "[wa DEBUG] whatsmeow debug line") {
		t.Errorf("output %q lacks the whatsmeow debug line", out)
	}
	if strings.Contains(string(out), "cipherKey") {
		t.Errorf("output %q contains a libsignal debug line", out)
	}
}

func TestCommandsRequireIdentity(t *testing.T) {
	for _, cmd := range []string{"pair", "groups"} {
		err := run(context.Background(), []string{cmd, "--state", t.TempDir()}, envMap(nil), io.Discard)
		if err == nil || !strings.Contains(err.Error(), envIdentity) {
			t.Errorf("%s: got %v", cmd, err)
		}
	}
}

func TestGroupsWithoutSession(t *testing.T) {
	env := envMap(map[string]string{envIdentity: testIdentity(t)})
	err := run(context.Background(), []string{"groups", "--state", t.TempDir()}, env, io.Discard)
	if !errors.Is(err, state.ErrNoSession) {
		t.Fatalf("groups: got %v, want ErrNoSession", err)
	}
}

func TestWriteGroupTable(t *testing.T) {
	self := types.NewADJID("919999999999", 0, 5)
	community := types.NewJID("120363000000000000", types.GroupServer)
	announce := types.NewJID("120363000000000001", types.GroupServer)
	other := types.NewJID("120363000000000002", types.GroupServer)

	parent := &types.GroupInfo{JID: community}
	parent.Name = "CP Community"
	parent.IsParent = true

	ann := &types.GroupInfo{JID: announce, Participants: []types.GroupParticipant{{JID: self.ToNonAD(), IsAdmin: true}}}
	ann.Name = "CP Community"
	ann.IsDefaultSubGroup = true
	ann.LinkedParentJID = community
	ann.IsAnnounce = true

	sub := &types.GroupInfo{JID: other, Participants: []types.GroupParticipant{{JID: self.ToNonAD()}}}
	sub.Name = "General"
	sub.LinkedParentJID = community

	var b strings.Builder
	if err := writeGroupTable(&b, []*types.GroupInfo{parent, ann, sub}, []types.JID{self}); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	for _, want := range []string{"JID", "NAME", "PARENT", "DEFAULT_SUB", "LINKED_PARENT", "ANNOUNCE", "ADMIN", "General"} {
		if !strings.Contains(got, want) {
			t.Errorf("table missing %q:\n%s", want, got)
		}
	}
	candidates := 0
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "ANNOUNCEMENTS CANDIDATE:") {
			candidates++
			if !strings.Contains(line, announce.String()) || !strings.Contains(line, "admin=yes") {
				t.Errorf("candidate line: %q", line)
			}
		}
	}
	if candidates != 1 {
		t.Errorf("candidate lines: got %d, want 1\n%s", candidates, got)
	}
	annRow := rowFor(got, announce.String())
	if !strings.Contains(annRow, "yes") || !strings.Contains(annRow, community.String()) {
		t.Errorf("announcements row: %q", annRow)
	}
	if subRow := rowFor(got, other.String()); strings.Count(subRow, "yes") != 0 {
		t.Errorf("sub-group row should have no yes flags: %q", subRow)
	}
}

func rowFor(table, jid string) string {
	for _, line := range strings.Split(table, "\n") {
		if strings.HasPrefix(line, jid) {
			return line
		}
	}
	return ""
}
