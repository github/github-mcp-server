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
type accountFeedState struct {
	T   int64    `json:"t"`
	IDs []string `json:"i,omitempty"`
}

// maxAccountFeedTies bounds the IDs remembered for the newest second.
const maxAccountFeedTies = 50

// fresh reports whether an item has not been consumed.
func (s accountFeedState) fresh(id string, at time.Time) bool {
	unix := at.Unix()
	return unix > s.T || (unix == s.T && !slices.Contains(s.IDs, id))
}

// consume records an item as consumed.
func (s *accountFeedState) consume(id string, at time.Time) {
	switch unix := at.Unix(); {
	case unix > s.T:
		s.T, s.IDs = unix, []string{id}
	case unix == s.T && !slices.Contains(s.IDs, id):
		if len(s.IDs) == maxAccountFeedTies {
			s.IDs = s.IDs[1:]
		}
		s.IDs = append(s.IDs, id)
	}
}

// compareAccountFeedItems orders items oldest first, breaking ties by numeric
// ID.
func compareAccountFeedItems(aAt time.Time, aID string, bAt time.Time, bID string) int {
	if c := aAt.Compare(bAt); c != 0 {
		return c
	}
	if len(aID) != len(bID) {
		return len(aID) - len(bID)
	}
	return strings.Compare(aID, bID)
}

func formatUnix(at time.Time) string { return strconv.FormatInt(at.Unix(), 10) }
