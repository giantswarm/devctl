package githubclient

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/giantswarm/microerror"
	"github.com/google/go-github/v93/github"
)

// pullRequestsAll lists pull requests whatever their state.
const pullRequestsAll = "all"

// graphQLOwner is the variable a query names its account in.
const graphQLOwner = "owner"

// NewestPullRequestForBranch returns the newest pull request whose head is
// owner's branch, whatever its state, so a merged or closed one is still
// found; nil when the branch has none.
func (c *Client) NewestPullRequestForBranch(ctx context.Context, owner, repo, branch string) (*github.PullRequest, error) {
	pulls, _, err := c.ghClient.PullRequests.List(ctx, owner, repo, &github.PullRequestListOptions{
		State:       pullRequestsAll,
		Head:        owner + ":" + branch,
		Sort:        "created",
		Direction:   "desc",
		ListOptions: github.ListOptions{PerPage: 1},
	})
	if err != nil {
		return nil, microerror.Mask(err)
	}
	if len(pulls) == 0 {
		return nil, nil
	}
	return pulls[0], nil
}

// BranchHead returns the commit at the head of branch and its committer
// date. A branch GitHub does not know is notFoundError.
func (c *Client) BranchHead(ctx context.Context, owner, repo, branch string) (string, time.Time, error) {
	b, _, err := c.ghClient.Repositories.GetBranch(ctx, owner, repo, branch, 1)
	if isGithub404(err) {
		return "", time.Time{}, microerror.Maskf(notFoundError, "branch %s of %s/%s", branch, owner, repo)
	}
	if err != nil {
		return "", time.Time{}, microerror.Mask(err)
	}
	commit := b.GetCommit()
	return commit.GetSHA(), commit.GetCommit().GetCommitter().GetDate().Time, nil
}

// MainRollup is GitHub's check rollup of the head of one repository's
// default branch.
type MainRollup struct {
	// Repository is owner/repo.
	Repository string
	// Branch is the default branch; empty for an empty repository.
	Branch string
	// SHA is the branch's head commit.
	SHA string
	// CommittedAt is the head commit's committer date.
	CommittedAt time.Time
	// State is the rollup's state: SUCCESS, FAILURE, ERROR, PENDING or
	// EXPECTED; empty when nothing reported on the commit.
	State string
}

// mainRollupsQuery reads one page of an account's repositories with the
// rollup of their default branch's head.
const mainRollupsQuery = `query($owner: String!, $first: Int!, $after: String) {
  repositoryOwner(login: $owner) {
    repositories(first: $first, after: $after, ownerAffiliations: [OWNER], orderBy: {field: NAME, direction: ASC}) {
      pageInfo { hasNextPage endCursor }
      nodes {
        nameWithOwner
        isArchived
        isDisabled
        defaultBranchRef {
          name
          target { ... on Commit { oid committedDate statusCheckRollup { state } } }
        }
      }
    }
  }
}`

// Limit how many status rollups GitHub has to resolve in one query.
const mainRollupsPageSize = 25
const mainRollupsPages = 3000 / mainRollupsPageSize

// MainRollups returns the rollup of the default branch's head of every
// repository of owner the token reads, archived and disabled ones left out,
// sorted by name, up to 3,000 repositories. An account GitHub
// does not know is notFoundError.
func (c *Client) MainRollups(ctx context.Context, owner string) ([]MainRollup, error) {
	var rollups []MainRollup
	variables := map[string]any{graphQLOwner: owner, "first": mainRollupsPageSize}
	for page := 0; page < mainRollupsPages; page++ {
		var data struct {
			RepositoryOwner *struct {
				Repositories struct {
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []struct {
						NameWithOwner    string `json:"nameWithOwner"`
						IsArchived       bool   `json:"isArchived"`
						IsDisabled       bool   `json:"isDisabled"`
						DefaultBranchRef *struct {
							Name   string `json:"name"`
							Target struct {
								OID               string    `json:"oid"`
								CommittedDate     time.Time `json:"committedDate"`
								StatusCheckRollup *struct {
									State string `json:"state"`
								} `json:"statusCheckRollup"`
							} `json:"target"`
						} `json:"defaultBranchRef"`
					} `json:"nodes"`
				} `json:"repositories"`
			} `json:"repositoryOwner"`
		}
		if err := c.mainRollupsPage(ctx, variables, &data); err != nil {
			return nil, fmt.Errorf("reading page %d of %s repositories: %w", page+1, owner, err)
		}
		if data.RepositoryOwner == nil {
			return nil, microerror.Maskf(notFoundError, "account %s", owner)
		}
		for _, node := range data.RepositoryOwner.Repositories.Nodes {
			if node.IsArchived || node.IsDisabled {
				continue
			}
			rollup := MainRollup{Repository: node.NameWithOwner}
			if ref := node.DefaultBranchRef; ref != nil {
				rollup.Branch, rollup.SHA, rollup.CommittedAt = ref.Name, ref.Target.OID, ref.Target.CommittedDate
				if ref.Target.StatusCheckRollup != nil {
					rollup.State = ref.Target.StatusCheckRollup.State
				}
			}
			rollups = append(rollups, rollup)
		}
		info := data.RepositoryOwner.Repositories.PageInfo
		if !info.HasNextPage {
			return rollups, nil
		}
		variables["after"] = info.EndCursor
	}
	return rollups, nil
}

// mainRollupsPage retries only this read-only query, at the same cursor.
// Bound the whole page, including time in the lane and the backoff.
func (c *Client) mainRollupsPage(ctx context.Context, variables map[string]any, data any) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	const attempts = 3
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		err := c.graphQL(ctx, "mainRollups", mainRollupsQuery, variables, data)
		var serverError *graphQLServerError
		if !errors.As(err, &serverError) || attempt == attempts {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w after %v", ctx.Err(), err)
		case <-time.After(backoff):
			backoff *= 2
		}
	}
}
