package githubclient

import (
	"context"
	"time"
)

// historyNodes is a GraphQL connection in the bounded history query.
type historyNodes[T any] struct {
	Nodes []T
}

// HistoryCommit is a commit and the first parent's checks at the time of the read.
type HistoryCommit struct {
	OID                    string
	CommittedDate          time.Time
	StatusCheckRollup      struct{ State string }
	Parents                historyNodes[HistoryParent]
	AssociatedPullRequests historyNodes[struct {
		Number                  int
		URL                     string
		MergedAt                time.Time
		ClosingIssuesReferences historyNodes[struct{ URL string }]
	}]
}

// HistoryParent is a commit's first parent and its checks at the time of the read.
type HistoryParent struct {
	OID               string
	StatusCheckRollup struct {
		State    string
		Contexts struct {
			PageInfo struct{ HasNextPage bool }
			Nodes    []struct {
				Status      string
				State       string
				CompletedAt time.Time
				CreatedAt   time.Time
			}
		}
	}
}

// A named start gets its own 30-commit page. The smaller default-branch
// page establishes membership without trusting an arbitrary Git object.
const mainHistoryQuery = `query($owner: String!, $repo: String!, $through: String!, $named: Boolean!) {
  repository(owner: $owner, name: $repo) {
    defaultBranchRef {
      target { ... on Commit {
        history(first: 30) { nodes {
          oid parents(first: 1) { nodes { oid } }
          ...HistoryEntry @skip(if: $named)
        } }
      } }
    }
    start: object(expression: $through) @include(if: $named) { ... on Commit {
      history(first: 30) { nodes { ...HistoryEntry } }
    } }
  }
}
fragment HistoryEntry on Commit {
  oid committedDate statusCheckRollup { state }
  associatedPullRequests(first: 1) { nodes {
    number url mergedAt closingIssuesReferences(first: 1) { nodes { url } }
  } }
  parents(first: 1) { nodes {
    oid statusCheckRollup { state contexts(first: 100) {
      pageInfo { hasNextPage }
      nodes {
        ... on CheckRun { status conclusion completedAt }
        ... on StatusContext { state createdAt }
      }
    } }
  } }
}`

// MainHistory reads one first-parent window from through, or the default
// branch head when empty. No rows means the start is outside the default
// branch window or there is no default branch.
func (c *Client) MainHistory(ctx context.Context, owner, repo, through string) ([]HistoryCommit, error) {
	type target struct{ History historyNodes[HistoryCommit] }
	var data struct {
		Repository struct {
			DefaultBranchRef struct{ Target target }
			Start            target
		}
	}
	variables := map[string]any{graphQLOwner: owner, "repo": repo, "through": through, "named": through != ""}
	if err := c.graphQL(ctx, "mainHistory", mainHistoryQuery, variables, &data); err != nil {
		return nil, err
	}
	branch := firstParentHistory(data.Repository.DefaultBranchRef.Target.History.Nodes)
	if through == "" {
		return branch, nil
	}
	start := data.Repository.Start.History.Nodes
	if len(start) > 0 {
		for _, commit := range branch {
			if commit.OID == start[0].OID {
				return firstParentHistory(start), nil
			}
		}
	}
	return nil, nil
}

// GitHub orders history like git log, which can interleave side branches.
// Stop at the page edge if the next first parent was outside this read.
func firstParentHistory(nodes []HistoryCommit) []HistoryCommit {
	if len(nodes) == 0 {
		return nil
	}
	byOID := make(map[string]HistoryCommit, len(nodes))
	for _, node := range nodes {
		byOID[node.OID] = node
	}
	var commits []HistoryCommit
	for node, ok := nodes[0], true; ok; node, ok = byOID[node.Parents.Nodes[0].OID] {
		commits = append(commits, node)
		if len(node.Parents.Nodes) == 0 {
			break
		}
	}
	return commits
}
