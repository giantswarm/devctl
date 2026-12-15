package merge

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/giantswarm/devctl/v8/pkg/prmerge"
)

func (f *flag) approval(dispatch *prmerge.Dispatch) (prmerge.Approval, error) {
	a := prmerge.Approval{HeadSHA: f.ExpectedHead, BaseSHA: f.ExpectedBase}
	if f.BeforeMerge != "" {
		if !filepath.IsAbs(f.BeforeMerge) {
			return a, fmt.Errorf("--%s requires an absolute path", flagBeforeMerge)
		}
		a.Check = f.beforeMerge
	}
	return a, a.Validate(f.UpdateBranch, f.AcceptRed, dispatch)
}

// The local caller supplies the executable. Pull request data goes only in
// the environment. Keep the executable's output out of the JSON document.
func (f *flag) beforeMerge(ctx context.Context, target prmerge.MergeTarget) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.BeforeMerge) // #nosec G204 -- absolute executable chosen by the local CLI caller, no shell or PR-derived arguments
	cmd.Env = append(os.Environ(),
		"DEVCTL_MERGE_REPOSITORY="+target.Repository,
		"DEVCTL_MERGE_NUMBER="+strconv.Itoa(target.Number),
		"DEVCTL_MERGE_HEAD_SHA="+target.HeadSHA,
		"DEVCTL_MERGE_BASE_SHA="+target.BaseSHA,
		"DEVCTL_MERGE_BASE_REF="+target.BaseRef,
		"DEVCTL_MERGE_AUTHOR="+target.Author,
		"DEVCTL_MERGE_CALLER="+target.Caller,
		"DEVCTL_MERGE_TEAM="+target.Team,
	)
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if _, ok := err.(*exec.ExitError); ok {
			return err
		}
		return fmt.Errorf("could not run --%s executable", flagBeforeMerge)
	}
	return nil
}
