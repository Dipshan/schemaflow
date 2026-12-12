package service

import (
	"strings"
	"testing"
)

// TestParseQuery checks whether the parser correctly extracts
// table names and column names from different SQL statements.
func TestParseQuery(t *testing.T) {
	tests := []struct {
		name    string
		query   string
		columns []string
		tables  []string
	}{
		{
			name: "SELECT with WHERE",
			query: `
				SELECT tconst, "primaryTitle"
				FROM title_basics
				WHERE "startYear" > 2020
			`,
			columns: []string{
				"tconst",
				"primaryTitle",
				"startYear",
			},
			tables: []string{
				"title_basics",
			},
		},
		{
			name: "SELECT with JOIN",
			query: `
				SELECT t."primaryTitle", r."averageRating"
				FROM title_basics AS t
				JOIN title_ratings AS r
					ON t.tconst = r.tconst
				WHERE r."numVotes" > 100
			`,
			columns: []string{
				"primaryTitle",
				"averageRating",
				"tconst",
				"numVotes",
			},
			tables: []string{
				"title_basics",
				"title_ratings",
			},
		},
		{
			name: "UPDATE",
			query: `
				UPDATE title_basics
				SET "primaryTitle" = 'New Title'
				WHERE tconst = 'tt123'
			`,
			columns: []string{
				"primaryTitle",
				"tconst",
			},
			tables: []string{
				"title_basics",
			},
		},
		{
			name: "INSERT",
			query: `
				INSERT INTO title_ratings
					(tconst, "averageRating", "numVotes")
				VALUES ('tt123', 8.5, 100)
			`,
			columns: []string{
				"tconst",
				"averageRating",
				"numVotes",
			},
			tables: []string{
				"title_ratings",
			},
		},
		{
			name: "DELETE",
			query: `
				DELETE FROM title_ratings
				WHERE "numVotes" = 0
			`,
			columns: []string{
				"numVotes",
			},
			tables: []string{
				"title_ratings",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ParseQuery(tt.query)
			if err != nil {
				t.Fatal(err)
			}

			// Check that all expected columns were extracted.
			for _, column := range tt.columns {
				if !result.HasColumn(column) {
					t.Errorf(
						"missing column %q",
						column,
					)
				}
			}

			// Check that all expected tables were extracted.
			for _, table := range tt.tables {
				found := false

				for _, actual := range result.GetTableNames() {
					if actual == table {
						found = true
						break
					}
				}

				if !found {
					t.Errorf(
						"missing table %q",
						table,
					)
				}
			}
		})
	}
}

// TestParseQueryRejectsInvalidSQL checks that unsupported
// or invalid SQL statements are rejected.
func TestParseQueryRejectsInvalidSQL(t *testing.T) {
	queries := []string{
		"",
		"SELECT FROM WHERE",
		"SELECT 1; SELECT 2;",
		"ALTER TABLE title_basics DROP COLUMN primaryTitle",
	}

	for _, query := range queries {
		if _, err := ParseQuery(query); err == nil {
			t.Errorf(
				"expected error for %q",
				query,
			)
		}
	}
}

// TestParseQueryDoesNotTreatLiteralsAsColumns checks that
// string values are not incorrectly identified as columns.
func TestParseQueryDoesNotTreatLiteralsAsColumns(t *testing.T) {
	result, err := ParseQuery(`
		SELECT "primaryTitle"
		FROM title_basics
		WHERE "primaryTitle" = 'startYear'
	`)

	if err != nil {
		t.Fatal(err)
	}

	for _, col := range result.Columns {
		if strings.EqualFold(col.Name, "startYear") {
			t.Fatal(
				"string literal was incorrectly treated as a column",
			)
		}
	}
}

// TestParseQueryWithSchema checks that the parser
// recognizes schema-qualified PostgreSQL tables.
func TestParseQueryWithSchema(t *testing.T) {
	result, err := ParseQuery(`
		SELECT tconst, movie_title
		FROM public.title_basics_250k
		WHERE movie_title IS NOT NULL
		LIMIT 5
	`)

	if err != nil {
		t.Fatal(err)
	}

	// Check expected columns.
	expectedColumns := []string{
		"tconst",
		"movie_title",
	}

	for _, column := range expectedColumns {
		if !result.HasColumn(column) {
			t.Errorf(
				"missing column %q",
				column,
			)
		}
	}

	// Check expected table.
	found := false

	for _, table := range result.GetTableNames() {
		if table == "title_basics_250k" {
			found = true
			break
		}
	}

	if !found {
		t.Error("missing table title_basics_250k")
	}
}
