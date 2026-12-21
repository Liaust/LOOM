package loomdapp

import (
	"database/sql"
	"errors"

	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/searchstore"
)

// openOptionalRankedNotesSearch never probes Search during Core startup.
// The daemon owns the reader's lifetime and keeps a failed binding optional.
func openOptionalRankedNotesSearch(db *sql.DB, dsn, grantsFile string) (*searchstore.RankedReader, *httpapi.RankedNotesAccess, error) {
	if dsn == "" {
		return nil, nil, nil
	}
	access, err := httpapi.NewRankedNotesAccess(db, grantsFile)
	if err != nil {
		return nil, nil, err
	}
	if access == nil {
		return nil, nil, errors.New("ranked Notes search requires the configured profile grants")
	}
	reader, err := searchstore.OpenRankedReader(dsn)
	if err != nil {
		return nil, nil, err
	}
	return reader, access, nil
}
