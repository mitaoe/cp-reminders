package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"cp-reminders/sender/internal/drain"
	"cp-reminders/sender/internal/state"
	"cp-reminders/sender/internal/wa"
)

type fakeClient struct {
	client
	dir               string
	presenceErr       map[types.Presence]error
	calls             []string
	savedAtDisconnect bool
	unavailableLeft   time.Duration
	unavailableCtx    context.Context
	callCtx           context.Context
	groupInfo         *types.GroupInfo
	groupErr          error
	selfJIDs          []types.JID
	sentID            types.MessageID
	sendErr           error
}

func (f *fakeClient) GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error) {
	f.calls = append(f.calls, "group "+jid.String())
	f.callCtx = ctx
	return f.groupInfo, f.groupErr
}

func (f *fakeClient) SelfJIDs() []types.JID {
	return f.selfJIDs
}

func (f *fakeClient) SendText(ctx context.Context, to types.JID, text string) (types.MessageID, error) {
	f.calls = append(f.calls, "send "+to.String()+" "+text)
	f.callCtx = ctx
	return f.sentID, f.sendErr
}

func (f *fakeClient) SendPresence(ctx context.Context, p types.Presence) error {
	f.calls = append(f.calls, "presence "+string(p))
	if p == types.PresenceUnavailable {
		f.unavailableCtx = ctx
		if deadline, ok := ctx.Deadline(); ok {
			f.unavailableLeft = time.Until(deadline)
		}
	}
	return f.presenceErr[p]
}

func (f *fakeClient) Disconnect() {
	f.calls = append(f.calls, "disconnect")
	f.savedAtDisconnect = state.SessionExists(f.dir)
}

func newTestConn(t *testing.T) (*conn, *fakeClient, *state.Session, string) {
	t.Helper()
	dir := t.TempDir()
	vault, err := state.NewVault(testIdentity(t))
	if err != nil {
		t.Fatal(err)
	}
	sess, err := state.CreateSession(context.Background(), dir, vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Discard() })
	fake := &fakeClient{dir: dir, presenceErr: map[types.Presence]error{}}
	return &conn{sess: sess, cli: fake}, fake, sess, dir
}

func wantCalls(t *testing.T, f *fakeClient, want ...string) {
	t.Helper()
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

func TestConnCloseWithoutOnlineSendsNoPresence(t *testing.T) {
	c, fake, _, dir := newTestConn(t)
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	wantCalls(t, fake, "disconnect")
	if !state.SessionExists(dir) {
		t.Error("session was not saved")
	}
}

func TestConnCloseAfterOnlineSendsUnavailableBeforeDisconnectAndSave(t *testing.T) {
	c, fake, _, dir := newTestConn(t)
	if err := c.Online(context.Background()); err != nil {
		t.Fatalf("Online: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	wantCalls(t, fake, "presence available", "presence unavailable", "disconnect")
	if fake.savedAtDisconnect {
		t.Error("session was saved before disconnect")
	}
	if !state.SessionExists(dir) {
		t.Error("session was not saved")
	}
}

func TestConnCloseAfterFailedOnlineSendsNoPresence(t *testing.T) {
	c, fake, _, _ := newTestConn(t)
	errAvailable := errors.New("available refused")
	fake.presenceErr[types.PresenceAvailable] = errAvailable
	if err := c.Online(context.Background()); !errors.Is(err, errAvailable) {
		t.Fatalf("Online: got %v, want %v", err, errAvailable)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	wantCalls(t, fake, "presence available", "disconnect")
}

func TestConnCloseBoundsAndIgnoresUnavailable(t *testing.T) {
	c, fake, _, dir := newTestConn(t)
	fake.presenceErr[types.PresenceUnavailable] = errors.New("unavailable refused")
	if err := c.Online(context.Background()); err != nil {
		t.Fatalf("Online: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	wantCalls(t, fake, "presence available", "presence unavailable", "disconnect")
	if !state.SessionExists(dir) {
		t.Error("session was not saved")
	}
	if fake.unavailableLeft <= unavailableTimeout-time.Second || fake.unavailableLeft > unavailableTimeout {
		t.Errorf("unavailable deadline in %v, want about %v", fake.unavailableLeft, unavailableTimeout)
	}
	if fake.unavailableCtx.Err() == nil {
		t.Error("unavailable context was not cancelled after Close")
	}
}

func TestConnCloseReturnsSaveError(t *testing.T) {
	c, fake, sess, _ := newTestConn(t)
	errUnavailable := errors.New("unavailable refused")
	fake.presenceErr[types.PresenceUnavailable] = errUnavailable
	if err := c.Online(context.Background()); err != nil {
		t.Fatalf("Online: %v", err)
	}
	if err := sess.Discard(); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	err := c.Close()
	if err == nil {
		t.Fatal("Close returned nil after the session was discarded")
	}
	if errors.Is(err, errUnavailable) {
		t.Errorf("Close returned the ignored unavailable error: %v", err)
	}
	wantCalls(t, fake, "presence available", "presence unavailable", "disconnect")
}

const (
	announceJID  = "120363000000000001@g.us"
	unparsedJID  = "abc:x@g.us"
	ctxMarkerVal = "marker"
)

type ctxKey struct{}

func markedContext() context.Context {
	return context.WithValue(context.Background(), ctxKey{}, ctxMarkerVal)
}

func wantMarkedContext(t *testing.T, f *fakeClient) {
	t.Helper()
	if f.callCtx == nil || f.callCtx.Value(ctxKey{}) != ctxMarkerVal {
		t.Error("the client did not receive the caller's context")
	}
}

func TestConnGroupRejectsUnparsableJIDWithoutAskingWhatsApp(t *testing.T) {
	c, fake, _, _ := newTestConn(t)
	_, err := c.Group(context.Background(), unparsedJID)
	if err == nil || !strings.Contains(err.Error(), envAnnounceJID) {
		t.Fatalf("Group: got %v, want an error naming %s", err, envAnnounceJID)
	}
	wantCalls(t, fake)
}

func TestConnGroupAsksForTheParsedJIDWithTheCallersContext(t *testing.T) {
	c, fake, _, _ := newTestConn(t)
	fake.groupInfo = &types.GroupInfo{}
	if _, err := c.Group(markedContext(), announceJID); err != nil {
		t.Fatalf("Group: %v", err)
	}
	wantCalls(t, fake, "group "+announceJID)
	wantMarkedContext(t, fake)
}

func TestConnGroupWrapsGetGroupInfoError(t *testing.T) {
	c, fake, _, _ := newTestConn(t)
	errInfo := errors.New("not in group")
	fake.groupErr = errInfo
	if _, err := c.Group(context.Background(), announceJID); !errors.Is(err, errInfo) {
		t.Fatalf("Group: got %v, want %v", err, errInfo)
	}
}

func TestConnGroupMapsDefaultSubGroupToAnnouncements(t *testing.T) {
	for _, want := range []bool{true, false} {
		c, fake, _, _ := newTestConn(t)
		fake.groupInfo = &types.GroupInfo{GroupIsDefaultSub: types.GroupIsDefaultSub{IsDefaultSubGroup: want}}
		got, err := c.Group(context.Background(), announceJID)
		if err != nil {
			t.Fatalf("Group: %v", err)
		}
		if got.IsAnnouncements != want {
			t.Errorf("IsAnnouncements with IsDefaultSubGroup=%v: got %v", want, got.IsAnnouncements)
		}
	}
}

func TestConnGroupAdminFollowsSelfJIDsAndParticipants(t *testing.T) {
	pn := types.NewADJID("919999999999", 0, 12)
	lid := types.NewJID("123456789012345", types.HiddenUserServer)
	other := types.NewJID("918888888888", types.DefaultUserServer)
	tests := []struct {
		name  string
		self  []types.JID
		parts []types.GroupParticipant
		want  bool
	}{
		{"admin by phone JID", []types.JID{pn}, []types.GroupParticipant{{JID: pn.ToNonAD(), IsAdmin: true}}, true},
		{"super admin by LID", []types.JID{pn, lid}, []types.GroupParticipant{{JID: lid, IsSuperAdmin: true}}, true},
		{"member only", []types.JID{pn, lid}, []types.GroupParticipant{{JID: pn.ToNonAD()}}, false},
		{"someone else admin", []types.JID{pn, lid}, []types.GroupParticipant{{JID: other, IsAdmin: true}}, false},
		{"no self JIDs", nil, []types.GroupParticipant{{JID: pn.ToNonAD(), IsAdmin: true}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, fake, _, _ := newTestConn(t)
			fake.selfJIDs = tt.self
			fake.groupInfo = &types.GroupInfo{Participants: tt.parts}
			got, err := c.Group(context.Background(), announceJID)
			if err != nil {
				t.Fatalf("Group: %v", err)
			}
			if got.IsAdmin != tt.want {
				t.Errorf("IsAdmin: got %v, want %v", got.IsAdmin, tt.want)
			}
		})
	}
}

func TestConnSendTextRejectsUnparsableJIDWithoutSending(t *testing.T) {
	c, fake, _, _ := newTestConn(t)
	_, err := c.SendText(context.Background(), unparsedJID, "hello")
	if err == nil || !strings.Contains(err.Error(), envAnnounceJID) {
		t.Fatalf("SendText: got %v, want an error naming %s", err, envAnnounceJID)
	}
	wantCalls(t, fake)
}

func TestConnSendTextSendsTheTextToTheParsedJIDAndReturnsTheID(t *testing.T) {
	c, fake, _, _ := newTestConn(t)
	fake.sentID = "3EB0ABCDEF"
	id, err := c.SendText(markedContext(), announceJID, "Round starts in 75 min")
	if err != nil {
		t.Fatalf("SendText: %v", err)
	}
	if id != "3EB0ABCDEF" {
		t.Errorf("id: got %q, want %q", id, "3EB0ABCDEF")
	}
	wantCalls(t, fake, "send "+announceJID+" Round starts in 75 min")
	wantMarkedContext(t, fake)
}

func TestConnSendTextReturnsClientError(t *testing.T) {
	c, fake, _, _ := newTestConn(t)
	errSend := errors.New("send refused")
	fake.sendErr = errSend
	id, err := c.SendText(context.Background(), announceJID, "hello")
	if !errors.Is(err, errSend) {
		t.Fatalf("SendText: got %v, want %v", err, errSend)
	}
	if errors.Is(err, drain.ErrUnconfirmed) {
		t.Errorf("a plain error was mapped to drain.ErrUnconfirmed: %v", err)
	}
	if id != "" {
		t.Errorf("id: got %q, want empty", id)
	}
}

func TestConnSendTextMapsUnconfirmedAndKeepsTheID(t *testing.T) {
	c, fake, _, _ := newTestConn(t)
	errAck := errors.New("timed out waiting for message send response")
	fake.sentID = "3EB0ABCDEF"
	fake.sendErr = fmt.Errorf("send message: %w", errors.Join(wa.ErrUnconfirmed, errAck))
	id, err := c.SendText(context.Background(), announceJID, "hello")
	if !errors.Is(err, drain.ErrUnconfirmed) {
		t.Fatalf("SendText: got %v, want drain.ErrUnconfirmed", err)
	}
	if !strings.Contains(err.Error(), errAck.Error()) {
		t.Errorf("SendText: got %q, want it to contain %q", err, errAck)
	}
	if id != "3EB0ABCDEF" {
		t.Errorf("id: got %q, want %q", id, "3EB0ABCDEF")
	}
}
