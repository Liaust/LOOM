package loomcli

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/version"
)

const cliInterfaceVersion = "2.2"

type cliHelp struct {
	Interface     string        `json:"interface_version,omitempty"`
	Path          string        `json:"path"`
	Summary       string        `json:"summary"`
	Group         string        `json:"group,omitempty"`
	Usage         string        `json:"usage"`
	Examples      []string      `json:"examples,omitempty"`
	Commands      []cliHelp     `json:"commands,omitempty"`
	Arguments     []cliArgument `json:"arguments,omitempty"`
	Flags         []cliFlag     `json:"flags,omitempty"`
	RequiredFlags [][]string    `json:"required_flag_groups,omitempty"`
	Exclusive     [][]string    `json:"exclusive_flag_groups,omitempty"`
	OneRequired   [][]string    `json:"one_required_flag_groups,omitempty"`
	Operation     *cliOperation `json:"operation,omitempty"`
}

type cliArgument struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
	Type     string `json:"type"`
}

type cliFlag struct {
	Name     string `json:"name"`
	Short    string `json:"short,omitempty"`
	Type     string `json:"type"`
	Default  string `json:"default"`
	Required bool   `json:"required,omitempty"`
	Help     string `json:"help"`
}

type cliOperation struct {
	Mutation   bool       `json:"mutation"`
	Retry      string     `json:"retry"`
	ResultType string     `json:"result_type"`
	Result     []cliField `json:"result_fields,omitempty"`
	Errors     []string   `json:"errors"`
}

type cliField struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

const cliOperationAnnotation = "loom.cli.operation"

// Keep operation metadata beside the handler. Result fields come from Go's
// response types, using the same JSON names that consumers receive.
func describeCLIOperation[T any](cmd *cobra.Command, mutation bool, retry string, codes ...string) {
	result := reflect.TypeFor[T]()
	details := cliOperation{Mutation: mutation, Retry: retry, ResultType: cliJSONType(result), Errors: append([]string{"cli.usage"}, codes...)}
	for result.Kind() == reflect.Pointer || result.Kind() == reflect.Slice || result.Kind() == reflect.Array {
		result = result.Elem()
	}
	if result.Kind() == reflect.Struct {
		for _, field := range reflect.VisibleFields(result) {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.Anonymous && name == "" || !field.IsExported() || name == "-" {
				continue
			}
			if name == "" {
				name = field.Name
			}
			details.Result = append(details.Result, cliField{name, cliJSONType(field.Type)})
		}
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		panic(err) // The metadata contains only strings and booleans.
	}
	if cmd.Annotations == nil {
		cmd.Annotations = make(map[string]string)
	}
	cmd.Annotations[cliOperationAnnotation] = string(encoded)
}

func cliJSONType(typ reflect.Type) string {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ == reflect.TypeFor[json.RawMessage]() {
		return "any"
	}
	if typ.Implements(reflect.TypeFor[encoding.TextMarshaler]()) {
		return "string"
	}
	switch typ.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Map, reflect.Struct:
		return "object"
	default:
		return "any"
	}
}

func addCLIGroup(root *cobra.Command, group string, commands ...*cobra.Command) {
	for _, cmd := range commands {
		cmd.GroupID = group
		root.AddCommand(cmd)
	}
}

func addCLICompatibility(parent *cobra.Command, commands ...*cobra.Command) {
	for _, cmd := range commands {
		cmd.Hidden = true
		parent.AddCommand(cmd)
	}
}

func hideCLIChildren(parent *cobra.Command, visible ...string) {
	for _, child := range parent.Commands() {
		if !child.Hidden {
			child.Hidden = true
			for _, name := range visible {
				if child.Name() == name {
					child.Hidden = false
					break
				}
			}
		}
	}
}

func setCLIHelp(root *cobra.Command, opts *options) {
	root.SetHelpCommand(&cobra.Command{
		Use: "help [command]", Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			target, remaining, err := root.Find(args)
			if err != nil || len(remaining) != 0 {
				return &cliUsageError{fmt.Errorf("unknown help topic")}
			}
			return target.Help()
		},
	})
	defaultHelp := root.HelpFunc()
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if !opts.jsonOutput {
			if cmd == root {
				printCLIRootHelp(root)
			} else {
				defaultHelp(cmd, args)
			}
			return
		}
		depth := 2
		if cmd == root {
			depth = 1
		}
		_ = writeCLISuccess(cmd, opts, describeCLIHelp(cmd, depth, true))
	})
}

func printCLIRootHelp(root *cobra.Command) {
	out := root.OutOrStdout()
	fmt.Fprintf(out, "%s\n\nUsage: loom [command] [flags]\n", root.Short)
	for _, group := range root.Groups() {
		fmt.Fprintln(out, "\n"+group.Title)
		for _, cmd := range root.Commands() {
			if cmd.GroupID == group.ID && cmd.IsAvailableCommand() {
				fmt.Fprintf(out, "  %-12s %s\n", cmd.Name(), cmd.Short)
			}
		}
	}
	fmt.Fprintln(out, "\nExamples:\n"+root.Example)
	fmt.Fprintln(out, "\nUse loom <command> --help for arguments, flags and examples.")
}

func describeCLIHelp(cmd *cobra.Command, depth int, detail bool) cliHelp {
	help := cliHelp{
		Path: cmd.CommandPath(), Summary: cmd.Short, Group: cmd.GroupID, Usage: cmd.UseLine(),
		Examples: strings.FieldsFunc(cmd.Example, func(r rune) bool { return r == '\n' }),
	}
	for i, example := range help.Examples {
		help.Examples[i] = strings.TrimSpace(example)
	}
	if depth > 0 {
		for _, sub := range cmd.Commands() {
			if sub.IsAvailableCommand() {
				help.Commands = append(help.Commands, describeCLIHelp(sub, depth-1, false))
			}
		}
	}
	if !detail {
		return help
	}
	help.Interface = cliInterfaceVersion
	if !cmd.HasParent() {
		order := make(map[string]int)
		for i, group := range cmd.Groups() {
			order[group.ID] = i
		}
		sort.SliceStable(help.Commands, func(i, j int) bool {
			return order[help.Commands[i].Group] < order[help.Commands[j].Group]
		})
	}
	for _, argument := range strings.Fields(cmd.Use)[1:] {
		if strings.HasPrefix(argument, "<") || strings.HasPrefix(argument, "[") {
			help.Arguments = append(help.Arguments, cliArgument{strings.Trim(argument, "<>[]"), argument[0] == '<', "string"})
		}
	}
	if metadata := cmd.Annotations[cliOperationAnnotation]; metadata != "" {
		_ = json.Unmarshal([]byte(metadata), &help.Operation)
	}
	// Inherited flags are merged by Cobra before invoking help.
	cmd.InheritedFlags()
	cmd.Flags().VisitAll(func(flag *pflag.Flag) {
		if flag.Hidden || flag.Deprecated != "" || flag.Name == "help" {
			return
		}
		help.Flags = append(help.Flags, cliFlag{
			flag.Name, flag.Shorthand, flag.Value.Type(), flag.DefValue,
			len(flag.Annotations[cobra.BashCompOneRequiredFlag]) != 0, flag.Usage,
		})
		for _, group := range []struct {
			key string
			dst *[][]string
		}{
			{"cobra_annotation_required_if_others_set", &help.RequiredFlags},
			{"cobra_annotation_mutually_exclusive", &help.Exclusive},
			{"cobra_annotation_one_required", &help.OneRequired},
		} {
			for _, names := range flag.Annotations[group.key] {
				// Visit each group from its first declared flag, once.
				if fields := strings.Fields(names); len(fields) > 0 && fields[0] == flag.Name {
					*group.dst = append(*group.dst, fields)
				}
			}
		}
	})
	return help
}

func writeCLISuccess[T any](cmd *cobra.Command, opts *options, data T) error {
	envelope := response.Success(correlation.Normalize(opts.correlationID), data)
	envelope.Meta.Source, envelope.Meta.Freshness = "local-cli", ""
	return json.NewEncoder(cmd.OutOrStdout()).Encode(envelope)
}

func renderCLIVersion(cmd *cobra.Command, opts *options) error {
	if _, err := resolveOutputMode(opts); err != nil {
		return &cliUsageError{err}
	}
	info := version.Current()
	switch {
	case opts.jsonOutput:
		return writeCLISuccess(cmd, opts, struct {
			version.Info
			Interface string `json:"interface_version"`
		}{info, cliInterfaceVersion})
	case opts.plainOutput:
		_, err := fmt.Fprintln(cmd.OutOrStdout(), info.Version)
		return err
	default:
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "loom %s interface=%s", info.Version, cliInterfaceVersion)
		if err == nil && (info.Commit != "" || info.BuildDate != "") {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), " commit=%s build_date=%s", info.Commit, info.BuildDate)
		}
		if err == nil {
			_, err = fmt.Fprintln(cmd.OutOrStdout())
		}
		return err
	}
}
