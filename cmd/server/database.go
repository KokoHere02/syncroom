package main

import (
	"context"
	"database/sql"

	"syncroom/internal/database"
)

func openDatabase(ctx context.Context) (*sql.DB, error) {
	return database.Open(ctx)
}
