package loomcli

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/inbox"
	"loom.local/loom/internal/localclient"
)

func newInboxCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{Use: "inbox", Short: "Read and file captured messages in a Box"}
	var limit int
	var text, cursor string
	var unfiled bool
	list := &cobra.Command{Use: "list", Short: "List captured messages", Args: cobra.NoArgs,
		Example: "  loom inbox list --box personal --unfiled --json",
		RunE: func(cmd *cobra.Command, args []string) error {
			return withInboxClient(cmd, opts, func(ctx context.Context, client localclient.Client, cid string) error {
				result, err := client.ListInbox(ctx, cid, text, cursor, unfiled, limit)
				if err != nil {
					return err
				}
				return workOutput(cmd, opts, result.Data, func(w io.Writer) error {
					for _, row := range result.Data.Messages {
						if err := printInbox(w, row); err != nil {
							return err
						}
					}
					if result.Data.NextCursor != "" {
						_, err := fmt.Fprintln(w, "Next cursor", result.Data.NextCursor)
						return err
					}
					return nil
				})
			})
		}}
	list.Flags().StringVar(&text, "text", "", "find text or original filenames")
	list.Flags().StringVar(&cursor, "cursor", "", "continue a previous page")
	list.Flags().IntVar(&limit, "limit", 25, "messages per page (1–50)")
	list.Flags().BoolVar(&unfiled, "unfiled", false, "only include messages awaiting filing")
	describeCLIOperation[inbox.Page](list, false, "safe", "inbox.access_denied", "inbox.invalid_input")
	show := &cobra.Command{Use: "show <message-id>", Short: "Read the original message and its current links", Args: cobra.ExactArgs(1),
		Example: "  loom inbox show 3c068100-4d41-4255-b0e3-1ad0f526c909 --box personal --json",
		RunE: func(cmd *cobra.Command, args []string) error {
			return withInboxClient(cmd, opts, func(ctx context.Context, client localclient.Client, cid string) error {
				out, err := client.ShowInbox(ctx, cid, args[0])
				if err != nil {
					return err
				}
				return workOutput(cmd, opts, out.Data, func(w io.Writer) error { return printInbox(w, out.Data) })
			})
		}}
	describeCLIOperation[inbox.Message](show, false, "safe", "inbox.access_denied", "inbox.not_found")
	var input inbox.Filing
	var file inbox.File
	var attachment int
	filing := &cobra.Command{Use: "file <message-id>", Short: "Record a confirmed result or leave the thought in Inbox", Args: cobra.ExactArgs(1),
		Example: "  loom inbox file 3c068100-4d41-4255-b0e3-1ad0f526c909 --box personal --file-root box --file Documents/example.pdf --attachment 1\n  loom inbox file 3c068100-4d41-4255-b0e3-1ad0f526c909 --box personal --keep",
		RunE: func(cmd *cobra.Command, args []string) error {
			request := input
			if file.Path != "" || file.Root != "" || file.Revision != "" {
				if file.Path == "" || file.Root == "" {
					return &cliUsageError{inbox.ErrInvalid}
				}
				request.Link.File = &file
			}
			if attachment != 0 {
				index := attachment - 1
				request.Link.Attachment = &index
			}
			if request.RequestID == "" {
				var random [16]byte
				if _, err := rand.Read(random[:]); err != nil {
					return err
				}
				random[6] = random[6]&0xf | 0x40
				random[8] = random[8]&0x3f | 0x80
				request.RequestID = fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", random[0:4], random[4:6], random[6:8], random[8:10], random[10:16])
			}
			return withInboxClient(cmd, opts, func(ctx context.Context, client localclient.Client, cid string) error {
				out, err := client.FileInbox(ctx, cid, args[0], request)
				if err != nil {
					return err
				}
				return workOutput(cmd, opts, out.Data, func(w io.Writer) error { return printInbox(w, out.Data) })
			})
		}}
	filing.Flags().StringVar(&input.RequestID, "request-id", "", "reuse the original UUID when retrying")
	filing.Flags().StringVar(&input.Replace, "replace", "", "link ID to correct after moving a file")
	filing.Flags().BoolVar(&input.Keep, "keep", false, "retain this thought without filing it elsewhere")
	filing.Flags().StringVar(&input.Link.TaskID, "task", "", "confirmed shared task ID")
	filing.Flags().StringVar(&input.Link.Label, "label", "", "destination label")
	filing.Flags().StringVar(&file.Root, "file-root", "", "exact Files root")
	filing.Flags().StringVar(&file.Path, "file", "", "confirmed root-relative file path")
	filing.Flags().StringVar(&file.Revision, "revision", "", "replacement-aware revision, if already verified")
	filing.Flags().IntVar(&attachment, "attachment", 0, "one-based index of the attachment this result belongs to")
	describeCLIOperation[inbox.Message](filing, true, "reuse the request UUID and identical arguments", "inbox.access_denied", "inbox.conflict", "inbox.invalid_input")
	cmd.AddCommand(list, show, filing)
	return cmd
}

func withInboxClient(cmd *cobra.Command, opts *options, call func(context.Context, localclient.Client, string) error) error {
	if opts.allBoxes {
		return &cliUsageError{fmt.Errorf("choose one Inbox Box")}
	}
	cfg, err := resolveCLIConfig(opts)
	if err != nil {
		return err
	}
	box, _, err := resolveCLIBoxSelection(cfg, opts)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
	defer cancel()
	return call(ctx, localclient.New(cfg.SocketPath).WithBoxContext(box, false), correlation.Normalize(opts.correlationID))
}

func printInbox(w io.Writer, msg inbox.Message) error {
	if _, err := fmt.Fprintln(w, msg.ID, msg.CreatedAt.Local().Format(time.RFC3339), msg.Content); err != nil {
		return err
	}
	for i, attachment := range msg.Attachments {
		if _, err := fmt.Fprintf(w, "  %d. %s", i+1, attachment.Name); err != nil {
			return err
		}
		if attachment.File != nil {
			if _, err := fmt.Fprintf(w, " (%s %s)", attachment.File.Root, attachment.File.Path); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
	}
	for _, link := range msg.Results {
		target := link.TaskID
		if link.File != nil {
			target = link.File.Root + " " + link.File.Path
		}
		if target == "" {
			target = "unavailable"
		}
		if _, err := fmt.Fprintln(w, " ", link.ID, link.Label, target); err != nil {
			return err
		}
	}
	return nil
}
