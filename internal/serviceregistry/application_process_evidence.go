package serviceregistry

import (
	"strconv"
	"strings"
)

const applicationProcessProperties = "Id,LoadState,UnitFileState,ActiveState,SubState,MainPID,ControlPID,Job,InvocationID,ControlGroup"

// Decode one systemctl show --all reply. Only settled states are returned as
// such, even when a caller retains the observation after an error.
func applicationDecodeProcessEvidence(raw []byte, unit string) (ApplicationProcessObservation, error) {
	unknown := ApplicationProcessObservation{State: "unknown"}
	invalid := applicationError("process.manager_evidence")
	const maxReplyBytes = 4096
	if len(raw) == 0 || len(raw) > maxReplyBytes || raw[len(raw)-1] != '\n' {
		return unknown, invalid
	}
	properties := strings.Split(applicationProcessProperties, ",")
	values := make(map[string]string, len(properties))
	for _, line := range strings.Split(string(raw[:len(raw)-1]), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if _, duplicate := values[key]; !ok || duplicate || len(values) == len(properties) {
			return unknown, invalid
		}
		values[key] = value
	}
	for _, key := range properties {
		if _, ok := values[key]; !ok {
			return unknown, invalid
		}
	}
	if values["Id"] != unit || unit == "" {
		return unknown, invalid
	}
	mainPID, mainErr := strconv.ParseUint(values["MainPID"], 10, 31)
	controlPID, controlErr := strconv.ParseUint(values["ControlPID"], 10, 31)
	if mainErr != nil || controlErr != nil || strconv.FormatUint(mainPID, 10) != values["MainPID"] ||
		strconv.FormatUint(controlPID, 10) != values["ControlPID"] {
		return unknown, invalid
	}
	invocation, group := values["InvocationID"], values["ControlGroup"]
	expectedGroup := "/system.slice/" + unit
	if (invocation != "" && !applicationProcessInvocationID(invocation)) || (group != "" && group != expectedGroup) {
		return unknown, invalid
	}
	job := values["Job"]
	if job != "" {
		// systemctl prints an empty property for no job and a positive uint32
		// job ID otherwise. A literal zero is not its no-job representation.
		id, err := strconv.ParseUint(job, 10, 32)
		if err != nil || id == 0 || strconv.FormatUint(id, 10) != job {
			return unknown, invalid
		}
	}
	load, file := values["LoadState"], values["UnitFileState"]
	state, substate := values["ActiveState"], values["SubState"]
	if state == "" || substate == "" {
		return unknown, invalid
	}
	if load == "masked" || file == "masked" || file == "masked-runtime" {
		unknown.Masked = true
		return unknown, nil
	}
	// The pinned manager still exposes all properties for a freshly missing
	// service. Only that exact, quiescent shape is equivalent to inactive.
	quiet := mainPID == 0 && controlPID == 0 && job == "" && group == ""
	if load == "not-found" && file == "" && state == "inactive" && substate == "dead" && quiet && invocation == "" {
		return ApplicationProcessObservation{State: "inactive"}, nil
	}
	if load != "loaded" {
		return unknown, invalid
	}
	switch file {
	case "static", "disabled", "enabled", "enabled-runtime", "linked", "linked-runtime", "indirect":
	default:
		return unknown, invalid
	}
	if job != "" || controlPID != 0 {
		return unknown, nil
	}
	// systemd can retain a cgroup after marking a failed or stopped unit if
	// processes remain. Even an exact cgroup is not proof of quiescence.
	switch {
	case state == "inactive" && substate == "dead" && quiet:
		return ApplicationProcessObservation{State: state, InvocationID: invocation}, nil
	case state == "failed" && substate == "failed" && quiet && invocation != "":
		return ApplicationProcessObservation{State: state, InvocationID: invocation}, nil
	case state == "active" && substate == "running" && mainPID > 0 && invocation != "" && group == expectedGroup:
		return ApplicationProcessObservation{State: state, PID: int(mainPID), InvocationID: invocation, ControlGroup: group}, nil
	}
	// In-flight replies remain retryable through the normal health wait, which
	// treats any unproven process observation as pending.
	return unknown, invalid
}

func applicationProcessInvocationID(id string) bool {
	if len(id) != 32 || id == "00000000000000000000000000000000" {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
