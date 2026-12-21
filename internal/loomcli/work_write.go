package loomcli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/boards"
	"loom.local/loom/internal/nodes"
)

func workResourcePrefix(resource string) byte {
	if resource == "board" {
		return 'B'
	}
	return 'T'
}

func newWorkBoardWrite(opts *options, verb string) *cobra.Command {
	var flags workWriteFlags
	var title, purpose string
	var tags []string
	short := map[string]string{"add": "Create a board", "edit": "Edit board metadata and optional fields", "file": "File a board with no open tasks", "restore": "Restore a filed board"}
	cmd := &cobra.Command{Use: verb + " <id>", Short: short[verb], Args: cobra.ExactArgs(1)}
	if verb == "add" {
		cmd.Use, cmd.Args = "add [title]", cobra.MaximumNArgs(1)
	}
	flags.bind(cmd, verb == "add" || verb == "edit", verb != "add")
	if verb == "add" || verb == "edit" {
		if verb == "edit" {
			cmd.Flags().StringVar(&title, "title", "", "replace the title")
		}
		cmd.Flags().StringVar(&purpose, "purpose", "", "set or clear board purpose")
		cmd.Flags().StringSliceVar(&tags, "tag", nil, "replace tags (repeatable)")
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runWork(opts, cmd, func(call workCall) error {
			var input boards.BoardInput
			id := ""
			if verb == "add" {
				if len(args) == 1 {
					input.Title = &args[0]
				}
			} else {
				id = args[0]
				if err := boards.ValidateID(id, 'B'); err != nil {
					return err
				}
			}
			if err := flags.decode(cmd, &input, verb == "add" && len(args) == 1, "title", "purpose", "tag"); err != nil {
				return err
			}
			if cmd.Flags().Changed("title") {
				input.Title = &title
			}
			if cmd.Flags().Changed("purpose") {
				input.Purpose = workJSONText(purpose)
			}
			if cmd.Flags().Changed("tag") {
				input.Tags = &tags
			}
			if verb == "file" || verb == "restore" {
				filed := verb == "file"
				input.Filed = &filed
			}
			if err := flags.request(&input.MutationRequest, id != ""); err != nil {
				return err
			}
			if id != "" && input.IfVersion == 0 {
				board, err := call.Client.WorkBoard(call.Context, call.CorrelationID, id)
				if err != nil {
					return err
				}
				input.IfVersion = board.Data.Version
			}
			out, err := call.Client.WriteWorkBoard(call.Context, call.CorrelationID, id, input)
			if err != nil {
				return err
			}
			return workWriteOutput(cmd, opts, out.Data)
		})
	}
	return cmd
}

func newWorkTaskWrite(opts *options, verb string) *cobra.Command {
	var flags workWriteFlags
	var title, home, body, assignee, dueDate string
	var tags, assignments, clearFields []string
	short := map[string]string{"add": "Capture a task in a board or the shared Inbox", "edit": "Edit supplied task fields",
		"move": "Move the same task to an exact board", "done": "Complete the task", "reopen": "Reopen the completed task"}
	cmd := &cobra.Command{Use: verb + " <id>", Short: short[verb], Args: cobra.ExactArgs(1)}
	if verb == "add" {
		cmd.Use, cmd.Args = "add [title]", cobra.MaximumNArgs(1)
	}
	flags.bind(cmd, verb == "add" || verb == "edit" || verb == "move", verb != "add")
	if verb == "add" || verb == "edit" {
		if verb == "edit" {
			cmd.Flags().StringVar(&title, "title", "", "replace the task title")
		}
		cmd.Flags().StringVar(&body, "body", "", "set or clear the task body")
		cmd.Flags().StringVar(&assignee, "assignee", "", "set or clear the assignee label")
		cmd.Flags().StringVar(&dueDate, "due", "", "set YYYY-MM-DD or clear the due date")
		cmd.Flags().StringSliceVar(&tags, "tag", nil, "replace tags (repeatable)")
		cmd.Flags().StringArrayVar(&assignments, "set", nil, "set a home-board field as key=value (repeatable)")
		cmd.Flags().StringArrayVar(&clearFields, "clear", nil, "clear an optional field (repeatable)")
	}
	if verb == "add" {
		cmd.Flags().StringVar(&home, "board", "", "exact home board ID (defaults to Inbox)")
	}
	if verb == "move" {
		cmd.Flags().StringVar(&home, "to", "", "exact destination board ID")
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runWork(opts, cmd, func(call workCall) error {
			var input boards.TaskInput
			id := ""
			if verb == "add" {
				if len(args) == 1 {
					input.Title = &args[0]
				}
			} else {
				id = args[0]
				if err := boards.ValidateID(id, 'T'); err != nil {
					return err
				}
			}
			if err := flags.decode(cmd, &input, verb == "add" && len(args) == 1,
				"title", "body", "assignee", "due", "board", "to", "tag", "set", "clear"); err != nil {
				return err
			}
			if home != "" {
				input.BoardID = home
			}
			if verb == "move" && input.BoardID == "" {
				return workInvalid("Supply an exact destination board with --to or board_id.")
			}
			if input.BoardID != "" && verb == "edit" {
				return workInvalid("Use work task move to change the home board.")
			}
			if cmd.Flags().Changed("title") {
				input.Title = &title
			}
			if cmd.Flags().Changed("body") {
				input.Body = workJSONText(body)
			}
			if cmd.Flags().Changed("assignee") {
				input.Assignee = workJSONText(assignee)
			}
			if cmd.Flags().Changed("due") {
				input.DueDate = workJSONText(dueDate)
			}
			if cmd.Flags().Changed("tag") {
				input.Tags = &tags
			}
			if verb == "done" {
				input.Status = "done"
			}
			if verb == "reopen" {
				input.Status = "open"
			}
			needVersion := verb == "edit" || verb == "move"
			if err := flags.request(&input.MutationRequest, needVersion); err != nil {
				return err
			}
			selected := input.BoardID
			if id != "" && (needVersion && input.IfVersion == 0 || len(assignments) != 0 && selected == "") {
				task, err := call.Client.WorkTask(call.Context, call.CorrelationID, id, "")
				if err != nil {
					return err
				}
				if input.IfVersion == 0 {
					input.IfVersion = task.Data.Version
				}
				if selected == "" {
					selected = task.Data.BoardID
				}
			}
			if len(assignments) != 0 || len(clearFields) != 0 {
				values, err := workValues(call, selected, assignments, clearFields)
				if err != nil {
					return err
				}
				input.Values = values
			}
			out, err := call.Client.WriteWorkTask(call.Context, call.CorrelationID, id, input)
			if err != nil {
				return err
			}
			return workWriteOutput(cmd, opts, out.Data)
		})
	}
	return cmd
}

func workValues(call workCall, boardID string, assignments, clearFields []string) (map[string]json.RawMessage, error) {
	values := map[string]json.RawMessage{}
	for _, key := range clearFields {
		values[key] = json.RawMessage("null")
	}
	if len(assignments) == 0 {
		return values, nil
	}
	if boardID == "" {
		return nil, workInvalid("Choose an exact board to set custom fields, or submit typed values using --input -.")
	}
	board, err := call.Client.WorkBoard(call.Context, call.CorrelationID, boardID)
	if err != nil {
		return nil, err
	}
	for _, entry := range assignments {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" || values[key] != nil {
			return nil, workInvalid("Supply each field once using --set key=value or --clear key.")
		}
		field := board.Data.Fields[key]
		switch field.Type {
		case "number", "boolean":
			if !json.Valid([]byte(value)) {
				return nil, &boards.Error{Code: "work.invalid_field", Message: "Use a JSON " + field.Type + " for this field.", Field: key}
			}
			values[key] = json.RawMessage(value)
		default:
			raw, _ := json.Marshal(value)
			values[key] = raw
		}
	}
	return values, nil
}

func newWorkNote(opts *options, verb string) *cobra.Command {
	var flags workWriteFlags
	var needs, question string
	var withdraw bool
	short := map[string]string{"note": "Append a handoff note", "ask": "Ask a named recipient one question", "answer": "Answer or withdraw the exact outstanding question"}
	cmd := &cobra.Command{Use: verb + " <task-id> [text]", Short: short[verb], Args: cobra.RangeArgs(1, 2)}
	flags.bind(cmd, true, false)
	if verb == "ask" {
		cmd.Flags().StringVar(&needs, "needs", "", "recipient label")
	}
	if verb == "answer" {
		cmd.Flags().StringVar(&question, "question", "", "exact outstanding question ID")
		cmd.Flags().BoolVar(&withdraw, "withdraw", false, "withdraw this question")
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runWork(opts, cmd, func(call workCall) error {
			var input boards.NoteInput
			if err := flags.decode(cmd, &input, len(args) == 2, "needs", "question", "withdraw"); err != nil {
				return err
			}
			kind := verb
			if verb == "ask" {
				kind = "question"
			}
			if withdraw || verb == "answer" && input.Kind == "withdraw" {
				kind = "withdraw"
			}
			if input.Kind != "" && input.Kind != kind {
				return workInvalid("The input kind must match the requested note operation.")
			}
			input.Kind = kind
			if len(args) == 2 {
				input.Text = args[1]
			}
			if needs != "" {
				input.Needs = needs
			}
			if question != "" {
				input.QuestionID = question
			}
			if err := flags.request(&input.MutationRequest, false); err != nil {
				return err
			}
			out, err := call.Client.AddWorkNote(call.Context, call.CorrelationID, args[0], input)
			if err != nil {
				return err
			}
			return workWriteOutput(cmd, opts, out.Data)
		})
	}
	return cmd
}

func newWorkLink(opts *options, resource string, unlink bool) *cobra.Command {
	var flags workWriteFlags
	var board, task, file, fileRoot, fileID, url, label string
	cmd := &cobra.Command{Use: "link <id>", Short: "Link an exact board or task", Args: cobra.ExactArgs(1)}
	if resource == "task" {
		cmd.Short = "Link an exact board, task, file or URL"
	}
	if unlink {
		cmd.Use, cmd.Short, cmd.Args = "unlink <id> <link-id>", "Remove an exact link by ID", cobra.ExactArgs(2)
	} else {
		cmd.Flags().StringVar(&board, "board", "", "target board ID")
		cmd.Flags().StringVar(&task, "task", "", "target task ID")
		if resource == "task" {
			cmd.Flags().StringVar(&file, "file", "", "path on this machine")
			cmd.Flags().StringVar(&fileID, "file-id", "", "stable Files ID")
			cmd.Flags().StringVar(&fileRoot, "file-root", "", "Files root for a portable root-relative path")
			cmd.Flags().StringVar(&url, "url", "", "complete HTTP or HTTPS URL")
		}
		cmd.Flags().StringVar(&label, "label", "", "explain the reference")
	}
	flags.bind(cmd, !unlink, false)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runWork(opts, cmd, func(call workCall) error {
			if err := boards.ValidateID(args[0], workResourcePrefix(resource)); err != nil {
				return err
			}
			input := boards.LinkInput{BoardID: board, TaskID: task, URL: url, Label: label}
			if err := flags.decode(cmd, &input, false, "board", "task", "file", "file-id", "file-root", "url", "label"); err != nil {
				return err
			}
			if fileRoot != "" {
				if file == "" || filepath.IsAbs(file) || !nodes.ValidWorkspacePath(file) {
					return workInvalid("Supply a portable root-relative path with --file and --file-root.")
				}
				input.File = &boards.FileRef{ID: fileID, Root: fileRoot, Path: file}
			} else if file != "" {
				absolute, err := filepath.Abs(file)
				if err != nil {
					return workInvalid("Resolve the file path on the calling machine.")
				}
				host, err := os.Hostname()
				if err != nil || host == "" {
					return workInvalid("The calling machine identity is unavailable for this path.")
				}
				input.File = &boards.FileRef{ID: fileID, Host: host, Path: absolute}
			} else if fileID != "" {
				input.File = &boards.FileRef{ID: fileID}
			}
			if err := flags.request(&input.MutationRequest, false); err != nil {
				return err
			}
			if unlink {
				out, err := call.Client.RemoveWorkLink(call.Context, call.CorrelationID, args[0], args[1], input.RequestID)
				if err != nil {
					return err
				}
				return workWriteOutput(cmd, opts, out.Data)
			}
			out, err := call.Client.AddWorkLink(call.Context, call.CorrelationID, args[0], input)
			if err != nil {
				return err
			}
			return workWriteOutput(cmd, opts, out.Data)
		})
	}
	return cmd
}
