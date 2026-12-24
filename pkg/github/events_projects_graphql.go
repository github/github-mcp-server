package github

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/shurcooL/githubv4"
)

const (
	// projectItemsPageSize is the page size of a walk of a project's items,
	// the most GraphQL allows.
	projectItemsPageSize = 100
	// projectItemDetailsBatch is the most items read by ID in one request.
	projectItemDetailsBatch = 100
	// projectStatusUpdateWindow is how many of a project's newest status
	// updates are compared on each poll.
	projectStatusUpdateWindow = 10
)

// projectProbe is the cheap, constant-cost read made on every poll that is not
// answered from what an earlier poll read.
type projectProbe struct {
	NodeID            string
	ID                uint64
	CreatedAt         time.Time
	UpdatedAt         time.Time
	Closed            bool
	ClosedAt          time.Time
	Title             string
	ShortDescription  string
	Public            bool
	Template          bool
	ItemCount         int
	StatusUpdateCount int
	// StatusUpdates are the newest status updates, newest first.
	StatusUpdates []projectStatusUpdate
}

type projectStatusUpdate struct {
	NodeID    string
	Status    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// projectItemInfo is what a walk of a project's items reads of each item.
type projectItemInfo struct {
	NodeID    string
	ID        uint64
	Type      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// projectItemsPage is one page of a walk, in the order of the project.
type projectItemsPage struct {
	Items []projectItemInfo
	// Next is the cursor of the next page, empty after the last.
	Next string
	// Readme is the project's readme, read with the first page only.
	Readme string
}

// projectFieldValue is a value set on an item, with no content: whether and
// when it was written is all the events report.
type projectFieldValue struct {
	ValueID   int64
	FieldID   uint64
	UpdatedAt time.Time
	IsStatus  bool
}

// projectItemDetail is an item read by ID.
type projectItemDetail struct {
	projectItemInfo
	Archived bool
	Values   map[uint64]projectFieldValue
}

// projectsReader is the part of the GitHub API the Projects v2 pollers read.
// The GraphQL implementation is the OSS one; the interface keeps the diffing
// independent of how the data is fetched.
type projectsReader interface {
	// probe reads the project, or returns nil when it is not found or not
	// readable. An owner that does not exist is errProjectsOwnerNotFound.
	probe(ctx context.Context, owner string, number int) (*projectProbe, error)
	// walk reads one page of the project's non-archived items.
	walk(ctx context.Context, owner string, number int, after string) (projectItemsPage, error)
	// items reads items by node ID. An item that no longer exists is absent
	// from the result.
	items(ctx context.Context, ids []string) (map[string]projectItemDetail, error)
}

var errProjectsOwnerNotFound = errors.New("owner not found")

// gqlProjectsReader reads projects with the caller's GraphQL client.
type gqlProjectsReader struct {
	client *githubv4.Client
}

func (r gqlProjectsReader) graphQLClient() *githubv4.Client { return r.client }

type projectFieldValueNode struct {
	Common struct {
		DatabaseID int64 `graphql:"databaseId"`
		UpdatedAt  githubv4.DateTime
		Field      struct {
			Common struct {
				DatabaseID int64 `graphql:"databaseId"`
				Name       string
				DataType   string
			} `graphql:"... on ProjectV2FieldCommon"`
		}
	} `graphql:"... on ProjectV2ItemFieldValueCommon"`
}

type projectItemNode struct {
	ID             string
	FullDatabaseID string `graphql:"fullDatabaseId"`
	Type           string
	CreatedAt      githubv4.DateTime
	UpdatedAt      githubv4.DateTime
}

func (n projectItemNode) info() (projectItemInfo, bool) {
	id, err := strconv.ParseUint(n.FullDatabaseID, 10, 64)
	if err != nil || id == 0 || n.ID == "" {
		return projectItemInfo{}, false
	}
	return projectItemInfo{NodeID: n.ID, ID: id, Type: n.Type, CreatedAt: n.CreatedAt.Time, UpdatedAt: n.UpdatedAt.Time}, true
}

func (r gqlProjectsReader) probe(ctx context.Context, owner string, number int) (*projectProbe, error) {
	var query struct {
		RepositoryOwner *struct {
			ProjectOwner struct {
				Project struct {
					ID               string
					FullDatabaseID   string `graphql:"fullDatabaseId"`
					CreatedAt        githubv4.DateTime
					UpdatedAt        githubv4.DateTime
					Closed           bool
					ClosedAt         *githubv4.DateTime
					Title            string
					ShortDescription *string
					Public           bool
					Template         bool
					Items            struct {
						TotalCount int
					} `graphql:"items(first: 1)"`
					StatusUpdates struct {
						TotalCount int
						Nodes      []struct {
							ID        string
							Status    string
							CreatedAt githubv4.DateTime
							UpdatedAt githubv4.DateTime
						}
					} `graphql:"statusUpdates(first: 10, orderBy: {field: CREATED_AT, direction: DESC})"`
				} `graphql:"projectV2(number: $number)"`
			} `graphql:"... on ProjectV2Owner"`
		} `graphql:"repositoryOwner(login: $owner)"`
	}
	err := r.client.Query(ctx, &query, map[string]any{"owner": githubv4.String(owner), "number": githubv4.Int(number)}) //nolint:gosec // The contract bounds the project number to the GraphQL Int range
	if err != nil && !isProjectNotFoundError(err) {
		return nil, err
	}
	if query.RepositoryOwner == nil {
		return nil, errProjectsOwnerNotFound
	}
	p := query.RepositoryOwner.ProjectOwner.Project
	id, parseErr := strconv.ParseUint(p.FullDatabaseID, 10, 64)
	if p.ID == "" || parseErr != nil || id == 0 {
		return nil, nil
	}
	probe := &projectProbe{
		NodeID:            p.ID,
		ID:                id,
		CreatedAt:         p.CreatedAt.Time,
		UpdatedAt:         p.UpdatedAt.Time,
		Closed:            p.Closed,
		Title:             p.Title,
		Public:            p.Public,
		Template:          p.Template,
		ItemCount:         p.Items.TotalCount,
		StatusUpdateCount: p.StatusUpdates.TotalCount,
	}
	if p.ClosedAt != nil {
		probe.ClosedAt = p.ClosedAt.Time
	}
	if p.ShortDescription != nil {
		probe.ShortDescription = *p.ShortDescription
	}
	for _, n := range p.StatusUpdates.Nodes {
		if n.ID != "" {
			probe.StatusUpdates = append(probe.StatusUpdates, projectStatusUpdate{NodeID: n.ID, Status: n.Status, CreatedAt: n.CreatedAt.Time, UpdatedAt: n.UpdatedAt.Time})
		}
	}
	return probe, nil
}

func (r gqlProjectsReader) walk(ctx context.Context, owner string, number int, after string) (projectItemsPage, error) {
	cursor := (*githubv4.String)(nil)
	if after != "" {
		c := githubv4.String(after)
		cursor = &c
	}
	vars := map[string]any{"owner": githubv4.String(owner), "number": githubv4.Int(number), "after": cursor} //nolint:gosec // The contract bounds the project number to the GraphQL Int range

	type pageInfo struct {
		HasNextPage bool
		EndCursor   string
	}
	var page projectItemsPage
	var nodes []projectItemNode
	var info pageInfo

	// The readme is read once, with the first page, so that it is not repeated
	// on every page.
	if after == "" {
		var query struct {
			RepositoryOwner *struct {
				ProjectOwner struct {
					Project struct {
						Readme *string
						Items  struct {
							PageInfo pageInfo
							Nodes    []projectItemNode
						} `graphql:"items(first: 100, after: $after)"`
					} `graphql:"projectV2(number: $number)"`
				} `graphql:"... on ProjectV2Owner"`
			} `graphql:"repositoryOwner(login: $owner)"`
		}
		if err := r.client.Query(ctx, &query, vars); err != nil {
			return page, err
		}
		if query.RepositoryOwner == nil {
			return page, errProjectsOwnerNotFound
		}
		project := query.RepositoryOwner.ProjectOwner.Project
		nodes, info = project.Items.Nodes, project.Items.PageInfo
		if project.Readme != nil {
			page.Readme = *project.Readme
		}
	} else {
		var query struct {
			RepositoryOwner *struct {
				ProjectOwner struct {
					Project struct {
						Items struct {
							PageInfo pageInfo
							Nodes    []projectItemNode
						} `graphql:"items(first: 100, after: $after)"`
					} `graphql:"projectV2(number: $number)"`
				} `graphql:"... on ProjectV2Owner"`
			} `graphql:"repositoryOwner(login: $owner)"`
		}
		if err := r.client.Query(ctx, &query, vars); err != nil {
			return page, err
		}
		if query.RepositoryOwner == nil {
			return page, errProjectsOwnerNotFound
		}
		project := query.RepositoryOwner.ProjectOwner.Project
		nodes, info = project.Items.Nodes, project.Items.PageInfo
	}

	for _, n := range nodes {
		if item, ok := n.info(); ok {
			page.Items = append(page.Items, item)
		}
	}
	if info.HasNextPage {
		page.Next = info.EndCursor
	}
	return page, nil
}

func (r gqlProjectsReader) items(ctx context.Context, ids []string) (map[string]projectItemDetail, error) {
	out := make(map[string]projectItemDetail, len(ids))
	for start := 0; start < len(ids); start += projectItemDetailsBatch {
		batch := ids[start:min(start+projectItemDetailsBatch, len(ids))]
		variables := make([]githubv4.ID, len(batch))
		for i, id := range batch {
			variables[i] = githubv4.ID(id)
		}
		var query struct {
			Nodes []struct {
				Item struct {
					projectItemNode
					IsArchived  bool
					FieldValues struct {
						Nodes []projectFieldValueNode
					} `graphql:"fieldValues(first: 50)"`
				} `graphql:"... on ProjectV2Item"`
			} `graphql:"nodes(ids: $ids)"`
		}
		// A deleted item reads as null with a NOT_FOUND error, which is the
		// answer rather than a failure.
		if err := r.client.Query(ctx, &query, map[string]any{"ids": variables}); err != nil && !isNodeNotFoundError(err) {
			return nil, err
		}
		for _, n := range query.Nodes {
			info, ok := n.Item.info()
			if !ok {
				continue
			}
			detail := projectItemDetail{projectItemInfo: info, Archived: n.Item.IsArchived, Values: map[uint64]projectFieldValue{}}
			for _, v := range n.Item.FieldValues.Nodes {
				if value, ok := v.value(); ok {
					detail.Values[value.FieldID] = value
				}
			}
			out[info.NodeID] = detail
		}
	}
	return out, nil
}

// value returns the value a field value node reports, for fields whose values
// are written in the project. Values derived from the item's content, such as
// labels or milestone, are not part of the interface the query selects, and
// the title is the content's own, so neither is reported.
func (n projectFieldValueNode) value() (projectFieldValue, bool) {
	field := n.Common.Field.Common
	if n.Common.DatabaseID == 0 || field.DatabaseID <= 0 || field.DataType == "TITLE" {
		return projectFieldValue{}, false
	}
	return projectFieldValue{
		ValueID:   n.Common.DatabaseID,
		FieldID:   uint64(field.DatabaseID),
		UpdatedAt: n.Common.UpdatedAt.Time,
		IsStatus:  field.DataType == "SINGLE_SELECT" && field.Name == "Status",
	}, true
}

func isProjectNotFoundError(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), "Could not resolve to a ProjectV2")
}

func isNodeNotFoundError(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), "Could not resolve to a node with the global id")
}

// projectsAPIError translates a failed GraphQL read into the extension's
// errors, as eventsAPIError does for REST. The GraphQL client reports only the
// message of the first error, so the classes are told apart by it.
func projectsAPIError(operation string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return err
	}
	message := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, errProjectsOwnerNotFound), isProjectNotFoundError(err):
		return events.NotFound("subscription", "project not found or not accessible")
	case strings.Contains(message, "rate limit"):
		return events.ResourceExhausted("GitHub API rate limit exceeded", "github_api_rate_limit", 0)
	case strings.Contains(message, "status code: 401"), strings.Contains(message, "status code: 403"),
		strings.Contains(message, "required scopes"), strings.Contains(message, "resource not accessible"),
		strings.Contains(message, "bad credentials"):
		return events.Forbidden("access to the project was denied")
	}
	return fmt.Errorf("%s: %w", operation, err)
}
