package loomdapp

import (
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/notesprojection"
	workerruntimes "loom.local/loom/internal/workers/runtimes"
)

func newNotesProjection(cfg config.Config, sources *knowledge.Service, reader notesprojection.SourceProvider) workerruntimes.NotesProjectionRuntime {
	projection := notesprojection.NewService(reader, cfg.NotesProjectionRoot())
	return workerruntimes.NewNotesProjectionRuntime(sources, &projection)
}
