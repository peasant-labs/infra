package policy

import (
	"slices"
	"strconv"
	"strings"

	"github.com/peasant-labs/infra/tools/release/internal/intent"
	regexp "github.com/wasilibs/go-re2"
	"gopkg.in/yaml.v3"
)

// guardEnforceBlockedEnvs are shell startup and execution variables that could
// intercept or alter the bash builtin `test` in the aggregator's guard-result
// enforcement step.
var guardEnforceBlockedEnvs = []string{
	"BASH_ENV",
	"ENV",
	"SHELLOPTS",
	"BASHOPTS",
	"PATH",
	"CDPATH",
	"PROMPT_COMMAND",
}

var (
	eventNameEqRHS = regexp.MustCompile(`^github\.event_name\s*==\s*'([^']+)'$`)
	eventNameEqLHS = regexp.MustCompile(`^'([^']+)'\s*==\s*github\.event_name$`)
)

// checkGatedTitleGuard enforces the title-guard no-early-success invariants
// when a repository exposes a single required aggregator context whose policy
// entry names guard_job in the same workflow. Both the guard job itself and
// the aggregator's enforcement of its result are checked: the guard job must
// exist, run steps directly with no job-level if, no conditional upstream
// dependency, no continue-on-error, and an unskippable check-title call; the
// aggregator must directly need the guard job, carry no continue-on-error, and
// enforce needs.<guard_job>.result == 'success' as its first unconditional
// single-command step.
func (c *queueChecker) checkGatedTitleGuard(req RequiredContext) {
	doc := c.needFile(QueueRuleTitleGuard, req.Workflow)
	if doc == nil {
		return
	}
	c.checkGuardActivityTypes(req, doc)
	for _, scalar := range fileScalars(doc) {
		if strings.Contains(scalar, "github.event.action") || strings.Contains(scalar, "github.event.changes") {
			c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
				"the guard workflow reads "+eventRead(scalar)+" during merge-queue policy validation. Never read the action or the changed-file list here: a body edit changes no commit, so a skipped run would replace a red check with green; check the title from git on every event")
			break
		}
		if strings.Contains(scalar, "GITHUB_EVENT_PATH") {
			c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
				"the guard workflow reads the event file during merge-queue policy validation. Read titles and SHAs from git through the tool's arguments instead, so a re-run of an old event cannot replace a newer result")
			break
		}
	}

	guardJob := jobNode(doc, req.GuardJob)
	switch {
	case guardJob == nil:
		c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
			"jobs."+req.GuardJob+", the guard_job for aggregator "+strconv.Quote(req.Job)+", is missing during merge-queue policy validation. Add the title-guard job to "+req.Workflow+" so the aggregator gates the full title check")
	case mappingValue(guardJob, "uses") != nil:
		c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
			"the guard job calls a reusable workflow during merge-queue policy validation. Define the title-guard steps directly in "+req.Workflow+" so every step and event condition can be checked")
	default:
		if cond := mappingValue(guardJob, "if"); cond != nil {
			c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
				"the guard job has a job-level if during merge-queue policy validation. Drop it so the full check runs on every event, including an edited PR body that changes no commit")
		}
		if hasContinueOnError(guardJob) {
			c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
				"the guard job sets continue-on-error during merge-queue policy validation. Drop the key so a failed check stays red instead of passing the queue; GitHub evaluates it as a value, and an expression such as ${{ fromJSON('true') }} makes it true")
		}
		for i, step := range stepsOf(guardJob) {
			if hasContinueOnError(step) {
				c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
					stepLabel(req.GuardJob, i, step)+" sets continue-on-error during merge-queue policy validation. Drop the key so a failed check stays red instead of passing the queue; GitHub evaluates it as a value, and an expression such as ${{ fromJSON('true') }} makes it true")
			}
		}
		upstream := c.checkGatedGuardUpstream(req, doc, guardJob)
		checkedJobs := append([]string{req.GuardJob}, upstream...)
		for _, where := range eventNameMisuseForJobs(doc, checkedJobs) {
			c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
				"the guard workflow tests github.event_name in "+where+" during merge-queue policy validation. Test the event name only in a step-level if or in the concurrency expression")
		}
		c.checkGatedGuardRunsCheckTitle(req, guardJob)
	}

	gateJob := jobNode(doc, req.Job)
	if gateJob == nil {
		return
	}
	if hasContinueOnError(gateJob) {
		c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
			"the aggregator job sets continue-on-error during merge-queue policy validation. Drop the key so a failed title-guard check stays red instead of passing the queue; GitHub evaluates it as a value, and an expression such as ${{ fromJSON('true') }} makes it true")
	}
	needs, err := needsList(gateJob)
	if err != nil || !slices.Contains(needs, req.GuardJob) {
		c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
			"the aggregator job does not need guard job "+strconv.Quote(req.GuardJob)+" during merge-queue policy validation. Add "+strconv.Quote(req.GuardJob)+" to jobs."+req.Job+".needs so the aggregator waits for and enforces the title guard")
	}
	steps := stepsOf(gateJob)
	if len(steps) == 0 {
		c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
			"the aggregator job has no steps to enforce guard job "+strconv.Quote(req.GuardJob)+" during merge-queue policy validation. Make the first step of jobs."+req.Job+" run `test \"${TITLE_GUARD_RESULT}\" = \"success\"` with env TITLE_GUARD_RESULT: ${{ needs."+req.GuardJob+".result }}")
		return
	}
	c.checkGuardEnforceStep(req, doc, gateJob, steps[0])
}

// checkGatedGuardUpstream walks the transitive needs graph of a gated guard
// job and rejects missing upstream jobs, cycles, and any upstream job carrying
// a job-level if (because a skipped dependency skips the guard job too).
func (c *queueChecker) checkGatedGuardUpstream(req RequiredContext, doc, guardJob *yaml.Node) []string {
	visited := map[string]bool{req.GuardJob: true}
	inStack := map[string]bool{req.GuardJob: true}
	var upstream []string

	var walk func(fromName string, fromNode *yaml.Node)
	walk = func(fromName string, fromNode *yaml.Node) {
		needs, err := needsList(fromNode)
		if err != nil {
			c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
				"jobs."+fromName+" has an unreadable needs value during merge-queue policy validation: "+err.Error()+". List literal job ids or drop needs on the guard job")
			return
		}
		for _, up := range needs {
			if inStack[up] {
				c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
					"the guard job has a circular needs dependency through jobs."+up+" during merge-queue policy validation. Remove the cycle so the guard job always runs")
				continue
			}
			if visited[up] {
				continue
			}
			upNode := jobNode(doc, up)
			if upNode == nil {
				c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
					"the guard job depends on missing job "+strconv.Quote(up)+" during merge-queue policy validation. Remove the missing dependency or define jobs."+up)
				continue
			}
			visited[up] = true
			inStack[up] = true
			upstream = append(upstream, up)
			if mappingValue(upNode, "if") != nil {
				c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
					"the guard job depends on jobs."+up+", which has a job-level if during merge-queue policy validation. A skipped upstream job skips the title guard too; remove the upstream dependency or its job-level if")
			}
			walk(up, upNode)
			delete(inStack, up)
		}
	}
	walk(req.GuardJob, guardJob)
	return upstream
}

// eventNameMisuseForJobs checks the workflow header and the named jobs for
// github.event_name outside step-level ifs and concurrency. Unrelated jobs in
// a combined CI workflow may legitimately branch on github.event_name.
func eventNameMisuseForJobs(doc *yaml.Node, jobs []string) []string {
	var out []string
	for _, scalar := range docScalarsExcept(doc, "jobs", "concurrency", workflowKeyOn) {
		if strings.Contains(scalar, "github.event_name") {
			out = append(out, "the workflow header")
			break
		}
	}
	for _, jobName := range jobs {
		job := jobNode(doc, jobName)
		if job == nil {
			continue
		}
		for i := 0; i+1 < len(job.Content); i += 2 {
			key, val := job.Content[i].Value, job.Content[i+1]
			switch key {
			case "concurrency", "steps":
				continue
			}
			for _, scalar := range nodeScalars(val) {
				if strings.Contains(scalar, "github.event_name") {
					out = append(out, "jobs."+jobName+"."+key)
					break
				}
			}
		}
		for _, step := range stepsOf(job) {
			for i := 0; i+1 < len(step.Content); i += 2 {
				key, val := step.Content[i].Value, step.Content[i+1]
				if key == "if" {
					continue
				}
				for _, scalar := range nodeScalars(val) {
					if strings.Contains(scalar, "github.event_name") {
						out = append(out, "a step "+key+" in jobs."+jobName)
						break
					}
				}
			}
		}
	}
	return out
}

// checkGatedGuardRunsCheckTitle requires the gated guard job to invoke
// release-intent check-title in at least one step that runs on every
// pull_request and merge_group event (either no step-level if or exactly
// github.event_name == 'pull_request' || github.event_name == 'merge_group').
func (c *queueChecker) checkGatedGuardRunsCheckTitle(req RequiredContext, guardJob *yaml.Node) {
	found := false
	covered := false
	for _, step := range stepsOf(guardJob) {
		if !stepInvokesCheckTitle(step) {
			continue
		}
		found = true
		if isCheckTitleStepIfAllowed(stepIfText(step)) {
			covered = true
			break
		}
	}
	if !found {
		c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
			"the guard job never calls "+intent.ProgramName+" "+intent.CommandCheckTitle.String()+" during merge-queue policy validation. Run "+intent.ProgramName+" "+intent.CommandCheckTitle.String()+" in jobs."+req.GuardJob+" so the gated guard actually validates pull request titles")
		return
	}
	if !covered {
		c.emit(QueueRuleTitleGuard, req.Workflow, req.GuardJob,
			"the guard job's "+intent.CommandCheckTitle.String()+" step has a step-level if that can skip pull_request or merge_group during merge-queue policy validation. Remove the step-level if or gate it only on github.event_name == 'pull_request' || github.event_name == 'merge_group'")
	}
}

func stepInvokesCheckTitle(step *yaml.Node) bool {
	for _, call := range toolCalls(stepRunText(step)) {
		if len(call) > 1 && call[1].bare == intent.CommandCheckTitle.String() {
			return true
		}
	}
	return false
}

// isCheckTitleStepIfAllowed reports whether a check-title step's if runs on
// every pull_request and merge_group event: either absent, or the exact
// disjunction of github.event_name == 'pull_request' and
// github.event_name == 'merge_group' in either order.
func isCheckTitleStepIfAllowed(cond string) bool {
	expr := trimOuterParens(stripIfExpression(cond))
	if expr == "" {
		return true
	}
	parts := strings.Split(expr, "||")
	if len(parts) != 2 {
		return false
	}
	hasPR, hasMG := false, false
	for _, part := range parts {
		ev, ok := eventNameEquality(trimOuterParens(part))
		if !ok {
			return false
		}
		switch ev {
		case GitHubEventPullRequest:
			hasPR = true
		case GitHubEventMergeGroup:
			hasMG = true
		default:
			return false
		}
	}
	return hasPR && hasMG
}

func eventNameEquality(expr string) (GitHubEvent, bool) {
	if m := eventNameEqRHS.FindStringSubmatch(expr); m != nil {
		ev, err := ParseGitHubEvent(m[1])
		return ev, err == nil
	}
	if m := eventNameEqLHS.FindStringSubmatch(expr); m != nil {
		ev, err := ParseGitHubEvent(m[1])
		return ev, err == nil
	}
	return "", false
}

// checkGuardEnforceStep verifies that the aggregator's first step strictly
// enforces needs.<guard_job>.result == 'success' via a single bash command
// (`test "${VAR}" = "success"`) with no step-level if, no continue-on-error,
// no shell-hook env variables, and VAR mapped from ${{ needs.<guard_job>.result }}.
// Requiring this as the first step guarantees no earlier step in the aggregator
// could have modified $GITHUB_ENV or $GITHUB_PATH before the check runs.
func (c *queueChecker) checkGuardEnforceStep(req RequiredContext, doc, gateJob, step *yaml.Node) {
	fix := "Make the first step of jobs." + req.Job + " run `test \"${TITLE_GUARD_RESULT}\" = \"success\"` with env TITLE_GUARD_RESULT: ${{ needs." + req.GuardJob + ".result }}"
	if stepUsesText(step) != "" {
		c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
			"the aggregator job's first step uses an action instead of enforcing guard job "+strconv.Quote(req.GuardJob)+" during merge-queue policy validation. "+fix)
		return
	}
	if mappingValue(step, "if") != nil {
		c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
			"the aggregator job's guard-enforcement step has a step-level if during merge-queue policy validation. Drop the if so every run enforces the guard job's result")
	}
	if hasContinueOnError(step) {
		c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
			"the aggregator job's guard-enforcement step sets continue-on-error during merge-queue policy validation. Drop the key so a non-success guard result fails the aggregator; GitHub evaluates it as a value, and an expression such as ${{ fromJSON('true') }} makes it true")
	}
	for _, scope := range []*yaml.Node{doc, gateJob, step} {
		if env := mappingValue(scope, "env"); env != nil && env.Kind != yaml.MappingNode {
			c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
				"the aggregator job's guard-enforcement step has a non-mapping env during merge-queue policy validation. Write an explicit env mapping so the guard result binding and shell environment can be verified")
			return
		}
		for _, kv := range envEntries(scope) {
			if slices.Contains(guardEnforceBlockedEnvs, kv[0]) {
				c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
					"the aggregator job's guard-enforcement step runs with env "+strconv.Quote(kv[0])+" during merge-queue policy validation. Remove it so shell initialization cannot alter the guard result check")
			}
		}
	}
	words, why := singleCommand(doc, gateJob, step)
	if why != "" {
		c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
			"the aggregator job's first step does not run one guard-enforcement command during merge-queue policy validation: "+why+". "+fix)
		return
	}
	varName, ok := matchGuardResultTest(words)
	if !ok {
		c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
			"the aggregator job's first step does not check that guard job "+strconv.Quote(req.GuardJob)+" succeeded during merge-queue policy validation. "+fix)
		return
	}
	for _, scope := range []*yaml.Node{doc, gateJob, step} {
		count := 0
		for _, kv := range envEntries(scope) {
			if kv[0] == varName {
				count++
			}
		}
		if count > 1 {
			c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
				"the aggregator job's guard-enforcement step sets env "+strconv.Quote(varName)+" more than once during merge-queue policy validation. Bind "+varName+" once to ${{ needs."+req.GuardJob+".result }}")
			return
		}
	}
	val, has := effectiveEnv(doc, gateJob, step)[varName]
	if !has || !isGuardResultExpr(val, req.GuardJob) {
		c.emit(QueueRuleTitleGuard, req.Workflow, req.Job,
			"the aggregator job's guard-enforcement step compares "+strconv.Quote(varName)+" instead of ${{ needs."+req.GuardJob+".result }} during merge-queue policy validation. Bind "+varName+": ${{ needs."+req.GuardJob+".result }} in the step env so only a successful guard job can pass the gate")
	}
}

// matchGuardResultTest matches `test "${VAR}" = "success"` or
// `test "success" = "${VAR}"` from singleCommand words and returns VAR.
func matchGuardResultTest(words []templateWord) (string, bool) {
	if len(words) != 4 {
		return "", false
	}
	for _, w := range words {
		if w.redirect {
			return "", false
		}
	}
	if w0, ok := words[0].literal(); !ok || w0 != "test" {
		return "", false
	}
	if w2, ok := words[2].literal(); !ok || w2 != "=" {
		return "", false
	}
	if name, ok := soleParam(words[1]); ok {
		if lit, ok := words[3].literal(); ok && lit == "success" {
			return name, true
		}
	}
	if name, ok := soleParam(words[3]); ok {
		if lit, ok := words[1].literal(); ok && lit == "success" {
			return name, true
		}
	}
	return "", false
}

func soleParam(w templateWord) (string, bool) {
	if w.redirect || len(w.parts) != 1 || w.parts[0].kind != partParam {
		return "", false
	}
	return w.parts[0].text, true
}

// isGuardResultExpr reports whether raw is the exact GitHub expression reading
// guardJob's result (`${{ needs.<guardJob>.result }}` or
// `${{ needs['<guardJob>'].result }}`).
func isGuardResultExpr(raw, guardJob string) bool {
	body := soleExpression(raw)
	if body == "" {
		return false
	}
	return body == "needs."+guardJob+".result" || body == "needs['"+guardJob+"'].result"
}
