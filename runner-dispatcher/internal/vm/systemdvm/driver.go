// Package systemdvm boots runner VMs through the microvm.nix systemd units.
// Each slot maps to one `microvm@<slot>.service`; the guest is a Nix-declared
// VM whose JIT config is written into the slot's shared directory before the
// unit starts.
package systemdvm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peasant-labs/infra/runner-dispatcher/internal/vm"
)

// Runner is one GitHub Actions runner registration.
type Runner struct {
	Name   string
	Status string
	Busy   bool
}

// RunnerLister lists current runner registrations for the organization.
type RunnerLister interface {
	ListRunners(ctx context.Context) ([]Runner, error)
}

// Config describes the systemd unit slots backing the runner pool.
type Config struct {
	// Slots are the VM instance names, for example runner-vm-1.
	Slots []string
	// UnitTemplate renders one slot name into a systemd unit; %s is the slot.
	UnitTemplate string
	// VirtiofsdTemplate renders one slot name into the virtiofsd unit reset
	// before boot; empty skips the reset. The daemons exit once the VM stops
	// and their supervisor never respawns them, so a boot without a reset
	// connects to stale sockets. The reset is its own systemctl invocation
	// before start — never a unit hook inside the start transaction, where
	// the virtiofsd Before= edge deadlocks against the VM start.
	VirtiofsdTemplate string
	// JITDir holds one subdirectory per slot; Boot writes <JITDir>/<slot>/jit-config.
	JITDir string
	// Systemctl is the systemctl binary; tests point this at a fake.
	Systemctl string
	// CommandTimeout bounds each systemctl invocation.
	CommandTimeout time.Duration
	// BootGrace is how long an active unit may run without an online or busy
	// runner registration before List reports it as exited for reclamation.
	// Zero disables wedged-slot detection.
	BootGrace time.Duration
	// Runners lists GitHub runner registrations; required when BootGrace > 0.
	Runners RunnerLister
	// Now is injected for tests; defaults to time.Now.
	Now    func() time.Time
	Logger *slog.Logger
}

// Driver controls VMs through their systemd units.
type Driver struct {
	cfg Config
}

// New validates the config and returns a driver.
func New(cfg Config) (*Driver, error) {
	if len(cfg.Slots) == 0 {
		return nil, errors.New("systemdvm: at least one slot is required")
	}
	if strings.TrimSpace(cfg.JITDir) == "" {
		return nil, errors.New("systemdvm: jit dir is required")
	}
	if cfg.UnitTemplate == "" {
		cfg.UnitTemplate = "microvm@%s.service"
	}
	if cfg.VirtiofsdTemplate == "" {
		cfg.VirtiofsdTemplate = "microvm-virtiofsd@%s.service"
	}
	if cfg.Systemctl == "" {
		cfg.Systemctl = "systemctl"
	}
	if cfg.CommandTimeout <= 0 {
		// `systemctl start` now waits for guest boot-readiness (the units are
		// Type=notify and the guest loads its runner image before signalling),
		// which takes tens of seconds and longer under load. A tighter bound
		// aborts healthy boots and takes the dispatcher down with them.
		cfg.CommandTimeout = 300 * time.Second
	}
	if cfg.BootGrace < 0 {
		return nil, errors.New("systemdvm: boot grace must not be negative")
	}
	if cfg.BootGrace > 0 && cfg.Runners == nil {
		return nil, errors.New("systemdvm: runner lister is required when boot grace is positive")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Driver{cfg: cfg}, nil
}

func (d *Driver) unit(slot string) string {
	return fmt.Sprintf(d.cfg.UnitTemplate, slot)
}

func (d *Driver) jitPath(slot string) string {
	return filepath.Join(d.cfg.JITDir, slot, "jit-config")
}

// Boot writes the JIT config for one slot and starts its unit. The context
// bounds the start command only; the VM runs until it powers off or Kill is
// called.
func (d *Driver) Boot(ctx context.Context, spec vm.BootSpec) (vm.Instance, error) {
	if !slices.Contains(d.cfg.Slots, spec.Name) {
		return vm.Instance{}, fmt.Errorf("systemdvm: %q is not a configured slot", spec.Name)
	}
	jitPath := d.jitPath(spec.Name)
	if err := os.MkdirAll(filepath.Dir(jitPath), 0o700); err != nil {
		return vm.Instance{}, fmt.Errorf("systemdvm: create slot dir: %w", err)
	}
	// A VM that powered off on its own leaves its read-only config behind,
	// and only a privileged process may overwrite a 0400 file.
	if err := os.Remove(jitPath); err != nil && !os.IsNotExist(err) {
		return vm.Instance{}, fmt.Errorf("systemdvm: remove stale jit config: %w", err)
	}
	if err := os.WriteFile(jitPath, []byte(spec.JITConfig), 0o400); err != nil {
		return vm.Instance{}, fmt.Errorf("systemdvm: write jit config: %w", err)
	}
	if d.cfg.VirtiofsdTemplate != "" {
		vfs := fmt.Sprintf(d.cfg.VirtiofsdTemplate, spec.Name)
		if _, err := d.run(ctx, "try-restart", vfs); err != nil {
			_ = os.Remove(jitPath)
			return vm.Instance{}, fmt.Errorf("systemdvm: reset virtiofsd %s: %w", spec.Name, err)
		}
	}
	if _, err := d.run(ctx, "start", d.unit(spec.Name)); err != nil {
		_ = os.Remove(jitPath)
		return vm.Instance{}, fmt.Errorf("systemdvm: start %s: %w", spec.Name, err)
	}
	d.cfg.Logger.Info("started runner vm unit", "slot", spec.Name, "unit", d.unit(spec.Name), "job", spec.JobID)
	return vm.Instance{ID: spec.Name, JobID: spec.JobID, State: vm.StateBusy}, nil
}

// List reports every slot whose unit is active or activating. Slots active
// longer than BootGrace with no online or busy runner registration are reported
// as StateExited so the planner reclaims them.
func (d *Driver) List(ctx context.Context) ([]vm.Instance, error) {
	activeSlots := make([]string, 0, len(d.cfg.Slots))
	for _, slot := range d.cfg.Slots {
		state, err := d.activeState(ctx, d.unit(slot))
		if err != nil {
			return nil, err
		}
		switch state {
		case "active", "activating", "reloading":
			activeSlots = append(activeSlots, slot)
		}
	}
	out := make([]vm.Instance, 0, len(activeSlots))
	if len(activeSlots) == 0 || d.cfg.BootGrace <= 0 {
		for _, slot := range activeSlots {
			out = append(out, vm.Instance{ID: slot, State: vm.StateBusy})
		}
		return out, nil
	}

	ages := make(map[string]time.Duration, len(activeSlots))
	needLookup := false
	for _, slot := range activeSlots {
		age := d.unitAge(ctx, slot, d.unit(slot))
		ages[slot] = age
		if age > d.cfg.BootGrace {
			needLookup = true
		}
	}
	if !needLookup {
		for _, slot := range activeSlots {
			out = append(out, vm.Instance{ID: slot, State: vm.StateBusy})
		}
		return out, nil
	}

	runners, err := d.cfg.Runners.ListRunners(ctx)
	if err != nil {
		d.cfg.Logger.Warn("list github runners failed; skipping wedged-slot check", "err", err)
		for _, slot := range activeSlots {
			out = append(out, vm.Instance{ID: slot, State: vm.StateBusy})
		}
		return out, nil
	}

	for _, slot := range activeSlots {
		age := ages[slot]
		if age > d.cfg.BootGrace && !hasHealthyRegistration(slot, runners) {
			d.cfg.Logger.Warn("reclaiming wedged runner slot",
				"slot", slot,
				"unit", d.unit(slot),
				"age", age.Round(time.Second).String(),
				"reason", "no online or busy runner registration after boot grace",
			)
			out = append(out, vm.Instance{ID: slot, State: vm.StateExited})
			continue
		}
		out = append(out, vm.Instance{ID: slot, State: vm.StateBusy})
	}
	return out, nil
}

// Kill stops one slot's unit and removes its JIT config.
func (d *Driver) Kill(ctx context.Context, id string) error {
	if !slices.Contains(d.cfg.Slots, id) {
		return fmt.Errorf("systemdvm: %q is not a configured slot", id)
	}
	if _, err := d.run(ctx, "stop", d.unit(id)); err != nil {
		return fmt.Errorf("systemdvm: stop %s: %w", id, err)
	}
	if err := os.Remove(d.jitPath(id)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("systemdvm: remove jit config: %w", err)
	}
	d.cfg.Logger.Info("stopped runner vm unit", "slot", id, "unit", d.unit(id))
	return nil
}

// activeState runs `systemctl is-active` and returns its first output line.
// An inactive unit exits non-zero but is not an error.
func (d *Driver) activeState(ctx context.Context, unit string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, d.cfg.CommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.cfg.Systemctl, "is-active", unit)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return "", fmt.Errorf("systemdvm: is-active %s: %w", unit, err)
		}
		// Non-zero is expected for inactive units; the state is on stdout.
	}
	state := strings.TrimSpace(strings.SplitN(stdout.String(), "\n", 2)[0])
	if state == "" {
		state = "inactive"
	}
	return state, nil
}

func (d *Driver) run(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, d.cfg.CommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.cfg.Systemctl, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func (d *Driver) unitAge(ctx context.Context, slot, unit string) time.Duration {
	raw, err := d.run(ctx, "show", "-p", "InactiveExitTimestamp", "--timestamp=unix", "--value", unit)
	if err != nil {
		d.cfg.Logger.Warn("read unit age failed; skipping wedged-slot check", "slot", slot, "unit", unit, "err", err)
		return 0
	}
	raw = strings.TrimSpace(strings.TrimPrefix(raw, "InactiveExitTimestamp="))
	if raw == "" || raw == "n/a" {
		return 0
	}
	if !strings.HasPrefix(raw, "@") {
		d.cfg.Logger.Warn("parse unit age failed; skipping wedged-slot check", "slot", slot, "unit", unit, "timestamp", raw)
		return 0
	}
	secs, err := strconv.ParseInt(raw[1:], 10, 64)
	if err != nil {
		d.cfg.Logger.Warn("parse unit age failed; skipping wedged-slot check", "slot", slot, "unit", unit, "timestamp", raw, "err", err)
		return 0
	}
	if secs <= 0 {
		return 0
	}
	age := d.cfg.Now().Sub(time.Unix(secs, 0))
	if age < 0 {
		return 0
	}
	return age
}

func registrationMatchesSlot(name, slot string) bool {
	if name == slot {
		return true
	}
	idx := strings.LastIndex(name, "-")
	return idx > 0 && name[:idx] == slot
}

func hasHealthyRegistration(slot string, runners []Runner) bool {
	for _, r := range runners {
		if !registrationMatchesSlot(r.Name, slot) {
			continue
		}
		if strings.EqualFold(r.Status, "online") || r.Busy {
			return true
		}
	}
	return false
}
