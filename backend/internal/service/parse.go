package service

import (
	"encoding/json"
	"fmt"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"

	"schemaflow-backend/internal/models"
)

// ParseQuery extracts table and column references from one SQL statement.
// It uses PostgreSQL's parser instead of string-based SQL inspection.
func ParseQuery(query string) (*models.ParsedQuery, error) {
	if strings.TrimSpace(query) == "" {
		return nil, fmt.Errorf("SQL query cannot be empty")
	}

	treeJSON, err := pg_query.ParseToJSON(query)
	if err != nil {
		return nil, fmt.Errorf("invalid PostgreSQL SQL: %w", err)
	}

	var tree map[string]any
	if err := json.Unmarshal([]byte(treeJSON), &tree); err != nil {
		return nil, fmt.Errorf("cannot decode SQL syntax tree: %w", err)
	}

	stmts, ok := tree["stmts"].([]any)
	if !ok || len(stmts) != 1 {
		return nil, fmt.Errorf("exactly one SQL statement is required")
	}

	result := &models.ParsedQuery{
		OriginalQuery: query,
		Columns:       []models.ColumnReference{},
		Tables:        []models.TableReference{},
	}

	statement := asMap(asMap(stmts[0])["stmt"])

	if !supportedStatement(statement) {
		return nil, fmt.Errorf(
			"only SELECT, INSERT, UPDATE and DELETE are supported",
		)
	}

	collector := &referenceCollector{
		result: result,
	}

	collector.walk(statement)

	return result, nil
}

// referenceCollector stores extracted SQL references.
type referenceCollector struct {
	result *models.ParsedQuery
}

// walk recursively visits PostgreSQL AST nodes.
func (c *referenceCollector) walk(value any) {
	switch node := value.(type) {
	case []any:
		for _, child := range node {
			c.walk(child)
		}

	case map[string]any:
		if raw, ok := node["RangeVar"]; ok {
			c.addTable(asMap(raw))
			return
		}

		if raw, ok := node["ColumnRef"]; ok {
			c.addColumn(asMap(raw))
			return
		}

		if raw, ok := node["InsertStmt"]; ok {
			c.walkInsert(asMap(raw))
			return
		}

		if raw, ok := node["UpdateStmt"]; ok {
			c.walkUpdate(asMap(raw))
			return
		}

		if raw, ok := node["DeleteStmt"]; ok {
			c.walkDelete(asMap(raw))
			return
		}

		for _, child := range node {
			c.walk(child)
		}
	}
}

// walkRelation extracts the target table from a statement.
// PostgreSQL may represent relation as a direct RangeVar object
// or as a map containing a RangeVar wrapper.
func (c *referenceCollector) walkRelation(value any) {
	relation := asMap(value)
	if relation == nil {
		return
	}

	if raw, ok := relation["RangeVar"]; ok {
		c.addTable(asMap(raw))
		return
	}

	if _, ok := relation["relname"]; ok {
		c.addTable(relation)
		return
	}

	c.walk(relation)
}

// walkInsert extracts the target table, inserted columns,
// and other column references from INSERT statements.
func (c *referenceCollector) walkInsert(stmt map[string]any) {
	c.walkRelation(stmt["relation"])

	// INSERT column targets are ResTarget nodes.
	for _, raw := range asSlice(stmt["cols"]) {
		target := asMap(asMap(raw)["ResTarget"])
		c.addTarget(target)
	}

	// Walk remaining parts such as SELECT, VALUES, and RETURNING.
	for key, value := range stmt {
		if key != "relation" && key != "cols" {
			c.walk(value)
		}
	}
}

// walkUpdate extracts the target table, updated columns,
// and other column references from UPDATE statements.
func (c *referenceCollector) walkUpdate(stmt map[string]any) {
	c.walkRelation(stmt["relation"])

	// UPDATE SET targets are represented as ResTarget nodes.
	for _, raw := range asSlice(stmt["targetList"]) {
		target := asMap(asMap(raw)["ResTarget"])

		c.addTarget(target)
		c.walk(target["val"])
		c.walk(target["indirection"])
	}

	// Walk WHERE, FROM, and RETURNING clauses.
	for key, value := range stmt {
		if key != "relation" && key != "targetList" {
			c.walk(value)
		}
	}
}

// walkDelete extracts the target table and references
// from DELETE statements.
func (c *referenceCollector) walkDelete(stmt map[string]any) {
	c.walkRelation(stmt["relation"])

	// Walk WHERE, USING, and RETURNING clauses.
	for key, value := range stmt {
		if key != "relation" {
			c.walk(value)
		}
	}
}

// addTarget adds a column referenced by an INSERT or UPDATE target.
func (c *referenceCollector) addTarget(target map[string]any) {
	name := asString(target["name"])
	if name == "" {
		return
	}

	c.result.Columns = append(
		c.result.Columns,
		models.ColumnReference{
			Name:     name,
			Position: len(c.result.Columns),
		},
	)
}

// addTable adds a table reference to the parsed result.
func (c *referenceCollector) addTable(node map[string]any) {
	name := asString(node["relname"])
	if name == "" {
		return
	}

	alias := ""

	if aliasNode := asMap(node["alias"]); aliasNode != nil {
		alias = asString(
			asMap(aliasNode["Alias"])["aliasname"],
		)

		// Handle an alias represented without a wrapper.
		if alias == "" {
			alias = asString(aliasNode["aliasname"])
		}
	}

	// Avoid duplicate references to the same table and alias.
	for _, existing := range c.result.Tables {
		if existing.Name == name &&
			existing.Schema == asString(node["schemaname"]) &&
			existing.Alias == alias {
			return
		}
	}

	c.result.Tables = append(
		c.result.Tables,
		models.TableReference{
			Name:   name,
			Schema: asString(node["schemaname"]),
			Alias:  alias,
		},
	)
}

// addColumn extracts a column name from a ColumnRef node.
func (c *referenceCollector) addColumn(node map[string]any) {
	var parts []string

	for _, raw := range asSlice(node["fields"]) {
		field := asMap(raw)

		if strNode, ok := field["String"]; ok {
			name := asString(asMap(strNode)["sval"])
			if name != "" {
				parts = append(parts, name)
			}
		}

		if _, ok := field["A_Star"]; ok {
			parts = append(parts, "*")
		}
	}

	if len(parts) == 0 {
		return
	}

	name := parts[len(parts)-1]
	table := ""

	if len(parts) >= 2 {
		table = parts[len(parts)-2]
	}

	c.result.Columns = append(
		c.result.Columns,
		models.ColumnReference{
			Name:      name,
			TableName: table,
			Position:  len(c.result.Columns),
		},
	)
}

// supportedStatement checks whether the SQL statement is supported.
func supportedStatement(node map[string]any) bool {
	for _, kind := range []string{
		"SelectStmt",
		"InsertStmt",
		"UpdateStmt",
		"DeleteStmt",
	} {
		if _, ok := node[kind]; ok {
			return true
		}
	}

	return false
}

// asMap converts a value into a map when possible.
func asMap(value any) map[string]any {
	result, _ := value.(map[string]any)
	return result
}

// asSlice converts a value into a slice when possible.
func asSlice(value any) []any {
	result, _ := value.([]any)
	return result
}

// asString converts a value into a string when possible.
func asString(value any) string {
	result, _ := value.(string)
	return result
}
