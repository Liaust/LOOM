package workers

import (
	"database/sql"
	"log/slog"
	"maps"
	"slices"
)

type Service struct {
	DB       *sql.DB
	Registry *Registry
	Logger   *slog.Logger
}

func NewService(db *sql.DB, registry *Registry, logger *slog.Logger) Service {
	return Service{DB: db, Registry: registry, Logger: logger}
}

func (s Service) registeredKinds() *string {
	if s.Registry == nil {
		return nil
	}
	kinds := textArrayLiteral(slices.Sorted(maps.Keys(s.Registry.runtimes)))
	return &kinds
}
