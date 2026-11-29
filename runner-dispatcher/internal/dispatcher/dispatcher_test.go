package dispatcher

import (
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

	"github.com/peasant-labs/infra/runner-dispatcher/internal/heartbeat"
	"github.com/peasant-labs/infra/runner-dispatcher/internal/vm"
	"github.com/peasant-labs/infra/runner-dispatcher/internal/vm/dryrun"
	"github.com/peasant-labs/infra/runner-dispatcher/internal/vm/systemdvm"
)

// scriptedSession serves a fixed message list, then returns nextErr.
type scriptedSession struct {
	messages []*Message
	index    int
	nextErr  error
	acks     []int
}

func (s *scriptedSession) Next(ctx context.Context, lastMessageID, maxCapacity int) (*Message, error) {
	if s.index >= len(s.messages) {
		if s.nextErr != nil {
			return nil, s.nextErr
		}
		return nil, ctx.Err()
	}
	msg := s.messages[s.index]
	s.index++
	return msg, nil
}

func (s *scriptedSession) Ack(_ context.Context, messageID int) error {
	s.acks = append(s.acks, messageID)
	return nil
}

type countingJIT struct {
	mints int
	names []string
}

func (j *countingJIT) Mint(_ context.Context, name string) (string, error) {
	j.mints++
	j.names = append(j.names, name)
	return "jit-config", nil
}

// flakyJIT fails its first `failures` mints, then succeeds; it models the
// transient failures (stale names, queue hiccups) that must not end a session.
type flakyJIT struct {
	failures int
	calls    int
}

func (j *flakyJIT) Mint(_ context.Context, _ string) (string, error) {
	j.calls++
	if j.calls <= j.failures {
		return "", errors.New("transient mint failure")
	}
	return "jit-config", nil
}

// redeliveringSession serves one message until it is acknowledged, like the
// real queue redelivering an unacknowledged message, and then reports nextErr.
type redeliveringSession struct {
	msg     *Message
	acked   bool
	nextErr error
}

func (s *redeliveringSession) Next(context.Context, int, int) (*Message, error) {
	if s.acked {
		return nil, s.nextErr
	}
	return s.msg, nil
}

func (s *redeliveringSession) Ack(context.Context, int) error {
	s.acked = true
	return nil
}

func newTestDispatcher(t *testing.T, session Session, driver vm.Driver) (*Dispatcher, *countingJIT) {
	t.Helper()
	jit := &countingJIT{}
	d := New(Config{
		MaxCapacity: 4,
		Class:       "default",
		NamePrefix:  "vm",
		DrainPoll:   5 * time.Millisecond,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, session, jit, driver)
	return d, jit
}

func TestRunBootsAndAcknowledges(t *testing.T) {
	driver := dryrun.New()
	session := &scriptedSession{
		messages: []*Message{{ID: 7, Statistics: Statistics{AssignedJobs: 2}}},
		nextErr:  context.Canceled,
	}
	d, jit := newTestDispatcher(t, session, driver)

	if err := d.Run(context.Background()); err != context.Canceled {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
	instances, err := driver.List(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(instances) != 2 {
		t.Fatalf("instances = %+v, want 2", instances)
	}
	if jit.mints != 2 {
		t.Fatalf("jit mints = %d, want 2", jit.mints)
	}
	if len(jit.names) != 2 || jit.names[0] != "vm-1" || jit.names[1] != "vm-2" {
		t.Fatalf("jit names = %v, want the booted slot names [vm-1 vm-2]", jit.names)
	}
	if len(session.acks) != 1 || session.acks[0] != 7 {
		t.Fatalf("acks = %v, want [7]", session.acks)
	}
}

func TestStepReclaimsExited(t *testing.T) {
	driver := dryrun.New()
	if _, err := driver.Boot(context.Background(), vm.BootSpec{Name: "vm-1"}); err != nil {
		t.Fatalf("boot: %v", err)
	}
	driver.SetState("vm-1", vm.StateExited)

	d, _ := newTestDispatcher(t, &scriptedSession{}, driver)
	if err := d.Step(context.Background(), Statistics{}); err != nil {
		t.Fatalf("Step: %v", err)
	}
	instances, _ := driver.List(context.Background())
	if len(instances) != 0 {
		t.Fatalf("instances = %+v, want none", instances)
	}
}

func TestBootNamesAreReusedBelowCapacity(t *testing.T) {
	driver := dryrun.New()
	ctx := context.Background()
	if _, err := driver.Boot(ctx, vm.BootSpec{Name: "vm-1"}); err != nil {
		t.Fatalf("boot: %v", err)
	}
	driver.SetState("vm-1", vm.StateExited)

	d, _ := newTestDispatcher(t, &scriptedSession{}, driver)
	if err := d.Step(ctx, Statistics{}); err != nil {
		t.Fatalf("reclaim step: %v", err)
	}
	if err := d.Step(ctx, Statistics{AssignedJobs: 1}); err != nil {
		t.Fatalf("boot step: %v", err)
	}
	instances, _ := driver.List(ctx)
	if len(instances) != 1 || instances[0].ID != "vm-1" {
		t.Fatalf("instances = %+v, want the recycled name vm-1", instances)
	}
}

func TestStepPublishesHeartbeat(t *testing.T) {
	driver := dryrun.New()
	hb := &fakeHeartbeat{}
	d := New(Config{
		MaxCapacity: 4,
		Class:       "default",
		NamePrefix:  "vm",
		DrainPoll:   5 * time.Millisecond,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Heartbeat:   hb,
	}, &scriptedSession{}, &countingJIT{}, driver)

	if err := d.Step(context.Background(), Statistics{AssignedJobs: 2, RunningJobs: 1}); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if len(hb.records) != 1 {
		t.Fatalf("heartbeat records = %d, want 1", len(hb.records))
	}
	record := hb.records[0]
	if !record.ListenerHealthy || record.AssignedJobs != 2 || record.RunningJobs != 1 || record.LiveRunners != 2 {
		t.Fatalf("record = %+v", record)
	}
	if record.Timestamp.IsZero() {
		t.Fatal("record timestamp is zero")
	}
}

type fakeHeartbeat struct {
	records []heartbeat.Record
}

func (f *fakeHeartbeat) Publish(_ context.Context, record heartbeat.Record) error {
	f.records = append(f.records, record)
	return nil
}

func TestRunPublishesHealthBeforeFirstMessage(t *testing.T) {
	driver := dryrun.New()
	hb := &fakeHeartbeat{}
	d := New(Config{
		MaxCapacity: 4,
		Class:       "default",
		NamePrefix:  "vm",
		DrainPoll:   5 * time.Millisecond,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Heartbeat:   hb,
	}, &scriptedSession{nextErr: context.Canceled}, &countingJIT{}, driver)

	if err := d.Run(context.Background()); err != context.Canceled {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
	if len(hb.records) != 1 {
		t.Fatalf("heartbeat records = %d, want 1 before the first queue message", len(hb.records))
	}
	record := hb.records[0]
	if !record.ListenerHealthy || record.AssignedJobs != 0 || record.RunningJobs != 0 || record.LiveRunners != 0 {
		t.Fatalf("record = %+v", record)
	}
	if record.Timestamp.IsZero() {
		t.Fatal("record timestamp is zero")
	}
}

func TestDrainWaitsForBusyThenReclaimsIdle(t *testing.T) {
	driver := dryrun.New()
	ctx := context.Background()
	if _, err := driver.Boot(ctx, vm.BootSpec{Name: "vm-busy"}); err != nil {
		t.Fatalf("boot: %v", err)
	}
	if _, err := driver.Boot(ctx, vm.BootSpec{Name: "vm-idle"}); err != nil {
		t.Fatalf("boot: %v", err)
	}
	driver.SetState("vm-busy", vm.StateBusy)
	driver.SetState("vm-idle", vm.StateIdle)

	d, _ := newTestDispatcher(t, &scriptedSession{}, driver)
	go func() {
		time.Sleep(20 * time.Millisecond)
		driver.SetState("vm-busy", vm.StateExited)
	}()

	drainCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := d.Drain(drainCtx); err != nil {
		t.Fatalf("Drain: %v", err)
	}
	instances, _ := driver.List(ctx)
	if len(instances) != 0 {
		t.Fatalf("instances = %+v, want none", instances)
	}
}

func TestDrainTimesOutWhileBusy(t *testing.T) {
	driver := dryrun.New()
	if _, err := driver.Boot(context.Background(), vm.BootSpec{Name: "vm-busy"}); err != nil {
		t.Fatalf("boot: %v", err)
	}
	driver.SetState("vm-busy", vm.StateBusy)

	d, _ := newTestDispatcher(t, &scriptedSession{}, driver)
	drainCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := d.Drain(drainCtx); err != context.DeadlineExceeded {
		t.Fatalf("Drain = %v, want context.DeadlineExceeded", err)
	}
}

// A transient planning failure must not end the session: the message stays
// unacknowledged, the queue redelivers it, and the retry succeeds in the same
// process. Exiting here would drop the session and the queue would wait for a
// new one before delivering the assignment again.
func TestRunRetriesFailedPlanningCycleInSession(t *testing.T) {
	driver := dryrun.New()
	jit := &flakyJIT{failures: 2}
	session := &redeliveringSession{
		msg:     &Message{ID: 9, Statistics: Statistics{AssignedJobs: 1}},
		nextErr: context.Canceled,
	}
	d := New(Config{
		MaxCapacity: 4,
		Class:       "default",
		NamePrefix:  "vm",
		DrainPoll:   5 * time.Millisecond,
		RetryDelay:  time.Millisecond,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, session, jit, driver)

	if err := d.Run(context.Background()); err != context.Canceled {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
	if jit.calls != 3 {
		t.Fatalf("jit calls = %d, want 3 (two failures, then success)", jit.calls)
	}
	if !session.acked {
		t.Fatal("message was never acknowledged")
	}
	instances, err := driver.List(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(instances) != 1 {
		t.Fatalf("instances = %+v, want 1", instances)
	}
}

// A transient ack failure must also keep the session. The redelivered message
// is planned again, but the planner reconciles, so no second VM boots.
func TestRunRetriesFailedAckInSession(t *testing.T) {
	driver := dryrun.New()
	session := &flakyAckSession{
		msg:     &Message{ID: 3, Statistics: Statistics{AssignedJobs: 1}},
		nextErr: context.Canceled,
	}
	d := New(Config{
		MaxCapacity: 4,
		Class:       "default",
		NamePrefix:  "vm",
		DrainPoll:   5 * time.Millisecond,
		RetryDelay:  time.Millisecond,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, session, &countingJIT{}, driver)

	if err := d.Run(context.Background()); err != context.Canceled {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
	if session.acks != 2 {
		t.Fatalf("acks = %d, want 2 (one failure, then success)", session.acks)
	}
	instances, err := driver.List(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(instances) != 1 {
		t.Fatalf("instances = %+v, want 1 (the redelivered message must not boot twice)", instances)
	}
}

// flakyAckSession fails the first Ack, like a transient queue error.
type flakyAckSession struct {
	msg     *Message
	acks    int
	nextErr error
}

func (s *flakyAckSession) Next(context.Context, int, int) (*Message, error) {
	if s.acks >= 2 {
		return nil, s.nextErr
	}
	return s.msg, nil
}

func (s *flakyAckSession) Ack(context.Context, int) error {
	s.acks++
	if s.acks == 1 {
		return errors.New("transient ack failure")
	}
	return nil
}

// A dispatcher that restarts while a job runs finds the job's VM through the
// driver and adopts it: the same statistics plan no boot and no reclaim, and
// the next boot takes a different slot name.
func TestRestartAdoptsTheRunningVM(t *testing.T) {
	ctx := context.Background()
	driver := dryrun.New()
	if _, err := driver.Boot(ctx, vm.BootSpec{Name: "vm-1"}); err != nil {
		t.Fatalf("boot: %v", err)
	}
	driver.SetState("vm-1", vm.StateBusy)

	d, jit := newTestDispatcher(t, &scriptedSession{}, driver)
	if err := d.Step(ctx, Statistics{AssignedJobs: 1, RunningJobs: 1}); err != nil {
		t.Fatalf("Step: %v", err)
	}
	instances, _ := driver.List(ctx)
	if jit.mints != 0 || len(instances) != 1 || instances[0].ID != "vm-1" || instances[0].State != vm.StateBusy {
		t.Fatalf("after restart: mints=%d instances=%+v, want the busy vm-1 adopted untouched", jit.mints, instances)
	}

	if err := d.Step(ctx, Statistics{AssignedJobs: 2, RunningJobs: 1}); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if jit.mints != 1 || len(jit.names) != 1 || jit.names[0] != "vm-2" {
		t.Fatalf("second job: mints=%d names=%v, want one boot on vm-2", jit.mints, jit.names)
	}
}

// A VM killed mid-job disappears from the driver while GitHub still counts
// its job as running, so the planner boots a replacement into the freed slot.
// The replacement's runner gets no job once GitHub fails the lost one; the
// guest's idle guard powers it off. Pinned so a planner change that stops
// replacing (or starts double-booting) is a deliberate one.
func TestKilledVMIsReplacedInTheFreedSlot(t *testing.T) {
	ctx := context.Background()
	driver := dryrun.New()
	d, jit := newTestDispatcher(t, &scriptedSession{}, driver)

	if err := d.Step(ctx, Statistics{AssignedJobs: 1}); err != nil {
		t.Fatalf("Step: %v", err)
	}
	driver.SetState("vm-1", vm.StateBusy)
	if err := driver.Kill(ctx, "vm-1"); err != nil {
		t.Fatalf("kill: %v", err)
	}

	if err := d.Step(ctx, Statistics{AssignedJobs: 1, RunningJobs: 1}); err != nil {
		t.Fatalf("Step: %v", err)
	}
	instances, _ := driver.List(ctx)
	if jit.mints != 2 || len(instances) != 1 || instances[0].ID != "vm-1" {
		t.Fatalf("after kill: mints=%d names=%v instances=%+v, want one replacement in vm-1", jit.mints, jit.names, instances)
	}
}

type fakeRunnerLister struct {
	runners []systemdvm.Runner
}

func (f *fakeRunnerLister) ListRunners(context.Context) ([]systemdvm.Runner, error) {
	return f.runners, nil
}

// Reproduces the 2026-11-19 stall end to end through the real systemdvm.Driver:
// runner-vm-4 is active past the boot grace (13h old) with only an offline
// GitHub registration (runner-vm-4-e7446e75), assigned=1 running=0, and
// capacity is free. One Step must stop runner-vm-4 and start a replacement.
func TestStepReclaimsWedgedSlotAndBootsReplacement(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	systemctl := filepath.Join(dir, "systemctl")
	script := `#!/bin/sh
set -eu
state_dir="$(dirname "$0")/state"
mkdir -p "$state_dir"
cmd="$1"
eval "unit=\${$#}"
echo "$cmd $unit" >> "$state_dir/calls.log"
case "$cmd" in
  start)
    : > "$state_dir/$unit"
    ;;
  try-restart)
    touch "$state_dir/$unit"
    ;;
  stop)
    rm -f "$state_dir/$unit" "$state_dir/$unit.enter"
    ;;
  is-active)
    if [ -f "$state_dir/$unit" ]; then
      echo active
    else
      echo inactive
      exit 3
    fi
    ;;
  show)
    if [ -f "$state_dir/$unit.enter" ]; then
      cat "$state_dir/$unit.enter"
    fi
    ;;
  *)
    echo "unknown command $cmd" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(systemctl, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake systemctl: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "microvm@runner-vm-4.service"), nil, 0o644); err != nil {
		t.Fatalf("seed active unit: %v", err)
	}
	enterTS := fmt.Sprintf("@%d\n", now.Add(-13*time.Hour).Unix())
	if err := os.WriteFile(filepath.Join(stateDir, "microvm@runner-vm-4.service.enter"), []byte(enterTS), 0o644); err != nil {
		t.Fatalf("seed enter timestamp: %v", err)
	}

	driver, err := systemdvm.New(systemdvm.Config{
		Slots:     []string{"runner-vm-1", "runner-vm-2", "runner-vm-3", "runner-vm-4"},
		JITDir:    t.TempDir(),
		Systemctl: systemctl,
		BootGrace: 10 * time.Minute,
		Runners: &fakeRunnerLister{
			runners: []systemdvm.Runner{
				{Name: "runner-vm-4-e7446e75", Status: "offline", Busy: false},
			},
		},
		Now:    func() time.Time { return now },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("systemdvm.New: %v", err)
	}

	jit := &countingJIT{}
	d := New(Config{
		MaxCapacity: 4,
		Class:       "default",
		NamePrefix:  "runner-vm",
		DrainPoll:   5 * time.Millisecond,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, &scriptedSession{}, jit, driver)

	if err := d.Step(ctx, Statistics{AssignedJobs: 1, RunningJobs: 0}); err != nil {
		t.Fatalf("Step: %v", err)
	}

	callsBytes, err := os.ReadFile(filepath.Join(stateDir, "calls.log"))
	if err != nil {
		t.Fatalf("read calls.log: %v", err)
	}
	calls := string(callsBytes)
	if !strings.Contains(calls, "stop microvm@runner-vm-4.service") {
		t.Fatalf("calls.log missing stop for wedged runner-vm-4:\n%s", calls)
	}
	if !strings.Contains(calls, "start microvm@runner-vm-1.service") {
		t.Fatalf("calls.log missing start for replacement runner-vm-1:\n%s", calls)
	}
	if jit.mints != 1 || len(jit.names) != 1 || jit.names[0] != "runner-vm-1" {
		t.Fatalf("jit mints=%d names=%v, want [runner-vm-1]", jit.mints, jit.names)
	}
	instances, err := driver.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(instances) != 1 || instances[0].ID != "runner-vm-1" || instances[0].State != vm.StateBusy {
		t.Fatalf("instances = %+v, want [runner-vm-1=busy]", instances)
	}
}
