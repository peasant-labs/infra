package policy

import (
	"fmt"
	"slices"

	"github.com/peasant-labs/infra/tools/release/internal/closedset"
	"github.com/peasant-labs/infra/tools/release/internal/intent"
	regexp "github.com/wasilibs/go-re2"
	"gopkg.in/yaml.v3"
)

// QueueRule names one merge-queue workflow rule the shared checker applies to
// every repo. The set is closed: adding a rule is a contract change, so callers
// compare against these constants rather than bare strings and diagnostics
// carry the member that fired.
//
// Each member names the workflow shape it pins: which workflows trigger on
// the merge queue and report unfiltered, how the release job gates every
// write on the planner's action, how the title guard stays honest, how range
// readers take the floor, how every credential stays in the listed jobs and
// runs only closed templates there, and how the tool pin, the cut button,
// and the title checks stay exact.
// Required-contexts entries must resolve, and the operator compares the
// printed list with the ruleset. The token rule and the classify rule keep
// one classifier, no branch literals, and the ref checked before the App key
// exists, and the tool-call rule holds every invocation to the CLI's flags.
type QueueRule string

const (
	// QueueRuleRequiredContexts pins every required check the merge queue waits
	// on: each entry names a workflow file in the workflows directory and the
	// job inside it that reports the context. The checker returns the list for
	// the operator to compare against the queue ruleset.
	QueueRuleRequiredContexts QueueRule = "required-contexts"
	// QueueRuleMergeGroup requires every workflow that owns a required context
	// to trigger on merge_group as well as on pull_request.
	QueueRuleMergeGroup QueueRule = "merge-group-on-required-workflows"
	// QueueRuleConcurrency requires every workflow that owns a required context
	// to key its concurrency group on the ref or the run id, and to cancel
	// in-progress runs only for pull_request. A group keyed only on the PR
	// number is empty on a merge group, so every group build would share one
	// group and cancel all but one pending run.
	QueueRuleConcurrency QueueRule = "required-workflows-concurrency-per-ref"
	// QueueRuleReleaseActions gates every step of the release job that can
	// write on the action the tool printed in the same run, in the canonical
	// verdict form. A tool output is not a gate by itself: a needs edge is
	// satisfied by any job that succeeds and an exit 0 in one step does not
	// stop the next step.
	QueueRuleReleaseActions QueueRule = "release-actions-gated"
	// QueueRuleTitleGuard keeps the title guard honest: the guard job carries
	// no job-level if and no continue-on-error key at the job or on any step,
	// and the guard workflow never reads the pull-request action or the
	// changed-file list. A run that ends green without checking would replace
	// a red run, and a body edit does not change the head commit.
	QueueRuleTitleGuard QueueRule = "title-guard-no-early-success"
	// QueueRuleRangeFloor requires every workflow step that reads a commit
	// range to pass the recovery floor from its repository variable, so a
	// subject the tool cannot parse leaves parsing everywhere at once.
	QueueRuleRangeFloor QueueRule = "range-readers-take-the-floor"
	// QueueRuleTokenReadOnly holds the default workflow token to reads:
	// every workflow and every job declares permissions; every scope is read
	// or none, except id-token write (OIDC publishing, no ref) and contents
	// write in the workflow that runs only on a pushed release tag; and
	// every actions/checkout sets persist-credentials: false.
	QueueRuleTokenReadOnly QueueRule = "default-token-read-only"
	// QueueRuleCredentialScope keeps every credential (the minted App token,
	// the secrets that mint it, a default token that can write) inside the
	// release job, the listed bot jobs and the publish jobs, and there only
	// in the mint step's inputs and the env of a run step: never a workflow
	// or job env, a job output, a reusable workflow, an action's inputs, or
	// a run block's text.
	QueueRuleCredentialScope QueueRule = "credentials-stay-in-listed-jobs"
	// QueueRuleCredentialActions holds every job that may hold a credential
	// to the allowed actions, each pinned to a 40-hex commit, with no
	// reusable workflow and no container.
	QueueRuleCredentialActions QueueRule = "credential-jobs-use-pinned-actions"
	// QueueRuleCredentialTemplates holds every step that receives a
	// credential to exactly one command from the closed template set its
	// job may run, built from the release config and the job's own bot kind.
	// It also resolves each listed job's bot branch: a kind the config does
	// not name, or a kind two jobs claim, is reported here.
	QueueRuleCredentialTemplates QueueRule = "credential-steps-run-one-template"
	// QueueRuleCredentialJobShape holds every job that may hold a credential
	// to allowed actions, plumbing templates and credential templates: no
	// general step, no service container, no working directory, an
	// environment of template env names only, and a handoff from the jobs it
	// needs through job outputs and artifacts alone.
	QueueRuleCredentialJobShape QueueRule = "credential-jobs-run-no-general-steps"
	// QueueRuleReleaseAssets holds a publish job that publishes release
	// assets to the one publisher: a pinned infra checkout, setup-go, the
	// tool build, the build job's release-dist download and one
	// release-intent publish-release, in that order, with no if and no
	// continue-on-error, and no other release command. The id is kept from
	// the retired gh release create form.
	QueueRuleReleaseAssets QueueRule = "release-assets-one-atomic-create"
	// QueueRuleTagVerified requires every job of a tag-triggered workflow
	// that can publish (contents or id-token write) to need a job without a
	// credential that runs release-intent verify-tag on the triggering tag
	// and the default branch. A tag push needs only a write to refs/tags/,
	// so nothing may publish a tag before the tool has checked it.
	QueueRuleTagVerified QueueRule = "tag-publish-verifies-the-tag"
	// QueueRuleReleaseTagBoundary requires the release job that pushes a tag
	// to run where its own condition proves the run is on the default branch,
	// and to prove the tag's commit is the run's commit or an ancestor of it
	// before the tag push, under the same if as the push. A tag-triggered
	// publish workflow runs from the tagged commit, so the tag has to be
	// checked before it leaves the only job that can write it.
	QueueRuleReleaseTagBoundary QueueRule = "release-tag-checked-before-push"
	// QueueRuleTokenMint requires every job that mints the releaser App token
	// to check that github.ref is the default branch, in a job-level or
	// mint-step if, and to mint only when tag mode is on. A dispatch on any
	// branch would otherwise run that branch's workflow file with the App key.
	QueueRuleTokenMint QueueRule = "token-mint-ref-check"
	// QueueRuleUnfiltered requires every workflow that owns a required context
	// to run on every pull_request and merge_group event: no paths,
	// paths-ignore, or branches-ignore filter that could skip the check the
	// queue waits on.
	QueueRuleUnfiltered QueueRule = "required-workflows-unfiltered"
	// QueueRuleMergeGate requires the aggregator job that always reports so a
	// change touching no heavy path is never stuck in the queue: it carries
	// if: always() and a needs list.
	QueueRuleMergeGate QueueRule = "merge-gate-always-reports"
	// QueueRuleTitles requires that no run or env block interpolates a PR
	// title or a commit message expression: titles are untrusted input.
	QueueRuleTitles QueueRule = "titles-never-interpolated"
	// QueueRuleCutRelease requires the cut-release job to trigger only on
	// workflow_dispatch, to take its level from a choice of exactly patch and
	// minor, and to write only when tag mode is on.
	QueueRuleCutRelease QueueRule = "cut-release-is-dispatch-only"
	// QueueRuleToolPin requires every checkout of the tool to name a 40-hex
	// commit, and all of them in one repo to name the same commit.
	QueueRuleToolPin QueueRule = "tool-pin-is-a-sha"
	// QueueRuleClassify requires workflows to call the shared classifier
	// instead of comparing a bot branch literal: no if or run compares == or
	// != against a configured bot branch, and the guard workflow invokes the
	// classifier to tell the release PR apart.
	QueueRuleClassify QueueRule = "bot-branch-via-classify"
	// QueueRuleToolCalls requires every release tool invocation in every
	// workflow to name an implemented command, to pass only flags that
	// command takes, and to pass every flag it requires, read from the shared
	// CLI vocabulary the tool parses its own arguments with. A call that
	// fails this fails at run time, after the check passed.
	QueueRuleToolCalls QueueRule = "tool-calls-match-the-cli"
	// QueueRuleInheritVerdict holds a repository that opts into verdict
	// inheritance to a shape the tool can read back: the aggregator needs the
	// full-suite job and a job that runs inherit-verdict with checks and
	// actions read, the full-suite job has a literal name, and the aggregator
	// ends with one marker step per recorded verdict source.
	QueueRuleInheritVerdict QueueRule = "inherited-verdicts-are-recorded"
	// QueueRulePrivateNpm keeps global npm installs out of the shared runner
	// tool cache.
	QueueRulePrivateNpm QueueRule = "npm-installs-use-private-prefix"
)

// AllQueueRules is the canonical ordered closed set, used by generators and
// boundary validators.
var AllQueueRules = []QueueRule{
	QueueRuleRequiredContexts,
	QueueRuleMergeGroup,
	QueueRuleConcurrency,
	QueueRuleReleaseActions,
	QueueRuleTitleGuard,
	QueueRuleRangeFloor,
	QueueRuleTokenReadOnly,
	QueueRuleCredentialScope,
	QueueRuleCredentialActions,
	QueueRuleCredentialTemplates,
	QueueRuleCredentialJobShape,
	QueueRuleReleaseAssets,
	QueueRuleTagVerified,
	QueueRuleReleaseTagBoundary,
	QueueRuleTokenMint,
	QueueRuleUnfiltered,
	QueueRuleMergeGate,
	QueueRuleTitles,
	QueueRuleCutRelease,
	QueueRuleToolPin,
	QueueRuleClassify,
	QueueRuleToolCalls,
	QueueRuleInheritVerdict,
	QueueRulePrivateNpm,
}

// String renders the rule for diagnostic messages and CLI output.
func (r QueueRule) String() string { return string(r) }

// IsValid reports whether the rule is one of the known members.
func (r QueueRule) IsValid() bool { return slices.Contains(AllQueueRules, r) }

// ParseQueueRule maps a rule name to its member. Any other name is refused,
// never mapped to a nearby rule.
func ParseQueueRule(name string) (QueueRule, error) {
	return closedset.Parse(AllQueueRules, name, closedset.Context{
		Set:   "merge-queue rule",
		Where: "policy.ParseQueueRule",
		When:  "reading a rule name for a diagnostic or a test case",
		Means: "a rule name selects which check a diagnostic or a test case belongs to, so an unknown name selects none",
	})
}

// UnmarshalText parses a rule name at a decoding boundary, so a document
// that names a rule holds a member or fails to load.
func (r *QueueRule) UnmarshalText(text []byte) error {
	rule, err := ParseQueueRule(string(text))
	if err != nil {
		return err
	}
	*r = rule
	return nil
}

// Diagnostic is one merge-queue policy violation. Rule names the closed rule
// that fired; Workflow names the file carrying the fault (empty for a fault in
// the policy itself); Job names the offending job when the fault is scoped to
// one; Message states what is wrong, where, why it matters, and how to fix it.
type Diagnostic struct {
	Rule     QueueRule
	Workflow string
	Job      string
	Message  string
}

// RequiredContext is one required check the merge queue waits on: the context
// name the ruleset requires, the workflow file that reports it, and the job
// inside that file. Aggregator marks the job that always reports so a
// docs-only change is never stuck in the queue; Guard marks the title-guard
// job that must run the full check on every event with no early exit;
// GuardJob names the title-guard job inside an aggregator's workflow when a
// repository exposes a single required merge-gate instead of a separate
// title-guard context.
type RequiredContext struct {
	Context    string `yaml:"context"`
	Workflow   string `yaml:"workflow"`
	Job        string `yaml:"job"`
	Aggregator bool   `yaml:"aggregator"`
	Guard      bool   `yaml:"guard"`
	GuardJob   string `yaml:"guard_job"`
}

// guardJobIDPattern matches one literal GitHub Actions job id.
var guardJobIDPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// ReleaseJobRule locates the release job: the workflow file and job that carry
// out the one action the planner prints, and the ordered pre-tag step ids the
// canonical verdict reads. The release PR's head branch is not named here: it
// comes from the release config's bot_branches release entry, the one source,
// resolved by the checker.
type ReleaseJobRule struct {
	Workflow    string       `yaml:"workflow"`
	Job         string       `yaml:"job"`
	PreTagSteps []PreTagStep `yaml:"pre_tag_steps"`
}

type PreTagCheck string

const (
	PreTagCheckConfig    PreTagCheck = "config"
	PreTagCheckWorkflows PreTagCheck = "workflows"
	PreTagCheckContract  PreTagCheck = "contract"
	PreTagCheckFreeze    PreTagCheck = "freeze"
)

var AllPreTagChecks = []PreTagCheck{PreTagCheckConfig, PreTagCheckWorkflows, PreTagCheckContract, PreTagCheckFreeze}

func (c PreTagCheck) IsValid() bool  { return slices.Contains(AllPreTagChecks, c) }
func (c PreTagCheck) String() string { return string(c) }

type PreTagStep struct {
	ID    string      `yaml:"id"`
	Check PreTagCheck `yaml:"check"`
}

func (s *PreTagStep) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("pre_tag_steps entry must be a mapping {id, check}, not a bare string")
	}
	seen := map[string]bool{}
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if seen[key.Value] {
			return fmt.Errorf("duplicate pre_tag_steps key %q; use one {id, check} entry", key.Value)
		}
		seen[key.Value] = true
		switch key.Value {
		case "id":
			if err := value.Decode(&s.ID); err != nil {
				return err
			}
		case "check":
			if err := value.Decode(&s.Check); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown pre_tag_steps key %q; use {id, check}", key.Value)
		}
	}
	return nil
}

// BotJobRule locates one bot job that may push a branch: the workflow file,
// the job, and the bot kind whose branch it pushes. The branch itself is not
// named here: it comes from the release config's bot_branches entry for that
// kind, the one source, resolved by the checker.
type BotJobRule struct {
	Workflow string        `yaml:"workflow"`
	Job      string        `yaml:"job"`
	Kind     intent.PRKind `yaml:"kind"`
}

// CommentJobRule locates a job that may post evidence on the triggering PR.
// ReviewedScript and PATSecret are optional for a job using pr-comment. A job
// running a reviewed script names its literal repository path and the secret
// carrying the user token; the checker confines both.
type CommentJobRule struct {
	Workflow       string `yaml:"workflow"`
	Job            string `yaml:"job"`
	ReviewedScript string `yaml:"reviewed_script"`
	PATSecret      string `yaml:"pat_secret"`
}

// botKinds lists the bot PR kinds a bot job may claim: every closed kind
// except ordinary, which is not a bot PR, and release, which belongs to the
// release job. It is derived from the intent set, so a new kind is admitted
// here by membership, never by a restated list.
func botKinds() []intent.PRKind {
	var out []intent.PRKind
	for _, k := range intent.AllPRKinds {
		if k != intent.PRKindOrdinary && k != intent.PRKindRelease {
			out = append(out, k)
		}
	}
	return out
}

// botKindValid reports whether kind is a bot PR kind a bot job may claim.
func botKindValid(kind intent.PRKind) bool {
	return slices.Contains(botKinds(), kind)
}

// QueueSection is the body of a repo's merge-queue policy. Required must be
// non-empty; ReleaseJob is absent only in a repo with no release job, and
// BotJobs lists every other job that may push a branch. CommentJobs lists the
// jobs that may comment without owning a branch.
type QueueSection struct {
	Required       []RequiredContext   `yaml:"required"`
	ReleaseJob     *ReleaseJobRule     `yaml:"release_job"`
	BotJobs        []BotJobRule        `yaml:"bot_jobs"`
	CommentJobs    []CommentJobRule    `yaml:"comment_jobs"`
	InheritVerdict *InheritVerdictRule `yaml:"inherit_verdict"`
}

// InheritVerdictRule opts a repository into verdict inheritance: a
// release-only candidate inherits the merge-queue verdict its base commit
// recorded under the aggregator Context instead of running FullSuiteJob. The
// workflow is the aggregator's own; FullSuiteJob is a job id in it, whose
// check name the tool reads from that workflow file.
type InheritVerdictRule struct {
	Context      string `yaml:"context"`
	FullSuiteJob string `yaml:"full_suite_job"`
}

// validateQueueSection rejects a malformed queue section with an actionable
// error naming the entry and the fix. Semantic checks (a guard entry exists,
// one writer per bot branch, the workflow shapes) belong to the rule checker,
// which reports them as diagnostics; this only guards the structure a typo'd
// policy would otherwise silently disable.
func validateQueueSection(path string, queue QueueSection) error {
	prefix := "load queue policy: " + path + " queue"
	if len(queue.Required) == 0 {
		return fmt.Errorf("%s declares no required contexts during merge-queue policy validation. A queue section must list at least the title-guard context under 'required:'", prefix)
	}
	seen := make(map[string]bool, len(queue.Required))
	for i, req := range queue.Required {
		where := fmt.Sprintf("%s required[%d]", prefix, i)
		if req.Context == "" {
			return fmt.Errorf("%s has an empty context during merge-queue policy validation. Every required entry must set 'context:' to the check name the merge queue waits on", where)
		}
		if req.Workflow == "" {
			return fmt.Errorf("%s (context %q) has an empty workflow during merge-queue policy validation. Set 'workflow:' to the file in .github/workflows that reports it", where, req.Context)
		}
		if req.Job == "" {
			return fmt.Errorf("%s (context %q) has an empty job during merge-queue policy validation. Set 'job:' to the job in that file that reports the context", where, req.Context)
		}
		if seen[req.Context] {
			return fmt.Errorf("%s declares context %q twice during merge-queue policy validation. Each required context must appear once so the printed list compares exactly with the queue ruleset", where, req.Context)
		}
		if req.Guard && req.Aggregator {
			return fmt.Errorf("%s (context %q) sets both aggregator and guard during merge-queue policy validation. An aggregator job carries if: always() while a guard job carries no job-level if; set guard_job on the aggregator instead", where, req.Context)
		}
		if req.GuardJob != "" {
			if !req.Aggregator {
				return fmt.Errorf("%s (context %q) sets guard_job %q without aggregator: true during merge-queue policy validation. Set aggregator: true on the entry that gates the guard job, or declare the guard job as its own required entry with guard: true", where, req.Context, req.GuardJob)
			}
			if !guardJobIDPattern.MatchString(req.GuardJob) {
				return fmt.Errorf("%s (context %q) has an invalid guard_job %q during merge-queue policy validation. Name one literal job id in %s", where, req.Context, req.GuardJob, req.Workflow)
			}
			if req.GuardJob == req.Job {
				return fmt.Errorf("%s (context %q) names itself (%q) as guard_job during merge-queue policy validation. The aggregator carries if: always() and cannot be its own guard job; name the separate title-guard job it needs and enforces", where, req.Context, req.GuardJob)
			}
		}
		seen[req.Context] = true
	}
	if queue.ReleaseJob != nil {
		where := prefix + " release_job"
		if queue.ReleaseJob.Workflow == "" {
			return fmt.Errorf("%s has an empty workflow during merge-queue policy validation. Set 'workflow:' to the release workflow file", where)
		}
		if queue.ReleaseJob.Job == "" {
			return fmt.Errorf("%s has an empty job during merge-queue policy validation. Set 'job:' to the release job that carries out the planner's action", where)
		}
		seenSteps := map[string]bool{}
		for i, step := range queue.ReleaseJob.PreTagSteps {
			if step.ID == "" {
				return fmt.Errorf("%s pre_tag_steps[%d] is empty during merge-queue policy validation. Name the pre-tag step ids in verdict order, or drop the key when the repo has no pre-tag steps", where, i)
			}
			if !step.Check.IsValid() || seenSteps[step.ID] {
				return fmt.Errorf("%s pre_tag_steps[%d] has an unknown check %q or a duplicate id during merge-queue policy validation. Use distinct {id, check} entries with a check from %s", where, i, step.Check, closedset.Join(AllPreTagChecks, ", "))
			}
			seenSteps[step.ID] = true
		}
	}
	if rule := queue.InheritVerdict; rule != nil {
		where := prefix + " inherit_verdict"
		if _, ok := inheritAggregator(queue, rule); !ok {
			return fmt.Errorf("%s names context %q during merge-queue policy validation, which is no required entry marked aggregator: true. Name the aggregator context whose merge-queue verdict a release-only candidate inherits", where, rule.Context)
		}
		if rule.FullSuiteJob == "" {
			return fmt.Errorf("%s has an empty full_suite_job during merge-queue policy validation. Name the job id in the aggregator's workflow that runs the full suite", where)
		}
	}
	for i, bot := range queue.BotJobs {
		where := fmt.Sprintf("%s bot_jobs[%d]", prefix, i)
		if bot.Workflow == "" {
			return fmt.Errorf("%s has an empty workflow during merge-queue policy validation. Set 'workflow:' to the file holding the bot job", where)
		}
		if bot.Job == "" {
			return fmt.Errorf("%s has an empty job during merge-queue policy validation. Set 'job:' to the bot job that pushes its kind's branch", where)
		}
		if !botKindValid(bot.Kind) {
			return fmt.Errorf("%s names kind %q during merge-queue policy validation. A bot job claims one of the bot PR kinds (%s), so the checker can resolve its branch from the release config; the %s kind belongs to the release job", where, bot.Kind.String(), closedset.Join(botKinds(), ", "), intent.PRKindRelease.String())
		}
	}
	for i, comment := range queue.CommentJobs {
		where := fmt.Sprintf("%s comment_jobs[%d]", prefix, i)
		if comment.Workflow == "" {
			return fmt.Errorf("%s has an empty workflow during merge-queue policy validation. Set 'workflow:' to the file holding the comment job", where)
		}
		if comment.Job == "" {
			return fmt.Errorf("%s has an empty job during merge-queue policy validation. Set 'job:' to the job that posts the evidence comment", where)
		}
		if comment.ReviewedScript != "" && !safeRelativePath(comment.ReviewedScript) {
			return fmt.Errorf("%s has an invalid reviewed_script during merge-queue policy validation. Name one literal relative script path", where)
		}
		if comment.PATSecret != "" && !secretName.MatchString(comment.PATSecret) {
			return fmt.Errorf("%s has an invalid pat_secret during merge-queue policy validation. Name one literal secret", where)
		}
	}
	return nil
}
