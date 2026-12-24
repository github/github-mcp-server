package github

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

// Helpers shared by the notification, organization, team, governance and user
// events.

func acctBooleanSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "boolean", Description: description}
}

func acctStringArraySchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "array", Description: description, Items: &jsonschema.Schema{Type: "string"}}
}

func acctEnumSchema(description string, values []string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Description: description, Enum: stringsToAny(values)}
}

func acctDigitsSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Description: description, Pattern: "^[0-9]{1,20}$"}
}

// validateAccountName checks a login, organization or team slug.
func validateAccountName(field, value string, required bool) error {
	if value == "" {
		if required {
			return fmt.Errorf("%s is required", field)
		}
		return nil
	}
	if err := ValidateRepositoryIdentifier(value); err != nil {
		return fmt.Errorf("invalid %s: %w", field, err)
	}
	return nil
}

func validateThreadID(value string) error {
	if value == "" {
		return fmt.Errorf("thread_id is required")
	}
	if len(value) > 20 {
		return fmt.Errorf("thread_id is not a notification thread ID")
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return fmt.Errorf("thread_id is not a notification thread ID")
		}
	}
	return nil
}

// accountFeedState is the position of a feed whose items carry a timestamp but
// no usable order: the newest timestamp consumed, in seconds, and the items
// already consumed within that second, since timestamps are not unique.
//
// Items are consumed oldest first and, within a second, by ascending ID. When
// more of them share the newest second than can be remembered, the lowest IDs
// are forgotten and the highest one forgotten is kept as a watermark: an item
// of that second at or below it counts as consumed.
type accountFeedState struct {
	T   int64    `json:"t"`
	IDs []string `json:"i,omitempty"`
	W   string   `json:"w,omitempty"`
	// S is the since the notifications were last listed from while a backlog
	// was being drained, so that every poll of the drain asks for the same URL.
	S int64 `json:"s,omitempty"`
}

// maxAccountFeedTies bounds the IDs remembered for the newest second.
const maxAccountFeedTies = 50

// valid reports whether a decoded cursor is one this server could have issued.
func (s accountFeedState) valid() bool {
	return s.T >= 0 && s.S >= 0 && s.S <= s.T && len(s.IDs) <= maxAccountFeedTies
}

// fresh reports whether an item has not been consumed.
func (s accountFeedState) fresh(id string, at time.Time) bool {
	unix := at.Unix()
	if unix != s.T {
		return unix > s.T
	}
	return !slices.Contains(s.IDs, id) && (s.W == "" || compareAccountFeedIDs(id, s.W) > 0)
}

// consume records an item as consumed.
func (s *accountFeedState) consume(id string, at time.Time) {
	switch unix := at.Unix(); {
	case unix > s.T:
		s.T, s.IDs, s.W = unix, []string{id}, ""
	case unix == s.T && s.fresh(id, at):
		if len(s.IDs) == maxAccountFeedTies {
			lowest := 0
			for i, tied := range s.IDs {
				if compareAccountFeedIDs(tied, s.IDs[lowest]) < 0 {
					lowest = i
				}
			}
			if s.W == "" || compareAccountFeedIDs(s.IDs[lowest], s.W) > 0 {
				s.W = s.IDs[lowest]
			}
			s.IDs = slices.Delete(s.IDs, lowest, lowest+1)
		}
		s.IDs = append(s.IDs, id)
	}
}

// compareAccountFeedIDs orders IDs numerically.
func compareAccountFeedIDs(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

// compareAccountFeedItems orders items oldest first, breaking ties by numeric
// ID.
func compareAccountFeedItems(aAt time.Time, aID string, bAt time.Time, bID string) int {
	if c := aAt.Compare(bAt); c != 0 {
		return c
	}
	return compareAccountFeedIDs(aID, bID)
}

func formatUnix(at time.Time) string { return strconv.FormatInt(at.Unix(), 10) }
