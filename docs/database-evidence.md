# Database Evidence Layer v1

The current release provides a redacted access preflight and an
environment Credential Provider adapter. `database source add` can derive the environment reference from
`source_id`, and `database source access` checks in-process whether that
environment variable is set and non-empty without printing, saving, validating
its DSN format, or connecting (`status=ready` means non-empty, not format-valid;
the driver validates format on explicit `source inspect`, `snapshot`, or
`verify`).
No credential value is saved; Vault, Kubernetes, and cloud secret providers
remain future adapters. The public derived-view boundary is in
[`aoci-system-cognition-runtime-v1.txt`](../spec/public/aoci-system-cognition-runtime-v1.txt).

The Database Evidence Layer provides explicit, read-only evidence for
PostgreSQL, MySQL, the constrained openGauss and SQLite profiles, and MongoDB
collections described below. For SQL sources it answers which base tables,
columns, keys, constraints, indexes, and partition facts are visible now; for
MongoDB sources it records logical collections, time-series collections, views,
validators, options, and indexes using `database-collection-evidence/v1`. In
both cases it computes deterministic fingerprints and reports how current facts
differ from an explicitly accepted evidence Baseline.

It does not author Database Cognition. Tags and F/R/A/S remain entirely
model-authored after the model reads the evidence. The Evidence Layer does not create
`aoci.database.txt`, change Root or Meta, or claim Database Cognition alignment.

The executable format authority is `internal/dbevidence`; the public contract
is [Database Evidence v1](../spec/public/aoci-database-evidence-v1.txt). The
[MongoDB collection profile](mongodb-collection-evidence-profile.md) documents
the catalog-only collection rules, canonical Extended JSON encoding, and
acceptance boundary.

## Source configuration and credentials

Add a logical source declaration to team configuration:

```bash
aoci database source add \
  --source-id primary \
  --engine postgresql \
  --database-name app \
  --namespace public \
  --credential-env AOCI_DB_PRIMARY_DSN
```

For MySQL, `--namespace` must equal `--database-name` in v1. `--namespace`
defaults to `public` for PostgreSQL and openGauss and to the configured
database for MySQL.

MongoDB uses the explicit server declaration with one database and a matching
namespace:

```bash
aoci database source add --source-id app --engine mongodb --database-name app --credential-env AOCI_DB_APP_URI
```

Its namespace defaults to the configured database and must equal it. Namespace
filters select that database, and `--include-table` / `--exclude-table` patterns
filter logical collection and view names before `listIndexes` and two-pass
comparison. The connection URI (`mongodb://` or `mongodb+srv://`) lives only in
the named environment variable; TLS-disabling options (`tlsInsecure`,
`sslInsecure`, `tlsAllowInvalidCertificates`, `tlsAllowInvalidHostnames`) and
non-MongoDB services (DocumentDB, Cosmos DB, FerretDB) are rejected. Use a
custom catalog-only MongoDB role with `listCollections` and `listIndexes`
privileges on the selected database rather than the built-in `read` role.
Enabled MongoDB sources participate in `source access`, `source inspect`,
`snapshot`, `verify`, `baseline accept`, `evidence bundle`, governance, and
Database Cognition using `database-collection-evidence/v1`. Every host sharing
a MongoDB source or its Collection Evidence needs a MongoDB-capable binary,
since older releases fail closed on the engine and format version.

SQLite sources use a single explicit
file path, without a database name or credential environment variable:

```bash
aoci database source add --source-id local --engine sqlite --path data/app.db
```

Relative paths are anchored to the repository root; absolute paths name one
specific file. The declaration defaults to the `main` namespace. Saving,
listing, and `source access` do not open it; access reports the `file` provider
and declared path, not proof that the file is readable. Inspect, snapshot, and
verify explicitly open that file without credentials or directory discovery.
Enabled SQLite sources now require Evidence in governance, Database Cognition
Bootstrap, policy-bound auto eligibility, and Database Entry removal, and
`onboard next --collect-database` can collect and accept their Evidence. As
for every collectable engine, that requirement starts at the declaration:
until the snapshot is accepted, `verify` reports `evidence_required` and
Maintain stops with the snapshot and accept commands, even while the
Database Volume does not exist yet.

The include/exclude flags accept Go-style glob patterns over the entire
identifier and may be repeated. A slash is an identifier character, not a path
separator:

```bash
--include-namespace 'tenant_*' --exclude-table '*_archive'
```

`source_id` is a stable project-local logical name, not a host, IP, username,
or credential. For server sources, the team file stores only `credential_env`
as a credential reference. Put the connection string in that environment
variable:

```bash
export AOCI_DB_PRIMARY_DSN='<user-owned connection string>'
```

### Connection string formats

Each server engine passes the environment value directly to its Go driver. Use
placeholders below as templates and supply real read-only account values only in
the external process environment:

- PostgreSQL (`pgx`): `postgres://<user>:<password>@<host>:<port>/<database>`
- MySQL (`go-sql-driver/mysql`, not a `mysql://` URL): `<user>:<password>@tcp(<host>:<port>)/<database>`
- openGauss (`openGauss-connector-go-pq` strict parser): `opengauss://<user>:<password>@<host>:<port>/<database>?sslmode=verify-full`
- MongoDB (`go.mongodb.org/mongo-driver/v2`): `mongodb://<user>:<password>@<host>:<port>/<database>?authSource=<authdb>`

For openGauss, `host`, `port`, `database`, `user`, `password`, and `sslmode`
must all be explicit (`opengauss://`, `postgres://`, and `postgresql://`
schemes are accepted). Any TCP connection outside a numeric loopback address
must use `sslmode=verify-full` (with an optional absolute path in
`sslrootcert`); `sslmode=disable` is accepted only for numeric loopback
addresses or Unix domain sockets.

`aoci database source access` checks only whether the configured environment
variable is set and non-empty inside the process; it never prints, saves, or
opens a connection with the value, and it does not parse or validate DSN
syntax. A `status=ready` result therefore does not guarantee that the format is
valid—format and connectivity are validated only when an explicit
`source inspect`, `snapshot`, or `verify` runs the engine driver.

The environment value is passed directly to the selected driver and is never
placed in configuration, Evidence, Snapshot, Baseline, Ledger, Research
Manifest, or returned diagnostics. Connection failures expose a stable error
code and source_id while suppressing driver endpoint details.

Database source declarations are team-owned. `config.local.json` cannot replace
them. A source must be enabled, and database network access happens only for an
explicit `source inspect`, `snapshot`, or `verify` command. With no source
configuration, existing AOCI commands do not open a database connection or
create database assets.

## User flow

```bash
# No network: show non-secret declarations.
aoci database source list --json

# Explicit network: test connection, read-only transaction, and visibility.
aoci database source inspect --source primary --json

# Explicit network: write reproducible runtime Evidence and Snapshot.
aoci database snapshot --source primary --json

# No network: compare the saved Snapshot with the evidence Baseline.
aoci database inventory --source primary --json

# Explicit network: collect fresh Evidence and report drift. Never accepts it.
aoci database verify --source primary --json

# Explicit formal action: bind and accept one exact saved Snapshot. The
# snapshot command prints this line with its digest filled in.
aoci database baseline accept --source primary \
  --snapshot-sha <source_snapshot_sha256> --json

# No network: export one model-facing table bundle to stdout.
aoci database evidence bundle --source primary \
  --object database://primary/public/users --json
```

Human output is compact. JSON outputs include source identity, visible table
count or drift counts, Snapshot SHA, stable error code when applicable, and
`business_data_read: false`.

When accepted Evidence is ready for a Database Volume in `auto` mode, the
next no-argument `aoci_maintain` creates the Volume itself, so the Guide and
the status page point at that call. In other modes the Guide binds
`commands.database_bootstrap` to the current executable and repository, and
the status page uses that command for bootstrap. Either way the status page
suggests snapshots for sources whose Evidence is missing or invalid.

### After code changes affect database schema

AOCI Maintain, Apply, Verify, and Check run offline: they compare only the
saved Snapshot against the accepted Evidence Baseline and never reconnect to a
database automatically. When a repository has an enabled collectable database
source and code changes may have altered the live schema (entities, migrations,
DDL scripts, or ORM AutoMigrate), run `aoci database verify --source <id>`
before treating task closing as finished to inspect the database read-only
(without advancing Baseline; credentials supplied by the host for the command):

```bash
aoci database verify --source <id>
```

If `verify` reports schema drift (exits `1` with non-zero `new`, `changed`, or
`removed` counts—a normal drift signal rather than a tool failure), capture and
accept the fresh snapshot, then run no-argument `aoci_maintain` to update
Database Cognition:

```bash
aoci database snapshot --source <id>
aoci database baseline accept --source <id> --snapshot-sha <sha>
```

If `verify` exits `0` with no drift, task closing is complete. If `verify` cannot run
(for example because the credential environment variable is missing),
`terminal_proof` proves alignment only for code and previously accepted
database Evidence; stop, tell the user that the database part was not verified,
and do not report overall alignment.

## SQLite collector

The initial collector uses the pure Go ncruces driver and supports ordinary
rowid tables in the explicitly configured file's `main` namespace. It records
declared column types and SQLite affinities (an untyped column has an empty
`native_type` and `canonical_type=blob`), nullability, defaults, INTEGER
primary-key AUTOINCREMENT, ordered primary and foreign keys, unique constraints,
and basic column indexes including descending order. Primary and foreign keys
use stable synthetic names because SQLite's catalog PRAGMAs do not expose
their declared constraint names. Unique constraints use the backing index name.
Views and SQLite-owned tables are excluded.

In a column default, CRLF and LF inside a quoted string yield different
fingerprints. Changing only SQL or comment line endings leaves the fingerprint
unchanged. Older snapshots remain readable. If an older snapshot folded a
literal CRLF to LF, review the corrected snapshot before accepting its digest.

SQLite index names retain their catalog spelling, including leading and
trailing spaces. Existing snapshots keep their original fingerprints. After
upgrading, a fresh capture can report index drift where an earlier version
trimmed a name. Review the corrected snapshot before accepting its digest.
AOCI v0.2.0 rejects new snapshots with index names its canonicalizer would
trim or rewrite. Upgrade every host that reads that Evidence before writing
an affected snapshot.

Selected virtual tables (including FTS), generated columns, CHECK constraints,
DEFERRABLE clauses, ON CONFLICT clauses, STRICT or WITHOUT ROWID tables,
expression or partial indexes, explicit column COLLATE clauses, and non-BINARY
index collations fail closed with
`database_unsupported_catalog_feature`. They are not silently dropped from a
successful snapshot. Include/exclude rules can leave an unsupported table out
of the selection. Triggers and views are outside Table Evidence v1.

The connection uses `mode=ro`, `query_only`, and an authorizer that denies
business-table reads, writes, ATTACH, and extension loading. Catalog PRAGMAs
are direct statements, so user objects named `pragma_*` cannot substitute their
rows. One deferred read transaction pins the catalog snapshot, with the source
timeouts and cancellation. A missing, empty, or invalid file fails; collection
does not create a database. It does not change journal mode or use `immutable`.
WAL commits are included. As with SQLite's ordinary read-only WAL access, its
`-shm` coordination file may be created or updated; the database and WAL remain
read-only. This is not a promise of zero filesystem writes.

The Evidence JSON versions and object identity remain unchanged:
`database://<source_id>/main/<table>`. The existing `database` field in Evidence,
Snapshot, and Baseline binds the configured path exactly, without replacing a
relative path with a machine-specific absolute path. Changing it requires new
Evidence even when both files have identical schemas. Existing server Evidence
loads unchanged. Use 0.2.0-rc1 or later on all hosts for SQLite: 0.1.x
releases reject the SQLite configuration. An earlier decoder also rejects an
untyped SQLite column's empty native type. No automatic format migration runs.

## PostgreSQL collector

The PostgreSQL collector supports base and partitioned tables visible through
the configured schemas. It records:

- catalog spelling for quoted and unquoted identifiers;
- ordinal columns, `format_type` native types and information-schema type;
- nullability, default, catalog-owned serial sequence, identity, and
  generated-column facts;
- ordered primary, unique, and foreign keys plus update/delete actions;
- check definitions;
- ordered index expressions, uniqueness, method, included columns, and partial
  predicates;
- partition method/key, parent/bound, and sorted child object identities.

Queries use `information_schema` and the necessary `pg_catalog` functions and
tables. `information_schema`, `pg_catalog`, `pg_toast*`, and `pg_temp_*` are
always excluded as object namespaces.

If an index on a selected table is invalid, unready, or no longer live,
`database snapshot` and `database verify` stop with
`database_unsupported_catalog_feature`, leaving the saved snapshot and
accepted baseline in place. The human-readable `database verify` output
identifies the table and index. A concurrent index build can leave an invalid index when it fails.
A partitioned index stays invalid until all required partition indexes are
attached. Retry collection after the build or attachment finishes, or after
the failed index is repaired.

The collector sets transaction-local `search_path` (`pg_catalog`),
`TimeZone` (`UTC`), `DateStyle` (`ISO, MDY`), `IntervalStyle` (`postgres`),
`bytea_output` (`hex`), `extra_float_digits` (`1`),
`standard_conforming_strings` (`on`), `quote_all_identifiers` (`off`), and
`lc_monetary` (`C`) for the read-only transaction. Readers with different
settings then see the same qualified names, identifier quoting, and temporal,
binary, floating-point, string, and monetary literals in catalog expressions.

After upgrading, the first capture or `aoci database verify` may report a
one-time drift if an earlier snapshot used unqualified names (such as a
sequence in a `SERIAL` default) or rendered those literals or identifiers
differently under other reader settings. Run
`aoci database snapshot --source <id>` and review the result. If these
differences explain the drift, accept it once with
`aoci database baseline accept --source <id> --snapshot-sha <digest>`.

For PostgreSQL 15 and later, a unique index declared with `NULLS NOT DISTINCT`
records `nulls_not_distinct: true` in Evidence. This applies to standalone
unique indexes and the indexes that back unique constraints. Ordinary unique
indexes, non-unique indexes (where PostgreSQL accepts the clause but it has no
effect), and servers without this feature omit the field.

Older snapshots remain readable with their original digests. Recapturing can
report index drift if an older snapshot omitted this setting. Review the new
snapshot before accepting its digest. AOCI v0.2.0 rejects snapshots that
contain `nulls_not_distinct`. Upgrade all readers before saving affected
snapshots.

PostgreSQL index keys record `nulls_first: true` for `ASC NULLS FIRST` and
`nulls_first: false` for `DESC NULLS LAST`. The field is omitted for default
ordering, included columns, and unordered index methods.

Older snapshots remain readable with their original digests. Recapturing can
report index drift if an older snapshot omitted a NULL ordering override.
Review the new snapshot before accepting its digest. AOCI v0.2.0 rejects
snapshots that contain `nulls_first`. Upgrade all readers before saving
affected snapshots.

PostgreSQL preserves the internal bytes of column defaults, generated columns,
CHECK constraints, index predicates and expressions, partition keys, and
partition bounds as rendered by the catalog. CRLF and LF in a quoted value
yield different fingerprints.
Older snapshots remain readable. If a previous capture folded a literal CRLF
to LF, the first corrected capture can show drift. Review the new Snapshot
before accepting its digest. Use the corrected binary on all hosts that read
the source because an older binary rejects Evidence with newly preserved CRLF.

Partition links are checked when either table is selected. Evidence for the
selected table still names its parent or child when the other table is
outside the selection.

## MySQL collector

The MySQL collector supports MySQL 5.7.6 and later and records:

- the exact catalog spelling and `lower_case_table_names` value;
- ordinal columns, `COLUMN_TYPE`, normalized data type, nullability, default,
  `auto_increment`, and generated-column facts;
- ordered primary, unique, and foreign keys plus update/delete actions;
- check clauses;
- index uniqueness, order, column or expression, prefix length, descending
  direction, index method, and visibility;
- partition method/expression and ordered partition definitions.

The server version reported by `VERSION()` selects two of those queries;
everything else is shared by every supported release.
`information_schema.CHECK_CONSTRAINTS` exists from 8.0.16, so the check query
runs only there. An older server parses a `CHECK` clause and stores nothing,
so its empty check list is the exact fact, not a loss. `STATISTICS.EXPRESSION`
exists from 8.0.13 and `STATISTICS.IS_VISIBLE` from 8.0.0; an older server
runs a projection of the same shape that records `NULL` for the expression
and `YES` for visibility, which is all it can have. Canonical Table Evidence
therefore has one shape on every supported release. A server below 5.7.6, a
version that cannot be read as `major.minor.patch`, or MariaDB fails closed
with `unsupported_catalog_feature` (`catalog_query_facts_mysql_version` or
`catalog_query_facts_mysql_variant`) before any table query. MariaDB and other
forks are not supported.

`information_schema`, `mysql`, `performance_schema`, and `sys` are always
excluded as object namespaces. MySQL v1 intentionally treats one configured
database as the source namespace.

On MySQL 8.0.16 and later, a `NOT ENFORCED` check on a selected table stops
collection with `unsupported_catalog_feature` (`catalog_query_checks_mysql_check_not_enforced`).
Table Evidence v1 records the check expression and has no field for enforcement.
Excluding that table allows collection of the remaining tables.

A selected table with named subpartitions stops collection with
`unsupported_catalog_feature` (`catalog_query_partitions_mysql_subpartition`)
and reports the table name before producing any Evidence.

MySQL preserves `COLUMN_DEFAULT` verbatim and keeps the internal bytes of
generated column expressions (`GENERATION_EXPRESSION`), CHECK clauses
(`CHECK_CLAUSE`), index expressions (`STATISTICS.EXPRESSION`), partition
expressions (`PARTITION_EXPRESSION`), and partition descriptions
(`PARTITION_DESCRIPTION`) while trimming surrounding whitespace. CRLF and LF
inside those expressions yield different fingerprints. Older snapshots remain
readable. If a previous capture folded a literal CRLF to LF in one of those
expressions, the first capture after upgrading can report one-time drift;
review the new Snapshot before accepting its digest. An AOCI v0.2.0 binary
rejects newly saved Evidence with newly preserved CRLF in those fields, so
upgrade every host that reads the source before capturing it again.

## openGauss collector

The initial openGauss profile supports exactly openGauss 6.0.5 LTS in A/PG
compatibility mode. It uses the dedicated `opengauss` engine token and the
reviewed local patch over the official openGauss Go Connector v1.0.8 source;
`postgresql`, `mogdb`, and product-name aliases do not select this collector.

The collector supports ordinary, non-partitioned base tables visible through
the configured schemas. It records the v1 column, primary-key, unique,
foreign-key, check, and ordinary-index facts that the openGauss catalog can
represent without translation loss. It verifies the server identity, 6.0.5
profile, and A/PG compatibility mode before accepting PostgreSQL-style
identifier case semantics.

For the read-only catalog transaction in both A and PG compatibility modes, the
collector pins transaction-local `search_path` (`pg_catalog`), `TimeZone`
(`UTC`), `DateStyle` (`ISO, MDY`), `IntervalStyle` (`postgres`), `bytea_output`
(`hex`), `extra_float_digits` (`0`), `standard_conforming_strings` (`on`),
`quote_all_identifiers` (`off`), and `lc_monetary` (`C`). Readers with
different session settings then see the same qualified names, identifier
quoting, and catalog literals. After upgrading, the first capture or
`aoci database verify` may report a one-time drift if an earlier snapshot used
unqualified names or different session formatting. Run
`aoci database snapshot --source <id>`, review the result, and accept it once
with `aoci database baseline accept --source <id> --snapshot-sha <digest>`.

Column defaults, generated columns, CHECK constraints, and index predicates
retain the internal bytes of the catalog expression in both modes. CRLF and LF
in a quoted value yield different fingerprints. Existing snapshots remain
readable. A first corrected capture can report drift if a previous capture
folded a literal CRLF to LF. Review the new Snapshot before accepting it. An
older binary rejects Evidence with newly preserved CRLF, so use the corrected
binary on all hosts that read that source.

The openGauss collector uses its own fixed query inventory. It does not route
through the PostgreSQL collector or retry failed openGauss queries as
PostgreSQL. `PG_PARTITION` is used to detect catalog features outside the
initial profile. Partitioned or subpartitioned tables, local/global index
semantics, Dolphin/B/MySQL compatibility mode, MogDB/GaussDB aliases,
column-store, MOT, foreign or temporary tables, and views are not silently
reduced to ordinary table evidence. A selected visible table-like object that
requires one of those unsupported semantics fails closed with
`unsupported_catalog_feature` and does not advance Evidence or Baseline.
Routines and triggers are outside the v1 table-object domain; they are not
selected as table objects and never become or decorate canonical table facts.

`information_schema`, `pg_catalog`, `pg_toast*`, `pg_temp_*`, and openGauss
engine-owned administration, performance, snapshot, and service schemas are
always excluded. Include filters cannot re-admit a system schema.

The production opener uses the patched connector's deterministic strict parser.
It accepts only the reviewed connection parameters, requires host, port,
database, user, password, and `sslmode` in the externally supplied DSN, and
ignores ambient libpq-style environment, service, password-file, HOME, and
logger configuration. TCP outside a numeric loopback address accepts only
`sslmode=verify-full`, uses TLS 1.2 or later, and requires `sslrootcert` to be an
absolute path when supplied; `allow`, `prefer`, `require`, and `verify-ca` are
rejected instead of creating a downgrade or identity-verification gap.
`sslmode=disable` is limited to a Unix socket or numeric loopback address for an
explicit local/test boundary.

## Read-only and data boundary

Each operation uses a single connection and a repeatable-read transaction with
the driver's read-only transaction flag. Connect and whole-transaction timeouts
are explicit and context cancellation is propagated. Query text is centralized
and tested as a fixed inventory.

The product never issues a query against a user table. It never selects or
counts business rows, samples values, reads table size/statistics, or executes
INSERT, UPDATE, DELETE, TRUNCATE, ALTER, CREATE, DROP, or migrations. Integration
fixtures insert conspicuous business sentinels using the test administrator;
collector output is scanned to prove those values and runtime-generated reader
credentials are absent.

A database account should have the minimum catalog visibility needed for the
selected namespaces and read-only access. Driver, TLS, permission, connection,
and timeout errors are mapped to redacted codes. Raw driver text is not returned
or appended to Ledger.

## Evidence, fingerprints, and drift

Runtime Evidence is stored under `.aoci/database/evidence/` and is ignored by
Git. `source.json` contains non-secret source/audit facts. Each table file is
content addressed by `table_evidence_sha256`; `snapshot.json` lists the sorted
object identities and hashes and carries `source_snapshot_sha256`.

Table fingerprints exclude engine patch version, endpoint, host, IP, username,
credential, capture time, row facts, size, statistics, and comments. A source
fingerprint also records engine, database, namespace and case semantics, empty
versus non-empty state, sorted include/exclude selection rules, and the complete
sorted table identity/hash set.

`.aoci/database-baseline.json` is a separate formal evidence identity asset. It
does not modify or reuse `.aoci/baseline.json`. The implementation reuses AOCI's
existing repository write lock and atomic writer; it does not introduce another
CAS, Apply, Ledger, or Recovery state machine.

Drift reports:

- `unchanged`: current and accepted table hashes match;
- `new`: the current table has no accepted record;
- `changed`: hashes differ, with changed component names;
- `removed`: an accepted identity is absent now;
- `source_unavailable`: a fresh source cannot be read reliably;
- `evidence_invalid`: runtime Evidence is incomplete or non-canonical.

The report also carries `source_identity_changed` for engine, database,
namespace, evidence-version, or identifier-case semantics that differ from the
accepted source. It remains drift even when all surviving table hashes match.

Rename similarity is never inferred; a rename is `removed` plus `new` until a
model and maintainer decide what cognition work is appropriate.

## Evidence Bundle and Database Cognition authoring

The bundle contains the complete current Table Evidence and its SHA, optional
migration/code evidence references, and the old Database Entry if it exists.
It contains no proposed tag or F/R/A/S field and does not copy foreign keys into
a relationship candidate. Its terminal state is “evidence ready; waiting for
the model to author table-level FRAS.”

Database Cognition authoring uses the existing `aoci_maintain` and
`aoci_update_entry` tools to author and govern table cognition in an already
present Database Volume. A machine
candidate receipt binds the Database Cognition Volume preimage and each target
table Evidence SHA separately. The AI Agent submits `batch_id` and `candidate_id`
rather than copying both hashes into `source_sha256`. See
[`database-cognition-authoring.md`](database-cognition-authoring.md).

## Dependencies and platform evidence

The PostgreSQL driver is `github.com/jackc/pgx/v5` (MIT). The MySQL driver is
`github.com/go-sql-driver/mysql` (MPL-2.0). The openGauss driver is
`gitcode.com/opengauss/openGauss-connector-go-pq` (MIT), required at the
reviewed upstream v1.0.8 identity and replaced by the complete patched module
under `third_party/`. Its canonical patch, origin/sum/license/tree provenance,
and replay gate are versioned beside that module; AOCI uses only its
`opengauss` database/sql registration. The SQLite collector uses
`github.com/ncruces/go-sqlite3` (MIT), with its Go translation module (MIT-0;
SQLite remains public domain) and julianday (MIT). All four driver paths are pure Go in this build and
`CGO_ENABLED=0` remains supported. The dependency gate locks the direct modules
and keeps `internal/dbevidence` outside the AI orchestration closure.

Default tests cover offline canonicalization through 10,000 tables, randomized
catalog ordering, source validation, redaction, fixed catalog queries, atomic
runtime storage, explicit Baseline acceptance, drift, Bundle boundaries,
Locale parity, and CLI JSON.

## Real PostgreSQL, MySQL, and openGauss acceptance

Separate Linux CI jobs run the integration contract against disposable
PostgreSQL 18, MySQL 5.7 and 8.4, and openGauss 6.0.5 LTS instances. The
PostgreSQL job starts an isolated container after masking its
runtime-randomized administrator password; the MySQL job runs once per image,
`mysql:5.7` and `mysql:8.4`, each as an isolated test-only service instance,
and then drives the black-box `database` lifecycle suite against the same
image. The openGauss
job downloads the project's official 6.0.5 x86_64 Docker tar, verifies the
publisher-provided SHA-256 pinned in the workflow, and only then loads the
`opengauss:6.0.5` image. It does not use a floating registry tag or present the
tar checksum as a registry OCI digest. Test administrators prepare the fixture
and sentinel rows, while product collection uses a distinct runtime-randomized
read-only account. No source is persistent or connected to production.

The public openGauss support claim is release-gated on that named real-engine
test being present and passing with a reviewed canonical Golden. The workflow
checks the test name before execution, so a missing test cannot become a green
no-op through Go's `-run` filtering.

The PostgreSQL fixture covers multiple schemas, same-name tables across
schemas, quoted identifiers, composite keys and foreign keys, unique and check
constraints, JSONB, serial, identity and generated columns, ordinary,
composite, expression, included and partial indexes, partitions, system-schema
exclusion, partial visibility, catalog permission denial, failure cases, and a
connection terminated during collection. The MySQL fixture records the real
lower_case_table_names fact and covers quoted and reserved identifiers,
composite keys and foreign keys, unique and check constraints, JSON,
auto_increment and generated columns, ordinary, composite, prefix, descending
and invisible indexes, partitions, system-database exclusion, partial
visibility, failure cases, and a killed collection connection. On 5.7 the same
fixture omits the `INVISIBLE` clause, which that release cannot parse, and
expects what 5.7 stores: an empty check list, every index visible, and
ascending elements.

The openGauss fixture proves the exact 6.0.5 A/PG profile, quoted identifiers,
multiple schemas and same-name tables, ordinary v1 keys, constraints and
indexes, system-schema exclusion, partial visibility, redacted failure paths,
and interruption handling. The server is configured with an ephemeral CI CA
and loopback certificate, and the collector connects with `verify-full`; the
fixture also rejects wrong trust/identity material without TLS downgrade. It
also presents unsupported partition/catalog
features and requires fail-closed behavior without a partial Evidence or
Baseline advance. This test does not imply support for another openGauss
version, compatibility mode, edition-specific storage engine, MogDB, or
GaussDB.

All three jobs require byte-identical repeated collection, explicit Baseline
acceptance followed by unchanged verification, exactly one changed table after
test-admin DDL, a stable unrelated table fingerprint, new and removed states,
and failure paths that preserve the last valid Evidence and Baseline. The
reviewed canonical Goldens are
`internal/dbevidence/testdata/real/postgresql_accounts.json` with SHA-256
`d4a04d14f0cca18478e33a86c2988f862457ace07c3b6f865e888ddf4f362c04`
`internal/dbevidence/testdata/real/mysql_accounts.json` with SHA-256
`79f1de81b949fd5de0e3d8a53042cbfb28aeb014a8234ced266ab694453c346a`,
and `internal/dbevidence/testdata/real/mysql57_accounts.json` (the same fixture
on MySQL 5.7) with SHA-256
`c03595d75efad745d84aa9d6ba024977f3395fcdd0eef67d23f4c4c08fa0cba7`;
the openGauss A and PG fixtures are
`internal/dbevidence/testdata/real/opengauss_a_accounts.json` with SHA-256
`563e92b64b3144d03455026ca03b9aa0f7ecced003809da4b61d7d7ab148fca6`
and `internal/dbevidence/testdata/real/opengauss_pg_accounts.json` with SHA-256
`4a215f5154e9140ac36167a4aaba565746c84f46fdf47f1c97ceeedff8fda81f`.
These fixtures are derived acceptance evidence, not a duplicate
canonicalization authority. Native builds remain separate platform evidence;
cross-compilation does not claim live database coverage on Windows or macOS. A
native Windows job runs the offline canonical Evidence and Database CLI JSON
tests, while CI also builds Windows amd64 and Darwin amd64/arm64 CGO-free
binaries.
