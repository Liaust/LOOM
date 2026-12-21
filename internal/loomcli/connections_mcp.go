package loomcli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"
)

// Recheck the registration in the opened profile and read Hermes's configured
// aliases and disabled markers. Live attachments belong to the native runtime.
func readNativeMCPNames(root *os.File, inventory connectionInventory) (map[string]bool, error) {
	file, err := openConnectionFile(root, "config.yaml", unix.O_RDONLY, false)
	if err != nil {
		return nil, fmt.Errorf("reopen the selected native profile configuration: %w", err)
	}
	defer file.Close()
	contents, err := readConnectionFile(file)
	if err != nil {
		return nil, fmt.Errorf("read the selected native profile configuration: %w", err)
	}
	var config struct {
		ProfileContext struct {
			Environment struct {
				Profile string `yaml:"LOOM_RUNTIME_PROFILE"`
			} `yaml:"environment"`
		} `yaml:"profile_context"`
		Servers yaml.Node `yaml:"mcp_servers"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(contents))
	if err := decoder.Decode(&config); err != nil || decoder.Decode(new(yaml.Node)) != io.EOF {
		return nil, errors.New("could not read MCP declarations from the native profile")
	}
	if config.ProfileContext.Environment.Profile != inventory.Profile {
		return nil, errors.New("native profile registration changed; retry connections list")
	}
	if !inventory.Hermes || config.Servers.Kind == 0 {
		return nil, nil
	}
	var servers map[string]*struct {
		Enabled *bool `yaml:"enabled"`
	}
	if err := config.Servers.Decode(&servers); err != nil {
		return nil, errors.New("could not read MCP declarations from the native profile")
	}
	names := make(map[string]bool)
	for name, server := range servers {
		if server != nil && connectionAlias.MatchString(name) {
			names[name] = server.Enabled == nil || *server.Enabled
		}
	}
	return names, nil
}
