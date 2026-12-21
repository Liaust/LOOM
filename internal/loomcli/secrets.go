package loomcli

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"loom.local/loom/internal/identity"
)

var secretsAlias = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

const secretsMaxBundle = 32

func newSecretsCommand(opts *options) *cobra.Command {
	return secretsCommand(opts, secretsUnixClient(secretsSocketPath))
}

func secretsCommand(opts *options, client *http.Client) *cobra.Command {
	var fromStdin, generate, bundle bool
	var fromEntity string
	login := func(cmd *cobra.Command, profile identity.RuntimeProfile) (secretsSession, error) {
		binding, err := readSecretsBinding(profile)
		if err != nil {
			return secretsSession{}, err
		}
		return openSecretsSession(cmd.Context(), binding, client)
	}
	cmd := &cobra.Command{Use: "secrets", Short: "Use the current profile's OpenBao credentials"}
	add := &cobra.Command{
		Use:   "add <alias>",
		Short: "Create a credential and report its alias and version",
		Args:  secretsAliasArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if fromStdin == generate {
				return secretsCommandError(cmd, errors.New("choose exactly one of --stdin or --generate"))
			}
			var input *os.File
			if fromStdin {
				input = secretsPipe(cmd.InOrStdin(), unix.O_RDONLY)
				if input == nil {
					return secretsCommandError(cmd, errors.New("pipe the credential into stdin from a trusted source"))
				}
			}
			binding, err := readSecretsBinding(identity.ResolveRuntimeProfile())
			if err != nil {
				return secretsCommandError(cmd, err)
			}
			value, err := secretsInput(input)
			defer clear(value)
			if err != nil {
				return secretsCommandError(cmd, err)
			}
			session, err := openSecretsSession(cmd.Context(), binding, client)
			if err != nil {
				return secretsCommandError(cmd, err)
			}
			version, err := session.add(cmd.Context(), args[0], value)
			if err != nil {
				return secretsCommandError(cmd, err)
			}
			if opts.jsonOutput {
				err = json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
					Alias   string `json:"alias"`
					Version int    `json:"version"`
				}{args[0], version})
			} else {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), args[0], version)
			}
			if err != nil {
				return secretsCommandError(cmd, errors.New("credential was created, but its receipt could not be written"))
			}
			return nil
		},
	}
	add.Flags().BoolVar(&fromStdin, "stdin", false, "read from an anonymous pipe on stdin")
	add.Flags().BoolVar(&generate, "generate", false, "generate a random password locally")
	list := &cobra.Command{
		Use:   "list",
		Short: "List aliases under the current profile",
		Args:  cobra.ExactArgs(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			session, err := login(cmd, identity.ResolveRuntimeProfile())
			if err != nil {
				return secretsCommandError(cmd, err)
			}
			aliases, err := session.list(cmd.Context())
			if err != nil {
				return secretsCommandError(cmd, err)
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(aliases)
			}
			for _, alias := range aliases {
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), alias); err != nil {
					return secretsCommandError(cmd, errors.New("could not write credential aliases"))
				}
			}
			return nil
		},
	}
	status := &cobra.Command{
		Use:   "status",
		Short: "Check that the current profile can use its private vault",
		Args:  cobra.ExactArgs(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			profile := identity.ResolveRuntimeProfile()
			session, err := login(cmd, profile)
			if err == nil {
				_, err = session.list(cmd.Context())
			}
			if err != nil {
				return secretsCommandError(cmd, err)
			}
			if opts.jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
					Profile  string `json:"profile"`
					EntityID string `json:"entity_id"`
					Ready    bool   `json:"ready"`
				}{profile.Name, session.entityID, true})
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), profile.Name, "ready")
			return err
		},
	}
	read := &cobra.Command{
		Use:   "read <alias> [alias...]",
		Short: "Pipe credentials directly to a trusted consumer",
		Args: func(cmd *cobra.Command, args []string) error {
			if !bundle {
				return secretsAliasArg(cmd, args)
			}
			if len(args) == 0 || len(args) > secretsMaxBundle {
				return secretsCommandError(cmd, fmt.Errorf("supply between 1 and %d aliases for --bundle", secretsMaxBundle))
			}
			seen := make(map[string]bool, len(args))
			for _, alias := range args {
				if !secretsAlias.MatchString(alias) || seen[alias] {
					return secretsCommandError(cmd, errors.New("supply distinct, valid non-sensitive aliases for --bundle"))
				}
				seen[alias] = true
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("from-entity") && !secretsEntityID.MatchString(fromEntity) {
				return secretsCommandError(cmd, errors.New("supply the granted owner's OpenBao entity ID"))
			}
			out := secretsPipe(cmd.OutOrStdout(), unix.O_WRONLY)
			if out == nil || opts.jsonOutput {
				return secretsCommandError(cmd, errors.New("pipe stdout directly to the trusted consumer without --json"))
			}
			session, err := login(cmd, identity.ResolveRuntimeProfile())
			if err != nil {
				return secretsCommandError(cmd, err)
			}
			if bundle {
				// Buffer the bounded bundle so a denied read delivers no values.
				values := make(map[string][]byte, len(args))
				defer func() {
					for _, value := range values {
						clear(value)
					}
				}()
				for _, alias := range args {
					value, err := session.read(cmd.Context(), fromEntity, alias)
					if err != nil {
						return secretsCommandError(cmd, err)
					}
					values[alias] = value
				}
				if err := json.NewEncoder(out).Encode(values); err != nil {
					return secretsCommandError(cmd, errors.New("could not deliver credential bundle to the recipient pipe"))
				}
				return nil
			}
			value, err := session.read(cmd.Context(), fromEntity, args[0])
			defer clear(value)
			if err != nil {
				return secretsCommandError(cmd, err)
			}
			if _, err := out.Write(value); err != nil {
				return secretsCommandError(cmd, errors.New("could not deliver credential to the recipient pipe"))
			}
			return nil
		},
	}
	read.Flags().BoolVar(&bundle, "bundle", false, "pipe an alias-to-base64 JSON object using one login")
	read.Flags().StringVar(&fromEntity, "from-entity", "", "read an explicitly granted entry from this OpenBao entity ID")
	for _, command := range []*cobra.Command{cmd, add, list, status, read} {
		command.SetFlagErrorFunc(func(cmd *cobra.Command, _ error) error {
			return secretsCommandError(cmd, errors.New("invalid secrets options"))
		})
	}
	cmd.AddCommand(add, list, status, read)
	return cmd
}

func secretsAliasArg(cmd *cobra.Command, args []string) error {
	if len(args) != 1 || !secretsAlias.MatchString(args[0]) {
		return secretsCommandError(cmd, errors.New("supply one non-sensitive alias of up to 64 lowercase letters, digits, hyphens or underscores, starting with a letter or digit"))
	}
	return nil
}

func secretsCommandError(cmd *cobra.Command, err error) error {
	_, _ = fmt.Fprintln(cmd.ErrOrStderr(), err.Error())
	return &renderedCLIError{err: err}
}

func secretsPipe(stream any, direction int) *os.File {
	if wrapped, ok := stream.(cliWriter); ok {
		stream = wrapped.destination
	}
	file, ok := stream.(*os.File)
	if !ok {
		return nil
	}
	fd := file.Fd()
	var info unix.Stat_t
	if unix.Fstat(int(fd), &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFIFO || !anonymousProofPipe(int(fd), info) {
		return nil
	}
	flags, err := unix.FcntlInt(fd, unix.F_GETFL, 0)
	if err != nil || flags&unix.O_ACCMODE != direction {
		return nil
	}
	return file
}

func secretsInput(input *os.File) ([]byte, error) {
	if input == nil {
		var random [32]byte
		defer clear(random[:])
		rand.Read(random[:])
		return base64.RawURLEncoding.AppendEncode(nil, random[:]), nil
	}
	value, err := io.ReadAll(io.LimitReader(input, secretsMaxValue+1))
	if err != nil || len(value) == 0 || len(value) > secretsMaxValue {
		clear(value)
		return nil, errors.New("credential input must contain between 1 and 65536 bytes")
	}
	return value, nil
}
