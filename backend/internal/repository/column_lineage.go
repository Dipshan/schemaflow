package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ColumnLineageRepo provides data access for column_lineage.
type ColumnLineageRepo struct {
	pool *pgxpool.Pool
}

// NewColumnLineageRepo creates a column lineage repository.
func NewColumnLineageRepo(pool *pgxpool.Pool) *ColumnLineageRepo {
	return &ColumnLineageRepo{pool: pool}
}

// MarkOldAsSuperseded marks previous mappings as inactive.
func (r *ColumnLineageRepo) MarkOldAsSuperseded(
	ctx context.Context,
	schemaName, tableName, oldName, newName string,
) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE column_lineage
		SET is_current = false,
		    valid_to = NOW()
		WHERE schema_name = $1
		  AND table_name = $2
		  AND (old_column_name = $3 OR current_column_name = $3)
		  AND is_current = true
	`, schemaName, tableName, oldName)

	return err
}

// MarkOldAsSupersededTx marks previous mappings as inactive
// inside a database transaction.
func (r *ColumnLineageRepo) MarkOldAsSupersededTx(
	ctx context.Context,
	tx pgx.Tx,
	schemaName, tableName, oldName, newName string,
) error {
	_, err := tx.Exec(ctx, `
		UPDATE column_lineage
		SET is_current = false,
		    valid_to = NOW()
		WHERE schema_name = $1
		  AND table_name = $2
		  AND (old_column_name = $3 OR current_column_name = $3)
		  AND is_current = true
	`, schemaName, tableName, oldName)

	return err
}

// Insert saves a new column rename mapping.
func (r *ColumnLineageRepo) Insert(
	ctx context.Context,
	eventID, schemaName, tableName, oldName, newName string,
) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO column_lineage
			(schema_event_id, schema_name, table_name,
			 old_column_name, new_column_name, current_column_name,
			 is_current, valid_from, valid_to, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, true, NOW(), NULL, NOW())
	`, eventID, schemaName, tableName, oldName, newName, newName)

	return err
}

// InsertTx saves a new column rename mapping inside a transaction.
func (r *ColumnLineageRepo) InsertTx(
	ctx context.Context,
	tx pgx.Tx,
	eventID, schemaName, tableName, oldName, newName string,
) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO column_lineage
			(schema_event_id, schema_name, table_name,
			 old_column_name, new_column_name, current_column_name,
			 is_current, valid_from, valid_to, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, true, NOW(), NULL, NOW())
	`, eventID, schemaName, tableName, oldName, newName, newName)

	return err
}

// List returns all lineage records, newest first.
func (r *ColumnLineageRepo) List(
	ctx context.Context,
) ([]map[string]interface{}, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT lineage_id, schema_event_id, schema_name, table_name,
		       old_column_name, new_column_name, is_current,
		       valid_from, valid_to
		FROM column_lineage
		ORDER BY lineage_id DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []map[string]interface{}{}

	for rows.Next() {
		var lineageID int
		var eventID, schemaName, tableName, oldName, newName string
		var isCurrent bool
		var validFrom, validTo interface{}

		if err := rows.Scan(
			&lineageID,
			&eventID,
			&schemaName,
			&tableName,
			&oldName,
			&newName,
			&isCurrent,
			&validFrom,
			&validTo,
		); err != nil {
			return nil, err
		}

		out = append(out, map[string]interface{}{
			"lineage_id":      lineageID,
			"schema_event_id": eventID,
			"schema_name":     schemaName,
			"table_name":      tableName,
			"old_column_name": oldName,
			"new_column_name": newName,
			"is_current":      isCurrent,
			"valid_from":      validFrom,
			"valid_to":        validTo,
		})
	}

	return out, rows.Err()
}

// GetCurrentName resolves a historical column name to its
// current physical name.
//
// Returns "" when the requested column already exists,
// or when no rename history exists.
//
// Rename events are processed in chronological order.
// This avoids false cycles when names are reused.
func (r *ColumnLineageRepo) GetCurrentName(
	ctx context.Context,
	tableName, oldName string,
) (string, error) {
	var columnExists bool

	err := r.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM pg_attribute a
			JOIN pg_class t ON t.oid = a.attrelid
			JOIN pg_namespace n ON n.oid = t.relnamespace
			WHERE n.nspname = 'public'
			  AND t.relname = $1
			  AND a.attname = $2
			  AND a.attnum > 0
			  AND NOT a.attisdropped
		)
	`, tableName, oldName).Scan(&columnExists)

	if err != nil {
		return "", fmt.Errorf(
			"failed to inspect current column: %w", err,
		)
	}

	// Existing physical columns must not be rewritten.
	if columnExists {
		return "", nil
	}

	rows, err := r.pool.Query(ctx, `
		SELECT old_column_name, new_column_name
		FROM column_lineage
		WHERE schema_name = 'public'
		  AND table_name = $1
		ORDER BY lineage_id ASC
	`, tableName)
	if err != nil {
		return "", fmt.Errorf(
			"failed to read column lineage: %w", err,
		)
	}

	currentName := oldName
	started := false

	for rows.Next() {
		var fromName, toName string

		if err := rows.Scan(&fromName, &toName); err != nil {
			rows.Close()
			return "", fmt.Errorf(
				"failed to scan column lineage: %w", err,
			)
		}

		if !started {
			if fromName != oldName {
				continue
			}
			started = true
		}

		if currentName == fromName {
			currentName = toName
		}
	}

	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", fmt.Errorf(
			"failed to read column lineage rows: %w", err,
		)
	}

	if !started || currentName == oldName {
		return "", nil
	}

	// Verify the resolved name exists in PostgreSQL.
	// Do not silently return an invalid historical name.
	var resolvedExists bool

	err = r.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM pg_attribute a
			JOIN pg_class t ON t.oid = a.attrelid
			JOIN pg_namespace n ON n.oid = t.relnamespace
			WHERE n.nspname = 'public'
			  AND t.relname = $1
			  AND a.attname = $2
			  AND a.attnum > 0
			  AND NOT a.attisdropped
		)
	`, tableName, currentName).Scan(&resolvedExists)

	if err != nil {
		return "", fmt.Errorf(
			"failed to verify resolved column: %w", err,
		)
	}

	if !resolvedExists {
		return "", fmt.Errorf(
			"resolved column public.%s.%s does not exist",
			tableName,
			currentName,
		)
	}

	return currentName, nil
}

// GetCurrentNameTx checks for an active mapping
// inside the current database transaction.
//
// Retained for compatibility with existing callers.
func (r *ColumnLineageRepo) GetCurrentNameTx(
	ctx context.Context,
	tx pgx.Tx,
	tableName, oldName string,
) (string, error) {
	var currentName string

	err := tx.QueryRow(ctx, `
		SELECT current_column_name
		FROM column_lineage
		WHERE schema_name = 'public'
		  AND table_name = $1
		  AND old_column_name = $2
		  AND is_current = true
		ORDER BY lineage_id DESC
		LIMIT 1
	`, tableName, oldName).Scan(&currentName)

	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf(
			"failed to check active lineage: %w", err,
		)
	}

	return currentName, nil
}
