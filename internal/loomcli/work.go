package loomcli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/boards"
	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/localclient"
)

type workCall struct {
	context.Context
	Client        localclient.Client
	CorrelationID string
}

type workMeta struct {
	NextCursor *string `json:"next_cursor"`
	Assignee   string  `json:"assignee,omitempty"`
}

type workResult struct {
	OK    bool          `json:"ok"`
	Data  any           `json:"data,omitempty"`
	Meta  *workMeta     `json:"meta,omitempty"`
	Error *boards.Error `json:"error,omitempty"`
}

func newWorkCommand(opts *options) *cobra.Command {
	work := &cobra.Command{Use: "work", Short: "Manage shared boards and tasks"}
	board := &cobra.Command{Use: "board", Short: "Discover and edit shared boards"}
	task := &cobra.Command{Use: "task", Short: "Capture work and continue task handoffs"}
	board.AddCommand(newWorkBoardList(opts), newWorkShow(opts, "board"))
	for _, verb := range []string{"add", "edit", "file", "restore"} {
		board.AddCommand(newWorkBoardWrite(opts, verb))
	}
	task.AddCommand(newWorkTaskList(opts), newWorkShow(opts, "task"))
	for _, verb := range []string{"add", "edit", "move", "done", "reopen"} {
		task.AddCommand(newWorkTaskWrite(opts, verb))
	}
	for _, verb := range []string{"note", "ask", "answer"} {
		task.AddCommand(newWorkNote(opts, verb))
	}
	for _, group := range []*cobra.Command{board, task} {
		group.AddCommand(newWorkLink(opts, group.Name(), false), newWorkLink(opts, group.Name(), true),
			newWorkLinks(opts, group.Name()))
	}
	work.AddCommand(board, task)
	work.Example = `  loom work task add "Renew library card" --json
  loom work board list --tag purchasing --json
  loom work board show B7 --json
  loom work task list --needs operator --json
  loom work task note T42 "Two quotes received."
  loom work task answer T42 --question Q3 "Use Friday as the cutoff."`
	return work
}

func workFailure(report *boards.Error) error {
	switch report.Code {
	case "work.invalid", "work.invalid_input", "work.invalid_field":
		return &cliUsageError{report}
	default:
		return report
	}
}

func runWork(opts *options, cmd *cobra.Command, run func(workCall) error) error {
	var err error
	if opts.boxRef != "" || opts.allBoxes {
		err = workInvalid("Shared work does not take a Box selector.")
	} else {
		cfg, configErr := resolveCLIConfig(opts)
		err = configErr
		if err == nil {
			ctx, stop := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer stop()
			err = run(workCall{ctx, localclient.New(cfg.SocketPath), correlation.Normalize(opts.correlationID)})
		}
	}
	if err == nil {
		return nil
	}
	var report *boards.Error
	if !errors.As(err, &report) {
		report = &boards.Error{Code: "work.unavailable", Message: "Could not complete the work command."}
	}
	if !opts.jsonOutput {
		if report.Hint != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), report.Message+" "+report.Hint)
		} else {
			fmt.Fprintln(cmd.ErrOrStderr(), report.Message)
		}
		return renderOwnedCLIError(cmd, workFailure(report), func(*cobra.Command) error { return nil })
	}
	return renderOwnedCLIError(cmd, workFailure(report), func(c *cobra.Command) error {
		return json.NewEncoder(c.OutOrStdout()).Encode(workResult{Error: report})
	})
}

func workInvalid(message string) *boards.Error {
	return &boards.Error{Code: "work.invalid_input", Message: message}
}

func workOutput(cmd *cobra.Command, opts *options, data any, human func(io.Writer) error) error {
	if opts.jsonOutput {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(workResult{OK: true, Data: data})
	}
	return human(cmd.OutOrStdout())
}

func workWriteOutput(cmd *cobra.Command, opts *options, row boards.Mutation) error {
	return workOutput(cmd, opts, row, func(w io.Writer) error {
		_, err := fmt.Fprintln(w, strings.TrimSpace(row.ID+" "+row.BoardID+" "+row.Status))
		return err
	})
}

type workWriteFlags struct {
	input, requestID string
	version          int64
}

func (f *workWriteFlags) bind(cmd *cobra.Command, input, version bool) {
	describeCLIOperation[boards.Mutation](cmd, true, "reuse the same request ID and original inputs, including any version", "work.invalid_input", "work.conflict", "work.request_conflict", "work.access_denied")
	cmd.Flags().StringVar(&f.requestID, "request-id", "", "retry a write with this exact request ID")
	if version {
		cmd.Flags().Int64Var(&f.version, "if-version", 0, "edit only this record version")
	}
	if input {
		cmd.Flags().StringVar(&f.input, "input", "", "read one JSON object from standard input with -")
	}
}

func (f *workWriteFlags) decode(cmd *cobra.Command, target any, argConflict bool, conflictingFlags ...string) error {
	if f.input == "" {
		return nil
	}
	for _, flag := range conflictingFlags {
		argConflict = argConflict || cmd.Flags().Changed(flag)
	}
	if f.input != "-" || argConflict {
		return workInvalid("Use --input - with an object and omit fields supplied on the command line.")
	}
	if err := readCLIObject(cmd, f.input, target); err != nil {
		return workInvalid("Use one JSON object with supported fields, at most 64 KiB.")
	}
	return nil
}

func (f workWriteFlags) request(req *boards.MutationRequest, needsVersion bool) error {
	if f.requestID != "" && req.RequestID != "" || f.version != 0 && req.IfVersion != 0 {
		return workInvalid("Supply each request ID and version once.")
	}
	if f.requestID != "" {
		req.RequestID = f.requestID
	}
	if f.version != 0 {
		req.IfVersion = f.version
	}
	if req.RequestID != "" && needsVersion && req.IfVersion == 0 {
		return workInvalid("Supply --if-version when retrying a versioned edit with --request-id.")
	}
	if req.RequestID == "" {
		req.RequestID = rand.Text()
	}
	return nil
}

func workJSONText(value string) json.RawMessage {
	if value == "" {
		return json.RawMessage("null")
	}
	raw, _ := json.Marshal(value)
	return raw
}
