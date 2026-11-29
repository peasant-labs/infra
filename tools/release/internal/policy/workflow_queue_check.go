package policy

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/peasant-labs/infra/tools/release/internal/intent"
	"gopkg.in/yaml.v3"
)

// This file is the merge-queue half of the workflow policy checker. It reads
// every workflow file in a directory and applies the closed queue rules from
// the policy's queue section (AllQueueRules): required contexts resolve,
// required workflows trigger on merge_group with per-ref concurrency, the
// release job's write steps are gated on the planner's action in the
// canonical verdict form, the title guard cannot pass early, range readers
// take the floor, every credential stays in the listed jobs and runs only
// closed templates there, and token-minting jobs check the ref first.
//
// A repo with no release job skips the release-job clauses. Every diagnostic is actionable:
// it names the file, the job, and the rule, says why the shape matters, and
// how to fix it.

// CheckWorkflows validates every workflow file in dir against the policy's
// queue section and the release config, and returns the violations plus the
// policy order (for the operator to compare against the queue ruleset).
//
// A non-empty diagnostic list means the directory is rejected; an empty one
// means it satisfies every rule. A file that cannot be read or parsed is
// reported under the first rule that needs it, so one run names every broken
// file instead of stopping at the first.
func CheckWorkflows(policy QueuePolicy, cfg intent.Config, dir string) ([]Diagnostic, []RequiredContext) {
	c := &queueChecker{policy: policy, cfg: cfg, dir: dir}
	if err := c.load(); err != nil {
		return []Diagnostic{{
			Rule:     QueueRuleRequiredContexts,
			Workflow: dir,
			Message:  "check workflows: " + dir + ": rule " + QueueRuleRequiredContexts.String() + ": cannot list the workflows directory during merge-queue policy validation: " + err.Error() + ". Fix the " + intent.FlagDir.String() + " path or run from the repository root",
		}}, append([]RequiredContext(nil), policy.Queue.Required...)
	}
	c.pushes = c.resolvePushes(QueueRuleCredentialTemplates)
	comments := c.resolveCommentJobs(QueueRuleCredentialTemplates)
	c.creds = c.credentialJobs(c.pushes, comments)
	c.secrets = c.mintSecrets()
	c.checkRequiredContexts()
	c.checkMergeGroup()
	c.checkConcurrency()
	c.checkUnfiltered()
	c.checkMergeGate()
	c.checkTitles()
	c.checkReleaseActions()
	c.checkTitleGuard()
	c.checkRangeFloor()
	c.checkTokenReadOnly()
	c.checkCredentialScope()
	c.checkCredentialActions()
	c.checkCredentialTemplates()
	c.checkCredentialJobShape()
	c.checkReleaseAssets()
	c.checkReleaseTagBoundary()
	c.checkTagVerified()
	c.checkTokenMint()
	c.checkCutRelease()
	c.checkToolPin()
	c.checkClassify()
	c.checkToolCalls()
	c.checkInheritVerdict()
	c.checkPrivateNpm()
	return c.diagnostics, append([]RequiredContext(nil), policy.Queue.Required...)
}

// CheckPrivateNpm validates every workflow file in dir against only the
// global-npm-install rule (QueueRulePrivateNpm), without requiring a queue
// policy or release config. Repositories without release-queue policy files
// use this standalone mode to guard the shared runner tool cache.
func CheckPrivateNpm(dir string) []Diagnostic {
	c := &queueChecker{dir: dir}
	if err := c.load(); err != nil {
		return []Diagnostic{{
			Rule:     QueueRulePrivateNpm,
			Workflow: dir,
			Message:  "check workflows: " + dir + ": rule " + QueueRulePrivateNpm.String() + ": cannot list the workflows directory: " + err.Error() + ". Fix the " + intent.FlagDir.String() + " path or run from the repository root",
		}}
	}
	c.checkPrivateNpm()
	return c.diagnostics
}

// queueChecker holds one CheckWorkflows run: the parsed workflow files keyed by
// base name, the faults already reported, and the diagnostics so far. Files
// are parsed once up front; a read or parse fault is attributed to the first
// rule that needs the file and skipped by later rules.
type queueChecker struct {
	policy      QueuePolicy
	cfg         intent.Config
	dir         string
	files       map[string]*queueFile
	diagnostics []Diagnostic
	// pushes, creds and secrets are the credential model, built once after
	// the files load: each listed job's bot branch, every job's place in
	// the model, and the secret names the mint steps read.
	pushes  []allowedPush
	creds   map[string]map[string]credentialJob
	secrets map[string]bool
}

// queueFile is one parsed workflow file, or the fault that kept it from
// parsing with whether a rule has already reported that fault.
type queueFile struct {
	name     string
	raw      []byte
	doc      *yaml.Node
	fault    string
	reported bool
	missing  bool
}

// load reads every *.yml and *.yaml file in the directory in sorted order. A
// directory that cannot be listed is a hard failure for the caller; a file
// that cannot be read or parsed becomes a fault reported by the first rule
// that needs it.
func (c *queueChecker) load() error {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return err
	}
	c.files = map[string]*queueFile{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ext := filepath.Ext(name)
		if ext != ".yml" && ext != ".yaml" {
			continue
		}
		path := filepath.Join(c.dir, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			c.files[name] = &queueFile{name: name, fault: "cannot read " + path + " during merge-queue policy validation: " + err.Error() + ". Restore the file or fix its permissions"}
			continue
		}
		var doc yaml.Node
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			c.files[name] = &queueFile{name: name, raw: raw, fault: "cannot parse " + path + " as YAML during merge-queue policy validation: " + err.Error() + ". Fix the workflow syntax before it can be guarded"}
			continue
		}
		if len(doc.Content) == 0 {
			c.files[name] = &queueFile{name: name, raw: raw, fault: "empty workflow " + path + " during merge-queue policy validation. Restore the workflow before it can be guarded"}
			continue
		}
		c.files[name] = &queueFile{name: name, raw: raw, doc: doc.Content[0]}
	}
	return nil
}

// eachDoc runs fn over every parsed workflow file in sorted order. A missing
// file is skipped silently (needFile owns that report); a file that cannot be
// read or parsed is reported once, under the first rule that needs it, and
// skipped by later rules.
func (c *queueChecker) eachDoc(rule QueueRule, fn func(name string, doc *yaml.Node)) {
	for _, name := range c.sortedNames() {
		f := c.files[name]
		if f.missing || f.fault != "" {
			if !f.reported && f.fault != "" {
				f.reported = true
				c.emit(rule, name, "", f.fault)
			}
			continue
		}
		fn(name, f.doc)
	}
}

// needFile returns the parsed workflow file a rule needs. A missing file and
// a faulted file are reported once, under the first rule that needs them;
// later rules skip the file silently so one broken file yields one diagnostic.
func (c *queueChecker) needFile(rule QueueRule, name string) *yaml.Node {
	f, ok := c.files[name]
	if !ok {
		c.emit(rule, name, "", "the required workflow "+name+" is missing from "+c.dir+" during merge-queue policy validation. Add the file so the queue can run the required checks")
		c.files[name] = &queueFile{name: name, missing: true, reported: true}
		return nil
	}
	if f.missing {
		return nil
	}
	if f.fault != "" {
		if !f.reported {
			f.reported = true
			c.emit(rule, name, "", f.fault)
		}
		return nil
	}
	return f.doc
}

// emit appends one diagnostic. The message carries the rule so CLI output and
// fixture assertions can name what fired without parsing the text.
func (c *queueChecker) emit(rule QueueRule, workflow, job, what string) {
	where := workflow
	if where == "" {
		where = "policy queue"
	} else {
		where = c.dir + "/" + workflow
	}
	c.diagnostics = append(c.diagnostics, Diagnostic{
		Rule:     rule,
		Workflow: workflow,
		Job:      job,
		Message:  "check workflows: " + where + ": rule " + rule.String() + ": " + what,
	})
}

// sortedNames returns the loaded file names in sorted order for deterministic
// whole-directory scans.
func (c *queueChecker) sortedNames() []string {
	names := make([]string, 0, len(c.files))
	for name := range c.files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// checkRequiredContexts pins every required check the queue waits on: the
// workflow file must exist in the directory and hold the named job. The
// equality with the queue ruleset itself is an operator step over the returned
// required contexts, not something this checker can observe.
func (c *queueChecker) checkRequiredContexts() {
	for _, req := range c.policy.Queue.Required {
		doc := c.needFile(QueueRuleRequiredContexts, req.Workflow)
		if doc == nil {
			continue
		}
		if jobNode(doc, req.Job) == nil {
			c.emit(QueueRuleRequiredContexts, req.Workflow, req.Job,
				"jobs."+req.Job+" is missing during merge-queue policy validation, but the policy requires context "+req.Context+" from it. Add the job so the context the queue waits on is actually reported")
		}
	}
}

// checkMergeGroup requires every workflow that owns a required context to
// trigger on merge_group as well as on pull_request, so every queued entry is
// checked again after enqueue.
func (c *queueChecker) checkMergeGroup() {
	for _, req := range c.policy.Queue.Required {
		doc := c.needFile(QueueRuleMergeGroup, req.Workflow)
		if doc == nil {
			continue
		}
		if !hasTrigger(doc, GitHubEventMergeGroup) {
			c.emit(QueueRuleMergeGroup, req.Workflow, req.Job,
				"no "+GitHubEventMergeGroup.String()+" trigger during merge-queue policy validation, but the workflow owns required context "+req.Context+". Trigger on "+GitHubEventMergeGroup.String()+" so the queue build checks the entry that is actually landing")
		}
	}
}

// checkConcurrency requires every workflow that owns a required context to key
// its concurrency group on the ref or the run id, and to cancel in-progress
// runs only for pull_request. A group keyed only on the PR number is empty on
// a merge group, so every group build would share one group and cancel all
// but one pending run. Both the workflow level and the required jobs' own
// level are checked: a job-level group that cancels unconditionally cancels
// that job's merge-group builds too.
func (c *queueChecker) checkConcurrency() {
	for _, req := range c.policy.Queue.Required {
		doc := c.needFile(QueueRuleConcurrency, req.Workflow)
		if doc == nil {
			continue
		}
		c.checkConcurrencyNode(req.Workflow, "", mappingValue(doc, "concurrency"))
		if job := jobNode(doc, req.Job); job != nil {
			c.checkConcurrencyNode(req.Workflow, req.Job, mappingValue(job, "concurrency"))
		}
		if req.GuardJob != "" {
			if guard := jobNode(doc, req.GuardJob); guard != nil {
				c.checkConcurrencyNode(req.Workflow, req.GuardJob, mappingValue(guard, "concurrency"))
			}
		}
	}
}

// checkConcurrencyNode applies the keying and cancellation rules to one
// concurrency node, at workflow scope (job empty) or one job's scope.
func (c *queueChecker) checkConcurrencyNode(workflow, job string, concurrency *yaml.Node) {
	if concurrency == nil {
		return
	}
	scope := "concurrency"
	if job != "" {
		scope = "jobs." + job + " concurrency"
	}
	var group, cancel string
	switch concurrency.Kind {
	case yaml.ScalarNode:
		group = concurrency.Value
	case yaml.MappingNode:
		if g := mappingValue(concurrency, "group"); g != nil {
			group = g.Value
		}
		if k := mappingValue(concurrency, "cancel-in-progress"); k != nil {
			cancel = k.Value
		}
	default:
		c.emit(QueueRuleConcurrency, workflow, job,
			scope+" is neither a group name nor a mapping during merge-queue policy validation. Key the group on the ref or the run id so merge-group builds never share a group")
		return
	}
	if !strings.Contains(group, "github.ref") && !strings.Contains(group, "github.run_id") {
		c.emit(QueueRuleConcurrency, workflow, job,
			scope+" group "+strconv.Quote(group)+" is not keyed on the ref or the run id during merge-queue policy validation. A group keyed only on the PR number is empty on a merge group, so every group build would share one group and cancel all but one pending run; key it on github.ref or github.run_id")
	}
	switch {
	case cancel == "", cancel == "false":
	case cancel == "true":
		c.emit(QueueRuleConcurrency, workflow, job,
			scope+" sets cancel-in-progress true during merge-queue policy validation. Cancelling applies to the merge-group builds too; scope it to "+pullRequestOnly+" or drop it")
	default:
		if !strings.Contains(cancel, GitHubEventPullRequest.String()) {
			c.emit(QueueRuleConcurrency, workflow, job,
				scope+" cancel-in-progress expression "+strconv.Quote(cancel)+" is not scoped to "+GitHubEventPullRequest.String()+" during merge-queue policy validation. Scope the cancellation to "+pullRequestOnly+" so merge-group builds are never cancelled")
		}
	}
}

// pullRequestOnly is the expression that scopes a setting to pull-request
// runs, as the messages recommend it.
var pullRequestOnly = "${{ github.event_name == '" + GitHubEventPullRequest.String() + "' }}"
