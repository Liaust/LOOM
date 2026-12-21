package loomdapp

import (
	"context"
	"database/sql"

	"loom.local/loom/internal/config"
	"loom.local/loom/internal/db"
	"loom.local/loom/internal/knowledge"
)

func openCoreKnowledge(ctx context.Context, cfg config.Config) (*sql.DB, *knowledge.Service, error) {
	sqlDB, err := db.OpenSQL(ctx, cfg.DBURL)
	if err != nil {
		return nil, nil, err
	}
	// Core needs its database at startup. The optional Notes backend is checked
	// only when a read actually uses it.
	return sqlDB, knowledge.NewService(sqlDB, knowledge.WithNotesSearchBackend(cfg.NotesSearchBackend)), nil
}
