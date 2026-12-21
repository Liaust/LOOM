package loomcli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/boards"
)

type workPageFlags struct {
	cursor string
	limit  int
	fields []string
}

func (p *workPageFlags) bind(cmd *cobra.Command, projection bool) {
	cmd.Flags().IntVar(&p.limit, "limit", 25, "maximum items (1–100)")
	cmd.Flags().StringVar(&p.cursor, "cursor", "", "continue a page using its returned cursor")
	if projection {
		cmd.Flags().StringSliceVar(&p.fields, "fields", nil, "return requested fields and the stable ID")
	}
}

func workPageOutput[T any](cmd *cobra.Command, opts *options, page boards.Page[T], fields []string, allowed string, assignee string, human func(io.Writer, T)) error {
	cursor := cliCursor(page.NextCursor)
	var data any = page.Items
	if len(fields) != 0 {
		names, err := parseCLIFields(strings.Join(fields, ","), strings.Fields(allowed), "id")
		if err != nil || len(names) == 0 {
			return workInvalid("Choose output fields from: " + strings.TrimSpace(allowed))
		}
		data, err = projectCLIRows(page.Items, names)
		if err != nil {
			return err
		}
	}
	w := cmd.OutOrStdout()
	if opts.jsonOutput {
		return json.NewEncoder(w).Encode(workResult{OK: true, Data: data, Meta: &workMeta{NextCursor: cursor, Assignee: assignee}})
	}
	if assignee != "" {
		fmt.Fprintln(w, "Assignee", assignee)
	}
	if len(fields) != 0 {
		if err := json.NewEncoder(w).Encode(data); err != nil {
			return err
		}
	} else {
		for _, row := range page.Items {
			human(w, row)
		}
	}
	if cursor != nil {
		_, err := fmt.Fprintln(w, "Next cursor", *cursor)
		return err
	}
	return nil
}

func newWorkBoardList(opts *options) *cobra.Command {
	var page workPageFlags
	var f boards.BoardFilter
	var filed, all bool
	cmd := &cobra.Command{Use: "list", Short: "Find boards by tag, title or purpose", Args: cobra.NoArgs}
	page.bind(cmd, true)
	describeCLIOperation[[]boards.BoardSummary](cmd, false, "safe", "work.invalid_input", "work.access_denied")
	cmd.Flags().StringVar(&f.Text, "text", "", "literal substring in title or purpose")
	cmd.Flags().StringVar(&f.Tag, "tag", "", "match this exact tag")
	cmd.Flags().BoolVar(&filed, "filed", false, "show filed boards")
	cmd.Flags().BoolVar(&all, "all", false, "include active and filed boards")
	cmd.MarkFlagsMutuallyExclusive("filed", "all")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return runWork(opts, cmd, func(call workCall) error {
			filter := f
			filter.Limit, filter.Cursor = page.limit, page.cursor
			if filed {
				filter.Filed = "filed"
			}
			if all {
				filter.Filed = "all"
			}
			result, err := call.Client.WorkBoards(call.Context, call.CorrelationID, filter)
			if err != nil {
				return err
			}
			return workPageOutput(cmd, opts, result.Data, page.fields,
				" id title purpose tags inbox filed open_count done_count version ", "", printWorkBoard)
		})
	}
	return cmd
}

func newWorkTaskList(opts *options) *cobra.Command {
	var page workPageFlags
	var f boards.TaskFilter
	var mine bool
	cmd := &cobra.Command{Use: "list", Short: "Find open work, unanswered questions and board references", Args: cobra.NoArgs}
	page.bind(cmd, true)
	describeCLIOperation[[]boards.TaskSummary](cmd, false, "safe", "work.invalid_input", "work.access_denied")
	cmd.Flags().StringVar(&f.BoardID, "board", "", "exact home board ID")
	cmd.Flags().StringVar(&f.Text, "text", "", "literal substring in title or task notes")
	cmd.Flags().StringVar(&f.Tag, "tag", "", "match this exact tag")
	cmd.Flags().StringVar(&f.Status, "status", "", "open, done or all (defaults to all with --needs)")
	cmd.Flags().StringVar(&f.Assignee, "assignee", "", "match this exact assignee")
	cmd.Flags().StringVar(&f.Needs, "needs", "", "match an outstanding question for this recipient")
	cmd.Flags().StringVar(&f.DueBefore, "due-before", "", "due before this YYYY-MM-DD date")
	cmd.Flags().StringVar(&f.Where, "where", "", "filter a home-board field by key=value")
	cmd.Flags().BoolVar(&f.IncludeRefs, "include-refs", false, "include directly referenced tasks")
	cmd.Flags().BoolVar(&mine, "mine", false, "match the current authenticated profile")
	cmd.MarkFlagsMutuallyExclusive("mine", "assignee")
	cmd.MarkFlagsMutuallyExclusive("include-refs", "where")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		return runWork(opts, cmd, func(call workCall) error {
			filter := f
			filter.Limit, filter.Cursor = page.limit, page.cursor
			result, err := call.Client.WorkTasks(call.Context, call.CorrelationID, filter, mine)
			if err != nil {
				return err
			}
			return workPageOutput(cmd, opts, result.Data, page.fields,
				" id board_id title status assignee due_date tags version referenced ", result.Data.Assignee, printWorkTask)
		})
	}
	return cmd
}

func printWorkBoard(w io.Writer, board boards.BoardSummary) {
	fmt.Fprintf(w, "%s  %s  %d open  %d done", board.ID, board.Title, board.OpenCount, board.DoneCount)
	if board.Filed {
		fmt.Fprint(w, "  filed")
	}
	if len(board.Tags) != 0 {
		fmt.Fprintf(w, "  [%s]", strings.Join(board.Tags, ", "))
	}
	fmt.Fprintln(w)
}

func printWorkTask(w io.Writer, task boards.TaskSummary) {
	fmt.Fprintf(w, "%s  %s  %s  %s", task.ID, task.BoardID, task.Status, task.Title)
	if task.Assignee != "" {
		fmt.Fprint(w, "  @"+task.Assignee)
	}
	if task.DueDate != "" {
		fmt.Fprint(w, "  "+task.DueDate)
	}
	if task.Referenced {
		fmt.Fprint(w, "  (reference)")
	}
	fmt.Fprintln(w)
}

func printWorkLink(w io.Writer, link boards.Link) {
	target := strings.TrimSpace(link.BoardID + " " + link.TaskID + " " + link.URL)
	if link.File != nil {
		target = strings.TrimSpace(link.File.ID + " " + link.File.Root + " " + link.File.Host + " " + link.File.Path)
	}
	fmt.Fprintln(w, strings.TrimSpace(link.ID+" "+link.SourceBoard+" "+link.SourceTask)+" → "+strings.TrimSpace(target+" "+link.TaskBoardID+" "+link.TaskStatus+" "+link.Label))
}

func newWorkShow(opts *options, resource string) *cobra.Command {
	var cursor string
	cmd := &cobra.Command{Use: "show <id>", Short: "Show exact " + resource + " detail", Args: cobra.ExactArgs(1)}
	if resource == "board" {
		describeCLIOperation[boards.Board](cmd, false, "safe", "work.not_found", "work.access_denied")
	}
	if resource == "task" {
		describeCLIOperation[boards.Task](cmd, false, "safe", "work.not_found", "work.access_denied")
		cmd.Flags().StringVar(&cursor, "cursor", "", "continue task note history")
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runWork(opts, cmd, func(call workCall) error {
			if resource == "board" {
				result, err := call.Client.WorkBoard(call.Context, call.CorrelationID, args[0])
				if err != nil {
					return err
				}
				board := result.Data
				return workOutput(cmd, opts, board, func(w io.Writer) error {
					printWorkBoard(w, board.BoardSummary)
					if board.Purpose != "" {
						fmt.Fprintln(w, board.Purpose)
					}
					if len(board.Fields) != 0 {
						raw, _ := json.Marshal(board.Fields)
						fmt.Fprintln(w, "Fields", string(raw))
					}
					for _, link := range append(board.Links, board.Backlinks...) {
						printWorkLink(w, link)
					}
					_, err := fmt.Fprintln(w, "loom work task list --board", board.ID)
					return err
				})
			}
			result, err := call.Client.WorkTask(call.Context, call.CorrelationID, args[0], cursor)
			if err != nil {
				return err
			}
			task := result.Data
			return workOutput(cmd, opts, task, func(w io.Writer) error {
				printWorkTask(w, task.TaskSummary)
				if task.Body != "" {
					fmt.Fprintln(w, task.Body)
				}
				if len(task.Values) != 0 {
					raw, _ := json.Marshal(task.Values)
					fmt.Fprintln(w, "Values", string(raw))
				}
				if task.Question != nil {
					fmt.Fprintf(w, "Needs %s  %s  %s\n", task.Question.Needs, task.Question.ID, task.Question.Text)
				}
				for _, item := range task.Notes {
					fmt.Fprintln(w, item.ID, item.Kind, item.Author, item.Text)
				}
				for _, link := range append(task.Links, task.Backlinks...) {
					printWorkLink(w, link)
				}
				if task.NotesNextCursor != "" {
					fmt.Fprintln(w, "Next notes cursor", task.NotesNextCursor)
				}
				return nil
			})
		})
	}
	return cmd
}

func newWorkLinks(opts *options, resource string) *cobra.Command {
	var page workPageFlags
	var backwards bool
	cmd := &cobra.Command{Use: "links <id>", Short: "Page through outgoing or incoming references", Args: cobra.ExactArgs(1)}
	page.bind(cmd, false)
	describeCLIOperation[[]boards.Link](cmd, false, "safe", "work.not_found", "work.access_denied")
	cmd.Flags().BoolVar(&backwards, "backlinks", false, "show incoming references")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runWork(opts, cmd, func(call workCall) error {
			if err := boards.ValidateID(args[0], workResourcePrefix(resource)); err != nil {
				return err
			}
			out, err := call.Client.WorkLinks(call.Context, call.CorrelationID, args[0], page.cursor, page.limit, backwards)
			if err != nil {
				return err
			}
			return workPageOutput(cmd, opts, out.Data, nil, "", "", printWorkLink)
		})
	}
	return cmd
}
