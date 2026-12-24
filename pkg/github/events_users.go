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

// Event types for who follows a user and whom a user follows. The REST API
// lists both in user ID order with no timestamps, so each is a set event.
const (
	EventUsersFollowerChanged  = "users.follower.changed"
	EventUsersFollowingChanged = "users.following.changed"
)

// Actions reported by users.follower.changed and users.following.changed.
const (
	FollowerGained      = "gained"
	FollowerLost        = "lost"
	FollowingFollowed   = "followed"
	FollowingUnfollowed = "unfollowed"
)

var (
	followerActions  = []string{FollowerGained, FollowerLost}
	followingActions = []string{FollowingFollowed, FollowingUnfollowed}
)

// UsersFollowChangedArgs are the subscription arguments of
// users.follower.changed and users.following.changed: whose followers, or
// whose follows, to watch. Without Username, it is the authenticated user's.
type UsersFollowChangedArgs struct {
	Username string `json:"username,omitempty"`
}

// UsersFollowChangedData is the payload of users.follower.changed and
// users.following.changed. Username is the watched user, unless it is the
// authenticated one. Login is set unless the user was lost or unfollowed.
type UsersFollowChangedData struct {
	Username string `json:"username,omitempty"`
	Action   string `json:"action"`
	UserID   int64  `json:"user_id"`
	Login    string `json:"login,omitempty"`
}

func followContract(name, title, description string, actions []string) *events.Contract {
	return events.MustContract(events.Definition{
		Name:        name,
		Title:       title,
		Description: description,
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"username": stringSchema("Whose to watch; the authenticated user by default"),
		}),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"username": stringSchema("The watched user, unless it is the authenticated user"),
			"action":   acctEnumSchema("What happened", actions),
			"user_id":  integerSchema("ID of the user who followed, was followed or stopped"),
			"login":    stringSchema("Login of that user, unless they are no longer listed"),
		}, "action", "user_id"),
	}, func(a UsersFollowChangedArgs) (UsersFollowChangedArgs, error) {
		return a, validateAccountName("username", a.Username, false)
	})
}

var (
	// UsersFollowerChangedContract is the contract of users.follower.changed.
	UsersFollowerChangedContract = followContract(EventUsersFollowerChanged, "Followers changed",
		"Someone started or stopped following the user. Up to 1000 followers are watched; a user with more is refused.",
		followerActions)

	// UsersFollowingChangedContract is the contract of users.following.changed.
	UsersFollowingChangedContract = followContract(EventUsersFollowingChanged, "Following changed",
		"The user started or stopped following someone. Up to 1000 followed users are watched; a user following more is refused.",
		followingActions)
)

func followPath(username, list string) string {
	if username == "" {
		return "user/" + list
	}
	return fmt.Sprintf("users/%s/%s", accountsSegments(username, list)...)
}

func newFollowSource(list, event string, gained, lost string) setSource[UsersFollowChangedArgs] {
	return setSource[UsersFollowChangedArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args UsersFollowChangedArgs) (setFetched, error) {
			entries, first, _, err := accountsReadSet(ctx, client, followPath(args.Username, list), "the list of "+list, "listing "+list, "user", false,
				func(u *gogithub.User) (string, setEntry, bool) {
					return strconv.FormatInt(u.GetID(), 10), setEntry{Info: u.GetLogin()}, u.GetID() > 0
				})
			if err != nil {
				return setFetched{}, err
			}
			return setFetched{Entries: entries, PollHint: first.PollInterval}, nil
		},
		occur: func(args UsersFollowChangedArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			if c.Kind == setChanged {
				return events.Occurrence{}, false
			}
			userID, _ := parseSetKey(c.Key)
			data := UsersFollowChangedData{Username: args.Username, Action: gained, UserID: userID}
			if c.Kind == setRemoved {
				data.Action = lost
			} else {
				data.Login, _ = c.New.Info.(string)
			}
			return events.Occurrence{
				EventID:   event + ":" + strings.ToLower(args.Username) + ":" + c.Key + ":" + data.Action + ":" + strconv.FormatInt(b.Number, 10),
				Name:      event,
				Timestamp: b.At.UTC(),
				Data:      data,
			}, true
		},
	}
}
