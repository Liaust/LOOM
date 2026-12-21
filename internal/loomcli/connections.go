package loomcli

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/response"
)

var connectionAlias = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
var connectionPurpose = regexp.MustCompile(`^[\pL\pN][\pL\pN ._,-]{0,95}$`)

type connectionDeclaration struct {
	Kind    string `yaml:"kind" json:"kind"`
	Name    string `yaml:"name" json:"name"`
	Account string `yaml:"account,omitempty" json:"account,omitempty"`
	Purpose string `yaml:"purpose,omitempty" json:"purpose,omitempty"`
}

func (entry connectionDeclaration) validate() error {
	switch entry.Kind {
	case "cli", "mcp", "ssh":
	default:
		return errors.New("connection kind must be cli, mcp, or ssh")
	}
	if !connectionAlias.MatchString(entry.Name) || (entry.Account != "" && !connectionAlias.MatchString(entry.Account)) {
		return errors.New("use short aliases for the connection name and account")
	}
	if entry.Purpose != "" && !connectionPurpose.MatchString(entry.Purpose) {
		return errors.New("use a short plain-text purpose")
	}
	return nil
}

func newConnectionsCommand(opts *options) *cobra.Command {
	command := &cobra.Command{Use: "connections", Short: "List and maintain the current profile's connection metadata"}
	var limit int
	var cursor, fieldList string
	list := &cobra.Command{
		Use:   "list",
		Short: "List connections for the current profile on this host",
		Long:  "List the current profile's declarations and its configured Hermes MCP names. Check declared CLI and SSH clients on PATH without starting them. Check connections and effective accounts through the native runtime or client when using them.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 1 || limit > 100 || fieldList != "" && !opts.jsonOutput {
				return &cliUsageError{errors.New("use a limit of 1-100 and --json with --fields")}
			}
			fields, err := parseCLIFields(fieldList,
				[]string{"id", "kind", "name", "account", "purpose", "declared", "client_status", "native_config", "availability", "account_status"},
				"id", "kind", "name")
			if err != nil {
				return err
			}
			root, inventory, err := openConnectionInventory()
			if err != nil {
				return err
			}
			defer root.Close()
			nativeMCP, err := readNativeMCPNames(root, inventory)
			if err != nil {
				return err
			}
			if err := inventory.read(root); err != nil {
				return err
			}
			return renderConnectionInventory(cmd, opts, inventory, nativeMCP, limit, cursor, fields)
		},
	}
	list.Flags().IntVar(&limit, "limit", 25, "maximum connections per page (1-100)")
	list.Flags().StringVar(&cursor, "cursor", "", "continue listing within this profile and host")
	list.Flags().StringVar(&fieldList, "fields", "", "comma-separated JSON fields; IDs and names are always included")
	describeCLIOperation[[]listedConnection](list, false, "safe with the same profile and cursor", "cli.command_failed")
	command.AddCommand(list)
	command.AddCommand(newConnectionChange(opts, "add", "Declare connection metadata"))
	command.AddCommand(newConnectionChange(opts, "correct", "Correct declared connection metadata"))
	command.AddCommand(newConnectionChange(opts, "forget", "Remove a connection declaration"))
	return command
}

type connectionChangeResult struct {
	Action string `json:"action"`
	connectionDeclaration
}

func newConnectionChange(opts *options, action, summary string) *cobra.Command {
	var entry connectionDeclaration
	var input string
	cmd := &cobra.Command{
		Use:   action + " <cli|mcp|ssh> <name>",
		Short: summary,
		Args:  cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			request := entry
			accountChanged, purposeChanged := cmd.Flags().Changed("account"), cmd.Flags().Changed("purpose")
			if cmd.Flags().Changed("input") {
				if len(args) != 0 || accountChanged || purposeChanged {
					return &cliUsageError{errors.New("--input conflicts with positional arguments, --account and --purpose")}
				}
				var supplied struct {
					Kind    string  `json:"kind"`
					Name    string  `json:"name"`
					Account *string `json:"account"`
					Purpose *string `json:"purpose"`
				}
				if err := readCLIObject(cmd, input, &supplied); err != nil {
					return err
				}
				request.Kind, request.Name = supplied.Kind, supplied.Name
				if supplied.Account != nil {
					request.Account, accountChanged = *supplied.Account, true
				}
				if supplied.Purpose != nil {
					request.Purpose, purposeChanged = *supplied.Purpose, true
				}
			} else {
				if len(args) != 2 {
					return &cliUsageError{errors.New("specify connection kind and name")}
				}
				request.Kind, request.Name = args[0], args[1]
			}
			if err := request.validate(); err != nil {
				return &cliUsageError{err}
			}
			if action == "correct" && !accountChanged && !purposeChanged {
				return &cliUsageError{errors.New("specify --account or --purpose to correct")}
			}
			root, inventory, err := openConnectionInventory()
			if err != nil {
				return err
			}
			defer root.Close()
			result, err := inventory.change(root, action, request, accountChanged, purposeChanged)
			if err != nil {
				return err
			}
			if opts.jsonOutput {
				return writeCLISuccess(cmd, opts, connectionChangeResult{action, result})
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s %s %s\n", action, result.Kind, result.Name)
			return err
		},
	}
	if action != "forget" {
		cmd.Use = action + " [<cli|mcp|ssh> <name>]"
		cmd.Flags().StringVar(&input, "input", "", "read one JSON object with kind, name, account and purpose from stdin (-)")
		cmd.Flags().StringVar(&entry.Account, "account", "", "Non-sensitive account alias")
		cmd.Flags().StringVar(&entry.Purpose, "purpose", "", "Short, non-sensitive purpose")
		cmd.MarkFlagsMutuallyExclusive("input", "account")
		cmd.MarkFlagsMutuallyExclusive("input", "purpose")
		cmd.Example = "  loom connections " + action + " cli gh --account work"
	}
	describeCLIOperation[connectionChangeResult](cmd, true, "check connections list before retrying", "cli.command_failed")
	return cmd
}

type listedConnection struct {
	ID string `json:"id"`
	connectionDeclaration
	Declared      bool   `json:"declared"`
	ClientStatus  string `json:"client_status,omitempty"`
	NativeConfig  string `json:"native_config,omitempty"`
	Availability  string `json:"availability"`
	AccountStatus string `json:"account_status"`
}

func renderConnectionInventory(cmd *cobra.Command, opts *options, inventory connectionInventory, nativeMCP map[string]bool, limit int, cursor string, fields []string) error {
	entries := make([]listedConnection, 0, len(inventory.Connections)+len(nativeMCP))
	configStatus := func(enabled bool) string {
		if !enabled {
			return "disabled"
		}
		return "configured"
	}
	for _, entry := range inventory.Connections {
		listed := listedConnection{ID: entry.Kind + ":" + entry.Name, connectionDeclaration: entry, Declared: true, Availability: "unverified", AccountStatus: "unverified"}
		switch entry.Kind {
		case "cli":
			listed.ClientStatus = connectionClientStatus(entry.Name)
		case "ssh":
			listed.ClientStatus = connectionClientStatus("ssh")
		}
		if enabled, configured := nativeMCP[entry.Name]; entry.Kind == "mcp" && configured {
			listed.NativeConfig = configStatus(enabled)
			delete(nativeMCP, entry.Name)
		}
		entries = append(entries, listed)
	}
	for name, enabled := range nativeMCP {
		entries = append(entries, listedConnection{
			ID:                    "mcp:" + name,
			connectionDeclaration: connectionDeclaration{Kind: "mcp", Name: name},
			NativeConfig:          configStatus(enabled),
			Availability:          "unverified",
			AccountStatus:         "unverified",
		})
	}
	compare := func(a, b listedConnection) int {
		if kindOrder := strings.Compare(a.Kind, b.Kind); kindOrder != 0 {
			return kindOrder
		}
		return strings.Compare(a.Name, b.Name)
	}
	slices.SortFunc(entries, compare)
	scope := inventory.Profile + "\x00" + inventory.Host + "\x00"
	if cursor != "" {
		if len(cursor) > 1024 {
			return &cliUsageError{errors.New("invalid connection cursor")}
		}
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		kind, name, valid := strings.Cut(strings.TrimPrefix(string(raw), scope), ":")
		if err != nil || !strings.HasPrefix(string(raw), scope) || !valid ||
			(connectionDeclaration{Kind: kind, Name: name}).validate() != nil {
			return &cliUsageError{errors.New("invalid connection cursor for this profile and host")}
		}
		marker := listedConnection{connectionDeclaration: connectionDeclaration{Kind: kind, Name: name}}
		first, found := slices.BinarySearchFunc(entries, marker, compare)
		if found {
			first++
		}
		entries = entries[first:]
	}
	var next string
	if len(entries) > limit {
		entries = entries[:limit]
		next = base64.RawURLEncoding.EncodeToString([]byte(scope + entries[limit-1].ID))
	}
	if opts.jsonOutput {
		rows, err := projectCLIRows(entries, fields)
		if err != nil {
			return err
		}
		type inventoryPage struct {
			Profile     string          `json:"profile"`
			Host        string          `json:"host"`
			Connections json.RawMessage `json:"connections"`
		}
		metadata := response.NewMeta(correlation.Normalize(opts.correlationID))
		metadata.Source, metadata.Freshness = "local-cli", ""
		return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
			OK   bool            `json:"ok"`
			Data json.RawMessage `json:"data"`
			Meta cliPageMeta     `json:"meta"`
			inventoryPage
		}{true, rows, cliPageMeta{metadata, cliCursor(next)}, inventoryPage{inventory.Profile, inventory.Host, rows}})
	}
	var report strings.Builder
	fmt.Fprintf(&report, "Profile: %s (%s)\n", inventory.Profile, inventory.Host)
	if len(entries) == 0 {
		fmt.Fprintln(&report, "No connections listed.")
	}
	for _, entry := range entries {
		var source []string
		if entry.Declared {
			source = append(source, "declared")
		}
		if entry.NativeConfig != "" {
			source = append(source, entry.NativeConfig+" in Hermes")
		}
		if entry.ClientStatus != "" {
			source = append(source, "native client: "+entry.ClientStatus)
		}
		fmt.Fprintf(&report, "  %s %s [%s, availability: %s]", entry.Kind, entry.Name, strings.Join(source, ", "), entry.Availability)
		if entry.Account != "" {
			fmt.Fprintf(&report, " account: %s (%s)", entry.Account, entry.AccountStatus)
		}
		if entry.Purpose != "" {
			fmt.Fprintf(&report, " — %s", entry.Purpose)
		}
		fmt.Fprintln(&report)
	}
	if next != "" {
		fmt.Fprintln(&report, "Continue with --cursor", next)
	}
	_, err := fmt.Fprint(cmd.OutOrStdout(), report.String())
	return err
}

func connectionClientStatus(name string) string {
	_, err := exec.LookPath(name)
	switch {
	case err == nil:
		return "installed"
	case errors.Is(err, exec.ErrNotFound):
		return "missing"
	default:
		return "unverified"
	}
}
