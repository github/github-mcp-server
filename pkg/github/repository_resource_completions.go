package github

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// completionResultLimit is the most values a completion response returns.
const completionResultLimit = 100

// completionPageLimit is the most list pages one branch or tag completion
// reads. A prefix that matches nothing would otherwise read every ref.
const completionPageLimit = 10

// errTooManyRefPages is returned when a branch or tag completion reaches
// completionPageLimit with refs left unread, rather than a list that may be
// missing matches.
var errTooManyRefPages = fmt.Errorf("read %d pages of refs without finishing; type a longer prefix", completionPageLimit)

// CompleteHandler defines function signature for completion handlers
type CompleteHandler func(ctx context.Context, client *github.Client, resolved map[string]string, argValue string) ([]string, error)

// RepositoryResourceArgumentResolvers is a map of argument names to their completion handlers
var RepositoryResourceArgumentResolvers = map[string]CompleteHandler{
	"owner":    completeOwner,
	"repo":     completeRepo,
	"branch":   completeBranch,
	"sha":      completeSHA,
	"tag":      completeTag,
	"prNumber": completePRNumber,
	"path":     completePath,
}

// RepositoryResourceCompletionHandler returns a CompletionHandlerFunc for repository resource completions.
func RepositoryResourceCompletionHandler(getClient GetClientFn) func(ctx context.Context, req *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
	return func(ctx context.Context, req *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
		if req.Params.Ref.Type != "ref/resource" {
			return &mcp.CompleteResult{
				Completion: mcp.CompletionResultDetails{Values: []string{}},
			}, nil
		}

		argName := req.Params.Argument.Name
		argValue := req.Params.Argument.Value
		var resolved map[string]string
		if req.Params.Context != nil && req.Params.Context.Arguments != nil {
			resolved = req.Params.Context.Arguments
		} else {
			resolved = map[string]string{}
		}

		client, err := getClient(ctx)
		if err != nil {
			return nil, err
		}

		// Argument resolver functions
		resolvers := RepositoryResourceArgumentResolvers

		resolver, ok := resolvers[argName]
		if !ok {
			return nil, errors.New("no resolver for argument: " + argName)
		}

		values, err := resolver(ctx, client, resolved, argValue)
		if err != nil {
			return nil, err
		}
		if values == nil {
			values = []string{}
		}
		// A resolver may stop reading once it has more than the limit, so the
		// full count is unknown when values are cut. Leave Total unset then.
		total, hasMore := len(values), false
		if len(values) > completionResultLimit {
			values = values[:completionResultLimit]
			total, hasMore = 0, true
		}

		return &mcp.CompleteResult{
			Completion: mcp.CompletionResultDetails{
				Values:  values,
				Total:   total,
				HasMore: hasMore,
			},
		}, nil
	}
}

// --- Per-argument resolver functions ---

func completeOwner(ctx context.Context, client *github.Client, _ map[string]string, argValue string) ([]string, error) {
	var values []string
	user, _, err := client.Users.Get(ctx, "")
	if err == nil && user.GetLogin() != "" {
		values = append(values, user.GetLogin())
	}

	orgs, _, err := client.Organizations.List(ctx, "", &github.ListOptions{PerPage: 100})
	if err != nil {
		return nil, err
	}
	for _, org := range orgs {
		values = append(values, org.GetLogin())
	}

	// filter values based on argValue and replace values slice
	if argValue != "" {
		var filteredValues []string
		for _, value := range values {
			if strings.Contains(value, argValue) {
				filteredValues = append(filteredValues, value)
			}
		}
		values = filteredValues
	}
	if len(values) > 100 {
		values = values[:100]
		return values, nil // Limit to 100 results
	}
	// Else also do a client.Search.Users()
	if argValue == "" {
		return values, nil // No need to search if no argValue
	}
	users, _, err := client.Search.Users(ctx, argValue, &github.SearchOptions{PerPage: 100 - len(values)})
	if err != nil || users == nil {
		return nil, err
	}
	for _, user := range users.Users {
		values = append(values, user.GetLogin())
	}

	if len(values) > 100 {
		values = values[:100]
	}
	return values, nil
}

func completeRepo(ctx context.Context, client *github.Client, resolved map[string]string, argValue string) ([]string, error) {
	var values []string
	owner := resolved["owner"]
	if owner == "" {
		return values, errors.New("owner not specified")
	}

	query := fmt.Sprintf("org:%s", owner)

	if argValue != "" {
		query = fmt.Sprintf("%s %s", query, argValue)
	}
	repos, _, err := client.Search.Repositories(ctx, query, &github.SearchOptions{PerPage: 100})
	if err != nil || repos == nil {
		return values, errors.New("failed to get repositories")
	}
	// filter repos based on argValue
	for _, repo := range repos.Repositories {
		name := repo.GetName()
		if argValue == "" || strings.HasPrefix(name, argValue) {
			values = append(values, name)
		}
	}

	return values, nil
}

func completeBranch(ctx context.Context, client *github.Client, resolved map[string]string, argValue string) ([]string, error) {
	var values []string
	owner := resolved["owner"]
	repo := resolved["repo"]
	if owner == "" || repo == "" {
		return values, errors.New("owner or repo not specified")
	}
	opts := &github.BranchListOptions{PerPage: 100}
	for page := 1; ; page++ {
		branches, resp, err := client.Repositories.ListBranches(ctx, owner, repo, opts)
		if err != nil {
			return nil, err
		}
		for _, branch := range branches {
			if argValue == "" || strings.HasPrefix(branch.GetName(), argValue) {
				values = append(values, branch.GetName())
			}
		}
		// One value past the limit is enough for the handler to report hasMore.
		if len(values) > completionResultLimit || resp.NextPage == 0 {
			break
		}
		if page >= completionPageLimit {
			return nil, errTooManyRefPages
		}
		opts.Page = resp.NextPage
	}
	return values, nil
}

func completeSHA(ctx context.Context, client *github.Client, resolved map[string]string, argValue string) ([]string, error) {
	var values []string
	owner := resolved["owner"]
	repo := resolved["repo"]
	if owner == "" || repo == "" {
		return values, errors.New("owner or repo not specified")
	}
	commits, _, _ := client.Repositories.ListCommits(ctx, owner, repo, nil)

	for _, commit := range commits {
		sha := commit.GetSHA()
		if argValue == "" || strings.HasPrefix(sha, argValue) {
			values = append(values, sha)
		}
	}
	if len(values) > 100 {
		values = values[:100]
	}
	return values, nil
}

func completeTag(ctx context.Context, client *github.Client, resolved map[string]string, argValue string) ([]string, error) {
	owner := resolved["owner"]
	repo := resolved["repo"]
	if owner == "" || repo == "" {
		return nil, errors.New("owner or repo not specified")
	}
	opts := &github.ListOptions{PerPage: 100}
	var values []string
	for page := 1; ; page++ {
		tags, resp, err := client.Repositories.ListTags(ctx, owner, repo, opts)
		if err != nil {
			return nil, err
		}
		for _, tag := range tags {
			if argValue == "" || strings.Contains(tag.GetName(), argValue) {
				values = append(values, tag.GetName())
			}
		}
		if len(values) > completionResultLimit || resp.NextPage == 0 {
			break
		}
		if page >= completionPageLimit {
			return nil, errTooManyRefPages
		}
		opts.Page = resp.NextPage
	}
	return values, nil
}

func completePRNumber(ctx context.Context, client *github.Client, resolved map[string]string, argValue string) ([]string, error) {
	var values []string
	owner := resolved["owner"]
	repo := resolved["repo"]
	if owner == "" || repo == "" {
		return values, errors.New("owner or repo not specified")
	}

	prs, _, err := client.Search.Issues(ctx, fmt.Sprintf("repo:%s/%s is:open is:pr", owner, repo), &github.SearchOptions{PerPage: 100})
	if err != nil {
		return values, err
	}
	for _, pr := range prs.Issues {
		num := fmt.Sprintf("%d", pr.GetNumber())
		if argValue == "" || strings.HasPrefix(num, argValue) {
			values = append(values, num)
		}
	}
	if len(values) > 100 {
		values = values[:100]
	}
	return values, nil
}

func completePath(ctx context.Context, client *github.Client, resolved map[string]string, argValue string) ([]string, error) {
	owner := resolved["owner"]
	repo := resolved["repo"]
	if owner == "" || repo == "" {
		return nil, errors.New("owner or repo not specified")
	}
	refVal := resolved["branch"]
	if refVal == "" {
		refVal = resolved["sha"]
	}
	if refVal == "" {
		refVal = resolved["tag"]
	}
	if refVal == "" && resolved["prNumber"] != "" {
		if _, err := strconv.Atoi(resolved["prNumber"]); err != nil {
			return nil, fmt.Errorf("invalid pull request number: %w", err)
		}
		refVal = "refs/pull/" + resolved["prNumber"] + "/head"
	}
	if refVal == "" {
		refVal = "HEAD"
	}

	// Determine the prefix to complete (directory path or file path)
	prefix := argValue
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		lastSlash := strings.LastIndex(prefix, "/")
		if lastSlash >= 0 {
			prefix = prefix[:lastSlash+1]
		} else {
			prefix = ""
		}
	}

	// Get the tree for the ref (recursive)
	tree, _, err := client.Git.GetTree(ctx, owner, repo, refVal, true)
	if err != nil || tree == nil {
		return nil, errors.New("failed to get file tree")
	}

	// Collect immediate children of the prefix (files and directories, no duplicates)
	dirs := map[string]struct{}{}
	files := map[string]struct{}{}
	prefixLen := len(prefix)
	for _, entry := range tree.Entries {
		if !strings.HasPrefix(entry.GetPath(), prefix) {
			continue
		}
		rel := entry.GetPath()[prefixLen:]
		if rel == "" {
			continue
		}
		// Only immediate children
		slashIdx := strings.Index(rel, "/")
		if slashIdx >= 0 {
			// Directory: only add the directory name (with trailing slash), prefixed with full path
			dirName := prefix + rel[:slashIdx+1]
			dirs[dirName] = struct{}{}
		} else if entry.GetType() == "blob" {
			// File: add as-is, prefixed with full path
			fileName := prefix + rel
			files[fileName] = struct{}{}
		}
	}

	// Optionally filter by argValue (if user is typing after last slash)
	var filter string
	if argValue != "" {
		if _, after, ok := strings.CutLast(argValue, "/"); ok {
			filter = after
		} else {
			filter = argValue
		}
	}

	var values []string
	// Add directories first, then files, both filtered
	for dir := range dirs {
		// Only filter on the last segment after the last slash
		if filter == "" {
			values = append(values, dir)
		} else {
			last := dir
			if idx := strings.LastIndex(strings.TrimRight(dir, "/"), "/"); idx >= 0 {
				last = dir[idx+1:]
			}
			if strings.HasPrefix(last, filter) {
				values = append(values, dir)
			}
		}
	}
	for file := range files {
		if filter == "" {
			values = append(values, file)
		} else {
			last := file
			if _, after, ok := strings.CutLast(file, "/"); ok {
				last = after
			}
			if strings.HasPrefix(last, filter) {
				values = append(values, file)
			}
		}
	}

	if len(values) > 100 {
		values = values[:100]
	}
	return values, nil
}
