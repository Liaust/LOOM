package process

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
)

func TestStartTicks(t *testing.T) {
	stat := "42 (worker ) with ( spaces)) S" + strings.Repeat(" 0", 18) + " 18446744073709551615 0\n"
	if got := startTicks([]byte(stat), 42); got != ^uint64(0) {
		t.Fatalf("start ticks = %d", got)
	}
	for _, bad := range []string{
		"garbage", "42 (short) S 0", "43" + stat[2:],
		strings.Replace(stat, "18446744073709551615", "18446744073709551616", 1),
		strings.Replace(stat, "18446744073709551615", "0", 1),
	} {
		if got := startTicks([]byte(bad), 42); got != 0 {
			t.Errorf("startTicks(%q) = %d, want no identity", bad, got)
		}
	}
}

func TestProcessBindingRequiresCompleteIdentity(t *testing.T) {
	from := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	ref := observation.ProcessRef{NodeID: "node-a", BootID: "boot-a", PID: 42, StartTicks: 10}
	binding := observation.Binding{
		Scope:    observation.ScopeRef{NodeID: ref.NodeID, BoxID: "box-a"},
		Work:     observation.WorkRef{JobID: "job-a", AttemptID: "attempt-a"},
		Process:  ref,
		Lifetime: observation.TimeRange{From: from, Until: from.Add(time.Second)},
	}
	if !binding.Matches(binding.Scope, ref, from) {
		t.Fatal("complete process identity did not join")
	}
	for _, changed := range []observation.ProcessRef{
		{NodeID: ref.NodeID, BootID: ref.BootID, PID: ref.PID},
		{NodeID: ref.NodeID, BootID: ref.BootID, PID: ref.PID, StartTicks: ref.StartTicks + 1},
		{NodeID: ref.NodeID, BootID: "boot-b", PID: ref.PID, StartTicks: ref.StartTicks},
	} {
		if binding.Matches(binding.Scope, changed, from) {
			t.Errorf("incorrect process joined: %+v", changed)
		}
	}
}

func TestReadIdentity(t *testing.T) {
	ref, gap := ReadIdentity("node-a", os.Getpid())
	if runtime.GOOS != "linux" {
		if ref != (observation.ProcessRef{}) || gap != observation.GapUnsupported {
			t.Fatalf("non-Linux identity = %+v, gap = %q", ref, gap)
		}
		return
	}
	if gap != "" || !ref.Valid() || ref.PID != os.Getpid() || ref.NodeID != "node-a" {
		t.Fatal("local Linux process identity is unavailable or invalid")
	}
}
