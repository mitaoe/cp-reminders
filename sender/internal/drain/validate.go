package drain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"cp-reminders/sender/internal/outbox"
	"cp-reminders/sender/internal/reminder"
)

const (
	MaxItems      = 5
	MaxSentPerDay = 8
)

const groupServer = "@g.us"

var (
	ErrInvalidTarget = errors.New("ANNOUNCE_JID must be a group JID like 120363...@g.us")
	ErrDailyLimit    = fmt.Errorf("daily limit of %d messages in 24 hours reached", MaxSentPerDay)
)

func ValidateItems(items []outbox.Item) []error {
	errs := make([]error, len(items))
	if len(items) > MaxItems {
		err := fmt.Errorf("claim returned %d items, more than the limit of %d", len(items), MaxItems)
		for i := range errs {
			errs[i] = err
		}
		return errs
	}
	seen := make(map[string]bool, len(items))
	for i, it := range items {
		errs[i] = validateItem(it, seen[it.Key])
		seen[it.Key] = true
	}
	return errs
}

func validateItem(it outbox.Item, duplicate bool) error {
	switch {
	case it.Key == "":
		return errors.New("empty key")
	case duplicate:
		return errors.New("duplicate key in claim")
	}
	if _, err := time.Parse(time.RFC3339, it.DeadlineUTC); err != nil {
		return errors.New("deadline is not an RFC 3339 time")
	}
	_, err := reminder.Parse(it.Text)
	return err
}

func ValidateTarget(jid string) error {
	user, ok := strings.CutSuffix(jid, groupServer)
	if !ok || user == "" || strings.Trim(user, "0123456789-") != "" {
		return ErrInvalidTarget
	}
	return nil
}
