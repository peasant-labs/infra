package policy

import (
	"slices"
	"strconv"
	"strings"

	"github.com/peasant-labs/infra/tools/release/internal/closedset"
	"github.com/peasant-labs/infra/tools/release/internal/intent"
	regexp "github.com/wasilibs/go-re2"
	"gopkg.in/yaml.v3"
)

// CredentialTemplate is one command a step that receives a credential may
// run. A template is matched on the words of one command with an exact
// structure, never by a pattern over the text; its variable parts are named
// and typed: the job's own bot branch from the release config, the
// planner's tag output, the triggering tag, and quoted title or body text.
// A bot PR is named by its branch; a comment names the triggering PR. Every
// value that is not literal comes from the step's env. The zero value is unknown.
type CredentialTemplate string

const (
	// TemplatePushOwnBranch pushes the job's own bot branch.
	TemplatePushOwnBranch CredentialTemplate = "push-own-branch"
	// TemplatePushOwnBranchLease pushes the job's own bot branch with an exact
	// remote-head lease bound to one direct needed preparation job's declared
	// expected_head output, scoped to updates with a non-empty expectation;
	// bot job only.
	TemplatePushOwnBranchLease CredentialTemplate = "push-own-branch-lease"
	// TemplatePushOwnBranchCreate creates the job's own bot branch with an
	// empty exact-lease expectation so Git refuses to overwrite an existing
	// branch, guarded on one direct needed credential-free preparation job's
	// declared bootstrap == 'true' output; bot job only.
	TemplatePushOwnBranchCreate CredentialTemplate = "push-own-branch-create"
	// TemplatePushReleaseTag pushes the planner's tag; release job only.
	TemplatePushReleaseTag CredentialTemplate = "push-release-tag"
	// TemplatePRCreate opens a PR from the job's own bot branch.
	TemplatePRCreate CredentialTemplate = "pr-create"
	// TemplatePREdit retitles or rewrites the body of the job's own PR, named
	// by its bot branch.
	TemplatePREdit CredentialTemplate = "pr-edit"
	// TemplatePRClose closes the job's own PR, named by its bot branch.
	TemplatePRClose CredentialTemplate = "pr-close"
	// TemplatePRMerge turns auto-merge on or off for the job's own PR, named
	// by its bot branch.
	TemplatePRMerge CredentialTemplate = "pr-merge"
	// TemplateQueueRead reads the merge queue through one GraphQL query,
	// for a repository whose default token cannot read it.
	TemplateQueueRead CredentialTemplate = "merge-queue-read"
	// TemplateReleaseView reads the Release of the triggering tag.
	TemplateReleaseView CredentialTemplate = "release-view"
	// TemplateReleaseEdit edits the Release of the triggering tag.
	TemplateReleaseEdit CredentialTemplate = "release-edit"
	// TemplateReleaseCreate creates the Release of the triggering tag, which
	// must already exist.
	TemplateReleaseCreate CredentialTemplate = "release-create"
	// TemplateReleasePublish publishes the triggering tag's Release with its
	// assets through the release tool built in the same job.
	TemplateReleasePublish CredentialTemplate = "release-publish"
	// TemplatePRComment comments on the PR that triggered the run.
	TemplatePRComment CredentialTemplate = "pr-comment"
	// TemplateReviewedScript runs the policy's default-branch evidence script.
	TemplateReviewedScript CredentialTemplate = "run-reviewed-script"
)

// AllCredentialTemplates is the canonical closed set of templates.
var AllCredentialTemplates = []CredentialTemplate{
	TemplatePushOwnBranch,
	TemplatePushOwnBranchLease,
	TemplatePushOwnBranchCreate,
	TemplatePushReleaseTag,
	TemplatePRCreate,
	TemplatePREdit,
	TemplatePRClose,
	TemplatePRMerge,
	TemplateQueueRead,
	TemplateReleaseView,
	TemplateReleaseEdit,
	TemplateReleaseCreate,
	TemplateReleasePublish,
	TemplatePRComment,
	TemplateReviewedScript,
}

func (t CredentialTemplate) String() string { return string(t) }

// ParseCredentialTemplate maps a template name to its member and refuses
// anything else.
func ParseCredentialTemplate(raw string) (CredentialTemplate, error) {
	return closedset.Parse(AllCredentialTemplates, raw, closedset.Context{
		Set:   "credential template",
		Where: "policy.ParseCredentialTemplate",
		When:  "reading a template name for a diagnostic or a test case",
		Means: "a template name selects one command shape, so an unknown name selects none",
	})
}

// Shape renders the template's exact word structure for messages.
func (t CredentialTemplate) Shape() string {
	switch t {
	case TemplatePushOwnBranch:
		return `git [-c ` + gitCredentialHelper + `] push [--force-with-lease|--force] [--no-verify] origin <own bot branch | HEAD:<own bot branch>>`
	case TemplatePushOwnBranchLease:
		return `git [-c ` + gitCredentialHelper + `] push --force-with-lease="` + intent.BranchRefPrefix + `<own bot branch>:${` + TemplateEnvExpectedHead.String() + `}" origin ` + intent.BranchRefPrefix + `<own bot branch>:` + intent.BranchRefPrefix + `<own bot branch>`
	case TemplatePushOwnBranchCreate:
		return `git [-c ` + gitCredentialHelper + `] push --force-with-lease="` + intent.BranchRefPrefix + `<own bot branch>:" origin ` + intent.BranchRefPrefix + `<own bot branch>:` + intent.BranchRefPrefix + `<own bot branch>`
	case TemplatePushReleaseTag:
		return `git [-c ` + gitCredentialHelper + `] push origin "` + intent.TagRefPrefix + `${` + TemplateEnvTag.String() + `}:` + intent.TagRefPrefix + `${` + TemplateEnvTag.String() + `}"`
	case TemplatePRCreate:
		return `gh pr create --head <own bot branch> [--base <branch>] [--title <text>] [--body <text>]`
	case TemplatePREdit:
		return `gh pr edit [--title <text>] [--body <text>] [--] <own bot branch>`
	case TemplatePRClose:
		return `gh pr close [--comment <text>] [--] <own bot branch>`
	case TemplatePRMerge:
		return `gh pr merge (--auto [--squash|--merge|--rebase] | --disable-auto) [--] <own bot branch>`
	case TemplateQueueRead:
		return `gh api graphql [-F <name>=<literal>]... -f query='<a mergeQueue query>' [> <file>]`
	case TemplateReleaseView:
		return `gh release view <triggering tag> [--repo <repo>]`
	case TemplateReleaseEdit:
		return `gh release edit <triggering tag> [--repo <repo>] [--title <text>] [--notes <text> | --notes-file <file>] [--draft[=<v>]] [--prerelease[=<v>]] [--latest[=<v>]]`
	case TemplateReleaseCreate:
		return `gh release create <triggering tag> --verify-tag [--repo <repo>] [--title <text>] [--notes <text> | --notes-file <file>] [--draft[=<v>]] [--prerelease[=<v>]] [--latest[=<v>]]`
	case TemplateReleasePublish:
		return releasePublishShape
	case TemplatePRComment:
		return `gh pr comment [--repo "$GITHUB_REPOSITORY"] [--edit-last] [--create-if-none] "${PR_NUMBER}" (--body-file|-F) <file>`
	case TemplateReviewedScript:
		return `node reviewed/<policy reviewed_script>`
	}
	return "<unknown template>"
}

// templatesFor lists the templates a job class may run, in canonical order.
func templatesFor(class credentialJobClass) []CredentialTemplate {
	switch class {
	case credentialJobRelease:
		return []CredentialTemplate{TemplatePushOwnBranch, TemplatePushReleaseTag, TemplatePRCreate, TemplatePREdit, TemplatePRClose, TemplatePRMerge, TemplateQueueRead}
	case credentialJobBot:
		return []CredentialTemplate{TemplatePushOwnBranch, TemplatePushOwnBranchLease, TemplatePushOwnBranchCreate, TemplatePRCreate, TemplatePREdit, TemplatePRClose, TemplatePRMerge, TemplateQueueRead}
	case credentialJobPublish:
		return []CredentialTemplate{TemplateReleaseView, TemplateReleaseEdit, TemplateReleaseCreate, TemplateReleasePublish}
	case credentialJobComment:
		return []CredentialTemplate{TemplatePRComment, TemplateReviewedScript}
	}
	return nil
}

// PlumbingTemplate is one command a job that may hold a credential may run
// without a credential: it moves what an earlier job prepared from the
// downloaded artifact into the local repository, so a credential template
// can push it. Like a credential template it is matched on the exact words
// of one command. The zero value is unknown.
type PlumbingTemplate string

const (
	// PlumbingFetchBundleBranch fetches the job's own bot branch from a git
	// bundle into the local branch of the same name.
	PlumbingFetchBundleBranch PlumbingTemplate = "fetch-bundle-branch"
	// PlumbingFetchBundleTag fetches the planner's tag from a git bundle
	// into the local tag of the same name; release job only.
	PlumbingFetchBundleTag PlumbingTemplate = "fetch-bundle-tag"
	// PlumbingCheckTagAncestor proves the fetched tag's commit is the run's
	// commit or an ancestor of it, so a tag pushed from here names a commit
	// that is already on the branch the run is on; release job only.
	PlumbingCheckTagAncestor PlumbingTemplate = "check-tag-ancestor"
	// PlumbingBuildReleaseTool builds the release tool from the job's pinned
	// tool checkout into the runner's temporary directory, exactly as a
	// tag-verify job does; tag-triggered publish job only.
	PlumbingBuildReleaseTool PlumbingTemplate = "build-release-tool"
)

// AllPlumbingTemplates is the canonical closed set of plumbing templates.
var AllPlumbingTemplates = []PlumbingTemplate{PlumbingFetchBundleBranch, PlumbingFetchBundleTag, PlumbingCheckTagAncestor, PlumbingBuildReleaseTool}

func (t PlumbingTemplate) String() string { return string(t) }

// ParsePlumbingTemplate maps a plumbing template name to its member and
// refuses anything else.
func ParsePlumbingTemplate(raw string) (PlumbingTemplate, error) {
	return closedset.Parse(AllPlumbingTemplates, raw, closedset.Context{
		Set:   "plumbing template",
		Where: "policy.ParsePlumbingTemplate",
		When:  "reading a plumbing template name for a diagnostic or a test case",
		Means: "a plumbing template name selects one command shape, so an unknown name selects none",
	})
}

// Shape renders the plumbing template's exact word structure.
func (t PlumbingTemplate) Shape() string {
	switch t {
	case PlumbingFetchBundleBranch:
		return `git fetch [--no-tags] <file>` + bundleSuffix + ` <own bot branch>:<own bot branch>`
	case PlumbingFetchBundleTag:
		return `git fetch [--no-tags] <file>` + bundleSuffix + ` "` + intent.TagRefPrefix + `${` + TemplateEnvTag.String() + `}:` + intent.TagRefPrefix + `${` + TemplateEnvTag.String() + `}"`
	case PlumbingCheckTagAncestor:
		return `git merge-base --is-ancestor "` + intent.TagRefPrefix + `${` + TemplateEnvTag.String() + `}" "${` + runnerEnvSHA + `}"`
	case PlumbingBuildReleaseTool:
		return VerifyStepBuild.Shape()
	}
	return "<unknown plumbing template>"
}

// plumbingFor lists the plumbing templates a job class may run.
func plumbingFor(class credentialJobClass) []PlumbingTemplate {
	switch class {
	case credentialJobRelease:
		return []PlumbingTemplate{PlumbingFetchBundleBranch, PlumbingFetchBundleTag, PlumbingCheckTagAncestor}
	case credentialJobBot:
		return []PlumbingTemplate{PlumbingFetchBundleBranch}
	case credentialJobPublish:
		return []PlumbingTemplate{PlumbingBuildReleaseTool}
	}
	return nil
}

// templateStep is what a template needs to know about the step it judges:
// the job's class and bot branch, the step's effective env, and the
// workflow and job, to resolve where an env value comes from.
type templateStep struct {
	class          credentialJobClass
	branch         string
	env            map[string]string
	doc            *yaml.Node
	job            *yaml.Node
	reviewedScript string
	// runEvent is the comment job's event; workflow_run changes where the PR
	// number comes from.
	runEvent GitHubEvent
}

// The fixed words the templates are built from. These are git's and gh's,
// not the release tool's.
const (
	cmdGit                 = "git"
	cmdGH                  = "gh"
	gitConfigOption        = "-c"
	gitPush                = "push"
	gitFetch               = "fetch"
	gitMergeBase           = "merge-base"
	gitIsAncestor          = "--is-ancestor"
	gitRemote              = "origin"
	headRef                = "HEAD"
	ghPR                   = "pr"
	ghAPI                  = "api"
	ghGraphQL              = "graphql"
	ghRelease              = "release"
	graphQLQueryField      = "query"
	graphQLMergeQueue      = "mergeQueue"
	ghVerbCreate           = "create"
	ghVerbEdit             = "edit"
	ghVerbClose            = "close"
	ghVerbMerge            = "merge"
	ghVerbView             = "view"
	ghVerbList             = "list"
	ghVerbComment          = "comment"
	cmdNode                = "node"
	cmdGo                  = "go"
	ghFlagHead             = "--head"
	ghFlagVerifyTag        = "--verify-tag"
	ghFlagDraft            = "--draft"
	ghFlagAuto             = "--auto"
	ghFlagDisableAuto      = "--disable-auto"
	gitFlagForceLease      = "--force-with-lease"
	gitFlagForce           = "--force"
	gitFlagNoVerify        = "--no-verify"
	gitFlagNoTags          = "--no-tags"
	endOfOptions           = "--"
	bundleSuffix           = ".bundle"
	expectedHeadOutputName = "expected_head"
	bootstrapOutputName    = "bootstrap"
	triggeringRefName      = "github.ref_name"
	triggeringPRNumber     = "github.event.pull_request.number"
)

// gitCredentialHelper is the only accepted git -c value. The outer shell
// passes this single-quoted script literally to Git; Git's credential
// protocol invokes it later and it reads the App token from the environment.
// Exact spelling matters: treating a shell-valued config as general text
// would let it execute arbitrary commands in a credential-bearing job.
const gitCredentialHelper = `credential.helper='!f() { echo "username=x-access-token"; echo "password=${` +
	string(TemplateEnvAppToken) + `}"; }; f'`

// literalAt returns the literal text of word i, or "".
func literalAt(words []templateWord, i int) string {
	if i >= len(words) {
		return ""
	}
	s, _ := words[i].literal()
	return s
}

// classifyTemplate names the credential template a command's leading words
// select, without checking its parts: the push form by its last word, a gh
// command by its subcommand. ok is false for any other command.
func classifyTemplate(words []templateWord) (CredentialTemplate, bool) {
	switch literalAt(words, 0) {
	case cmdGit:
		i := 1
		if literalAt(words, i) == gitConfigOption {
			i += 2
		}
		if literalAt(words, i) != gitPush {
			return "", false
		}
		last := words[len(words)-1]
		if strings.Contains(last.raw, intent.TagRefPrefix) {
			return TemplatePushReleaseTag, true
		}
		if hasEmptyLeaseArg(words[i+1:]) {
			return TemplatePushOwnBranchCreate, true
		}
		if hasLeaseValueArg(words[i+1:]) {
			return TemplatePushOwnBranchLease, true
		}
		return TemplatePushOwnBranch, true
	case cmdGH:
		switch literalAt(words, 1) {
		case ghPR:
			switch literalAt(words, 2) {
			case ghVerbCreate:
				return TemplatePRCreate, true
			case ghVerbEdit:
				return TemplatePREdit, true
			case ghVerbClose:
				return TemplatePRClose, true
			case ghVerbMerge:
				return TemplatePRMerge, true
			case ghVerbComment:
				return TemplatePRComment, true
			}
		case ghAPI:
			if literalAt(words, 2) == ghGraphQL {
				return TemplateQueueRead, true
			}
		case ghRelease:
			switch literalAt(words, 2) {
			case ghVerbView:
				return TemplateReleaseView, true
			case ghVerbEdit:
				return TemplateReleaseEdit, true
			case ghVerbCreate:
				return TemplateReleaseCreate, true
			}
		}
	case cmdNode:
		return TemplateReviewedScript, true
	}
	if len(words) > 1 && words[0].params("", runnerEnvTemp, "/"+intent.ProgramName) && literalAt(words, 1) == intent.CommandPublishRelease.String() {
		return TemplateReleasePublish, true
	}
	return "", false
}

// stepTemplate classifies a step's run block, or ok false when the block is
// not one command or selects no credential template.
func stepTemplate(step *yaml.Node) (CredentialTemplate, bool) {
	words, why := tokenizeCommand(stepRunText(step))
	if why != "" {
		return "", false
	}
	return classifyTemplate(words)
}

// matchTemplate checks one credential step's command against the template
// its leading words select, with the job's class and branch. It returns the
// template and "" when the command is exactly that template, or the reason
// it is not.
func matchTemplate(words []templateWord, s templateStep) (CredentialTemplate, string) {
	tmpl, ok := classifyTemplate(words)
	if !ok {
		return "", "the command is none of the credential templates"
	}
	if !slices.Contains(templatesFor(s.class), tmpl) {
		if tmpl == TemplateReviewedScript {
			return "", "the command is none of the credential templates"
		}
		return tmpl, "a " + s.class.String() + " may not run the " + tmpl.String() + " template"
	}
	if needsOwnBranch(s.class) && s.branch == "" {
		return tmpl, "the release config names no bot branch for the job's kind, so the job owns no branch and no PR"
	}
	var why string
	switch tmpl {
	case TemplatePushOwnBranch, TemplatePushReleaseTag:
		why = s.matchPush(words, tmpl)
	case TemplatePushOwnBranchLease:
		why = s.matchPushLease(words)
	case TemplatePushOwnBranchCreate:
		why = s.matchPushCreate(words)
	case TemplatePRCreate:
		why = s.matchPRCreate(words[3:])
	case TemplatePREdit:
		why = s.matchPRSelectorCommand(words[3:], flagSpec{"--title": flagText, "-t": flagText, "--body": flagText, "-b": flagText})
	case TemplatePRClose:
		why = s.matchPRSelectorCommand(words[3:], flagSpec{"--comment": flagText, "-c": flagText})
	case TemplatePRMerge:
		why = s.matchPRMerge(words[3:])
	case TemplateQueueRead:
		why = s.matchQueueRead(words[3:])
	case TemplateReleaseView:
		why = s.matchReleaseView(words[3:])
	case TemplateReleasePublish:
		why = s.matchReleasePublish(words[1:])
	case TemplateReleaseEdit:
		why = s.matchRelease(words[3:], releaseFlags(), false)
	case TemplateReleaseCreate:
		spec := releaseFlags()
		spec[ghFlagVerifyTag] = flagSwitch
		why = s.matchRelease(words[3:], spec, true)
	case TemplatePRComment:
		if s.runEvent == GitHubEventWorkflowRun {
			why = "a workflow_run comment job cannot run gh pr comment: the event carries no pull request, so the PR number would come from PR-controlled evidence; run the policy's reviewed script, which reads and validates it"
		} else {
			why = s.matchPRComment(words[3:])
		}
	case TemplateReviewedScript:
		switch {
		case len(words) != 2 || s.reviewedScript == "" || literalAt(words, 1) != reviewedCheckoutDir+"/"+s.reviewedScript:
			why = "the reviewed script command must be node followed by exactly the policy's literal reviewed_script path"
		case s.runEvent == GitHubEventWorkflowRun:
			// The script reads the PR number from the evidence; the job
			// check refuses a PR_NUMBER env wherever it is set.
		case soleExpression(s.env[TemplateEnvPRNumber.String()]) != triggeringPRNumber:
			why = "PR_NUMBER must be mapped from this run's pull request number"
		}
	}
	return tmpl, why
}

// needsOwnBranch distinguishes ref-writing jobs from comment and publish jobs.
func needsOwnBranch(class credentialJobClass) bool {
	return class == credentialJobRelease || class == credentialJobBot
}

func (s templateStep) matchPRComment(words []templateWord) string {
	f, why := s.parseFlags(words, flagSpec{
		"--edit-last": flagSwitch, "--create-if-none": flagSwitch,
		"--body-file": flagPath, "-F": flagPath,
		"--repo": flagRepo, "-R": flagRepo,
	})
	if why != "" {
		return why
	}
	_, long := f.flags["--body-file"]
	_, short := f.flags["-F"]
	if long == short {
		return "gh pr comment must pass exactly one of --body-file and -F"
	}
	repo, longRepo := f.flags["--repo"]
	shortRepo, hasShortRepo := f.flags["-R"]
	if longRepo && hasShortRepo {
		return "gh pr comment must not name two repositories"
	}
	if hasShortRepo {
		repo = shortRepo
	}
	if longRepo || hasShortRepo {
		_, overridden := s.env[runnerEnvRepository]
		if !repo.params("", runnerEnvRepository, "") || overridden {
			return "gh pr comment --repo must name the runner's current repository"
		}
	}
	if len(f.positional) != 1 || !f.positional[0].params("", TemplateEnvPRNumber.String(), "") {
		return "gh pr comment must name this run's pull request as \"${PR_NUMBER}\""
	}
	if soleExpression(s.env[TemplateEnvPRNumber.String()]) != triggeringPRNumber {
		return "PR_NUMBER must be mapped from this run's pull request number"
	}
	return ""
}

// matchPlumbing checks one no-credential command of a credential job
// against the plumbing templates its class may run. It returns the template
// and "" when the command is exactly one of them, or the reason it is not.
func matchPlumbing(words []templateWord, s templateStep) (PlumbingTemplate, string) {
	if literalAt(words, 0) == cmdGo {
		tmpl := PlumbingBuildReleaseTool
		if !slices.Contains(plumbingFor(s.class), tmpl) {
			return tmpl, "a " + s.class.String() + " may not run the " + tmpl.String() + " plumbing template"
		}
		toolPath, why := verifyToolCheckout(stepsOf(s.job))
		if why != "" {
			return tmpl, "builds the release tool, but the job " + why
		}
		if matchVerifyBuild(words, toolPath) != "" {
			return tmpl, "the command is not the build template `" + tmpl.Shape() + "` for the job's tool checkout " + quote(toolPath)
		}
		if strings.TrimSpace(s.env[TemplateEnvGoWork.String()]) != VerifyEnvGoWork.Value() {
			return tmpl, "builds the tool without " + TemplateEnvGoWork.String() + ": " + VerifyEnvGoWork.Value() + ", so a go.work file in a parent directory could replace the tool's modules"
		}
		return tmpl, ""
	}
	if literalAt(words, 0) != cmdGit {
		return "", "the command is none of the plumbing templates"
	}
	if literalAt(words, 1) == gitMergeBase {
		tmpl := PlumbingCheckTagAncestor
		if !slices.Contains(plumbingFor(s.class), tmpl) {
			return tmpl, "a " + s.class.String() + " may not run the " + tmpl.String() + " plumbing template"
		}
		if literalAt(words, 2) != gitIsAncestor {
			return tmpl, "git merge-base runs " + quote(literalAt(words, 2)) + ", and the template takes only " + gitIsAncestor
		}
		return tmpl, s.matchCheckTag(words)
	}
	if literalAt(words, 1) != gitFetch {
		return "", "the command is none of the plumbing templates"
	}
	rest := words[2:]
	if literalAt(rest, 0) == gitFlagNoTags {
		rest = rest[1:]
	}
	if len(rest) != 2 {
		return "", "git fetch names " + strconv.Itoa(len(rest)) + " operands, and the plumbing templates take exactly one bundle file and one refspec"
	}
	if why := checkPath(rest[0]); why != "" {
		return "", why
	}
	if file, _ := rest[0].literal(); !strings.HasSuffix(file, bundleSuffix) {
		return "", "git fetch reads " + quote(file) + ", which is not a " + bundleSuffix + " file"
	}
	tmpl := PlumbingFetchBundleBranch
	if strings.Contains(rest[1].raw, intent.TagRefPrefix) {
		tmpl = PlumbingFetchBundleTag
	}
	if !slices.Contains(plumbingFor(s.class), tmpl) {
		return tmpl, "a " + s.class.String() + " may not run the " + tmpl.String() + " plumbing template"
	}
	if tmpl == PlumbingFetchBundleTag {
		return tmpl, s.releaseTagSpec(rest[1])
	}
	if s.branch == "" {
		return tmpl, "the release config names no bot branch for the job's kind, so the job owns no branch"
	}
	spec, isLit := rest[1].literal()
	if !isLit {
		return tmpl, "the refspec " + quote(rest[1].raw) + " expands, and the template takes the job's own bot branch as literal text"
	}
	spec = strings.TrimPrefix(spec, "+")
	for _, ref := range []string{s.branch, intent.BranchRef(s.branch).String()} {
		if spec == ref+":"+ref {
			return tmpl, ""
		}
	}
	return tmpl, "the refspec " + quote(spec) + " does not fetch the job's own bot branch " + quote(s.branch) + " into itself"
}

// matchCheckTag checks one command against the tag-ancestor template: the
// fetched tag on one side and the commit the run checked out on the other.
func (s templateStep) matchCheckTag(words []templateWord) string {
	if len(words) != 5 {
		return "the command names " + strconv.Itoa(len(words)) + " words, and the template takes git merge-base " + gitIsAncestor + " and exactly two operands"
	}
	if !words[3].params(intent.TagRefPrefix, TemplateEnvTag.String(), "") {
		return "the tag operand " + quote(words[3].raw) + " is not \"refs/tags/${" + TemplateEnvTag.String() + "}\""
	}
	if !words[4].params("", runnerEnvSHA, "") {
		return "the run operand " + quote(words[4].raw) + " is not \"${" + runnerEnvSHA + "}\""
	}
	return s.plannerOutput(TemplateEnvTag, intent.OutputTag)
}

// matchPush checks a git push: the optional fixed credential helper, the
// switches, the remote, and the one refspec.
func (s templateStep) matchPush(words []templateWord, tmpl CredentialTemplate) string {
	i := 1
	if literalAt(words, 1) == gitConfigOption {
		if why := s.credentialHelper(words[2]); why != "" {
			return why
		}
		i = 3
	}
	i++ // push
	var operands []templateWord
	for ; i < len(words); i++ {
		w := words[i]
		if w.redirect {
			return "the push redirects its output"
		}
		lit, isLit := w.literal()
		if isLit && strings.HasPrefix(lit, "-") {
			switch lit {
			case gitFlagForceLease, gitFlagForce, gitFlagNoVerify:
				if tmpl == TemplatePushReleaseTag {
					return "the tag push passes " + quote(lit) + ", and a release tag is pushed once and never moved"
				}
				continue
			}
			return "the push passes option " + quote(lit) + ", which the template does not allow"
		}
		operands = append(operands, w)
	}
	if len(operands) != 2 {
		return "the push names " + strconv.Itoa(len(operands)) + " operands, and the template takes exactly the remote and one refspec"
	}
	if lit, _ := operands[0].literal(); lit != gitRemote {
		return "the push names remote " + quote(operands[0].raw) + ", and the template pushes only to " + gitRemote
	}
	if tmpl == TemplatePushReleaseTag {
		if s.class != credentialJobRelease {
			return "only the release job pushes the release tag"
		}
		return s.releaseTagSpec(operands[1])
	}
	return s.ownBranchRefspec(operands[1])
}

// hasEmptyLeaseArg reports whether any word after `git push` is a literal
// `--force-with-lease=<ref>:` with an empty expected value, routing create-only
// pushes to TemplatePushOwnBranchCreate.
func hasEmptyLeaseArg(words []templateWord) bool {
	for _, w := range words {
		if w.redirect {
			continue
		}
		lit, isLit := w.literal()
		if isLit && strings.HasPrefix(lit, gitFlagForceLease+"=") && strings.HasSuffix(lit, ":") {
			return true
		}
	}
	return false
}

// hasLeaseValueArg reports whether any word after `git push` begins with
// `--force-with-lease=`, routing explicit lease pushes to the exact-lease
// template while leaving bare `--force-with-lease` on TemplatePushOwnBranch.
func hasLeaseValueArg(words []templateWord) bool {
	for _, w := range words {
		if w.redirect || len(w.parts) == 0 || w.parts[0].kind != partLiteral {
			continue
		}
		if strings.HasPrefix(w.parts[0].text, gitFlagForceLease+"=") {
			return true
		}
	}
	return false
}

// ownBranchRefspec checks that a push refspec is one of the literal forms
// targeting the job's own configured bot branch.
func (s templateStep) ownBranchRefspec(w templateWord) string {
	spec, isLit := w.literal()
	if !isLit {
		return "the refspec " + quote(w.raw) + " expands, and the template takes the job's own bot branch as literal text"
	}
	for _, want := range []string{s.branch, headRef + ":" + s.branch, intent.BranchRef(s.branch).String(), headRef + ":" + intent.BranchRef(s.branch).String()} {
		if spec == want {
			return ""
		}
	}
	return "the refspec " + quote(spec) + " is not the job's own bot branch " + quote(s.branch)
}

// parseExactLeasePush checks the common structure of an exact-lease or
// create-only git push: optional fixed credential helper, exactly one
// `--force-with-lease=...` flag (with no --force, --no-verify, bare
// --force-with-lease, or other option), remote origin, and the explicit
// refspec `refs/heads/<branch>:refs/heads/<branch>`.
func (s templateStep) parseExactLeasePush(words []templateWord, tmpl CredentialTemplate) (templateWord, string, string) {
	i := 1
	if literalAt(words, 1) == gitConfigOption {
		if why := s.credentialHelper(words[2]); why != "" {
			return templateWord{}, "", why
		}
		i = 3
	}
	i++ // push
	var lease *templateWord
	var operands []templateWord
	for ; i < len(words); i++ {
		w := words[i]
		if w.redirect {
			return templateWord{}, "", "the push redirects its output"
		}
		if len(w.parts) > 0 && w.parts[0].kind == partLiteral && strings.HasPrefix(w.parts[0].text, "-") {
			if strings.HasPrefix(w.parts[0].text, gitFlagForceLease+"=") {
				if lease != nil {
					return templateWord{}, "", "the push passes " + gitFlagForceLease + " twice"
				}
				leaseWord := w
				lease = &leaseWord
				continue
			}
			return templateWord{}, "", "the push passes option " + quote(w.raw) + ", which the " + tmpl.String() + " template does not allow"
		}
		operands = append(operands, w)
	}
	if lease == nil {
		return templateWord{}, "", "the push passes no exact " + gitFlagForceLease + " lease"
	}
	if len(operands) != 2 {
		return templateWord{}, "", "the push names " + strconv.Itoa(len(operands)) + " operands, and the template takes exactly the remote and one refspec"
	}
	if lit, _ := operands[0].literal(); lit != gitRemote {
		return templateWord{}, "", "the push names remote " + quote(operands[0].raw) + ", and the template pushes only to " + gitRemote
	}
	spec, isLit := operands[1].literal()
	if !isLit {
		return templateWord{}, "", "the refspec " + quote(operands[1].raw) + " expands, and the template takes the job's own bot branch as literal text"
	}
	branchRef := intent.BranchRef(s.branch).String()
	wantSpec := branchRef + ":" + branchRef
	if spec != wantSpec {
		return templateWord{}, "", "the refspec " + quote(spec) + " is not the job's own bot branch refspec " + quote(wantSpec)
	}
	return *lease, branchRef, ""
}

// matchPushLease checks an exact-lease git push: optional fixed credential
// helper, exactly one `--force-with-lease=refs/heads/<branch>:${EXPECTED_HEAD}`
// flag (with no --force, --no-verify, bare --force-with-lease, or other option),
// remote origin, and the explicit refspec `refs/heads/<branch>:refs/heads/<branch>`.
// exactLeaseFault checks the workflow that supplies EXPECTED_HEAD.
func (s templateStep) matchPushLease(words []templateWord) string {
	lease, branchRef, why := s.parseExactLeasePush(words, TemplatePushOwnBranchLease)
	if why != "" {
		return why
	}
	wantPrefix := gitFlagForceLease + "=" + branchRef + ":"
	if len(lease.parts) != 2 ||
		lease.parts[0].kind != partLiteral || lease.parts[0].text != wantPrefix ||
		lease.parts[1].kind != partParam || lease.parts[1].text != TemplateEnvExpectedHead.String() {
		return "the lease " + quote(lease.raw) + " is not \"" + wantPrefix + "${" + TemplateEnvExpectedHead.String() + "}\""
	}
	return ""
}

// matchPushCreate checks a create-only git push: optional fixed credential
// helper, exactly one `--force-with-lease=refs/heads/<branch>:` flag (with no
// --force, --no-verify, bare --force-with-lease, or other option), no
// EXPECTED_HEAD in the step env, remote origin, and the explicit refspec
// `refs/heads/<branch>:refs/heads/<branch>`. createLeaseFault checks the
// workflow that proves branch absence via bootstrap == 'true'.
func (s templateStep) matchPushCreate(words []templateWord) string {
	branchRef := intent.BranchRef(s.branch).String()
	if _, set := s.env[TemplateEnvExpectedHead.String()]; set {
		return TemplateEnvExpectedHead.String() + " must not be set in the step env for " + TemplatePushOwnBranchCreate.String() + "; for an update push, the lease is not \"" + gitFlagForceLease + "=" + branchRef + ":${" + TemplateEnvExpectedHead.String() + "}\""
	}
	lease, _, why := s.parseExactLeasePush(words, TemplatePushOwnBranchCreate)
	if why != "" {
		return why
	}
	wantLease := gitFlagForceLease + "=" + branchRef + ":"
	if lit, isLit := lease.literal(); !isLit || lit != wantLease {
		return "the lease " + quote(lease.raw) + " is not \"" + wantLease + "\""
	}
	return ""
}

// expectedHeadOutput checks that EXPECTED_HEAD is mapped from
// ${{ needs.<prepare>.outputs.expected_head }} where <prepare> is one direct
// needed job whose outputs.expected_head is declared from one of its own step
// outputs. TemplatePushOwnBranchLease is scoped to updates with a non-empty
// expectation (guarded at the push step by exactLeaseFault); separate
// branch-creation support needs its own explicit absence proof and empty lease.
func (s templateStep) expectedHeadOutput() (string, *yaml.Node, *yaml.Node, string) {
	raw, set := s.env[TemplateEnvExpectedHead.String()]
	if !set || strings.TrimSpace(raw) == "" {
		return "", nil, nil, TemplateEnvExpectedHead.String() + " is not set in the step env; bind it from a direct needed preparation job's declared " + expectedHeadOutputName + " output"
	}
	expr := soleExpression(raw)
	m := outputRead.FindStringSubmatch(expr)
	if m == nil || m[1] != "needs" {
		return "", nil, nil, TemplateEnvExpectedHead.String() + " is " + quote(raw) + ", which is not ${{ needs.<prepare>.outputs." + expectedHeadOutputName + " }}"
	}
	needs, err := needsList(s.job)
	if err != nil || !slices.Contains(needs, m[2]) {
		return "", nil, nil, TemplateEnvExpectedHead.String() + " reads needs." + m[2] + ", which is not a job this job directly needs"
	}
	if m[3] != expectedHeadOutputName {
		return "", nil, nil, TemplateEnvExpectedHead.String() + " reads jobs." + m[2] + "'s " + m[3] + " output instead of " + expectedHeadOutputName
	}
	prepStep, _, ok := resolveOutput(s.doc, s.job, expr)
	if !ok || prepStep == nil {
		return "", nil, nil, TemplateEnvExpectedHead.String() + " reads jobs." + m[2] + "'s " + expectedHeadOutputName + " output, which is not declared on jobs." + m[2] + " from one of its own step outputs"
	}
	return m[2], jobNode(s.doc, m[2]), prepStep, ""
}

// leaseFaultWording parameterizes the failure-masking messages shared between
// TemplatePushOwnBranchLease (update path) and TemplatePushOwnBranchCreate
// (create path).
type leaseFaultWording struct {
	pushKind     string
	statusImpact string
	resultImpact string
}

var (
	exactLeaseWording = leaseFaultWording{
		pushKind:     "a stale-lease push failure",
		statusImpact: "so an empty " + TemplateEnvExpectedHead.String() + " from a skipped preparation job could be conflated with branch absence",
		resultImpact: "so a skipped preparation job could supply an empty " + TemplateEnvExpectedHead.String(),
	}
	createLeaseWording = leaseFaultWording{
		pushKind:     "a branch creation failure",
		statusImpact: "so branch creation could run without a successful preparation job's " + bootstrapOutputName + " output",
		resultImpact: "so branch creation could run without a successful preparation job's " + bootstrapOutputName + " output",
	}
)

// leaseIfFault rejects job or step conditions that turn off GitHub's implicit
// success() check or inspect a needed job's result, which could let a skipped
// preparation job bypass the lease or bootstrap guard.
func leaseIfFault(scope, cond string, wording leaseFaultWording) string {
	if fns := statusFunctionsIn(cond); len(fns) > 0 {
		return scope + "'s if calls the status function " + fns[0].Call() + ", which turns off GitHub's implicit success() check, " + wording.statusImpact
	}
	if needsResultRead.MatchString(cond) {
		return scope + "'s if reads a needed job's result instead of relying on GitHub's implicit success() check, " + wording.resultImpact
	}
	return ""
}

// credentialHelper checks the complete raw -c word, including the single
// quotes. The fixed helper is the only shell-valued config the policy accepts.
func (s templateStep) credentialHelper(w templateWord) string {
	bad := "the git -c value " + quote(w.raw) + " is not the fixed credential helper " + gitCredentialHelper
	if w.redirect || w.raw != gitCredentialHelper {
		return bad
	}
	if _, set := s.env[TemplateEnvAppToken.String()]; !set {
		return bad + ": " + TemplateEnvAppToken.String() + " is not set in the step env"
	}
	return ""
}

// releaseTagSpec checks a tag refspec: exactly
// "refs/tags/${TAG}:refs/tags/${TAG}", with TAG mapped from the planner's
// tag output. Both sides are written out because git splits a refspec at
// its last ':': a ':' smuggled into TAG then leaves a source that names no
// ref, and the command fails, instead of retargeting a single-sided
// refspec at another ref.
func (s templateStep) releaseTagSpec(w templateWord) string {
	p := w.parts
	tag := TemplateEnvTag.String()
	if len(p) != 4 ||
		p[0].kind != partLiteral || p[0].text != intent.TagRefPrefix ||
		p[1].kind != partParam || p[1].text != tag ||
		p[2].kind != partLiteral || p[2].text != ":"+intent.TagRefPrefix ||
		p[3].kind != partParam || p[3].text != tag {
		return "the tag refspec " + quote(w.raw) + " is not \"" + intent.TagRefPrefix + "${" + tag + "}:" + intent.TagRefPrefix + "${" + tag + "}\""
	}
	return s.plannerOutput(TemplateEnvTag, intent.OutputTag)
}

// plannerOutput checks that an env name carries exactly one planner output:
// ${{ steps.<plan>.outputs.<key> }}, or ${{ needs.<job>.outputs.<name> }}
// where that job maps <name> from exactly that step output, and <plan> runs
// the planner.
func (s templateStep) plannerOutput(env TemplateEnv, key intent.OutputKey) string {
	expr := soleExpression(s.env[env.String()])
	step, gotKey, ok := resolveOutput(s.doc, s.job, expr)
	if !ok || gotKey != key.String() {
		return env.String() + " is " + quote(s.env[env.String()]) + ", which is not " + stepOutput("<plan>", key) + " or a needs output mapped from it"
	}
	if !planRunner.MatchString(stepRunText(step)) {
		return env.String() + " reads steps." + stepID(step) + ", which does not run " + intent.ProgramName + " " + intent.CommandPlan.String()
	}
	return ""
}

// outputRead matches one step output read or one needs output read, alone,
// and captures the context, the step or job id, and the output name.
var outputRead = regexp.MustCompile(`^(steps|needs)\.(` + stepIDPattern + `)\.outputs\.([A-Za-z0-9_-]+)$`)

// resolveOutput follows an expression body to the step output it reads:
// steps.<id>.outputs.<key> in the job itself, or needs.<job>.outputs.<name>
// where <job> is one of the job's needs and maps <name> from exactly one of
// its own step outputs. It returns that step and the output key.
func resolveOutput(doc, job *yaml.Node, expr string) (*yaml.Node, string, bool) {
	m := outputRead.FindStringSubmatch(expr)
	if m == nil {
		return nil, "", false
	}
	if m[1] == "steps" {
		for _, step := range stepsOf(job) {
			if stepID(step) == m[2] {
				return step, m[3], true
			}
		}
		return nil, "", false
	}
	needs, err := needsList(job)
	if err != nil || !slices.Contains(needs, m[2]) {
		return nil, "", false
	}
	producer := jobNode(doc, m[2])
	mapped := mappingValue(mappingValue(producer, "outputs"), m[3])
	if mapped == nil {
		return nil, "", false
	}
	n := outputRead.FindStringSubmatch(soleExpression(mapped.Value))
	if n == nil || n[1] != "steps" {
		return nil, "", false
	}
	for _, step := range stepsOf(producer) {
		if stepID(step) == n[2] {
			return step, n[3], true
		}
	}
	return nil, "", false
}

// soleExpression returns the body of a value that is exactly one ${{ }}
// expression, trimmed, or "".
func soleExpression(value string) string {
	v := strings.TrimSpace(value)
	if !strings.HasPrefix(v, "${{") || !strings.HasSuffix(v, "}}") {
		return ""
	}
	body := v[3 : len(v)-2]
	if strings.Contains(body, "}}") || strings.Contains(body, "${{") {
		return ""
	}
	return strings.TrimSpace(body)
}

// flagKind is what one gh flag takes.
type flagKind int

const (
	// flagSwitch takes no value.
	flagSwitch flagKind = iota + 1
	// flagText takes quoted text: literals and non-credential env names.
	flagText
	// flagLiteral takes one literal word.
	flagLiteral
	// flagPath takes one literal relative file path.
	flagPath
	// flagRepo takes the repository.
	flagRepo
	// flagSwitchValue is a switch that may carry =<value>.
	flagSwitchValue
)

// flagSpec maps each flag a template takes to its kind.
type flagSpec map[string]flagKind

func releaseFlags() flagSpec {
	return flagSpec{
		"--repo": flagRepo, "-R": flagRepo,
		"--title": flagText, "-t": flagText,
		"--notes": flagText, "-n": flagText,
		"--notes-file": flagPath, "-F": flagPath,
		ghFlagDraft: flagSwitchValue, "--prerelease": flagSwitchValue, "--latest": flagSwitchValue,
	}
}

// parsedFlags is one command's flags and positional words after the fixed
// leading words.
type parsedFlags struct {
	flags      map[string]templateWord
	positional []templateWord
}

// parseFlags reads the words after a gh subcommand against the template's
// flag spec: each flag at most once, every value checked by its kind, no
// flag outside the spec, and no redirection. After "--" every word is
// positional.
func (s templateStep) parseFlags(words []templateWord, spec flagSpec) (parsedFlags, string) {
	out := parsedFlags{flags: map[string]templateWord{}}
	ended := false
	for i := 0; i < len(words); i++ {
		w := words[i]
		if w.redirect {
			return out, "the command redirects its output, which the template does not allow there"
		}
		lead := ""
		if len(w.parts) > 0 && w.parts[0].kind == partLiteral {
			lead = w.parts[0].text
		}
		if !ended {
			if lit, ok := w.literal(); ok && lit == endOfOptions {
				ended = true
				continue
			}
		}
		if ended || !strings.HasPrefix(lead, "-") {
			out.positional = append(out.positional, w)
			continue
		}
		_, isLit := w.literal()
		name, _, attached := strings.Cut(lead, "=")
		if !isLit && !attached {
			return out, "the flag word " + quote(w.raw) + " expands"
		}
		kind, ok := spec[name]
		if !ok {
			return out, "the command passes " + quote(w.raw) + ", which the template does not take"
		}
		if _, dup := out.flags[name]; dup {
			return out, "the command passes " + name + " twice"
		}
		switch kind {
		case flagSwitch:
			if attached {
				return out, "the command passes " + name + " with a value"
			}
			out.flags[name] = w
		case flagSwitchValue:
			if attached {
				if why := s.checkSwitchValue(w, name); why != "" {
					return out, why
				}
			}
			out.flags[name] = w
		default:
			if attached {
				return out, "the command attaches a value to " + name + " with '='; pass the flag and its value as separate words"
			}
			if i+1 >= len(words) || words[i+1].redirect {
				return out, "the command passes " + name + " with no value"
			}
			i++
			if why := s.checkValue(words[i], kind, name); why != "" {
				return out, why
			}
			out.flags[name] = words[i]
		}
	}
	return out, ""
}

// checkSwitchValue checks the value after '=' of a switch that may carry
// one: true, false, or one double-quoted env name that carries no
// credential.
func (s templateStep) checkSwitchValue(w templateWord, name string) string {
	if lit, ok := w.literal(); ok {
		_, value, _ := strings.Cut(lit, "=")
		if value == "true" || value == "false" {
			return ""
		}
		return name + " carries " + quote(value) + ", which is neither true nor false"
	}
	if len(w.parts) == 2 && w.parts[0].text == name+"=" && w.parts[1].kind == partParam {
		return s.textParam(w.parts[1].text, name)
	}
	return name + " carries " + quote(w.raw) + ", which is neither true, false, nor one env name"
}

// checkValue checks one flag value by its kind.
func (s templateStep) checkValue(w templateWord, kind flagKind, name string) string {
	switch kind {
	case flagText:
		return s.checkText(w, name)
	case flagLiteral:
		if _, ok := w.literal(); !ok {
			return name + " takes literal text, and " + quote(w.raw) + " expands"
		}
	case flagPath:
		return checkPath(w)
	case flagRepo:
		return checkRepo(w)
	}
	return ""
}

// checkText accepts literal text and double-quoted env names that carry no
// credential.
func (s templateStep) checkText(w templateWord, name string) string {
	for _, p := range w.parts {
		if p.kind != partParam {
			continue
		}
		if why := s.textParam(p.text, name); why != "" {
			return why
		}
	}
	return ""
}

// textParam accepts an env name a text value may read: a template env name
// that carries no credential.
func (s templateStep) textParam(param, name string) string {
	env, err := ParseTemplateEnv(param)
	if err != nil {
		return name + " reads " + quote(param) + ", which is not one of the credential step env names (" + closedset.Join(AllTemplateEnvs, ", ") + ")"
	}
	if !env.allowedFor(s.class) {
		return name + " reads " + env.String() + ", which is not allowed for a " + s.class.String()
	}
	if env.carriesCredential() {
		return name + " reads the credential carrier " + env.String() + ", which would publish the credential"
	}
	return ""
}

// pathWord matches a literal relative file path.
var pathWord = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*$`)

func checkPath(w templateWord) string {
	lit, ok := w.literal()
	if !ok || !pathWord.MatchString(lit) || strings.Contains(lit, "..") {
		return "the file " + quote(w.raw) + " is not a literal relative path"
	}
	return ""
}

// repoWord matches a literal owner/name.
var repoWord = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func checkRepo(w templateWord) string {
	if lit, ok := w.literal(); ok && repoWord.MatchString(lit) {
		return ""
	}
	if len(w.parts) == 1 && w.parts[0].kind == partParam && w.parts[0].text == runnerEnvRepository {
		return ""
	}
	return "the repository " + quote(w.raw) + " is not owner/name or \"$" + runnerEnvRepository + "\""
}

// checkPRSelector accepts the job's own PR, named by the job's own bot
// branch from the release config. A PR number from a step or job output, or
// any literal number, could name any PR, so the App token could retitle,
// arm, disarm or close another PR; a title is release intent, so a wrong
// edit changes a version.
func (s templateStep) checkPRSelector(w templateWord) string {
	if lit, ok := w.literal(); ok && lit == s.branch {
		return ""
	}
	return "the PR " + quote(w.raw) + " is not the job's own bot branch " + quote(s.branch) + "; name the PR by its head branch, never by a number"
}

func (s templateStep) matchPRCreate(words []templateWord) string {
	f, why := s.parseFlags(words, flagSpec{
		ghFlagHead: flagLiteral, "--base": flagLiteral, "-B": flagLiteral,
		"--title": flagText, "-t": flagText, "--body": flagText, "-b": flagText,
	})
	if why != "" {
		return why
	}
	if len(f.positional) != 0 {
		return "gh pr create takes no positional words"
	}
	head, ok := f.flags[ghFlagHead]
	if !ok {
		return "gh pr create names no " + ghFlagHead + ", so the head branch is whatever is checked out"
	}
	if lit, _ := head.literal(); lit != s.branch {
		return "gh pr create opens from " + quote(head.raw) + ", not the job's own bot branch " + quote(s.branch)
	}
	return ""
}

func (s templateStep) matchPRSelectorCommand(words []templateWord, spec flagSpec) string {
	f, why := s.parseFlags(words, spec)
	if why != "" {
		return why
	}
	if len(f.positional) != 1 {
		return "the command names " + strconv.Itoa(len(f.positional)) + " PRs, and the template takes exactly the job's own PR"
	}
	return s.checkPRSelector(f.positional[0])
}

func (s templateStep) matchPRMerge(words []templateWord) string {
	f, why := s.parseFlags(words, flagSpec{
		ghFlagAuto: flagSwitch, ghFlagDisableAuto: flagSwitch,
		"--squash": flagSwitch, "-s": flagSwitch, "--merge": flagSwitch, "-m": flagSwitch, "--rebase": flagSwitch, "-r": flagSwitch,
	})
	if why != "" {
		return why
	}
	_, auto := f.flags[ghFlagAuto]
	_, disable := f.flags[ghFlagDisableAuto]
	methods := len(f.flags) - btoi(auto) - btoi(disable)
	switch {
	case auto == disable:
		return "gh pr merge passes neither or both of " + ghFlagAuto + " and " + ghFlagDisableAuto + "; a merge without " + ghFlagAuto + " would land the PR outside the merge queue"
	case disable && methods > 0:
		return "gh pr merge " + ghFlagDisableAuto + " passes a merge method"
	case methods > 1:
		return "gh pr merge passes more than one merge method"
	}
	if len(f.positional) != 1 {
		return "gh pr merge names " + strconv.Itoa(len(f.positional)) + " PRs, and the template takes exactly the job's own PR"
	}
	return s.checkPRSelector(f.positional[0])
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// graphQLFieldName matches a GraphQL variable name.
var graphQLFieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// graphQLOperation matches the leading keyword of a GraphQL document.
var graphQLOperation = regexp.MustCompile(`^\s*query\b`)

// graphQLWrite matches an operation keyword that writes or streams.
var graphQLWrite = regexp.MustCompile(`(?i)\b(mutation|subscription)\b`)

func (s templateStep) matchQueueRead(words []templateWord) string {
	query := ""
	for i := 0; i < len(words); i++ {
		w := words[i]
		if w.redirect {
			if w.raw != ">" {
				return "the queue read uses " + quote(w.raw) + "; it takes only -F/-f name=value fields and one stdout redirection"
			}
			if i+2 != len(words) {
				return "the queue read redirects to more than one file"
			}
			if why := checkPath(words[i+1]); why != "" {
				return why
			}
			break
		}
		lit, _ := w.literal()
		raw := false
		switch lit {
		case "-f", "--raw-field":
			raw = true
		case "-F", "--field":
		default:
			return "the queue read passes " + quote(w.raw) + "; it takes only -F/-f name=value fields and one stdout redirection"
		}
		if i+1 >= len(words) {
			return "the queue read passes " + lit + " with no field"
		}
		i++
		field, ok := words[i].literal()
		if !ok {
			return "the queue read field " + quote(words[i].raw) + " expands; GraphQL fields are literal text (gh fills {owner} and {repo})"
		}
		name, value, hasValue := strings.Cut(field, "=")
		if !hasValue || !graphQLFieldName.MatchString(name) {
			return "the queue read field " + quote(field) + " is not name=value"
		}
		if !raw && strings.HasPrefix(value, "@") {
			return "the queue read field " + name + " reads a file"
		}
		if name == graphQLQueryField {
			if !raw {
				return "the queue read passes its query with -F, which can read it from a file; pass -f query='...'"
			}
			if query != "" {
				return "the queue read passes two queries"
			}
			query = value
		}
	}
	switch {
	case query == "":
		return "the queue read passes no -f query='...'"
	case !graphQLOperation.MatchString(query) || graphQLWrite.MatchString(query):
		return "the GraphQL document is not one query: it must open with 'query' and name no mutation or subscription"
	case !strings.Contains(query, graphQLMergeQueue):
		return "the GraphQL query does not read " + graphQLMergeQueue
	}
	return ""
}

// matchReleaseView permits a plain view of the triggering tag's Release.
// The --json/--jq form that judged a release's completeness in jq is
// retired: release-publish verifies the release itself, by id, against the
// exact local manifest.
func (s templateStep) matchReleaseView(words []templateWord) string {
	spec := flagSpec{"--repo": flagRepo, "-R": flagRepo, "--json": flagLiteral, "--jq": flagLiteral}
	f, why := s.parseFlags(words, spec)
	if why != "" {
		return why
	}
	_, hasJSON := f.flags["--json"]
	_, hasJQ := f.flags["--jq"]
	if hasJSON || hasJQ {
		return "gh release view --json/--jq is retired from credential jobs: " + TemplateReleasePublish.String() + " verifies the release by id against the exact local assets; run " + releasePublishShape
	}
	return s.matchRelease(words, flagSpec{"--repo": flagRepo, "-R": flagRepo}, false)
}

// matchRelease checks a gh release view, edit, or create on the triggering
// tag. create additionally requires --verify-tag, so gh refuses to create a
// tag that does not exist.
func (s templateStep) matchRelease(words []templateWord, spec flagSpec, create bool) string {
	f, why := s.parseFlags(words, spec)
	if why != "" {
		return why
	}
	if len(f.positional) == 0 || (!create && len(f.positional) != 1) {
		return "the command names " + strconv.Itoa(len(f.positional)) + " tags, and the template takes exactly the triggering tag"
	}
	if create {
		if _, ok := f.flags[ghFlagVerifyTag]; !ok {
			return "gh release create does not pass " + ghFlagVerifyTag + ", so it would create the tag when it is missing"
		}
		if len(f.positional) > 1 {
			return "gh release create names assets, which is retired: release assets reach a Release only through " + TemplateReleasePublish.String() + ", which creates the draft, uploads, verifies and publishes by release id; run " + releasePublishShape
		}
	}
	if !s.triggeringTag(f.positional[0]) {
		return "the tag " + quote(f.positional[0].raw) + " is not the triggering tag: pass \"$" + runnerEnvRefName + "\", or \"${" + TemplateEnvTag.String() + "}\" with " + TemplateEnvTag.String() + " mapped from ${{ " + triggeringRefName + " }}"
	}
	return ""
}

// triggeringTag accepts the tag that triggered the workflow:
// "$GITHUB_REF_NAME" when no env overrides it, or "$TAG" with TAG mapped
// from ${{ github.ref_name }} in the step, job or workflow env. The
// workflow runs only on a tag under the release prefix, so the value never
// starts with '-'.
func (s templateStep) triggeringTag(w templateWord) bool {
	if len(w.parts) != 1 || w.parts[0].kind != partParam {
		return false
	}
	switch name := w.parts[0].text; name {
	case runnerEnvRefName:
		_, overridden := s.env[runnerEnvRefName]
		return !overridden
	case TemplateEnvTag.String():
		return soleExpression(s.env[name]) == triggeringRefName
	}
	return false
}
