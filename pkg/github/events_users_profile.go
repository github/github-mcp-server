package github

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
)

// EventUsersProfileChanged is the event type for changes to a user's profile.
const EventUsersProfileChanged = "users.profile.changed"

// UsersProfileChangedArgs are the subscription arguments of
// users.profile.changed: whose profile to watch. Without Username, it is the
// authenticated user's.
type UsersProfileChangedArgs struct {
	Username string `json:"username,omitempty"`
}

// UsersProfileChangedData is the payload of users.profile.changed. It names
// the field that changed and never its value, which is free text; read the
// profile with get_me, or the user with search_users, for that.
type UsersProfileChangedData struct {
	Username string `json:"username,omitempty"`
	UserID   int64  `json:"user_id"`
	Field    string `json:"field"`
}

// profileFields are the fields of a profile that are watched. Two exist only
// on the authenticated user's own profile.
var profileFields = []string{
	"login", "name", "company", "blog", "location", "email", "hireable", "bio",
	"twitter_username", "two_factor_authentication", "plan",
}

// UsersProfileChangedContract is the contract of users.profile.changed.
var UsersProfileChangedContract = events.MustContract(events.Definition{
	Name:        EventUsersProfileChanged,
	Title:       "Profile changed",
	Description: "A field of a user's profile changed: login, name, company, blog, location, public email, hireable, bio or X/Twitter username, and, for the authenticated user, two_factor_authentication or plan. Each changed field is its own occurrence and carries no value. A user who is renamed or deleted can no longer be found by login and is reported as not found.",
	InputSchema: objectSchema(map[string]*jsonschema.Schema{
		"username": stringSchema("Whose profile to watch; the authenticated user by default"),
	}),
	PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
		"username": stringSchema("The watched user, unless it is the authenticated user"),
		"user_id":  integerSchema("ID of the user"),
		"field":    acctEnumSchema("The profile field that changed", profileFields),
	}, "user_id", "field"),
}, func(a UsersProfileChangedArgs) (UsersProfileChangedArgs, error) {
	return a, validateAccountName("username", a.Username, false)
})

// profileValue returns the part of a decoded user that a field watches.
func profileValue(user map[string]any, field string) any {
	if field == "plan" {
		plan, _ := user["plan"].(map[string]any)
		return plan["name"]
	}
	return user[field]
}

func newProfileSource() setSource[UsersProfileChangedArgs] {
	return setSource[UsersProfileChangedArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args UsersProfileChangedArgs) (setFetched, error) {
			path := "user"
			if args.Username != "" {
				path = fmt.Sprintf("users/%s", accountsSegments(args.Username)...)
			}
			var user map[string]any
			page, _, err := accountsFetch(ctx, client, path, &user, "reading the profile", "user", false)
			if err != nil {
				return setFetched{}, err
			}
			userID, _ := user["id"].(float64)
			entries := make(map[string]setEntry, len(profileFields))
			for _, field := range profileFields {
				if _, present := user[field]; !present {
					continue
				}
				entries[field] = setEntry{Version: fingerprint24(canonicalJSON(profileValue(user, field))), Info: int64(userID)}
			}
			return setFetched{Entries: entries, PollHint: page.PollInterval}, nil
		},
		occur: func(args UsersProfileChangedArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			userID, _ := c.New.Info.(int64)
			return events.Occurrence{
				EventID:   "profile:" + strings.ToLower(args.Username) + ":" + c.Key + ":" + strconv.FormatInt(b.Number, 10),
				Name:      EventUsersProfileChanged,
				Timestamp: b.At.UTC(),
				Data:      UsersProfileChangedData{Username: args.Username, UserID: userID, Field: c.Key},
			}, c.Kind != setRemoved
		},
	}
}
