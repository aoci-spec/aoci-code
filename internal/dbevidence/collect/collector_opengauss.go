package collect

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const supportedOpenGaussVersion = "6.0.5"

var catalogVectorIntegerPattern = regexp.MustCompile(`-?[0-9]+`)

func collectOpenGauss(ctx context.Context, tx *sql.Tx, source dbevidence.SourceConfig, inspectOnly bool) (string, []dbevidence.TableEvidence, error) {
	var productVersion, serverVersion, deployment, compatibility, database string
	if err := queryRow(ctx, tx, openGaussFactsSQL).Scan(&productVersion, &serverVersion, &deployment, &compatibility, &database); err != nil {
		return "", nil, wrapCatalogQuery("facts", err)
	}
	productVersion = dbevidence.NormalizeCatalogText(productVersion)
	deployment = dbevidence.NormalizeCatalogText(deployment)
	compatibility = strings.ToUpper(dbevidence.NormalizeCatalogText(compatibility))
	if productVersion != supportedOpenGaussVersion {
		return "", nil, wrapCatalogQuery("facts", &unsupportedCatalogFeature{feature: "opengauss_version"})
	}
	if compatibility != "A" && compatibility != "PG" {
		return "", nil, wrapCatalogQuery("facts", &unsupportedCatalogFeature{feature: "compatibility_mode"})
	}
	if deployment != "OpenSourceCentralized" {
		return "", nil, wrapCatalogQuery("facts", &unsupportedCatalogFeature{feature: "deployment_mode"})
	}
	if database != source.Database {
		return "", nil, wrapCatalogQuery("facts", &unsupportedCatalogFeature{feature: "database_identity"})
	}
	if err := openGaussRejectUnsupported(ctx, tx, source); err != nil {
		return "", nil, wrapCatalogQuery("unsupported", err)
	}
	tables, err := openGaussTables(ctx, tx, source)
	err = wrapCatalogQuery("tables", err)
	if err != nil || inspectOnly {
		return openGaussServerAuditVersion(productVersion, serverVersion, deployment, compatibility), sortedTableValues(tables), err
	}
	for _, loader := range []struct {
		name string
		load func(context.Context, *sql.Tx, dbevidence.SourceConfig, map[string]*dbevidence.TableEvidence) error
	}{
		{"columns", openGaussColumns}, {"keys", openGaussKeys},
		{"foreign_keys", openGaussForeignKeys}, {"checks", openGaussChecks},
		{"indexes", openGaussIndexes},
	} {
		if err := loader.load(ctx, tx, source, tables); err != nil {
			return "", nil, wrapCatalogQuery(loader.name, err)
		}
	}
	return openGaussServerAuditVersion(productVersion, serverVersion, deployment, compatibility), sortedTableValues(tables), nil
}

func openGaussServerAuditVersion(productVersion, serverVersion, deployment, compatibility string) string {
	return productVersion + " (server " + dbevidence.NormalizeCatalogText(serverVersion) + "; deployment " + deployment + "; compatibility " + compatibility + ")"
}

func openGaussRejectUnsupported(ctx context.Context, tx *sql.Tx, source dbevidence.SourceConfig) error {
	rows, err := queryRows(ctx, tx, openGaussUnsupportedSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var namespace, tableName, feature string
		if err := rows.Scan(&namespace, &tableName, &feature); err != nil {
			return err
		}
		if dbevidence.Included(source, namespace, tableName) {
			return &unsupportedCatalogFeature{feature: feature, objectName: dbevidence.CatalogObjectName{Namespace: namespace, Table: tableName}}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	partitionRows, err := queryRows(ctx, tx, openGaussPartitionsSQL)
	if err != nil {
		return err
	}
	defer partitionRows.Close()
	for partitionRows.Next() {
		var namespace, tableName, partType, strategy string
		if err := partitionRows.Scan(&namespace, &tableName, &partType, &strategy); err != nil {
			return err
		}
		if dbevidence.Included(source, namespace, tableName) {
			feature := "pg_partition"
			if partType == "s" {
				feature = "subpartition"
			}
			return &unsupportedCatalogFeature{feature: feature, objectName: dbevidence.CatalogObjectName{Namespace: namespace, Table: tableName}}
		}
	}
	return partitionRows.Err()
}

func openGaussTables(ctx context.Context, tx *sql.Tx, source dbevidence.SourceConfig) (map[string]*dbevidence.TableEvidence, error) {
	rows, err := queryRows(ctx, tx, openGaussTablesSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tables := map[string]*dbevidence.TableEvidence{}
	for rows.Next() {
		var namespace, name string
		if err := rows.Scan(&namespace, &name); err != nil {
			return nil, err
		}
		if !dbevidence.Included(source, namespace, name) {
			continue
		}
		table, err := newEvidenceTable(source, namespace, name)
		if err != nil {
			return nil, err
		}
		tables[tableKey(namespace, name)] = &table
	}
	return tables, rows.Err()
}

func openGaussColumns(ctx context.Context, tx *sql.Tx, _ dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, openGaussColumnsSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var namespace, tableName, columnName, nativeType, canonicalType, generated string
		var ordinal int
		var nullable, serial bool
		var defaultExpression, generationExpression sql.NullString
		if err := rows.Scan(&namespace, &tableName, &ordinal, &columnName, &nativeType, &canonicalType,
			&nullable, &defaultExpression, &serial, &generated, &generationExpression); err != nil {
			return err
		}
		table := tables[tableKey(namespace, tableName)]
		if table == nil {
			continue
		}
		if generated == "NEVER" {
			generated = ""
		}
		table.Columns = append(table.Columns, dbevidence.Column{
			Ordinal: ordinal, Name: columnName, NativeType: nativeType, CanonicalType: canonicalType,
			Nullable: nullable, DefaultExpression: nullableString(defaultExpression), Serial: serial,
			Generated: generated, GenerationExpression: generationExpression.String,
		})
	}
	return rows.Err()
}

type openGaussKeyState struct {
	table   *dbevidence.TableEvidence
	kind    string
	key     dbevidence.KeyConstraint
	columns map[int]string
}

func openGaussKeys(ctx context.Context, tx *sql.Tx, _ dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, openGaussKeysSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	states := map[string]*openGaussKeyState{}
	order := []string{}
	for rows.Next() {
		var namespace, tableName, constraintName, kind, columnName, vector string
		if err := rows.Scan(&namespace, &tableName, &constraintName, &kind, &columnName, &vector); err != nil {
			return err
		}
		table := tables[tableKey(namespace, tableName)]
		if table == nil {
			continue
		}
		ordinals, err := catalogColumnVector(vector, dbevidence.CatalogObjectName{Namespace: namespace, Table: tableName, Member: constraintName})
		if err != nil {
			return err
		}
		ordinal, exists := ordinalForColumn(table, columnName)
		if !exists {
			return fmt.Errorf("constraint %s references unknown column %s", constraintName, columnName)
		}
		position, exists := positionInCatalogVector(ordinals, ordinal)
		if !exists {
			return fmt.Errorf("constraint %s has inconsistent catalog vector", constraintName)
		}
		stateKey := tableKey(namespace, tableName) + "\x00" + constraintName
		state := states[stateKey]
		if state == nil {
			state = &openGaussKeyState{table: table, kind: kind, key: dbevidence.KeyConstraint{Name: constraintName}, columns: map[int]string{}}
			states[stateKey] = state
			order = append(order, stateKey)
		}
		state.columns[position] = columnName
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, stateKey := range order {
		state := states[stateKey]
		state.key.Columns = orderedColumns(state.columns)
		if state.kind == "p" {
			key := state.key
			state.table.PrimaryKey = &key
		} else {
			state.table.UniqueConstraints = append(state.table.UniqueConstraints, state.key)
		}
	}
	return nil
}

type openGaussFKState struct {
	table             *dbevidence.TableEvidence
	fk                dbevidence.ForeignKey
	columns           map[int]string
	referencedColumns map[int]string
}

func openGaussForeignKeys(ctx context.Context, tx *sql.Tx, source dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, openGaussForeignKeysSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	states := map[string]*openGaussFKState{}
	order := []string{}
	for rows.Next() {
		var namespace, tableName, name, column, refNamespace, refTable, refColumn, updateAction, deleteAction, localVector, refVector string
		var localAttnum, refAttnum int
		if err := rows.Scan(&namespace, &tableName, &name, &localAttnum, &column, &refNamespace, &refTable, &refAttnum, &refColumn,
			&updateAction, &deleteAction, &localVector, &refVector); err != nil {
			return err
		}
		table := tables[tableKey(namespace, tableName)]
		if table == nil {
			continue
		}
		localOrdinal, exists := ordinalForColumn(table, column)
		if !exists || localOrdinal != localAttnum {
			return fmt.Errorf("foreign key %s references unknown local column %s", name, column)
		}
		object := dbevidence.CatalogObjectName{Namespace: namespace, Table: tableName, Member: name}
		localOrdinals, err := catalogColumnVector(localVector, object)
		if err != nil {
			return err
		}
		position, exists := positionInCatalogVector(localOrdinals, localOrdinal)
		if !exists {
			return fmt.Errorf("foreign key %s has inconsistent local catalog vector", name)
		}
		refOrdinals, err := catalogColumnVector(refVector, object)
		if err != nil {
			var unsupported *unsupportedCatalogFeature
			if errors.As(err, &unsupported) {
				return err
			}
			return fmt.Errorf("foreign key %s has inconsistent referenced catalog vector", name)
		}
		refPosition, exists := positionInCatalogVector(refOrdinals, refAttnum)
		if !exists {
			return fmt.Errorf("foreign key %s has inconsistent referenced catalog vector", name)
		}
		// The catalog joins local and referenced attributes independently. Keep
		// only the pair occupying the same constraint-vector position.
		if refPosition != position {
			continue
		}
		ref, err := dbevidence.CanonicalObjectRef(source.SourceID, refNamespace, refTable)
		if err != nil {
			return err
		}
		stateKey := tableKey(namespace, tableName) + "\x00" + name
		state := states[stateKey]
		if state == nil {
			state = &openGaussFKState{
				table: table, fk: dbevidence.ForeignKey{Name: name, ReferencedObject: ref, UpdateAction: updateAction, DeleteAction: deleteAction},
				columns: map[int]string{}, referencedColumns: map[int]string{},
			}
			states[stateKey] = state
			order = append(order, stateKey)
		}
		state.columns[position] = column
		state.referencedColumns[position] = refColumn
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, stateKey := range order {
		state := states[stateKey]
		state.fk.Columns = orderedColumns(state.columns)
		state.fk.ReferencedColumns = orderedColumns(state.referencedColumns)
		state.table.ForeignKeys = append(state.table.ForeignKeys, state.fk)
	}
	return nil
}

func openGaussChecks(ctx context.Context, tx *sql.Tx, _ dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, openGaussChecksSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var namespace, tableName, name, expression string
		if err := rows.Scan(&namespace, &tableName, &name, &expression); err != nil {
			return err
		}
		if table := tables[tableKey(namespace, tableName)]; table != nil {
			table.Checks = append(table.Checks, dbevidence.CheckConstraint{Name: name, Expression: expression})
		}
	}
	return rows.Err()
}

type openGaussIndexState struct {
	table *dbevidence.TableEvidence
	index dbevidence.Index
}

func openGaussIndexes(ctx context.Context, tx *sql.Tx, _ dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, openGaussIndexesSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	states := map[string]*openGaussIndexState{}
	order := []string{}
	for rows.Next() {
		var namespace, tableName, name, method, vector, definition, optionVector string
		var column, predicate sql.NullString
		var unique, primary, visible, usable, valid, ready, exclusion, immediate bool
		var keyCount, totalCount int
		if err := rows.Scan(&namespace, &tableName, &name, &unique, &primary, &method, &column,
			&vector, &definition, &predicate, &keyCount, &totalCount, &optionVector, &visible,
			&usable, &valid, &ready, &exclusion, &immediate); err != nil {
			return fmt.Errorf("scan: %w", err)
		}
		table := tables[tableKey(namespace, tableName)]
		if table == nil {
			continue
		}
		object := dbevidence.CatalogObjectName{Namespace: namespace, Table: tableName, Member: name}
		if keyCount != totalCount {
			return &unsupportedCatalogFeature{feature: "included_index_columns", objectName: object}
		}
		if !usable || !valid || !ready || exclusion || !immediate {
			return &unsupportedCatalogFeature{feature: "index_state", objectName: object}
		}
		if openGaussPartitionIndexDefinition(definition) {
			return &unsupportedCatalogFeature{feature: "partition_index", objectName: object}
		}
		// NULL placement is judged from indoption below, never from the DDL
		// text, which also matched an explicit, representable ASC NULLS LAST.
		ordinals, err := catalogColumnVector(vector, object)
		if err != nil {
			return err
		}
		for _, ordinal := range ordinals {
			if ordinal == 0 {
				return &unsupportedCatalogFeature{feature: "expression_index", objectName: object}
			}
		}
		options, err := catalogVectorOrdinals(optionVector)
		if err != nil || len(options) != len(ordinals) {
			return fmt.Errorf("index %s has inconsistent option vector", name)
		}
		for _, option := range options {
			// openGauss stores ASC NULLS LAST as 0 and DESC NULLS FIRST as
			// DESC|NULLS_FIRST (3). Evidence v1 restricts nulls_first to
			// PostgreSQL, so the openGauss collector keeps failing closed on
			// opposite NULL placement even when pg_get_indexdef omits the
			// spelling that produced the catalog bits.
			if option != 0 && option != 3 {
				return &unsupportedCatalogFeature{feature: "index_null_order", objectName: object}
			}
		}
		if !column.Valid {
			return fmt.Errorf("index %s references an unknown column", name)
		}
		ordinal, exists := ordinalForColumn(table, column.String)
		if !exists {
			return fmt.Errorf("index %s references unknown column %s", name, column.String)
		}
		position, exists := positionInCatalogVector(ordinals, ordinal)
		if !exists {
			return fmt.Errorf("index %s has inconsistent catalog vector", name)
		}
		columnCopy := column.String
		element := dbevidence.IndexElement{Position: position, Column: &columnCopy, Descending: options[position-1]&1 != 0}
		stateKey := tableKey(namespace, tableName) + "\x00" + name
		state := states[stateKey]
		if state == nil {
			visibleCopy := visible
			state = &openGaussIndexState{table: table, index: dbevidence.Index{Name: name, Unique: unique, Primary: primary, Visible: &visibleCopy, Method: method, Predicate: predicate.String, Elements: []dbevidence.IndexElement{}}}
			states[stateKey] = state
			order = append(order, stateKey)
		} else if state.index.Unique != unique || state.index.Primary != primary || state.index.Method != method || state.index.Predicate != predicate.String || state.index.Visible == nil || *state.index.Visible != visible {
			return fmt.Errorf("index %s has inconsistent catalog rows", name)
		}
		state.index.Elements = append(state.index.Elements, element)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, stateKey := range order {
		state := states[stateKey]
		sort.Slice(state.index.Elements, func(i, j int) bool { return state.index.Elements[i].Position < state.index.Elements[j].Position })
		state.table.Indexes = append(state.table.Indexes, state.index)
	}
	return nil
}

func catalogVectorOrdinals(value string) ([]int, error) {
	matches := catalogVectorIntegerPattern.FindAllString(value, -1)
	if len(matches) == 0 {
		return nil, fmt.Errorf("catalog vector is empty")
	}
	result := make([]int, len(matches))
	for index, match := range matches {
		ordinal, err := strconv.Atoi(match)
		if err != nil {
			return nil, fmt.Errorf("catalog vector is invalid")
		}
		result[index] = ordinal
	}
	return result, nil
}

// catalogColumnVector parses a vector of column ordinals. A column named
// twice cannot be placed by its first position, which silently dropped the
// repeat from an index or key, so it fails closed (audit G6-07).
func catalogColumnVector(value string, object dbevidence.CatalogObjectName) ([]int, error) {
	ordinals, err := catalogVectorOrdinals(value)
	if err != nil {
		return nil, err
	}
	seen := map[int]bool{}
	for _, ordinal := range ordinals {
		if seen[ordinal] {
			return nil, &unsupportedCatalogFeature{feature: "repeated_column", objectName: object}
		}
		seen[ordinal] = true
	}
	return ordinals, nil
}

func ordinalForColumn(table *dbevidence.TableEvidence, column string) (int, bool) {
	for _, candidate := range table.Columns {
		if candidate.Name == column {
			return candidate.Ordinal, true
		}
	}
	return 0, false
}

func positionInCatalogVector(vector []int, ordinal int) (int, bool) {
	for index, candidate := range vector {
		if candidate == ordinal {
			return index + 1, true
		}
	}
	return 0, false
}

// openGaussPartitionLocality finds the LOCAL or GLOBAL clause openGauss
// appends after an index's column list. Strip single-quoted SQL literals first
// so a partial-index WHERE literal containing ") LOCAL" or ") GLOBAL" never
// falsely classifies an ordinary index as partitioned.
var openGaussPartitionLocality = regexp.MustCompile(`(?i)\)\s+(TABLESPACE\s+\S+\s+)?(LOCAL|GLOBAL)\b`)

func stripSQLSingleQuotedLiterals(definition string) string {
	var b strings.Builder
	b.Grow(len(definition))
	inSingle := false
	for i := 0; i < len(definition); i++ {
		if definition[i] == '\'' {
			if inSingle && i+1 < len(definition) && definition[i+1] == '\'' {
				i++
				continue
			}
			inSingle = !inSingle
			continue
		}
		if !inSingle {
			b.WriteByte(definition[i])
		}
	}
	return b.String()
}

func openGaussPartitionIndexDefinition(definition string) bool {
	return openGaussPartitionLocality.MatchString(stripSQLSingleQuotedLiterals(definition))
}
