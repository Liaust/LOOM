package identity

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"
)

const maxProfileConfigSize = 1 << 20

var (
	profileName   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	permissionKey = regexp.MustCompile(`^[a-z][a-z0-9_.:-]{0,63}$`)
)

type RuntimeProfile struct {
	Name        string              `json:"profile"`
	Box         string              `json:"box,omitempty"`
	Permissions map[string][]string `json:"permissions"`
	// Home is local only. Consumers need not re-resolve an ambient home.
	Home string `json:"-"`
}

// ResolveRuntimeProfile reads the current native profile on every call.
// The shared shell can also set HERMES_HOME, so the profile subprocess
// environment must match the registration in that profile's settings.
// A zero result is unbound. The selection is local configuration, and
// must not be used by a remote service as proof of the caller's identity.
func ResolveRuntimeProfile() RuntimeProfile {
	name := os.Getenv("LOOM_RUNTIME_PROFILE")
	home := os.Getenv("HERMES_HOME")
	if shell := os.Getenv("OPENCLAW_SHELL"); shell != "" {
		if shell != "exec" || name != "" || home != "" {
			return RuntimeProfile{}
		}
		name, home = specialistProfile()
	}
	if !profileName.MatchString(name) || name == "owner" || name == "unbound" || !filepath.IsAbs(home) {
		return RuntimeProfile{}
	}

	raw, err := readProfileConfig(filepath.Join(home, "config.yaml"))
	if err != nil {
		return RuntimeProfile{}
	}
	var config struct {
		ProfileContext struct {
			Environment struct {
				Profile string `yaml:"LOOM_RUNTIME_PROFILE"`
				Box     string `yaml:"LOOM_BOX_KEY"`
			} `yaml:"environment"`
			LOOM struct {
				Permissions map[string][]string `yaml:"permissions"`
			} `yaml:"loom"`
		} `yaml:"profile_context"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&config); err != nil || decoder.Decode(new(yaml.Node)) != io.EOF {
		return RuntimeProfile{}
	}
	context := config.ProfileContext
	if context.Environment.Profile != name || context.LOOM.Permissions == nil {
		return RuntimeProfile{}
	}
	for resource, actions := range context.LOOM.Permissions {
		if !permissionKey.MatchString(resource) || len(actions) == 0 {
			return RuntimeProfile{}
		}
		for _, action := range actions {
			if !permissionKey.MatchString(action) {
				return RuntimeProfile{}
			}
		}
		slices.Sort(actions)
		context.LOOM.Permissions[resource] = slices.Compact(actions)
	}
	box := context.Environment.Box
	if !profileName.MatchString(box) {
		box = ""
	}
	return RuntimeProfile{Name: name, Box: box, Permissions: context.LOOM.Permissions, Home: home}
}

// On this OpenClaw version tools.exec.pathPrepend is per agent; store env
// is gateway-wide. Match only a configured profile bin in native state.
// Neither the working directory nor an executable found on PATH selects it.
func specialistProfile() (name, home string) {
	state := os.Getenv("OPENCLAW_STATE_DIR")
	if !filepath.IsAbs(state) {
		return "", ""
	}
	state = filepath.Clean(state)
	if state == "/" {
		return "", ""
	}
	prefix := filepath.Join(state, "agents") + "/"
	for _, path := range filepath.SplitList(os.Getenv("PATH")) {
		relative, ok := strings.CutPrefix(path, prefix)
		if !ok {
			continue
		}
		id, rest, ok := strings.Cut(relative, "/")
		if !ok || rest != "agent/loom/bin" {
			continue
		}
		if name != "" && name != id || !profileName.MatchString(id) {
			return "", ""
		}
		name, home = id, filepath.Dir(path)
	}
	return name, home
}

func readProfileConfig(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxProfileConfigSize {
		return nil, os.ErrInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxProfileConfigSize+1))
	if len(raw) > maxProfileConfigSize {
		return nil, os.ErrInvalid
	}
	return raw, err
}
