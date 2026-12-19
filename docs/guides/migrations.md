# Which side of the migration goes first?

A warehouse is adding delivery lanes. Parcels 41 and 44 are waiting
for pickup. A shipped parcel and a held parcel should stay off the list.
The migration adds a nullable column, fills it and renames one state.

```sql
ALTER TABLE parcels ADD COLUMN lane TEXT;
UPDATE parcels SET
    lane = CASE WHEN express = 1 THEN 'rush' ELSE 'regular' END,
    state = CASE WHEN state = 'waiting' THEN 'queued' ELSE state END;
```

The old worker selects `id, state` and lists parcels marked `waiting`.
The proposed worker selects `id, state, lane` and lists parcels marked
`queued`. Predict the IDs each worker will show if the database changes
first. What happens if the worker changes first?

## Test the recommendation

From the Tessera checkout, use Go, Git and Node 22. The driver creates
two commits in a temporary repository. It calls `tessera_preflight` and
`tessera_repair`, then runs the SQL itself. The SQLite exercise uses
Node's experimental SQLite module and an in-memory database.

```sh
make build
node --experimental-sqlite scripts/migration-demo.mjs
```

For the PostgreSQL exercise, put `initdb`, `pg_ctl` and `psql` from the
same installation on your path. Run as a regular user on macOS or Linux.
The script creates a temporary cluster with a private Unix socket and
TCP disabled. It ignores your database connection settings and stops
the cluster after the exercise.

```sh
node scripts/migration-demo.mjs --postgres
```

Both modes support `--json` for a compact report and `--keep` to retain
the Git example for inspection. The database is temporary in either case.

## Separate query success from a correct answer

The **bridge** reader selects the same three columns as the final reader
and recognizes both state names. The exercise separates the two migration
statements so you can see where a rolling release can pause.

| Database | Original worker | Bridge worker | Final worker |
| --- | --- | --- | --- |
| Original schema | 41, 44 | Missing column | Missing column |
| Column added, values unchanged | 41, 44 | 41, 44 | Empty |
| Rows rewritten | Empty | 41, 44 | 41, 44 |

The original worker's query succeeds after the rewrite. Its filter quietly
drops both parcels. The final worker can run immediately after the column
is added, yet returns an empty list until the values change. A control
query selecting just `id` still returns all four IDs in every phase.

After the rewrite, the exercise checks the actual stored values too.
Parcel 41 is `queued, rush` and 44 is `queued, regular`. Parcels 42 and
43 retain their respective `shipped` and `held` states.

### Try the old writer

The original application also omits the list of column names.

```sql
INSERT INTO parcels VALUES (45, 'waiting', 0);
```

This works before the migration. With a fourth nullable column at the end,
the example produces two different results.

| Engine exercised | Three positional values | Three named columns |
| --- | --- | --- |
| SQLite | Rejected | Accepted, `lane` is null |
| PostgreSQL 17 | Accepted, `lane` is null | Accepted, `lane` is null |

This is why `SQL_POSITIONAL_INSERT` is a request to test the actual
database. The column order, defaults and constraints matter.

### Let one writer run late

After the backfill, an old writer names its columns explicitly.

```sql
INSERT INTO parcels (id, state, express) VALUES (46, 'waiting', 0);
```

The insert succeeds on both engines. The bridge lists 41, 44 and 46.
The final reader misses 46. The driver updates remaining `waiting` rows
with no lane and verifies that the final reader lists all three.

A one-time update is insufficient while old writers can create more
rows. For this application, use the following sequence.

1. Name the insert columns and verify this code works on the old schema.
2. Add the nullable column. Keep the old state values.
3. Deploy readers that recognize both state names and tolerate a missing
   lane value. Confirm that old readers have drained.
4. Switch writers, backfill existing rows and reconcile late writes.
   Check the IDs and lanes before removing support for the old state.
5. Keep the bridge available for rollback. Returning directly to the
   original reader after the rewrite hides queued work.

This exercise checks visibility and stored values. It does not simulate
concurrent workers, locking, long transactions or message redelivery.
A worker that must dispatch a parcel also needs a rule for a null lane.

## Follow the evidence in MCP

In the temporary Git example, review `HEAD^` to `HEAD`. The default gate
passes with `needs_review`. The three advisories point at different risks.

| Rule | Evidence to inspect | Test |
| --- | --- | --- |
| `SQL_NEW_COLUMN_USE` | Candidate `readers/queue.sql:1` | Run it before the column exists. |
| `SQL_BACKFILL_REWRITE` | Baseline `readers/queue.sql:1` | Filter the rows again after the state rewrite. |
| `SQL_POSITIONAL_INSERT` | Baseline `readers/create.sql:1` | Check the old insert and every resulting column. |

Use these arguments with `tessera_preflight` on the example. The first
location matches one finding. The second matches two. The control matches
none. Verify the control by running its query even if its source location
is unresolved.

```json
{
  "locations": [
    {"file": "migrations/lanes.sql", "line": 4},
    {"file": "migrations/lanes.sql", "line": 1},
    {"file": "readers/queue.sql", "line": 2}
  ]
}
```

`tessera_repair` returns `rollout: "staged"`. It cannot infer the correct
business state names or tell you when a deployment has drained. Use the
[SQL evidence limits](../reference/analysis-limits.md#sql-migrations-queries) for the
limits of the source analysis.

## Check a public change

For a real source comparison, the public replay includes
[Libredesk's display name change](https://github.com/abhinavxd/libredesk/commit/d42923ddf95afc32e9f190363754e6f59c468433).
The check follows `schema.sql:829` to five references in
`internal/ai/queries.sql` and verifies that the ID-only query on line
112 stays out of the finding.

```sh
node scripts/check-agent-projects.mjs --sql
```

This command also runs the standard public checks. It fetches pinned Git
objects unless you supply [local copies](../contributing.md). It reads
source without running third-party application code or SQL. The parcel
exercise is a separate, synthetic database test.
