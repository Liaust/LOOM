package loomdapp

import (
	"testing"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/notesprojection"
	workerruntimes "loom.local/loom/internal/workers/runtimes"
)

func TestNotesProjectionHasSeparateOwner(t *testing.T) {
	service := knowledge.NewService(nil)
	reader := knowledge.NewStore(nil)
	projection := newNotesProjection(config.Config{}, service, reader)
	view, ok := projection.Projection.(*notesprojection.Service)
	if !ok || view.Sources != reader || projection.Dirty != service {
		t.Fatal("read-plan affinity changed the existing dirty-state owner")
	}
	indexer := workerruntimes.NewKnowledgeIndexerRuntime(service)
	if indexer.Projection != nil {
		t.Fatal("ordinary ingestion retained synchronous projection work")
	}
}
