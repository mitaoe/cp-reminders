package drain

import (
	"strings"
	"testing"

	"cp-reminders/sender/internal/outbox"
	"cp-reminders/sender/internal/reminder"
)

func reminderFor(name string) reminder.Reminder {
	return reminder.Reminder{
		Platform: "Codeforces",
		Name:     name,
		Timing:   "8:05 PM",
		Duration: "2:15 hours",
		Link:     "https://codeforces.com/contests/1",
	}
}

func item(key, name string) outbox.Item {
	return rawItem(key, reminderFor(name).String())
}

func rawItem(key, text string) outbox.Item {
	return outbox.Item{Key: key, Text: text, StartUTC: "2026-11-07T14:35:00Z", DeadlineUTC: "2026-11-07T14:25:00Z"}
}

func withDeadline(it outbox.Item, deadline string) outbox.Item {
	it.DeadlineUTC = deadline
	return it
}

func contestName(text string) string {
	if r, err := reminder.Parse(text); err == nil {
		return r.Name
	}
	return text
}

func TestValidateItems(t *testing.T) {
	tests := []struct {
		name    string
		items   []outbox.Item
		invalid []bool
	}{
		{"ok", []outbox.Item{item("a", "hi"), item("b", "there")}, []bool{false, false}},
		{"empty text", []outbox.Item{rawItem("a", "")}, []bool{true}},
		{"not a reminder", []outbox.Item{item("a", "ok"), rawItem("b", "join evil.com")}, []bool{false, true}},
		{"empty key", []outbox.Item{item("", "hi")}, []bool{true}},
		{"duplicate key", []outbox.Item{item("a", "hi"), item("a", "again")}, []bool{false, true}},
		{"deadline with milliseconds", []outbox.Item{withDeadline(item("a", "hi"), "2026-11-07T14:25:00.000Z")}, []bool{false}},
		{"empty deadline", []outbox.Item{withDeadline(item("a", "hi"), "")}, []bool{true}},
		{"deadline without a zone", []outbox.Item{withDeadline(item("a", "hi"), "2026-11-07T14:25:00")}, []bool{true}},
		{"deadline that is not a time", []outbox.Item{item("a", "ok"), withDeadline(item("b", "hi"), "soon")}, []bool{false, true}},
		{"too many items", []outbox.Item{item("1", "x"), item("2", "x"), item("3", "x"), item("4", "x"), item("5", "x"), item("6", "x")}, []bool{true, true, true, true, true, true}},
		{"max items ok", []outbox.Item{item("1", "x"), item("2", "x"), item("3", "x"), item("4", "x"), item("5", "x")}, []bool{false, false, false, false, false}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidateItems(tt.items)
			if len(errs) != len(tt.items) {
				t.Fatalf("got %d results for %d items", len(errs), len(tt.items))
			}
			for i, err := range errs {
				if (err != nil) != tt.invalid[i] {
					t.Errorf("item %d: err=%v, want invalid=%v", i, err, tt.invalid[i])
				}
			}
		})
	}
}

func TestValidateItemsRefusesAnUnparsableDeadlineWithAFixedMessage(t *testing.T) {
	const raw = "tomorrow-morning-12345"
	errs := ValidateItems([]outbox.Item{withDeadline(item("a", "hi"), raw)})
	if errs[0] == nil || errs[0].Error() != "deadline is not an RFC 3339 time" {
		t.Fatalf("got %v, want the fixed message", errs[0])
	}
	if strings.Contains(errs[0].Error(), raw) {
		t.Errorf("error echoes the deadline: %v", errs[0])
	}
}

func TestValidateTarget(t *testing.T) {
	for _, tc := range []struct {
		jid string
		ok  bool
	}{
		{"120363012345678901@g.us", true},
		{"", false},
		{"  ", false},
		{"919999999999@s.whatsapp.net", false},
		{"120363012345678901@g.us ", false},
		{"@g.us", false},
		{"120363012345678901@newsletter", false},
	} {
		if err := ValidateTarget(tc.jid); (err == nil) != tc.ok {
			t.Errorf("ValidateTarget(%q) = %v, want ok=%v", tc.jid, err, tc.ok)
		}
	}
}
