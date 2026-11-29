package policy

import (
	"path/filepath"
	"testing"

	"github.com/peasant-labs/infra/tools/release/internal/intent"
)

func TestCheckWorkflows_SingleAggregatorReturnsOneRequiredContext(t *testing.T) {
	t.Parallel()

	dir := materializeQueueFixture(t, "accept-single-aggregator")
	p, err := LoadQueuePolicy(filepath.Join(dir, DefaultPath))
	if err != nil {
		t.Fatalf("LoadQueuePolicy(accept-single-aggregator) failed: %v", err)
	}
	cfg, err := intent.LoadConfig(filepath.Join(dir, intent.DefaultConfigPath))
	if err != nil {
		t.Fatalf("LoadConfig(accept-single-aggregator) failed: %v", err)
	}
	diags, required := CheckWorkflows(p, cfg, filepath.Join(dir, fixtureWorkflowsDir))
	if len(diags) != 0 {
		t.Fatalf("CheckWorkflows(accept-single-aggregator) yielded diagnostics: %+v", diags)
	}
	if len(required) != 1 {
		t.Fatalf("CheckWorkflows(accept-single-aggregator) returned %d required contexts, want 1: %+v", len(required), required)
	}
	want := RequiredContext{
		Context:    "merge-gate",
		Workflow:   "ci.yml",
		Job:        "merge-gate",
		Aggregator: true,
		Guard:      false,
		GuardJob:   "title-guard",
	}
	if required[0] != want {
		t.Fatalf("required[0] = %+v, want %+v", required[0], want)
	}
}
