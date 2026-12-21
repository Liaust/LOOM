package loomdapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/searchstore"
)

const maxSearchPassageFrame = 4 << 20

var errSearchPassageBinding = errors.New("search passages requires an explicit protected Notes source binding")

type searchPassageBinding struct {
	BoxID     string `json:"box_id"`
	ScopeID   string `json:"scope_id"`
	ProjectID string `json:"project_id"`
	RootID    string `json:"notes_source_root_id"`
	ObjectID  string `json:"knowledge_object_id,omitempty"`
}

func newSearchPassagesCommand(opts *options) *cobra.Command {
	var bindingPath string
	parent := &cobra.Command{Use: "search-passages", Short: "Publish a page from one approved Core Notes source to isolated Search"}
	parent.PersistentFlags().StringVar(&bindingPath, "binding", "", "protected binding for one project and Notes root")
	for _, action := range []string{"export", "apply"} {
		var withdraw bool
		var after string
		child := &cobra.Command{Use: action, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			binding, err := readSearchPassageBinding(bindingPath)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("db-url") {
				return errors.New("search passages requires the configured local Core or Search peer")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			key := searchstore.ObjectKey(binding)
			currentBinding := func() error {
				current, err := readSearchPassageBinding(bindingPath)
				if err != nil || current != binding {
					return errSearchPassageBinding
				}
				return ctx.Err()
			}
			if action == "export" {
				out := cmd.OutOrStdout()
				if err := searchPassagePipe(out, true); err != nil {
					return err
				}
				page, err := exportSearchPassage(ctx, opts, key, after, withdraw)
				if err != nil {
					return err
				}
				raw, err := json.Marshal(page)
				if err != nil || len(raw) > maxSearchPassageFrame {
					return errors.New("could not encode a bounded search passage page")
				}
				defer clear(raw)
				if err := currentBinding(); err != nil {
					return err
				}
				if _, err := out.Write(raw); err != nil {
					return errors.New("could not send the search passage frame")
				}
				return nil
			}
			in := cmd.InOrStdin()
			if err := searchPassagePipe(in, false); err != nil {
				return err
			}
			page, err := readSearchPassageFrame(in)
			if err != nil {
				return err
			}
			if err := currentBinding(); err != nil {
				return err
			}
			db, err := searchstore.OpenProjectionWriter(os.Getenv("LOOM_SEARCH_PRODUCER_DSN"))
			if err != nil {
				return err
			}
			defer db.Close()
			receipt, err := searchstore.ApplyOperatorPage(ctx, db, key, page)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(receipt)
		}}
		if action == "export" {
			child.Short = "Send a page of current passage changes over a private pipe"
			child.Flags().BoolVar(&withdraw, "withdraw", false, "explicitly remove a page of passages under the binding")
			child.Flags().StringVar(&after, "after", "", "continue after the last confirmed cursor for this source")
		} else {
			child.Short = "Apply a complete bound frame as the dedicated Search writer"
		}
		parent.AddCommand(child)
	}
	return parent
}

func exportSearchPassage(ctx context.Context, opts *options, key searchstore.ObjectKey, after string, withdraw bool) (searchstore.OperatorPage, error) {
	cfg, err := config.Load(opts.config)
	if err != nil {
		return searchstore.OperatorPage{}, errors.New("could not load the local Core configuration")
	}
	conn, err := localCoreConnectionConfig(cfg)
	if err != nil {
		return searchstore.OperatorPage{}, errors.New("search export requires the configured Core owner on a single local PostgreSQL socket")
	}
	db := stdlib.OpenDB(*conn, stdlib.OptionAfterConnect(verifyLocalCoreTarget))
	defer db.Close()
	db.SetMaxOpenConns(1)
	return searchstore.ReadOperatorPage(ctx, knowledge.NewService(db), key, after, withdraw)
}

func searchPassagePipe(stream any, writing bool) error {
	file, ok := stream.(*os.File)
	if !ok {
		return nil
	}
	info, err := file.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return errors.New("search passage frames require a local pipe between export and apply")
	}
	if writing {
		_ = file.SetWriteDeadline(time.Now().Add(15 * time.Second))
	} else {
		_ = file.SetReadDeadline(time.Now().Add(15 * time.Second))
	}
	return nil
}

func readSearchPassageFrame(in io.Reader) (searchstore.OperatorPage, error) {
	raw, err := io.ReadAll(io.LimitReader(in, maxSearchPassageFrame+1))
	if err != nil || len(raw) > maxSearchPassageFrame {
		return searchstore.OperatorPage{}, errors.New("could not read a complete bounded search passage frame")
	}
	defer clear(raw)
	var page searchstore.OperatorPage
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&page) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return searchstore.OperatorPage{}, errors.New("expected exactly one search passage frame")
	}
	return page, nil
}

func readSearchPassageBinding(path string) (searchPassageBinding, error) {
	var b searchPassageBinding
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return b, errSearchPassageBinding
	}
	dir, err := unix.Open(filepath.Dir(path), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return b, errSearchPassageBinding
	}
	defer unix.Close(dir)
	var info unix.Stat_t
	owned := func(info unix.Stat_t) bool {
		return (info.Uid == 0 || info.Uid == uint32(os.Geteuid())) && info.Mode&0022 == 0
	}
	if unix.Fstat(dir, &info) != nil || !owned(info) {
		return b, errSearchPassageBinding
	}
	fd, err := unix.Openat(dir, filepath.Base(path), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return b, errSearchPassageBinding
	}
	f := os.NewFile(uintptr(fd), "Search passage binding")
	defer f.Close()
	const maxBinding = 4096
	if unix.Fstat(fd, &info) != nil || !owned(info) || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&0007 != 0 ||
		info.Nlink != 1 || info.Size <= 0 || info.Size > maxBinding {
		return b, errSearchPassageBinding
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBinding+1))
	if err != nil || len(raw) > maxBinding {
		return b, errSearchPassageBinding
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&b) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF ||
		!boxregistry.IsBoxRef("box:"+b.BoxID) || ids.Validate(ids.ScopePrefix, b.ScopeID) != nil ||
		ids.Validate(ids.ProjectPrefix, b.ProjectID) != nil || ids.Validate(ids.NotesSourceRootPrefix, b.RootID) != nil ||
		(b.ObjectID != "" && ids.Validate(ids.KnowledgeObjectPrefix, b.ObjectID) != nil) {
		return searchPassageBinding{}, errSearchPassageBinding
	}
	return b, nil
}
