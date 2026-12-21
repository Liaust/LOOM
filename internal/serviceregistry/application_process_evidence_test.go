package serviceregistry

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const applicationProcessFixtureInvocation = "0123456789abcdef0123456789abcdef"
const applicationProcessFixtureUnit = "loom-application@la-0123456789abcdef01234567.service"

func applicationProcessFailedReply(unit string) string {
	return "Id=" + unit + "\n" +
		"LoadState=loaded\nUnitFileState=static\nActiveState=failed\nSubState=failed\n" +
		"MainPID=0\nControlPID=0\nJob=\nInvocationID=" + applicationProcessFixtureInvocation + "\nControlGroup=\n"
}

type applicationProcessEvidenceFixtureHost struct {
	*applicationFixtureHost
	observe func(context.Context, ApplicationGeneration) (ApplicationProcessObservation, error)
}

func (h applicationProcessEvidenceFixtureHost) Observe(ctx context.Context, g ApplicationGeneration) (ApplicationProcessObservation, error) {
	return h.observe(ctx, g)
}

func TestApplicationRuntimeProcessEvidenceRetriesStartup(t *testing.T) {
	runtime, host, request, _ := applicationTestRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reads := 0
	runtime.System = applicationProcessEvidenceFixtureHost{host, func(ctx context.Context, g ApplicationGeneration) (ApplicationProcessObservation, error) {
		reads++
		if reads == 1 {
			transition := strings.NewReplacer("ActiveState=failed", "ActiveState=activating", "SubState=failed", "SubState=start").Replace(applicationProcessFailedReply(g.Owner.Unit()))
			return applicationDecodeProcessEvidence([]byte(transition), g.Owner.Unit())
		}
		return host.Observe(ctx, g)
	}}
	receipt, err := runtime.Execute(ctx, 1234, request)
	if err != nil || receipt.State != "succeeded" || receipt.Readiness.Process != "satisfied" || reads < 2 || host.restarts != 1 {
		t.Fatalf("apply did not settle after the startup transition: state=%s readiness=%s reads=%d restarts=%d err=%v",
			receipt.State, receipt.Readiness.Process, reads, host.restarts, err)
	}
}

func TestApplicationRuntimeProcessEvidenceDoesNotReconcileAnUnprovenStop(t *testing.T) {
	runtime, host, request, _ := applicationTestRuntime(t)
	ctx := context.Background()
	applied, err := runtime.Execute(ctx, 1234, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Operation, request.OperationToken = "retire", "retire-process-evidence"
	request.ExpectedInstallationRevision = applied.InstallationRevision
	request.Manifest = nil
	interrupted := errors.New("fixture stop interrupted")
	runtime.FailureHook = func(stage string) error {
		if stage == "effect:stop" {
			return interrupted
		}
		return nil
	}
	if _, err := runtime.Execute(ctx, 1234, request); !errors.Is(err, interrupted) {
		t.Fatalf("fixture did not leave the stop intent pending: %v", err)
	}
	unit := request.Owner.Unit()
	stopped := strings.NewReplacer("ActiveState=failed", "ActiveState=inactive", "SubState=failed", "SubState=dead").Replace(applicationProcessFailedReply(unit))
	managerReply := []byte(stopped)
	runtime.System = applicationProcessEvidenceFixtureHost{host, func(_ context.Context, g ApplicationGeneration) (ApplicationProcessObservation, error) {
		return applicationDecodeProcessEvidence(managerReply, g.Owner.Unit())
	}}
	runtime.FailureHook = func(stage string) error {
		if stage == "intent:stop" {
			return interrupted
		}
		return nil
	}
	for _, reply := range []string{
		strings.Replace(stopped, "MainPID=0\n", "", 1),
		strings.Replace(stopped, "Job=", "Job=123", 1),
		strings.Replace(stopped, "UnitFileState=static", "UnitFileState=masked", 1),
	} {
		managerReply = []byte(reply)
		result, err := runtime.Execute(ctx, 1234, request)
		if !errors.Is(err, interrupted) || result.Retired || host.removals != 0 {
			t.Fatalf("unproven observation reconciled the stop: state=%s retired=%t removals=%d err=%v", result.State, result.Retired, host.removals, err)
		}
		inspect := request
		inspect.Operation = "inspect"
		observed, err := runtime.Execute(ctx, 1234, inspect)
		if err != nil || observed.Readiness.Process == "stopped" || observed.Process.State != "unknown" {
			t.Fatalf("inspection treated unproven evidence as stopped: process=%s readiness=%s err=%v", observed.Process.State, observed.Readiness.Process, err)
		}
	}
	managerReply = []byte(stopped)
	result, err := runtime.Execute(ctx, 1234, request)
	if err != nil || !result.Retired || host.removals != 1 {
		t.Fatalf("settled stop did not reconcile: state=%s retired=%t removals=%d err=%v", result.State, result.Retired, host.removals, err)
	}
}

func TestApplicationProcessEvidenceQualifiesSettledUnits(t *testing.T) {
	unit := applicationProcessFixtureUnit
	group := "/system.slice/" + unit
	failed := applicationProcessFailedReply(unit)
	inactive := strings.NewReplacer("ActiveState=failed", "ActiveState=inactive", "SubState=failed", "SubState=dead").Replace(failed)
	fresh := strings.Replace(inactive, applicationProcessFixtureInvocation, "", 1)
	for _, test := range []struct {
		name string
		raw  string
		want ApplicationProcessObservation
	}{
		{"failed", failed, ApplicationProcessObservation{State: "failed", InvocationID: applicationProcessFixtureInvocation}},
		{"stopped after running", inactive, ApplicationProcessObservation{State: "inactive", InvocationID: applicationProcessFixtureInvocation}},
		{"fresh static template", fresh, ApplicationProcessObservation{State: "inactive"}},
		{"fresh disabled template", strings.Replace(fresh, "UnitFileState=static", "UnitFileState=disabled", 1), ApplicationProcessObservation{State: "inactive"}},
		{"fresh missing unit", strings.NewReplacer("LoadState=loaded", "LoadState=not-found", "UnitFileState=static", "UnitFileState=").Replace(fresh), ApplicationProcessObservation{State: "inactive"}},
		{"running", strings.NewReplacer(
			"ActiveState=failed", "ActiveState=active", "SubState=failed", "SubState=running", "MainPID=0", "MainPID=123", "ControlGroup=", "ControlGroup="+group,
		).Replace(failed), ApplicationProcessObservation{State: "active", PID: 123, InvocationID: applicationProcessFixtureInvocation, ControlGroup: group}},
		{"persistent mask", strings.Replace(fresh, "LoadState=loaded", "LoadState=masked", 1), ApplicationProcessObservation{State: "unknown", Masked: true}},
		{"runtime mask on loaded unit", strings.Replace(failed, "UnitFileState=static", "UnitFileState=masked-runtime", 1), ApplicationProcessObservation{State: "unknown", Masked: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := applicationDecodeProcessEvidence([]byte(test.raw), unit)
			if err != nil || got != test.want {
				t.Fatalf("observation = %+v, %v; want %+v", got, err, test.want)
			}
		})
	}
}

func TestApplicationProcessEvidenceRejectsInvalidOrUnsettledReplies(t *testing.T) {
	unit := applicationProcessFixtureUnit
	failed := applicationProcessFailedReply(unit)
	for _, test := range []struct {
		name string
		raw  string
	}{
		{"empty reply", ""},
		{"oversized reply", failed + strings.Repeat("a", 4096)},
		{"partial last line", strings.TrimSuffix(failed, "\n")},
		{"missing key", strings.Replace(failed, "MainPID=0\n", "", 1)},
		{"different key", strings.Replace(failed, "Job=", "Unexpected=", 1)},
		{"duplicate key", failed + "MainPID=0\n"},
		{"duplicate replaces a required key", strings.Replace(failed, "ControlPID=0", "MainPID=0", 1)},
		{"separate records", failed + "\n" + failed},
		{"missing identity", strings.Replace(failed, unit, "", 1)},
		{"wrong identity", strings.Replace(failed, unit, "another.service", 1)},
		{"empty PID", strings.Replace(failed, "MainPID=0", "MainPID=", 1)},
		{"invalid PID", strings.Replace(failed, "MainPID=0", "MainPID=bad", 1)},
		{"prefixed PID", strings.Replace(failed, "MainPID=0", "MainPID=+0", 1)},
		{"negative PID", strings.Replace(failed, "MainPID=0", "MainPID=-1", 1)},
		{"zero padded PID", strings.Replace(failed, "MainPID=0", "MainPID=00", 1)},
		{"overflowing PID", strings.Replace(failed, "MainPID=0", "MainPID=2147483648", 1)},
		{"live main PID", strings.Replace(failed, "MainPID=0", "MainPID=3", 1)},
		{"invalid control PID", strings.Replace(failed, "ControlPID=0", "ControlPID=00", 1)},
		{"control PID present", strings.Replace(failed, "ControlPID=0", "ControlPID=5", 1)},
		{"queued job", strings.Replace(failed, "Job=", "Job=12", 1)},
		{"literal zero job", strings.Replace(failed, "Job=", "Job=0", 1)},
		{"missing invocation", strings.Replace(failed, applicationProcessFixtureInvocation, "", 1)},
		{"all-zero invocation", strings.Replace(failed, applicationProcessFixtureInvocation, strings.Repeat("0", 32), 1)},
		{"non-hex invocation", strings.Replace(failed, applicationProcessFixtureInvocation, strings.Repeat("g", 32), 1)},
		{"retained cgroup", strings.Replace(failed, "ControlGroup=", "ControlGroup=/system.slice/"+unit, 1)},
		{"foreign cgroup", strings.Replace(failed, "ControlGroup=", "ControlGroup=/system.slice/other.service", 1)},
		{"load error", strings.Replace(failed, "LoadState=loaded", "LoadState=error", 1)},
		{"missing unit with failure history", strings.NewReplacer("LoadState=loaded", "LoadState=not-found", "UnitFileState=static", "UnitFileState=").Replace(failed)},
		{"unowned transient unit", strings.Replace(failed, "UnitFileState=static", "UnitFileState=transient", 1)},
		{"failed before auto restart", strings.Replace(failed, "SubState=failed", "SubState=failed-before-auto-restart", 1)},
		{"start in progress", strings.NewReplacer("ActiveState=failed", "ActiveState=activating", "SubState=failed", "SubState=start").Replace(failed)},
		{"stop in progress", strings.NewReplacer("ActiveState=failed", "ActiveState=deactivating", "SubState=failed", "SubState=stop-post").Replace(failed)},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := applicationDecodeProcessEvidence([]byte(test.raw), unit)
			if got != (ApplicationProcessObservation{State: "unknown"}) {
				t.Fatalf("unsupported evidence was retained: %+v, %v", got, err)
			}
			if err != nil && err.Error() != "application.process.manager_evidence" {
				t.Fatalf("unexpected diagnostic: %v", err)
			}
		})
	}
}
