package github

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/shurcooL/githubv4"
)

type discussionNodeID struct{ ID string }

type discussionCommentTimes struct {
	ID                                 string
	CreatedAt, LastEditedAt, DeletedAt githubv4.DateTime
}

func readDiscussionSnapshot(ctx context.Context, c *githubv4.Client, a DiscussionEventArgs, reader string) (*discussionSnapshot, error) {
	vars := map[string]any{"owner": githubv4.String(a.Owner), "repo": githubv4.String(a.Repo)}
	s := &discussionSnapshot{}
	if reader == "list_discussions" {
		var q struct {
			Repository struct {
				ID          string
				Discussions struct {
					Nodes []struct {
						ID        string
						Number    int
						CreatedAt githubv4.DateTime
					}
					PageInfo struct{ HasNextPage bool }
				} `graphql:"discussions(first: 100, orderBy: {field: CREATED_AT, direction: DESC})"`
			} `graphql:"repository(owner: $owner, name: $repo)"`
		}
		if err := c.Query(ctx, &q, vars); err != nil {
			return nil, discussionQueryError(err)
		}
		if q.Repository.ID == "" {
			return nil, events.NotFound("subscription", "repository not found or not accessible")
		}
		for _, d := range q.Repository.Discussions.Nodes {
			s.activity = append(s.activity, discussionActivity{
				data:    DiscussionEventData{DiscussionNumber: d.Number, DiscussionID: d.ID},
				created: d.CreatedAt.Time,
			})
		}
		s.partial = q.Repository.Discussions.PageInfo.HasNextPage
		return s, nil
	}

	vars["number"] = githubv4.Int(a.DiscussionNumber) // #nosec G115 -- validated by the contract
	if reader == "get_discussion_comments" {
		var q struct {
			Repository struct {
				Discussion struct {
					ID       string
					Comments struct {
						Nodes []struct {
							discussionCommentTimes
							Replies struct {
								Nodes    []discussionCommentTimes
								PageInfo struct{ HasPreviousPage bool }
							} `graphql:"replies(last: 100)"`
						}
						PageInfo struct{ HasPreviousPage bool }
					} `graphql:"comments(last: 100)"`
				} `graphql:"discussion(number: $number)"`
			} `graphql:"repository(owner: $owner, name: $repo)"`
		}
		if err := c.Query(ctx, &q, vars); err != nil {
			return nil, discussionQueryError(err)
		}
		d := q.Repository.Discussion
		if d.ID == "" {
			return nil, events.NotFound("subscription", "discussion not found or not accessible")
		}
		add := func(comment discussionCommentTimes) {
			s.activity = append(s.activity, discussionActivity{
				data:    DiscussionEventData{DiscussionNumber: a.DiscussionNumber, DiscussionID: d.ID, CommentID: comment.ID},
				created: comment.CreatedAt.Time, edited: comment.LastEditedAt.Time, deleted: comment.DeletedAt.Time,
			})
		}
		s.partial = d.Comments.PageInfo.HasPreviousPage
		for _, comment := range d.Comments.Nodes {
			add(comment.discussionCommentTimes)
			if comment.Replies.PageInfo.HasPreviousPage {
				var oldest time.Time
				for _, reply := range comment.Replies.Nodes {
					if oldest.IsZero() || reply.CreatedAt.Before(oldest) {
						oldest = reply.CreatedAt.Time
					}
				}
				s.replyWindows = append(s.replyWindows, oldest)
			}
			for _, reply := range comment.Replies.Nodes {
				add(reply)
			}
		}
		return s, nil
	}

	var q struct {
		Repository struct {
			Discussion struct {
				ID                                                string
				Repository, Category, Answer                      discussionNodeID
				Closed, Locked                                    bool
				UpdatedAt, LastEditedAt, AnswerChosenAt, ClosedAt githubv4.DateTime
				Labels                                            struct {
					TotalCount int
					Nodes      []discussionNodeID
				} `graphql:"labels(first: 100)"`
			} `graphql:"discussion(number: $number)"`
		} `graphql:"repository(owner: $owner, name: $repo)"`
	}
	if err := c.Query(ctx, &q, vars); err != nil {
		return nil, discussionQueryError(err)
	}
	d := q.Repository.Discussion
	if d.ID == "" || d.Repository.ID == "" {
		return nil, events.NotFound("subscription", "discussion not found or not accessible")
	}
	s.updated, s.closed, s.answered = d.UpdatedAt.Time, d.ClosedAt.Time, d.AnswerChosenAt.Time
	s.state = discussionState{
		ID: d.ID, Repository: d.Repository.ID, Category: d.Category.ID,
		Answer: d.Answer.ID, Closed: d.Closed, Locked: d.Locked, Edited: d.LastEditedAt.Unix(),
	}
	s.labelsIncomplete = d.Labels.TotalCount > len(d.Labels.Nodes)
	for _, label := range d.Labels.Nodes {
		hash := sha256.Sum256([]byte(label.ID))
		s.state.Labels = append(s.state.Labels, binary.BigEndian.Uint32(hash[:4]))
	}
	return s, nil
}

// A lookup by number can fail after a transfer. Only a readable node with
// the same ID and a different repository ID establishes that it moved.
func pollDiscussionTransfer(ctx context.Context, c *githubv4.Client, a DiscussionEventArgs, req events.PollRequest) (events.PollResult, error) {
	var old discussionState
	if json.Unmarshal(req.State, &old) != nil || old.ID == "" || old.Repository == "" {
		return events.PollResult{}, events.InvalidParams("invalid discussion transfer cursor")
	}
	if !hmac.Equal([]byte(old.Seal), []byte(discussionTransferSeal(a, old))) {
		// Unsealed, only the lookup by number binds the node ID to this
		// subscription, so a discussion that has moved is not found.
		snapshot, err := readDiscussionSnapshot(ctx, c, a, "get_discussion")
		if err != nil {
			return events.PollResult{}, err
		}
		if snapshot.state.ID != old.ID || snapshot.state.Repository != old.Repository {
			return events.PollResult{}, events.InvalidParams("cursor does not match this discussion")
		}
		return snapshot.transition(EventDiscussionTransferred, a, req)
	}
	var q struct {
		Node struct {
			Discussion struct {
				ID         string
				Repository discussionNodeID
				UpdatedAt  githubv4.DateTime
			} `graphql:"... on Discussion"`
		} `graphql:"node(id: $id)"`
	}
	if err := c.Query(ctx, &q, map[string]any{"id": githubv4.ID(old.ID)}); err != nil {
		return events.PollResult{}, discussionQueryError(err)
	}
	d := q.Node.Discussion
	if d.ID != old.ID || d.Repository.ID == "" {
		return events.PollResult{}, events.NotFound("subscription", "discussion not found or not accessible")
	}
	s := discussionSnapshot{state: discussionState{ID: d.ID, Repository: d.Repository.ID}, updated: d.UpdatedAt.Time}
	return s.transition(EventDiscussionTransferred, a, req)
}

// Cursors are client-editable, but a transfer poll reads the discussion by the
// node ID its cursor carries. This process seals that state to the
// subscription; a cursor from another process is re-bound by number.
var discussionTransferKey = func() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return key
}()

func discussionTransferSeal(args DiscussionEventArgs, state discussionState) string {
	state.Seal = ""
	mac := hmac.New(sha256.New, discussionTransferKey)
	_, _ = fmt.Fprintf(mac, "%s/%s#%d\x00", strings.ToLower(args.Owner), strings.ToLower(args.Repo), args.DiscussionNumber)
	_, _ = mac.Write(encodeEventState(state))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

func encodeDiscussionState(name string, args DiscussionEventArgs, state discussionState) json.RawMessage {
	if name == EventDiscussionTransferred {
		state.Seal = discussionTransferSeal(args, state)
	}
	return encodeEventState(state)
}

func discussionQueryError(err error) error {
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "could not resolve to"):
		return events.NotFound("subscription", "discussion or repository not found or not accessible")
	case strings.Contains(message, "rate limit"):
		return events.ResourceExhausted("GitHub GraphQL rate limit exceeded", "github_api_rate_limit", 0)
	case strings.Contains(message, "not accessible"), strings.Contains(message, "forbidden"),
		strings.Contains(message, "401 unauthorized"), strings.Contains(message, "bad credentials"):
		return events.Forbidden("access to discussions was denied")
	default:
		return fmt.Errorf("reading discussions: %w", err)
	}
}
