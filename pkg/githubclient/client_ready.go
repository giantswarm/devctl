package githubclient

import "context"

// MarkPullRequestReadyForReview changes a draft to a ready pull request.
func (c *Client) MarkPullRequestReadyForReview(ctx context.Context, nodeID string) error {
	return c.graphQLMutation(ctx, "mark pull request ready",
		`mutation($id: ID!) { markPullRequestReadyForReview(input: {pullRequestId: $id}) { pullRequest { id } } }`,
		map[string]any{"id": nodeID})
}
