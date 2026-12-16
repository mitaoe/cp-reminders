package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"

	"cp-reminders/sender/internal/state"
)

type fakeClient struct {
	client
	dir               string
	presenceErr       map[types.Presence]error
	calls             []string
	savedAtDisconnect bool
	unavailableLeft   time.Duration
	unavailableCtx    context.Context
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
		t.Errorf("calls = %v, want %v", f.calls, want)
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
