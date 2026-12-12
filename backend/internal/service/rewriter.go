package service

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"

	"schemaflow-backend/internal/repository"
)

// Rewriter handles SQL query rewriting using column lineage.
type Rewriter struct {
	pool *pgxpool.Pool
}

// NewRewriterService creates a rewriter using the database pool.
func NewRewriterService(pool *pgxpool.Pool) *Rewriter {
	return &Rewriter{pool: pool}
}

// Rewrite parses SQL, updates renamed column references,
// and generates the rewritten SQL.
//
// Supported statements:
// SELECT from one table
// INSERT INTO one table with VALUES
// UPDATE one table
// DELETE FROM one table
//
// Complex queries such as JOINs, CTEs, subqueries,
// and ON CONFLICT are not supported in this version.
func (r *Rewriter) Rewrite(
	ctx context.Context,
	query string,
) (string, error) {
	tree, err := pg_query.Parse(query)
	if err != nil {
		return "", fmt.Errorf("parse SQL: %w", err)
	}

	if len(tree.GetStmts()) != 1 {
		return "", fmt.Errorf("exactly one SQL statement required")
	}

	stmt := tree.GetStmts()[0].GetStmt()
	if stmt == nil {
		return "", fmt.Errorf("empty SQL statement")
	}

	var table *pg_query.RangeVar
	var targets []*pg_query.Node
	statementType := ""

	switch {
	case stmt.GetSelectStmt() != nil:
		statementType = "SELECT"
		s := stmt.GetSelectStmt()

		if s.GetWithClause() != nil ||
			len(s.GetFromClause()) != 1 ||
			s.GetFromClause()[0].GetRangeVar() == nil ||
			s.GetOp() != pg_query.SetOperation_SETOP_NONE {
			return "", fmt.Errorf("unsupported SELECT structure")
		}

		table = s.GetFromClause()[0].GetRangeVar()

	case stmt.GetInsertStmt() != nil:
		statementType = "INSERT"
		s := stmt.GetInsertStmt()

		if s.GetWithClause() != nil ||
			s.GetOnConflictClause() != nil ||
			s.GetSelectStmt() == nil {
			return "", fmt.Errorf("unsupported INSERT structure")
		}

		table = s.GetRelation()
		targets = s.GetCols()

		values := s.GetSelectStmt().GetSelectStmt()
		if values == nil || len(values.GetValuesLists()) == 0 {
			return "", fmt.Errorf(
				"only INSERT with VALUES is supported",
			)
		}

	case stmt.GetUpdateStmt() != nil:
		statementType = "UPDATE"
		s := stmt.GetUpdateStmt()

		if s.GetWithClause() != nil ||
			len(s.GetFromClause()) != 0 {
			return "", fmt.Errorf("unsupported UPDATE structure")
		}

		table = s.GetRelation()
		targets = s.GetTargetList()

	case stmt.GetDeleteStmt() != nil:
		statementType = "DELETE"
		s := stmt.GetDeleteStmt()

		if s.GetWithClause() != nil ||
			len(s.GetUsingClause()) != 0 {
			return "", fmt.Errorf("unsupported DELETE structure")
		}

		table = s.GetRelation()

	default:
		return "", fmt.Errorf("unsupported SQL statement")
	}

	if table == nil {
		return "", fmt.Errorf("missing table reference")
	}

	if table.GetSchemaname() != "" &&
		table.GetSchemaname() != "public" {
		return "", fmt.Errorf("only public schema is supported")
	}

	tableName := table.GetRelname()

	alias := ""
	if table.GetAlias() != nil {
		alias = table.GetAlias().GetAliasname()
	}

	// Reject unsupported nested queries and table references.
	selectCount := 0
	tableCount := 0

	err = walkProto(
		tree.ProtoReflect(),
		func(msg protoreflect.Message) error {
			switch msg.Interface().(type) {
			case *pg_query.SelectStmt:
				selectCount++
			case *pg_query.RangeVar:
				tableCount++
			case *pg_query.SubLink:
				return fmt.Errorf("subqueries are not supported")
			}
			return nil
		},
	)
	if err != nil {
		return "", err
	}

	if tableCount != 1 {
		return "", fmt.Errorf("multiple table references not supported")
	}

	if statementType == "SELECT" ||
		statementType == "INSERT" {
		if selectCount != 1 {
			return "", fmt.Errorf("nested SELECT not supported")
		}
	} else if selectCount != 0 {
		return "", fmt.Errorf("subqueries not supported")
	}

	changes := 0

	// Cache lookups for repeated column references in one query.
	resolved := make(map[string]string)

	rename := func(oldName string) (string, error) {
		if newName, ok := resolved[oldName]; ok {
			if newName != oldName {
				changes++
			}
			return newName, nil
		}

		newName, err := r.currentColumnName(
			ctx, tableName, oldName,
		)
		if err != nil {
			return "", err
		}

		if newName == "" {
			newName = oldName
		}

		resolved[oldName] = newName

		if newName != oldName {
			changes++
		}

		return newName, nil
	}

	// INSERT and UPDATE write targets use ResTarget.Name.
	for _, node := range targets {
		target := node.GetResTarget()
		if target == nil {
			return "", fmt.Errorf("unsupported write target")
		}

		if len(target.GetIndirection()) != 0 {
			return "", fmt.Errorf(
				"complex write targets are not supported",
			)
		}

		newName, err := rename(target.GetName())
		if err != nil {
			return "", err
		}
		target.Name = newName
	}

	// Rewrite actual column identifiers in the SQL AST.
	// String literals are not modified.
	err = walkProto(
		tree.ProtoReflect(),
		func(msg protoreflect.Message) error {
			col, ok := msg.Interface().(*pg_query.ColumnRef)
			if !ok {
				return nil
			}

			fields := col.GetFields()
			if len(fields) == 0 {
				return nil
			}

			last := fields[len(fields)-1].GetString_()
			if last == nil {
				return nil
			}

			if len(fields) == 2 {
				qualifier := fields[0].GetString_()
				if qualifier == nil {
					return fmt.Errorf(
						"unsupported column qualifier",
					)
				}

				name := qualifier.GetSval()
				if name != tableName && name != alias {
					return fmt.Errorf(
						"unknown table qualifier %q",
						name,
					)
				}
			} else if len(fields) != 1 {
				return fmt.Errorf(
					"unsupported column reference",
				)
			}

			newName, err := rename(last.GetSval())
			if err != nil {
				return err
			}

			last.Sval = newName
			return nil
		},
	)
	if err != nil {
		return "", err
	}

	if changes == 0 {
		return query, nil
	}

	rewritten, err := pg_query.Deparse(tree)
	if err != nil {
		return "", fmt.Errorf("deparse SQL: %w", err)
	}

	return rewritten, nil
}

// walkProto recursively visits PostgreSQL AST nodes.
func walkProto(
	msg protoreflect.Message,
	visit func(protoreflect.Message) error,
) error {
	if !msg.IsValid() {
		return nil
	}

	if err := visit(msg); err != nil {
		return err
	}

	var walkErr error

	msg.Range(func(
		fd protoreflect.FieldDescriptor,
		value protoreflect.Value,
	) bool {
		if fd.Kind() != protoreflect.MessageKind {
			return true
		}

		if fd.IsList() {
			list := value.List()

			for i := 0; i < list.Len(); i++ {
				if err := walkProto(
					list.Get(i).Message(),
					visit,
				); err != nil {
					walkErr = err
					return false
				}
			}
		} else {
			walkErr = walkProto(value.Message(), visit)
			if walkErr != nil {
				return false
			}
		}

		return true
	})

	return walkErr
}

// currentColumnName uses the shared repository resolver.
// This avoids maintaining two different lineage algorithms.
func (r *Rewriter) currentColumnName(
	ctx context.Context,
	tableName string,
	oldName string,
) (string, error) {
	lineage := repository.NewColumnLineageRepo(r.pool)

	return lineage.GetCurrentName(
		ctx,
		tableName,
		oldName,
	)
}
