package circleciapp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/giantswarm/devctl/v8/pkg/circleciclient"
	"github.com/giantswarm/devctl/v8/pkg/reposetup/reconcile"
)

// fakeCircleCI is a project with its definitions and triggers, recording
// the writes.
type fakeCircleCI struct {
	noProject bool
	// followCreates makes Follow create the project, as CircleCI does for
	// an organization repository: an OAuth definition with its trigger.
	followCreates bool
	forbidden     bool
	defs          []circleciclient.PipelineDefinition
	triggers      map[string][]circleciclient.Trigger
	// pipelines answers GetPipeline and ListPipelineWorkflows in turn, one
	// read per entry; the last repeats.
	reads  []pipelineRead
	read   int
	writes []string
	seq    int
	// setupWorkflows is the project's setting; settingsRefused answers its
	// read with 403.
	setupWorkflows  bool
	settingsRefused bool
	// autoCancel is the project's auto-cancel setting; settingsReadOnly
	// answers the write of the settings with 403.
	autoCancel       bool
	settingsReadOnly bool
	// failAutoCancel answers the write of the auto-cancel with a 502.
	failAutoCancel bool
	// failTriggers answers the trigger read of that definition with a 502.
	failTriggers string
	// failReads answers that many pipeline reads with a 502 first.
	failReads int
	// oauthJobs are the jobs an OAuth status links, by number, with the
	// pipeline each ran in: its checkout tag, or the default branch for "".
	oauthJobs map[int64]string
	// oauthWorkflows are the workflows an OAuth status links, as a follow
	// posts them, with the checkout tag of each one's pipeline ("" for the
	// default branch).
	oauthWorkflows map[string]string
	// github, when set, is the repository a Follow registers CircleCI's
	// webhook and deploy key on, as CircleCI does.
	github *fakeGitHub
	// workflowReads counts the reads of OAuth workflows, by id.
	workflowReads map[string]int
}

type pipelineRead struct {
	state     string
	workflows []circleciclient.Workflow
}

func newFake(defs ...circleciclient.PipelineDefinition) *fakeCircleCI {
	return &fakeCircleCI{defs: defs, triggers: map[string][]circleciclient.Trigger{}, setupWorkflows: true, autoCancel: true}
}

func oauthDef() circleciclient.PipelineDefinition {
	return circleciclient.PipelineDefinition{ID: "oauth", Name: "sample", ConfigSource: circleciclient.DefinitionSource{Provider: circleciclient.ProviderGitHubOAuth}}
}

func appDef() circleciclient.PipelineDefinition {
	d := circleciclient.AppDefinition("sample-app", "", "42")
	d.ID = "app"
	return d
}

func (f *fakeCircleCI) GetProject(_ context.Context, org, repo string) (*circleciclient.Project, error) {
	if f.noProject {
		return nil, notFound()
	}
	return &circleciclient.Project{ID: "p1", Slug: "gh/" + org + "/" + repo}, nil
}

func (f *fakeCircleCI) Follow(_ context.Context, org, repo string) error {
	f.writes = append(f.writes, "follow "+org+"/"+repo)
	if f.forbidden {
		return forbidden()
	}
	if f.followCreates && f.noProject {
		f.noProject = false
		f.defs = append(f.defs, oauthDef())
		f.triggers["oauth"] = append(f.triggers["oauth"], circleciclient.Trigger{ID: "followed"})
		if f.github != nil {
			f.github.hooks = append(f.github.hooks, circleCIHook())
			f.github.keys = append(f.github.keys, circleCIKey())
		}
	}
	return nil
}

func (f *fakeCircleCI) ListPipelineDefinitions(context.Context, string) ([]circleciclient.PipelineDefinition, error) {
	return f.defs, nil
}

func (f *fakeCircleCI) CreatePipelineDefinition(_ context.Context, _ string, def circleciclient.PipelineDefinition) (*circleciclient.PipelineDefinition, error) {
	if f.forbidden {
		return nil, forbidden()
	}
	def.ID = "created"
	f.defs = append(f.defs, def)
	f.writes = append(f.writes, fmt.Sprintf("create definition %s repo %s file %s", def.Name, def.ConfigSource.Repo.ExternalID, def.ConfigSource.FilePath))
	return &def, nil
}

func (f *fakeCircleCI) ListTriggers(_ context.Context, _, definitionID string) ([]circleciclient.Trigger, error) {
	if definitionID == f.failTriggers {
		return nil, clientError(502)
	}
	return f.triggers[definitionID], nil
}

func (f *fakeCircleCI) CreateTrigger(_ context.Context, _, definitionID string, t circleciclient.Trigger) (*circleciclient.Trigger, error) {
	t.ID = "t-" + definitionID
	f.triggers[definitionID] = append(f.triggers[definitionID], t)
	f.writes = append(f.writes, fmt.Sprintf("create trigger %s on %s", t.EventPreset, definitionID))
	return &t, nil
}

func (f *fakeCircleCI) DeleteTrigger(_ context.Context, _, triggerID string) error {
	if f.forbidden {
		return forbidden()
	}
	// The trigger CircleCI lists for the implicit OAuth definition is
	// synthetic: its delete answers 404 "Trigger not found", as live.
	for _, d := range f.defs {
		if !d.GitHubApp() && slices.ContainsFunc(f.triggers[d.ID], func(t circleciclient.Trigger) bool { return t.ID == triggerID }) {
			return notFound()
		}
	}
	for d, ts := range f.triggers {
		for i, t := range ts {
			if t.ID == triggerID {
				f.triggers[d] = append(ts[:i], ts[i+1:]...)
			}
		}
	}
	f.writes = append(f.writes, "delete trigger "+triggerID)
	return nil
}

func (f *fakeCircleCI) RunPipeline(_ context.Context, _, _, definitionID string, ref circleciclient.Ref) (*circleciclient.Pipeline, error) {
	f.seq++
	f.writes = append(f.writes, fmt.Sprintf("run %s on %s", definitionID, ref))
	return &circleciclient.Pipeline{ID: fmt.Sprintf("pl%d", f.seq), Number: int64(f.seq), State: "setup-pending"}, nil
}

func (f *fakeCircleCI) current() pipelineRead {
	if len(f.reads) == 0 {
		return pipelineRead{state: "created", workflows: []circleciclient.Workflow{{Name: "build", Status: "success"}}}
	}
	if f.read >= len(f.reads) {
		return f.reads[len(f.reads)-1]
	}
	return f.reads[f.read]
}

func (f *fakeCircleCI) GetProjectJob(_ context.Context, _, _ string, number int64) (*circleciclient.ProjectJob, error) {
	if _, ok := f.oauthJobs[number]; !ok {
		return nil, notFound()
	}
	j := &circleciclient.ProjectJob{Number: number}
	j.Pipeline.ID = fmt.Sprintf("oauth-%d", number)
	return j, nil
}

func (f *fakeCircleCI) GetPipeline(_ context.Context, id string) (*circleciclient.PipelineDetail, error) {
	tag, oauth := "", false
	var number int64
	if _, err := fmt.Sscanf(id, "oauth-%d", &number); err == nil {
		tag, oauth = f.oauthJobs[number], true
	}
	if wf, found := strings.CutPrefix(id, "oauth-wf-"); found {
		tag, oauth = f.oauthWorkflows[wf], true
	}
	if oauth {
		p := &circleciclient.PipelineDetail{Pipeline: circleciclient.Pipeline{ID: id}, ProjectSlug: circleciclient.ProjectSlug("giantswarm", "sample")}
		if tag != "" {
			p.VCS.Tag = tag
		} else {
			p.VCS.Branch = "main"
		}
		return p, nil
	}
	if f.failReads > 0 {
		f.failReads--
		return nil, clientError(502)
	}
	return &circleciclient.PipelineDetail{Pipeline: circleciclient.Pipeline{ID: id, State: f.current().state}}, nil
}

func (f *fakeCircleCI) GetWorkflow(_ context.Context, id string) (*circleciclient.WorkflowDetail, error) {
	if f.workflowReads == nil {
		f.workflowReads = map[string]int{}
	}
	f.workflowReads[id]++
	if _, ok := f.oauthWorkflows[id]; ok {
		return &circleciclient.WorkflowDetail{PipelineID: "oauth-wf-" + id, ProjectSlug: circleciclient.ProjectSlug("giantswarm", "sample")}, nil
	}
	if f.oauthWorkflows != nil {
		return nil, notFound()
	}
	return nil, fmt.Errorf("unexpected workflow attribution read")
}

func (f *fakeCircleCI) ListPipelineWorkflows(context.Context, string) ([]circleciclient.Workflow, error) {
	r := f.current()
	f.read++
	return r.workflows, nil
}

// notFound and forbidden are CircleCI's own errors, from a client against a
// server answering the status.
func notFound() error  { return clientError(404) }
func forbidden() error { return clientError(403) }

// fakeGitHub is a repository with a latest release and the statuses of its
// tag's commit.
type fakeGitHub struct {
	release  *github.RepositoryRelease
	statuses []*github.RepoStatus
	noConfig bool
	// templateContent is the entry's gen.ci.templateContent.
	templateContent bool
	// autoCancelOff is an entry with gen.ci.autoCancel: false; teamFileErr
	// fails its read.
	autoCancelOff bool
	teamFileErr   error
	// teamFileHangs never answers its read before the context ends.
	teamFileHangs bool
	// hooks and keys are the repository's webhooks and deploy keys, all of
	// them; hooksRefused and keysRefused answer their lists with 404, as
	// GitHub does for an identity that is no repository admin, and
	// deleteKeyRefused the deletes of keys with 403.
	hooks                                       []*github.Hook
	keys                                        []*github.Key
	hooksRefused, keysRefused, deleteKeyRefused bool
	// deleteHookRefused answers the deletes of webhooks with 403.
	deleteHookRefused bool
	// deleted records the deletes, "hook <id>" and "key <id>".
	deleted []string
	// files are the default branch's files besides .circleci/config.yml.
	files    map[string]bool
	releases []*github.RepositoryRelease
	// head are the statuses of the default branch's head; statuses those
	// of every other ref (the release tags).
	head []*github.RepoStatus
	// shas maps refs to commits; every other ref has a commit of its own.
	shas map[string]string
}

func (g *fakeGitHub) Repository(context.Context, string, string) (int64, string, error) {
	return 42, "main", nil
}

func (g *fakeGitHub) HasConfig(context.Context, string, string, string) (bool, error) {
	return !g.noConfig, nil
}

func (g *fakeGitHub) HasFile(_ context.Context, _, _, _, path string) (bool, error) {
	return g.files[path], nil
}

func (g *fakeGitHub) CircleCIHooks(context.Context, string, string) ([]*github.Hook, error) {
	if g.hooksRefused {
		return nil, githubError(http.StatusNotFound)
	}
	var out []*github.Hook
	for _, h := range g.hooks {
		if reconcile.IsCircleCIHook(h) {
			out = append(out, h)
		}
	}
	return out, nil
}

func (g *fakeGitHub) DeleteHook(_ context.Context, _, _ string, id int64) error {
	if g.deleteHookRefused {
		return githubError(http.StatusForbidden)
	}
	g.hooks = slices.DeleteFunc(g.hooks, func(h *github.Hook) bool { return h.GetID() == id })
	g.deleted = append(g.deleted, fmt.Sprintf("hook %d", id))
	return nil
}

func (g *fakeGitHub) CircleCIDeployKeys(context.Context, string, string) ([]*github.Key, error) {
	if g.keysRefused {
		return nil, githubError(http.StatusNotFound)
	}
	var out []*github.Key
	for _, k := range g.keys {
		if reconcile.IsCircleCIDeployKey(k) {
			out = append(out, k)
		}
	}
	return out, nil
}

func (g *fakeGitHub) DeleteKey(_ context.Context, _, _ string, id int64) error {
	if g.deleteKeyRefused {
		return githubError(http.StatusForbidden)
	}
	g.keys = slices.DeleteFunc(g.keys, func(k *github.Key) bool { return k.GetID() == id })
	g.deleted = append(g.deleted, fmt.Sprintf("key %d", id))
	return nil
}

// githubError is go-github's error for an answer of code.
func githubError(code int) error {
	return &github.ErrorResponse{Response: &http.Response{StatusCode: code, Request: &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/repos/giantswarm/sample"}}}, Message: http.StatusText(code)}
}

// circleCIHook and circleCIKey are the webhook and the deploy key a
// CircleCI follow registers, with the ids giantswarm/github carries.
func circleCIHook() *github.Hook {
	return &github.Hook{ID: new(int64(720499358)), Active: new(true), Config: &github.HookConfig{URL: new("https://circleci.com/hooks/github")}}
}

func circleCIKey() *github.Key {
	return &github.Key{ID: new(int64(172066078)), Title: new("CircleCI")}
}

func (g *fakeGitHub) TemplateContent(context.Context, string, string) (bool, error) {
	return g.templateContent, nil
}

func (g *fakeGitHub) AutoCancel(ctx context.Context, _, _ string) (bool, error) {
	if g.teamFileHangs {
		<-ctx.Done()
		return false, ctx.Err()
	}
	return !g.autoCancelOff, g.teamFileErr
}

func (g *fakeGitHub) CommitSHA(_ context.Context, _, _, ref string) (string, error) {
	if sha, ok := g.shas[ref]; ok {
		return sha, nil
	}
	return "sha-" + ref, nil
}

func (g *fakeGitHub) Releases(context.Context, string, string) ([]*github.RepositoryRelease, error) {
	return g.releases, nil
}

func (g *fakeGitHub) LatestRelease(context.Context, string, string) (*github.RepositoryRelease, error) {
	return g.release, nil
}

func (g *fakeGitHub) CircleCIStatuses(_ context.Context, _, _, ref string) ([]*github.RepoStatus, error) {
	if ref == "main" {
		return g.head, nil
	}
	return g.statuses, nil
}

// built gives the default branch's head a status of the App pipeline.
func (g *fakeGitHub) built() *fakeGitHub {
	g.head = []*github.RepoStatus{status("go-build", "success", "head", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))}
	return g
}

func release(tag string, published time.Time) *github.RepositoryRelease {
	return &github.RepositoryRelease{TagName: tag, PublishedAt: &github.Timestamp{Time: published}}
}

// oauthStatus is a status an OAuth follow posted as login, linking job
// number of the project.
func oauthStatus(context, state, login string, job int64, at time.Time) *github.RepoStatus {
	return &github.RepoStatus{
		Context:   new("ci/circleci: " + context),
		State:     new(state),
		TargetURL: new(fmt.Sprintf("https://circleci.com/gh/giantswarm/sample/%d", job)),
		CreatedAt: &github.Timestamp{Time: at},
		Creator:   &github.User{Login: new(login)},
	}
}

// oauthWorkflowStatus is a status an OAuth follow posted as login in the
// form a follow posts it, linking its job by workflow.
func oauthWorkflowStatus(context, state, login, workflow string, at time.Time) *github.RepoStatus {
	st := status(context, state, workflow, at)
	st.Creator = &github.User{Login: new(login)}
	return st
}

func status(context, state, workflow string, at time.Time) *github.RepoStatus {
	return &github.RepoStatus{
		Context:   new("ci/circleci: " + context),
		State:     new(state),
		TargetURL: new("https://app.circleci.com/workflow/" + workflow + "/job/j"),
		CreatedAt: &github.Timestamp{Time: at},
		Creator:   &github.User{Login: new("circleci-app[bot]")},
	}
}

func noSleep(context.Context, time.Duration) error { return nil }

func (f *fakeCircleCI) GetProjectSettings(context.Context, string, string) (*circleciclient.ProjectSettings, error) {
	if f.settingsRefused {
		return nil, forbidden()
	}
	sw, ac := f.setupWorkflows, f.autoCancel
	return &circleciclient.ProjectSettings{Advanced: circleciclient.AdvancedSettings{SetupWorkflows: &sw, AutocancelBuilds: &ac}}, nil
}

func (f *fakeCircleCI) UpdateProjectSettings(_ context.Context, _, _ string, s circleciclient.ProjectSettings) (*circleciclient.ProjectSettings, error) {
	if f.settingsReadOnly {
		return nil, forbidden()
	}
	if sw := s.Advanced.SetupWorkflows; sw != nil {
		f.setupWorkflows = *sw
		f.writes = append(f.writes, fmt.Sprintf("setup workflows %t", *sw))
	}
	if ac := s.Advanced.AutocancelBuilds; ac != nil {
		if f.failAutoCancel {
			return nil, clientError(502)
		}
		f.autoCancel = *ac
		f.writes = append(f.writes, fmt.Sprintf("auto-cancel %t", *ac))
	}
	return &s, nil
}
