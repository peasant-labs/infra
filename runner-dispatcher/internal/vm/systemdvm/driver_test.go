package systemdvm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/peasant-labs/infra/runner-dispatcher/internal/vm"
)

// fakeSystemctl writes a shell systemctl that tracks unit state in files
// next to itself.
func fakeSystemctl(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "systemctl")
	body := `#!/bin/sh
set -eu
state_dir="$(dirname "$0")/state"
mkdir -p "$state_dir"
cmd="$1"
eval "unit=\${$#}"
echo "$cmd $unit" >> "$state_dir/calls.log"
case "$cmd" in
  start)
    # Starting resets a failed unit, as systemd does.
    : > "$state_dir/$unit"
    ;;
  try-restart)
    touch "$state_dir/$unit"
    ;;
  stop)
    rm -f "$state_dir/$unit" "$state_dir/$unit.enter"
    ;;
  show)
    if [ -f "$state_dir/$unit.showfail" ]; then
      echo "dbus error" >&2
      exit 1
    fi
    if [ -f "$state_dir/$unit.enter" ]; then
      cat "$state_dir/$unit.enter"
    fi
    ;;
  is-active)
    # An empty state file is an active unit; a test writes another state
    # (for example "failed") into it to model a VM killed outright.
    if [ -f "$state_dir/$unit" ]; then
      state="$(cat "$state_dir/$unit")"
      state="${state:-active}"
      echo "$state"
      case "$state" in
        active|activating|reloading) ;;
        *) exit 3 ;;
      esac
    else
      echo inactive
      exit 3
    fi
    ;;
  *)
    echo "unknown command $cmd" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake systemctl: %v", err)
	}
	return script
}

func newTestDriver(t *testing.T) (*Driver, string) {
	t.Helper()
	jitDir := t.TempDir()
	d, err := New(Config{
		Slots:          []string{"runner-vm-1", "runner-vm-2"},
		JITDir:         jitDir,
		Systemctl:      fakeSystemctl(t),
		CommandTimeout: 0,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return d, jitDir
}

// Starting a slot waits for guest boot-readiness (boot plus the runner image
// load), so the default command timeout must comfortably exceed a fast boot —
// a tight bound kills `systemctl start` mid-boot and fails the dispatcher.
func TestNewDefaultCommandTimeoutFitsNotifyBoots(t *testing.T) {
	d, err := New(Config{
		Slots:     []string{"runner-vm-1"},
		JITDir:    t.TempDir(),
		Systemctl: fakeSystemctl(t),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if d.cfg.CommandTimeout < time.Minute {
		t.Fatalf("default command timeout = %s, want at least a minute", d.cfg.CommandTimeout)
	}
}

// The slot daemons exit with the VM and are never respawned, so Boot must
// reset them first — in its own invocation before start, where no Before=
// edge can deadlock the start transaction.
func TestBootResetsVirtiofsdBeforeStart(t *testing.T) {
	systemctl := fakeSystemctl(t)
	d, err := New(Config{
		Slots:             []string{"runner-vm-1"},
		JITDir:            t.TempDir(),
		Systemctl:         systemctl,
		VirtiofsdTemplate: "vfs@%s.service",
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := d.Boot(context.Background(), vm.BootSpec{Name: "runner-vm-1", JITConfig: "jit"}); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	calls, err := os.ReadFile(filepath.Join(filepath.Dir(systemctl), "state", "calls.log"))
	if err != nil {
		t.Fatalf("read calls: %v", err)
	}
	want := "try-restart vfs@runner-vm-1.service\nstart microvm@runner-vm-1.service\n"
	if string(calls) != want {
		t.Fatalf("calls = %q, want %q", calls, want)
	}
}

func TestBootSkipsVirtiofsdResetWhenUnset(t *testing.T) {
	systemctl := fakeSystemctl(t)
	d, err := New(Config{
		Slots:             []string{"runner-vm-1"},
		JITDir:            t.TempDir(),
		Systemctl:         systemctl,
		UnitTemplate:      "microvm@%s.service",
		VirtiofsdTemplate: "",
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Bypass the default template so the test exercises the opt-out.
	d.cfg.VirtiofsdTemplate = ""
	if _, err := d.Boot(context.Background(), vm.BootSpec{Name: "runner-vm-1", JITConfig: "jit"}); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	calls, err := os.ReadFile(filepath.Join(filepath.Dir(systemctl), "state", "calls.log"))
	if err != nil {
		t.Fatalf("read calls: %v", err)
	}
	want := "start microvm@runner-vm-1.service\n"
	if string(calls) != want {
		t.Fatalf("calls = %q, want %q", calls, want)
	}
}

func TestBootWritesJITAndStartsUnit(t *testing.T) {
	d, jitDir := newTestDriver(t)
	ctx := context.Background()

	inst, err := d.Boot(ctx, vm.BootSpec{Name: "runner-vm-1", JITConfig: "jit-payload"})
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if inst.State != vm.StateBusy {
		t.Fatalf("state = %q, want busy", inst.State)
	}
	data, err := os.ReadFile(filepath.Join(jitDir, "runner-vm-1", "jit-config"))
	if err != nil {
		t.Fatalf("read jit: %v", err)
	}
	if string(data) != "jit-payload" {
		t.Fatalf("jit = %q", data)
	}
	info, err := os.Stat(filepath.Join(jitDir, "runner-vm-1", "jit-config"))
	if err != nil {
		t.Fatalf("stat jit: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o400 {
		t.Fatalf("jit mode = %o, want 400", mode)
	}

	instances, err := d.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(instances) != 1 || instances[0].ID != "runner-vm-1" {
		t.Fatalf("instances = %+v", instances)
	}
}

func TestKillStopsUnitAndRemovesJIT(t *testing.T) {
	d, jitDir := newTestDriver(t)
	ctx := context.Background()

	if _, err := d.Boot(ctx, vm.BootSpec{Name: "runner-vm-2", JITConfig: "jit"}); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if err := d.Kill(ctx, "runner-vm-2"); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	instances, err := d.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(instances) != 0 {
		t.Fatalf("instances = %+v, want none", instances)
	}
	if _, err := os.Stat(filepath.Join(jitDir, "runner-vm-2", "jit-config")); !os.IsNotExist(err) {
		t.Fatalf("jit file still present, err = %v", err)
	}
}

func TestUnknownSlotRejected(t *testing.T) {
	d, _ := newTestDriver(t)
	ctx := context.Background()
	if _, err := d.Boot(ctx, vm.BootSpec{Name: "runner-vm-9"}); err == nil {
		t.Fatal("expected error for unknown slot")
	}
	if err := d.Kill(ctx, "runner-vm-9"); err == nil {
		t.Fatal("expected error for unknown slot")
	}
}

func TestEmptyStateIsInactive(t *testing.T) {
	d, _ := newTestDriver(t)
	instances, err := d.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(instances) != 0 {
		t.Fatalf("instances = %+v, want none", instances)
	}
}

// A VM killed outright (hypervisor crash, OOM) leaves its unit "failed", not
// "inactive". The slot must read as free and boot again: a failed unit that
// counted as busy would shrink the pool by one slot per crash.
func TestFailedUnitFreesItsSlot(t *testing.T) {
	d, _ := newTestDriver(t)
	ctx := context.Background()
	if _, err := d.Boot(ctx, vm.BootSpec{Name: "runner-vm-1", JITConfig: "jit"}); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	stateFile := filepath.Join(filepath.Dir(d.cfg.Systemctl), "state", d.unit("runner-vm-1"))
	if err := os.WriteFile(stateFile, []byte("failed"), 0o644); err != nil {
		t.Fatalf("mark failed: %v", err)
	}

	instances, err := d.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(instances) != 0 {
		t.Fatalf("instances = %+v, want the failed slot free", instances)
	}
	if _, err := d.Boot(ctx, vm.BootSpec{Name: "runner-vm-1", JITConfig: "jit"}); err != nil {
		t.Fatalf("re-Boot of the failed slot: %v", err)
	}
	if instances, _ := d.List(ctx); len(instances) != 1 || instances[0].State != vm.StateBusy {
		t.Fatalf("instances after re-boot = %+v, want one busy slot", instances)
	}
}

type fakeRunnerLister struct {
	runners []Runner
	err     error
	calls   int
}

func (f *fakeRunnerLister) ListRunners(context.Context) ([]Runner, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.runners, nil
}

type wedgedFixtureRunner struct {
	Name   string `yaml:"name"`
	Status string `yaml:"status"`
	Busy   bool   `yaml:"busy"`
}

type wedgedFixtureCase struct {
	Name            string                `yaml:"name"`
	BootGrace       string                `yaml:"bootGrace"`
	UnitState       string                `yaml:"unitState"`
	UnitAge         string                `yaml:"unitAge"`
	RawTimestamp    string                `yaml:"rawTimestamp"`
	ShowFail        bool                  `yaml:"showFail"`
	Runners         []wedgedFixtureRunner `yaml:"runners"`
	RunnersErr      bool                  `yaml:"runnersErr"`
	WantState       string                `yaml:"wantState"`
	WantRunnerCalls int                   `yaml:"wantRunnerCalls"`
	WantWarnSubstr  string                `yaml:"wantWarnSubstr"`
}

type wedgedManifest struct {
	RequiredNames []string `yaml:"requiredNames"`
}

func loadWedgedFixtures(t *testing.T) []wedgedFixtureCase {
	t.Helper()
	data, err := os.ReadFile("testdata/wedged.yaml")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var cases []wedgedFixtureCase
	if err := yaml.Unmarshal(data, &cases); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	mdata, err := os.ReadFile("testdata/wedged_manifest.yaml")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m wedgedManifest
	if err := yaml.Unmarshal(mdata, &m); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	seen := make(map[string]bool, len(cases))
	for _, tc := range cases {
		seen[tc.Name] = true
	}
	for _, req := range m.RequiredNames {
		if !seen[req] {
			t.Fatalf("required fixture case %q missing from wedged.yaml", req)
		}
	}
	return cases
}

func TestListWedgedSlots(t *testing.T) {
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	for _, tc := range loadWedgedFixtures(t) {
		t.Run(tc.Name, func(t *testing.T) {
			bootGrace, err := time.ParseDuration(tc.BootGrace)
			if err != nil {
				t.Fatalf("parse bootGrace: %v", err)
			}
			enterTS := tc.RawTimestamp
			if enterTS == "" && !tc.ShowFail {
				unitAge, err := time.ParseDuration(tc.UnitAge)
				if err != nil {
					t.Fatalf("parse unitAge: %v", err)
				}
				enterTS = fmt.Sprintf("@%d", now.Add(-unitAge).Unix())
			}

			var runners []Runner
			for _, fr := range tc.Runners {
				runners = append(runners, Runner{Name: fr.Name, Status: fr.Status, Busy: fr.Busy})
			}
			lister := &fakeRunnerLister{runners: runners}
			if tc.RunnersErr {
				lister.err = errors.New("github api unreachable")
			}

			var logs bytes.Buffer
			systemctl := fakeSystemctl(t)
			d, err := New(Config{
				Slots:     []string{"runner-vm-1"},
				JITDir:    t.TempDir(),
				Systemctl: systemctl,
				BootGrace: bootGrace,
				Runners:   lister,
				Now:       func() time.Time { return now },
				Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			ctx := context.Background()
			if _, err := d.Boot(ctx, vm.BootSpec{Name: "runner-vm-1", JITConfig: "jit"}); err != nil {
				t.Fatalf("Boot: %v", err)
			}
			if tc.UnitState != "" {
				stateFile := filepath.Join(filepath.Dir(systemctl), "state", d.unit("runner-vm-1"))
				if err := os.WriteFile(stateFile, []byte(tc.UnitState), 0o644); err != nil {
					t.Fatalf("write unit state: %v", err)
				}
			}
			if tc.ShowFail {
				failFile := filepath.Join(filepath.Dir(systemctl), "state", d.unit("runner-vm-1")+".showfail")
				if err := os.WriteFile(failFile, []byte("1"), 0o644); err != nil {
					t.Fatalf("write showfail: %v", err)
				}
			} else {
				enterFile := filepath.Join(filepath.Dir(systemctl), "state", d.unit("runner-vm-1")+".enter")
				if err := os.WriteFile(enterFile, []byte(enterTS+"\n"), 0o644); err != nil {
					t.Fatalf("write enter timestamp: %v", err)
				}
			}

			instances, err := d.List(ctx)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if len(instances) != 1 {
				t.Fatalf("instances = %+v, want 1", instances)
			}
			if instances[0].State != vm.State(tc.WantState) {
				t.Fatalf("state = %q, want %q", instances[0].State, tc.WantState)
			}
			if lister.calls != tc.WantRunnerCalls {
				t.Fatalf("ListRunners calls = %d, want %d", lister.calls, tc.WantRunnerCalls)
			}
			if tc.WantWarnSubstr != "" && !strings.Contains(logs.String(), tc.WantWarnSubstr) {
				t.Fatalf("logs = %q, want substring %q", logs.String(), tc.WantWarnSubstr)
			}
		})
	}
}

func TestListWedgedSlotsCallsRunnersOncePerCycle(t *testing.T) {
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	lister := &fakeRunnerLister{
		runners: []Runner{{Name: "runner-vm-1-aaaa1111", Status: "online"}},
	}
	systemctl := fakeSystemctl(t)
	d, err := New(Config{
		Slots:     []string{"runner-vm-1", "runner-vm-2"},
		JITDir:    t.TempDir(),
		Systemctl: systemctl,
		BootGrace: 10 * time.Minute,
		Runners:   lister,
		Now:       func() time.Time { return now },
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	for _, slot := range []string{"runner-vm-1", "runner-vm-2"} {
		if _, err := d.Boot(ctx, vm.BootSpec{Name: slot, JITConfig: "jit"}); err != nil {
			t.Fatalf("Boot %s: %v", slot, err)
		}
		enterFile := filepath.Join(filepath.Dir(systemctl), "state", d.unit(slot)+".enter")
		enterTS := fmt.Sprintf("@%d", now.Add(-20*time.Minute).Unix())
		if err := os.WriteFile(enterFile, []byte(enterTS+"\n"), 0o644); err != nil {
			t.Fatalf("write enter timestamp: %v", err)
		}
	}

	instances, err := d.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if lister.calls != 1 {
		t.Fatalf("ListRunners calls = %d, want 1", lister.calls)
	}
	if len(instances) != 2 || instances[0].State != vm.StateBusy || instances[1].State != vm.StateExited {
		t.Fatalf("instances = %+v, want [runner-vm-1=busy, runner-vm-2=exited]", instances)
	}
}

func TestNewRejectsInvalidBootGrace(t *testing.T) {
	if _, err := New(Config{
		Slots:     []string{"runner-vm-1"},
		JITDir:    t.TempDir(),
		BootGrace: -time.Second,
	}); err == nil {
		t.Fatal("expected error for negative BootGrace")
	}
	if _, err := New(Config{
		Slots:     []string{"runner-vm-1"},
		JITDir:    t.TempDir(),
		BootGrace: 10 * time.Minute,
	}); err == nil {
		t.Fatal("expected error when BootGrace > 0 without Runners")
	}
}
