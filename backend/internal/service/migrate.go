// Package service implements the business logic of SchemaFlow.
package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"schemaflow-backend/internal/models"
	"schemaflow-backend/internal/repository"
)

// MigrateService executes migrations and maintains column lineage.
type MigrateService struct {
	events  *repository.SchemaEventsRepo
	lineage *repository.ColumnLineageRepo
}

// NewMigrateService creates a migration service.
func NewMigrateService(
	events *repository.SchemaEventsRepo,
	lineage *repository.ColumnLineageRepo,
) *MigrateService {
	return &MigrateService{
		events:  events,
		lineage: lineage,
	}
}

var validIdentifier = regexp.MustCompile(
	`^[a-z_][a-z0-9_]*$`,
)

const (
	migrationMaxAttempts = 5
	migrationLockTimeout = "50ms"
	migrationRetryDelay  = 150 * time.Millisecond
)

// Record validates and retries a migration only on lock contention.
func (s *MigrateService) Record(
	ctx context.Context,
	req models.MigrateRequest,
) error {
	req.EventType = strings.ToUpper(strings.TrimSpace(req.EventType))
	req.TableName = strings.TrimSpace(req.TableName)
	req.OldName = strings.TrimSpace(req.OldName)
	req.NewName = strings.TrimSpace(req.NewName)
	req.AppliedBy = strings.TrimSpace(req.AppliedBy)

	if req.EventType == "" ||
		req.TableName == "" ||
		req.AppliedBy == "" {
		return errors.New(
			"missing required fields: event_type, table_name, applied_by",
		)
	}

	if req.EventType != "RENAME_COLUMN" {
		return fmt.Errorf(
			"unsupported migration type: %s",
			req.EventType,
		)
	}

	if req.OldName == "" || req.NewName == "" {
		return errors.New("old_name and new_name are required")
	}

	if req.OldName == req.NewName {
		return errors.New(
			"old_name and new_name cannot be the same",
		)
	}

	for _, name := range []string{
		req.TableName,
		req.OldName,
		req.NewName,
	} {
		if len(name) > 63 || !validIdentifier.MatchString(name) {
			return fmt.Errorf(
				"invalid SQL identifier: %s", name,
			)
		}
	}

	for attempt := 1; attempt <= migrationMaxAttempts; attempt++ {
		err := s.recordOnce(ctx, req)
		if err == nil {
			return nil
		}

		var pgErr *pgconn.PgError

		if !errors.As(err, &pgErr) ||
			pgErr.Code != "55P03" {
			return err
		}

		if attempt == migrationMaxAttempts {
			return fmt.Errorf(
				"migration could not acquire lock after %d attempts: %w",
				migrationMaxAttempts,
				err,
			)
		}

		log.Printf(
			"Migration lock unavailable, retry %d/%d",
			attempt,
			migrationMaxAttempts,
		)

		timer := time.NewTimer(migrationRetryDelay)

		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return ctx.Err()

		case <-timer.C:
		}
	}

	return errors.New("migration attempts exhausted")
}

// recordOnce performs one atomic migration attempt.
func (s *MigrateService) recordOnce(
	ctx context.Context,
	req models.MigrateRequest,
) error {
	tx, err := s.events.BeginTx(ctx)
	if err != nil {
		return fmt.Errorf(
			"failed to start transaction: %w", err,
		)
	}
	defer tx.Rollback(ctx)

	// Serialize SchemaFlow migrations.
	_, err = tx.Exec(ctx, `
		SELECT pg_advisory_xact_lock(476590)
	`)
	if err != nil {
		return fmt.Errorf(
			"failed to lock migrations: %w", err,
		)
	}

	// Limit waiting time for conflicting table locks.
	_, err = tx.Exec(
		ctx,
		`SELECT set_config('lock_timeout', $1, true)`,
		migrationLockTimeout,
	)
	if err != nil {
		return fmt.Errorf(
			"failed to set lock timeout: %w", err,
		)
	}

	var sourceExists bool

	err = tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM pg_class t
			JOIN pg_namespace n
				ON n.oid = t.relnamespace
			JOIN pg_attribute a
				ON a.attrelid = t.oid
			WHERE n.nspname = 'public'
			  AND t.relname = $1
			  AND t.relkind = 'r'
			  AND a.attname = $2
			  AND a.attnum > 0
			  AND NOT a.attisdropped
		)
	`, req.TableName, req.OldName).Scan(&sourceExists)

	if err != nil {
		return fmt.Errorf(
			"failed to inspect source column: %w", err,
		)
	}

	if !sourceExists {
		return fmt.Errorf(
			"source column public.%s.%s does not exist",
			req.TableName,
			req.OldName,
		)
	}

	var destinationExists bool

	err = tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM pg_class t
			JOIN pg_namespace n
				ON n.oid = t.relnamespace
			JOIN pg_attribute a
				ON a.attrelid = t.oid
			WHERE n.nspname = 'public'
			  AND t.relname = $1
			  AND a.attname = $2
			  AND a.attnum > 0
			  AND NOT a.attisdropped
		)
	`, req.TableName, req.NewName).Scan(&destinationExists)

	if err != nil {
		return fmt.Errorf(
			"failed to inspect destination column: %w", err,
		)
	}

	if destinationExists {
		return fmt.Errorf(
			"destination column %s already exists",
			req.NewName,
		)
	}

	// Do not reject a physical column just because its
	// name appeared in an earlier migration.
	//
	// PostgreSQL has already confirmed:
	// 1. The source column exists.
	// 2. The destination column does not exist.
	//
	// This permits valid reverse renames and name reuse.

	tableIdentifier := pgx.Identifier{
		"public",
		req.TableName,
	}.Sanitize()

	oldIdentifier := pgx.Identifier{
		req.OldName,
	}.Sanitize()

	newIdentifier := pgx.Identifier{
		req.NewName,
	}.Sanitize()

	renameSQL := fmt.Sprintf(
		"ALTER TABLE %s RENAME COLUMN %s TO %s",
		tableIdentifier,
		oldIdentifier,
		newIdentifier,
	)

	if _, err := tx.Exec(ctx, renameSQL); err != nil {
		return fmt.Errorf(
			"failed to rename PostgreSQL column: %w",
			err,
		)
	}

	version, err := s.events.NextVersionTx(ctx, tx)
	if err != nil {
		return fmt.Errorf(
			"failed to get migration version: %w", err,
		)
	}

	eventID, err := s.events.InsertTx(
		ctx,
		tx,
		version,
		req.EventType,
		req.TableName,
		req.OldName,
		req.NewName,
		req.AppliedBy,
	)
	if err != nil {
		return fmt.Errorf(
			"failed to save migration event: %w", err,
		)
	}

	err = s.lineage.MarkOldAsSupersededTx(
		ctx,
		tx,
		"public",
		req.TableName,
		req.OldName,
		req.NewName,
	)
	if err != nil {
		return fmt.Errorf(
			"failed to supersede lineage: %w", err,
		)
	}

	err = s.lineage.InsertTx(
		ctx,
		tx,
		eventID,
		"public",
		req.TableName,
		req.OldName,
		req.NewName,
	)
	if err != nil {
		return fmt.Errorf(
			"failed to insert lineage: %w", err,
		)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf(
			"failed to commit migration: %w", err,
		)
	}

	log.Printf(
		"Migration applied: version %d, event %s, table %s, %s -> %s",
		version,
		eventID,
		req.TableName,
		req.OldName,
		req.NewName,
	)

	return nil
}
