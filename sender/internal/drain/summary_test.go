package drain

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"cp-reminders/sender/internal/outbox"
)

func TestSummaryListsOnlyUnsentItemsWithText(t *testing.T) {
	items := []outbox.Item{rawItem("k1", "first reminder"), rawItem("k2", "second\nreminder"), rawItem("k3", "third")}
	results := []outbox.Result{
		{Key: "k1", Status: outbox.StatusSent, MessageID: "M1"},
		{Key: "k2", Status: outbox.StatusFailed, Error: "send: websocket closed"},
		{Key: "k3", Status: outbox.StatusFailed, Error: "not attempted"},
	}
	var b strings.Builder
	if err := writeSummary(&b, summary{Err: errors.New("send failed"), Items: items, Results: results, Invalid: make([]error, len(items))}); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	for _, want := range []string{
		"2 reminder(s) not delivered",
		"send failed",
		"k2", "send: websocket closed", "```\nsecond\nreminder\n```",
		"k3", "```\nthird\n```",
		"2026-11-07T14:35:00Z",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("summary missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "first reminder") {
		t.Errorf("summary includes a delivered item:\n%s", got)
	}
	if !strings.Contains(got, "## WhatsApp sender failed: 2 reminder(s) not delivered\n") {
		t.Errorf("summary header:\n%s", got)
	}
}

func TestSummaryListsAnItemPastItsDeadlineToPostByHandWithItsReason(t *testing.T) {
	var b strings.Builder
	writeSummary(&b, summary{
		Err:     fmt.Errorf("skip k: %w", ErrDeadlinePassed),
		Items:   []outbox.Item{rawItem("k", "late text")},
		Results: []outbox.Result{failedResult("k", ErrDeadlinePassed)},
		Invalid: []error{nil},
	})
	got := b.String()
	for _, want := range []string{
		"1 reminder(s) not delivered",
		"Post these manually in the Announcements group:",
		"### `k`",
		"Reason: `deadline passed`",
		"```\nlate text\n```",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("summary missing %q:\n%s", want, got)
		}
	}
}

func TestSummaryFenceIsLongerThanBackticksInText(t *testing.T) {
	text := "use ```code``` and ````more````"
	var b strings.Builder
	writeSummary(&b, summary{
		Err:     errors.New("x"),
		Items:   []outbox.Item{rawItem("k", text)},
		Results: []outbox.Result{{Key: "k", Status: outbox.StatusFailed}},
		Invalid: []error{nil},
	})
	if !strings.Contains(b.String(), "`````\n"+text+"\n`````") {
		t.Errorf("fence not widened:\n%s", b.String())
	}
}

func TestSummaryWithoutItems(t *testing.T) {
	var b strings.Builder
	writeSummary(&b, summary{Err: errors.New("outbox claim: HTTP 503")})
	got := b.String()
	if !strings.Contains(got, "outbox claim: HTTP 503") || !strings.Contains(got, "No reminders were claimed") {
		t.Errorf("summary:\n%s", got)
	}
}

func TestSummaryListsUnconfirmedItemsWithTextAndIDOutsideTheCount(t *testing.T) {
	items := []outbox.Item{rawItem("k1", "unconfirmed text"), rawItem("k2", "unsent text")}
	results := []outbox.Result{
		{Key: "k1", Status: outbox.StatusSent, MessageID: "MSGX"},
		{Key: "k2", Status: outbox.StatusFailed, Error: "not attempted"},
	}
	var b strings.Builder
	if err := writeSummary(&b, summary{
		Err:         errors.New("send k1: delivery not confirmed"),
		Items:       items,
		Results:     results,
		Invalid:     make([]error, len(items)),
		Unconfirmed: []bool{true, false},
	}); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	for _, want := range []string{
		"## WhatsApp sender failed: 1 reminder(s) not delivered, 1 not confirmed\n",
		"Delivery not confirmed; check the Announcements group and post these only if they are missing:",
		"### `k1`", "```\nunconfirmed text\n```", "MSGX",
		"Post these manually in the Announcements group:", "```\nunsent text\n```",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("summary missing %q:\n%s", want, got)
		}
	}
}

func TestSummaryUnconfirmedItemsAreNotListedAsUnackedWhenAckFailed(t *testing.T) {
	var b strings.Builder
	writeSummary(&b, summary{
		Err:         errors.New("ack failed"),
		Items:       []outbox.Item{rawItem("k1", "unconfirmed text")},
		Results:     []outbox.Result{{Key: "k1", Status: outbox.StatusSent, MessageID: "MSGX"}},
		Invalid:     []error{nil},
		AckErr:      errors.New("HTTP 502"),
		Unconfirmed: []bool{true},
	})
	got := b.String()
	if !strings.Contains(got, "## WhatsApp sender failed: 0 reminder(s) not delivered, 1 not confirmed\n") || !strings.Contains(got, "Delivery not confirmed") {
		t.Errorf("summary:\n%s", got)
	}
	if strings.Contains(got, "not acknowledged") {
		t.Errorf("unconfirmed item listed as unacknowledged:\n%s", got)
	}
}

func TestSummaryCapsUnconfirmedItems(t *testing.T) {
	n := MaxItems + 2
	items := make([]outbox.Item, n)
	results := make([]outbox.Result, n)
	unconfirmed := make([]bool, n)
	for i := range n {
		items[i] = rawItem(fmt.Sprint("k", i), "text")
		results[i] = outbox.Result{Key: items[i].Key, Status: outbox.StatusSent, MessageID: "M"}
		unconfirmed[i] = true
	}
	var b strings.Builder
	writeSummary(&b, summary{Err: errors.New("x"), Items: items, Results: results, Unconfirmed: unconfirmed})
	got := b.String()
	if strings.Count(got, "### ") != MaxItems || !strings.Contains(got, "2 more not listed.") {
		t.Errorf("summary:\n%s", got)
	}
}

func TestSummaryReportsDeliveredButUnacked(t *testing.T) {
	var b strings.Builder
	writeSummary(&b, summary{
		Err:     errors.New("ack failed"),
		Items:   []outbox.Item{rawItem("k1", "delivered text")},
		Results: []outbox.Result{{Key: "k1", Status: outbox.StatusSent, MessageID: "M1"}},
		AckErr:  errors.New("HTTP 502"),
	})
	got := b.String()
	if !strings.Contains(got, "k1") || !strings.Contains(got, "delivered") || !strings.Contains(got, "HTTP 502") {
		t.Errorf("summary:\n%s", got)
	}
	if strings.Contains(got, "delivered text") {
		t.Errorf("summary includes text of a delivered item:\n%s", got)
	}
}
