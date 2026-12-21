package workspaceactions

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
)

var ErrManagedPath = errors.New(managedCustodyMessage)

// GuardManagedPaths checks the custody owner's current and prepared paths.
// Historical locations can be reused after a completed relocation. Both ends
// of an incomplete operation stay fenced until that exact operation recovers.
func GuardManagedPaths(ctx context.Context, db Queryer, from, to string) error {
	if db == nil || !filepath.IsAbs(from) || filepath.Clean(from) != from || to != "" && (!filepath.IsAbs(to) || filepath.Clean(to) != to) {
		return fmt.Errorf("file custody is unavailable")
	}
	rows, err := db.QueryContext(ctx, `
 WITH paths AS (
   SELECT current_prefix AS path FROM storage.custody_locations
   WHERE custody_id NOT LIKE 'project-location:%'
   UNION ALL
   SELECT unnest(ARRAY[source_prefix,destination_prefix]) FROM storage.retained_relocations WHERE state='prepared'
 )
 SELECT 1 FROM paths WHERE path<>'' AND
 ($1=path OR left($1,length(path)+1)=path||'/' OR left(path,length($1)+1)=$1||'/'
  OR $2<>'' AND ($2=path OR left($2,length(path)+1)=path||'/' OR left(path,length($2)+1)=$2||'/'))
 LIMIT 1`, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return ErrManagedPath
	}
	return rows.Err()
}
