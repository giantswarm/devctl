package merge

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/giantswarm/devctl/v8/pkg/agentcli"
	"github.com/giantswarm/devctl/v8/pkg/prmerge"
	"github.com/giantswarm/devctl/v8/pkg/prwait"
	"github.com/giantswarm/devctl/v8/pkg/releasewait"
)

const (
	flagTimeout              = "timeout"
	flagReleaseTimeout       = "release-timeout"
	flagNoReleaseWait        = "no-release-wait"
	flagRebase               = "rebase"
	flagSquash               = "squash"
	flagCarryOf              = "carry-of"
	flagUpdateBranch         = "update-branch"
	flagExpectedHead         = "expected-head"
	flagExpectedBase         = "expected-base"
	flagBeforeMerge          = "before-merge"
	flagDispatch             = "dispatch"
	flagAcceptRed            = "accept-red"
	flagDetach               = "detach"
	flagOnDone               = "on-done"
	flagCircleCIFromStatuses = "circleci-from-statuses"
	// flagDetachedHandle is the hidden flag --detach gives the merge's own
	// process: the handle whose directory takes its document.
	flagDetachedHandle = "detached-handle"
)

type flag struct {
	Timeout              time.Duration
	ReleaseTimeout       time.Duration
	NoReleaseWait        bool
	Rebase               bool
	Squash               bool
	CarryOf              string
	UpdateBranch         bool
	ExpectedHead         string
	ExpectedBase         string
	BeforeMerge          string
	Dispatch             string
	AcceptRed            []string
	Detach               bool
	OnDone               string
	DetachedHandle       string
	Progress             bool
	FailedLog            prwait.FailedLog
	CircleCIFromStatuses bool
	// getenv reads DEVCTL_MERGE_DISPATCH; tests replace it.
	getenv func(string) string
}

func (f *flag) Init(cmd *cobra.Command) {
	cmd.Flags().DurationVar(&f.Timeout, flagTimeout, prwait.DefaultTimeout, "How long to wait for the CI outcome (and a merge queue) before exit 2; scaled by DEVCTL_TIME_SCALE")
	cmd.Flags().BoolVar(&f.CircleCIFromStatuses, flagCircleCIFromStatuses, false, "Read CircleCI jobs from the configuration and GitHub commit statuses for both waits without a CircleCI token; --failed-log uses the CircleCI API instead")
	cmd.Flags().DurationVar(&f.ReleaseTimeout, flagReleaseTimeout, releasewait.DefaultTimeout, "How long to wait after the merge for its release to be pullable before exit 9; scaled by DEVCTL_TIME_SCALE")
	cmd.Flags().BoolVar(&f.NoReleaseWait, flagNoReleaseWait, false, "End at the merge instead of waiting for the release it triggers (devctl release wait --pr does that wait on its own)")
	cmd.Flags().BoolVar(&f.Rebase, flagRebase, false, "Rebase-merge instead of squash-merging (repositories whose convention is one commit per patch); the default on a fork line")
	cmd.Flags().BoolVar(&f.Squash, flagSquash, false, "Squash-merge a fork line's pull request, which rebase-merges by default; elsewhere squash is the default already")
	cmd.Flags().StringVar(&f.CarryOf, flagCarryOf, "", "Original pull request number in the same repository; rebase the carrier only when every commit is by its author")
	cmd.Flags().BoolVar(&f.UpdateBranch, flagUpdateBranch, false, "A head behind its base, before the wait or after it, is updated from the base and the new head waited for, instead of exit 3 for a strict base")
	cmd.Flags().StringVar(&f.ExpectedHead, flagExpectedHead, "", "Only merge the reviewed head (full commit SHA), with a single merge attempt")
	cmd.Flags().StringVar(&f.ExpectedBase, flagExpectedBase, "", "With --expected-head, check the base commit SHA before and after the CI wait")
	cmd.Flags().StringVar(&f.BeforeMerge, flagBeforeMerge, "", "With --expected-head, require this local executable (absolute path) to exit 0 within 30 seconds just before merging")
	cmd.Flags().StringVar(&f.Dispatch, flagDispatch, "", "A workflow to dispatch after the merge, <owner>/<repo>/<workflow file>[@<ref>], with the inputs repository, pull_request and release; a failed dispatch is a warning. Default: $"+prmerge.EnvDispatch)
	cmd.Flags().StringArrayVar(&f.AcceptRed, flagAcceptRed, nil, prmerge.AcceptRedHelp())
	cmd.Flags().BoolVar(&f.Detach, flagDetach, false, "Start the merge in a process of its own and return at once with its handle; devctl pr merge status <handle> reads the outcome")
	cmd.Flags().StringVar(&f.OnDone, flagOnDone, "", "With --detach: a shell command run when the detached merge ended, with DEVCTL_MERGE_HANDLE, DEVCTL_MERGE_EXIT_CODE, DEVCTL_MERGE_DOCUMENT, DEVCTL_MERGE_REPOSITORY and DEVCTL_MERGE_NUMBER set")
	cmd.Flags().StringVar(&f.DetachedHandle, flagDetachedHandle, "", "The handle of the detached merge this process runs (set by --detach)")
	_ = cmd.Flags().MarkHidden(flagDetachedHandle)
	agentcli.ProgressFlag(cmd, &f.Progress)
	f.FailedLog.Init(cmd)
}

// childArgs is the command line of the detached merge's own process: the
// same merge, blocking, with --progress for its log and the handle whose
// directory takes its document. A dispatch from the environment is
// inherited with it.
func (f *flag) childArgs(repository string, number int, handle string) []string {
	argv := []string{"pr", "merge", repository, strconv.Itoa(number),
		"--" + flagTimeout + "=" + f.Timeout.String(),
		"--" + flagReleaseTimeout + "=" + f.ReleaseTimeout.String(),
		"--progress",
		"--" + flagDetachedHandle + "=" + handle,
	}
	for _, b := range []struct {
		name string
		on   bool
	}{{flagNoReleaseWait, f.NoReleaseWait}, {flagRebase, f.Rebase}, {flagSquash, f.Squash}, {flagUpdateBranch, f.UpdateBranch}, {flagCircleCIFromStatuses, f.CircleCIFromStatuses}} {
		if b.on {
			argv = append(argv, "--"+b.name)
		}
	}
	for _, s := range []struct{ name, value string }{
		{flagDispatch, f.Dispatch}, {flagCarryOf, f.CarryOf},
		{flagExpectedHead, f.ExpectedHead}, {flagExpectedBase, f.ExpectedBase},
		{flagBeforeMerge, f.BeforeMerge},
	} {
		if s.value != "" {
			argv = append(argv, "--"+s.name+"="+s.value)
		}
	}
	for _, name := range f.AcceptRed {
		argv = append(argv, "--"+flagAcceptRed+"="+name)
	}
	if f.FailedLog.Enabled {
		argv = append(argv, "--failed-log", "--failed-log-lines="+strconv.Itoa(f.FailedLog.Lines))
	}
	if f.OnDone != "" {
		argv = append(argv, "--"+flagOnDone+"="+f.OnDone)
	}
	return argv
}

// dispatch is the workflow to dispatch after the merge: the flag, or the
// environment's when the flag is not given; nil when neither is set.
func (f *flag) dispatch() (*prmerge.Dispatch, error) {
	target := f.Dispatch
	if target == "" {
		getenv := f.getenv
		if getenv == nil {
			getenv = os.Getenv
		}
		target = getenv(prmerge.EnvDispatch)
	}
	if target == "" {
		return nil, nil
	}
	d, err := prmerge.ParseDispatch(target)
	if err != nil {
		return nil, fmt.Errorf("--%s (or $%s): %w", flagDispatch, prmerge.EnvDispatch, err)
	}
	return d, nil
}
