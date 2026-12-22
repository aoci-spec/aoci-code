package collect

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
)

func collectPostgreSQL(ctx context.Context, tx *sql.Tx, source dbevidence.SourceConfig, inspectOnly bool) (string, []dbevidence.TableEvidence, error) {
	var serverVersion, database string
	if err := queryRow(ctx, tx, postgresFactsSQL).Scan(&serverVersion, &database); err != nil {
		return "", nil, wrapCatalogQuery("facts", err)
	}
	if database != source.Database {
		return "", nil, wrapCatalogQuery("facts", &unsupportedCatalogFeature{feature: "database_identity"})
	}
	tables, err := postgresqlTables(ctx, tx, source)
	err = wrapCatalogQuery("tables", err)
	if err != nil || inspectOnly {
		return serverVersion, sortedTableValues(tables), err
	}
	if catalogStepHook != nil {
		catalogStepHook(source, "tables")
	}
	for _, loader := range []struct {
		name string
		load func(context.Context, *sql.Tx, dbevidence.SourceConfig, map[string]*dbevidence.TableEvidence) error
	}{
		{"columns", postgresqlColumns}, {"keys", postgresqlKeys},
		{"foreign_keys", postgresqlForeignKeys}, {"checks", postgresqlChecks},
		{"indexes", postgresqlIndexes}, {"partition_parents", postgresqlPartitionParents},
		{"partition_children", postgresqlPartitionChildren},
	} {
		if err := loader.load(ctx, tx, source, tables); err != nil {
			return "", nil, wrapCatalogQuery(loader.name, err)
		}
	}
	return serverVersion, sortedTableValues(tables), nil
}

func postgresqlTables(ctx context.Context, tx *sql.Tx, source dbevidence.SourceConfig) (map[string]*dbevidence.TableEvidence, error) {
	rows, err := queryRows(ctx, tx, postgresTablesSQL)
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

func postgresqlColumns(ctx context.Context, tx *sql.Tx, _ dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, postgresColumnsSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var namespace, tableName, columnName, nativeType, canonicalType string
		var ordinal int
		var nullable, serial bool
		var defaultExpression, identityGeneration, generationExpression sql.NullString
		var isIdentity, isGenerated string
		if err := rows.Scan(&namespace, &tableName, &ordinal, &columnName, &nativeType, &canonicalType,
			&nullable, &defaultExpression, &serial, &isIdentity, &identityGeneration, &isGenerated, &generationExpression); err != nil {
			return err
		}
		table := tables[tableKey(namespace, tableName)]
		if table == nil {
			continue
		}
		identity := ""
		if boolFromYES(isIdentity) {
			identity = identityGeneration.String
		}
		generated := ""
		if isGenerated != "NEVER" {
			generated = isGenerated
		}
		table.Columns = append(table.Columns, dbevidence.Column{
			Ordinal: ordinal, Name: columnName, NativeType: nativeType, CanonicalType: canonicalType,
			Nullable: nullable, DefaultExpression: nullableString(defaultExpression), Identity: identity,
			Serial: serial, Generated: generated, GenerationExpression: generationExpression.String,
		})
	}
	return rows.Err()
}

func postgresqlKeys(ctx context.Context, tx *sql.Tx, _ dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, postgresKeysSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	type keyState struct {
		table   *dbevidence.TableEvidence
		kind    string
		key     dbevidence.KeyConstraint
		columns map[int]string
	}
	states := map[string]*keyState{}
	order := []string{}
	for rows.Next() {
		var namespace, tableName, constraintName, kind, columnName string
		var ordinal int
		if err := rows.Scan(&namespace, &tableName, &constraintName, &kind, &ordinal, &columnName); err != nil {
			return err
		}
		table := tables[tableKey(namespace, tableName)]
		if table == nil {
			continue
		}
		stateKey := tableKey(namespace, tableName) + "\x00" + constraintName
		state := states[stateKey]
		if state == nil {
			state = &keyState{table: table, kind: kind, key: dbevidence.KeyConstraint{Name: constraintName}, columns: map[int]string{}}
			states[stateKey] = state
			order = append(order, stateKey)
		}
		state.columns[ordinal] = columnName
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

func postgresqlForeignKeys(ctx context.Context, tx *sql.Tx, source dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, postgresForeignKeysSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	type fkState struct {
		table             *dbevidence.TableEvidence
		fk                dbevidence.ForeignKey
		columns           map[int]string
		referencedColumns map[int]string
	}
	states := map[string]*fkState{}
	order := []string{}
	for rows.Next() {
		var namespace, tableName, name, column, refNamespace, refTable, refColumn, updateAction, deleteAction string
		var ordinal int
		if err := rows.Scan(&namespace, &tableName, &name, &ordinal, &column, &refNamespace, &refTable, &refColumn, &updateAction, &deleteAction); err != nil {
			return err
		}
		table := tables[tableKey(namespace, tableName)]
		if table == nil {
			continue
		}
		ref, err := dbevidence.CanonicalObjectRef(source.SourceID, refNamespace, refTable)
		if err != nil {
			return err
		}
		stateKey := tableKey(namespace, tableName) + "\x00" + name
		state := states[stateKey]
		if state == nil {
			state = &fkState{table: table, fk: dbevidence.ForeignKey{Name: name, ReferencedObject: ref, UpdateAction: updateAction, DeleteAction: deleteAction}, columns: map[int]string{}, referencedColumns: map[int]string{}}
			states[stateKey] = state
			order = append(order, stateKey)
		}
		if state.fk.ReferencedObject != ref {
			return fmt.Errorf("foreign key %s has inconsistent target", name)
		}
		state.columns[ordinal] = column
		state.referencedColumns[ordinal] = refColumn
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, key := range order {
		state := states[key]
		state.fk.Columns = orderedColumns(state.columns)
		state.fk.ReferencedColumns = orderedColumns(state.referencedColumns)
		state.table.ForeignKeys = append(state.table.ForeignKeys, state.fk)
	}
	return nil
}

func postgresqlChecks(ctx context.Context, tx *sql.Tx, _ dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, postgresChecksSQL)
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

func postgresqlIndexes(ctx context.Context, tx *sql.Tx, _ dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, postgresIndexesSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	type indexState struct {
		table *dbevidence.TableEvidence
		index dbevidence.Index
	}
	states := map[string]*indexState{}
	order := []string{}
	for rows.Next() {
		var namespace, tableName, name, method, predicate string
		var column, expression sql.NullString
		var unique, primary, included, descending, nullsNotDistinct, valid, ready, live bool
		var nullsFirst sql.NullBool
		var position int
		if err := rows.Scan(&namespace, &tableName, &name, &unique, &primary, &method, &position, &column, &expression, &included, &predicate, &descending, &nullsNotDistinct, &nullsFirst, &valid, &ready, &live); err != nil {
			return err
		}
		table := tables[tableKey(namespace, tableName)]
		if table == nil {
			continue
		}
		if !valid || !ready || !live {
			return &unsupportedCatalogFeature{feature: "index_state", objectName: dbevidence.CatalogObjectName{Namespace: namespace, Table: tableName, Member: name}}
		}
		stateKey := tableKey(namespace, tableName) + "\x00" + name
		state := states[stateKey]
		if state == nil {
			// PostgreSQL also sets indnullsnotdistinct on a non-unique index
			// created with NULLS NOT DISTINCT, where the mode has no effect.
			state = &indexState{table: table, index: dbevidence.Index{Name: name, Unique: unique, NullsNotDistinct: unique && nullsNotDistinct, Primary: primary, Method: method, Predicate: predicate, Elements: []dbevidence.IndexElement{}}}
			states[stateKey] = state
			order = append(order, stateKey)
		}
		element := dbevidence.IndexElement{Position: position, Included: included, Descending: descending}
		// The default is NULLS LAST for ASC and NULLS FIRST for DESC.
		if !included && nullsFirst.Valid && nullsFirst.Bool != descending {
			element.NullsFirst = &nullsFirst.Bool
		}
		if column.Valid {
			columnCopy := column.String
			element.Column = &columnCopy
		} else if expression.Valid {
			expressionCopy := expression.String
			element.Expression = &expressionCopy
		} else {
			return fmt.Errorf("index %s element %d has neither column nor expression", name, position)
		}
		state.index.Elements = append(state.index.Elements, element)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, key := range order {
		state := states[key]
		state.table.Indexes = append(state.table.Indexes, state.index)
	}
	return nil
}

func postgresqlPartitionParents(ctx context.Context, tx *sql.Tx, _ dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, postgresPartitionParentsSQL)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var namespace, tableName, method, expression string
		if err := rows.Scan(&namespace, &tableName, &method, &expression); err != nil {
			return err
		}
		if table := tables[tableKey(namespace, tableName)]; table != nil {
			table.Partition = &dbevidence.Partition{Partitioned: true, Method: method, Expression: expression, ChildObjects: []string{}}
		}
	}
	return rows.Err()
}

func postgresqlPartitionChildren(ctx context.Context, tx *sql.Tx, source dbevidence.SourceConfig, tables map[string]*dbevidence.TableEvidence) error {
	rows, err := queryRows(ctx, tx, postgresPartitionChildrenSQL)
	if err != nil {
		return &catalogStageFailure{kind: "execute", err: err}
	}
	defer rows.Close()
	for rows.Next() {
		var namespace, tableName, parentNamespace, parentTable string
		var bound sql.NullString
		if err := rows.Scan(&namespace, &tableName, &parentNamespace, &parentTable, &bound); err != nil {
			return &catalogStageFailure{kind: "decode", err: err}
		}
		child := tables[tableKey(namespace, tableName)]
		parent := tables[tableKey(parentNamespace, parentTable)]
		if child == nil && parent == nil {
			continue
		}
		if !bound.Valid {
			return &catalogStageFailure{kind: "validate", err: fmt.Errorf("partition has no catalog bound")}
		}
		childRef, err := dbevidence.CanonicalObjectRef(source.SourceID, namespace, tableName)
		if err != nil {
			return &catalogStageFailure{kind: "identity", err: err}
		}
		parentRef, err := dbevidence.CanonicalObjectRef(source.SourceID, parentNamespace, parentTable)
		if err != nil {
			return &catalogStageFailure{kind: "identity", err: err}
		}
		attachPartitionParent(child, parentRef, bound.String)
		appendPartitionChild(parent, childRef)
	}
	if err := rows.Err(); err != nil {
		return &catalogStageFailure{kind: "iterate", err: err}
	}
	return nil
}

// attachPartitionParent records the parent partition this table belongs to while keeping the fact, possibly already
// established, that "this table is itself a partition parent".
//
// In multi-level partitioning an intermediate table is both a partition and a parent, and the partition-parent phase has already written
// Partitioned/Method/Expression for it. This place used to overwrite the whole as {Partitioned:false}, so
// the intermediate table was recorded as unpartitioned and lost its partition method, and ChildObjects survived or not by the lexical order
// of child table names: one schema could hash into two different canonical evidences, directly breaking
// the determinism promise of the evidence (review correction).
func attachPartitionParent(table *dbevidence.TableEvidence, parentRef, bound string) {
	if table == nil {
		return
	}
	if table.Partition == nil {
		table.Partition = &dbevidence.Partition{ChildObjects: []string{}}
	}
	table.Partition.ParentObject = parentRef
	table.Partition.Bound = bound
}

// appendPartitionChild registers a child partition with its parent; the parent may not yet have been hit by the partition-parent phase,
// in which case it is established as a partition parent with the method left empty for that phase to fill.
func appendPartitionChild(table *dbevidence.TableEvidence, childRef string) {
	if table == nil {
		return
	}
	if table.Partition == nil {
		table.Partition = &dbevidence.Partition{Partitioned: true, ChildObjects: []string{}}
	}
	table.Partition.Partitioned = true
	table.Partition.ChildObjects = append(table.Partition.ChildObjects, childRef)
}
