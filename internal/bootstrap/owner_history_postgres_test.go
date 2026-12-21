package bootstrap_test

import (
	"path/filepath"
	"testing"

	"loom.local/loom/internal/bootstrap"
	"loom.local/loom/internal/migrations"
	"loom.local/loom/internal/testpg"
)

func TestProductionBootstrapOwnerHistoryPostgres(t *testing.T) {
	db, url := testpg.NewEmpty(t)
	ctx := t.Context()
	if _, err := migrations.Up(ctx, url, filepath.Join("..", "..", "migrations")); err != nil {
		t.Fatal(err)
	}
	service := bootstrap.NewService(db)
	input := bootstrap.DefaultProductionInput()
	first, err := service.EnsureProductionBootstrap(ctx, input)
	if err != nil || !first.Ready || !first.Created || first.BootstrapEventID != "" || first.BootstrapEventCount != 0 {
		t.Fatalf("first bootstrap = %+v, %v", first, err)
	}
	second, err := service.EnsureProductionBootstrap(ctx, input)
	if err != nil || !second.Ready || second.Created || second.MainNodeID != first.MainNodeID || second.BootstrapEventCount != 0 {
		t.Fatalf("second bootstrap = %+v, %v", second, err)
	}

	var historical int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM events.events WHERE event_type='system.bootstrapped'`).Scan(&historical); err != nil || historical != 0 {
		t.Fatalf("bootstrap wrote %d global events, %v", historical, err)
	}
}
