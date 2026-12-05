# Team Cloud reset for 1.5.0

1.5.0 changes the Team Cloud schema without migrations: `0001_init.sql` and `0003_hindsight_memory.sql` were rewritten in place ([ADR 0001](../adr/0001-project-centric-memory.md), [hindsight-memory.md §10](../design/hindsight-memory.md)). A server that has run an older build must be wiped before 1.5.0 starts, or `schema_migrations` will skip the new definitions.

This is a one-off. It only applies because nothing was in production yet. **Nobody runs it without the founder's go-ahead for that server, given at the time.**

## What is lost

Every account, project, item, dictation record, report, auto-vocab term, MCP token and Hindsight memory on that server. Clients keep their local dictation history and show it as Unassigned; it is not uploaded again.

## Steps

1. Stop the Yapper server and the Hindsight sidecar so nothing writes during the wipe.
2. Back up the database, even though the data is test data: `pg_dump -Fc "$DATABASE_URL" > yapper-pre-1.5.0.dump`.
3. Drop both schemas the server and Hindsight use (they share one database):
   ```sql
   DROP SCHEMA IF EXISTS hindsight CASCADE;
   DROP SCHEMA public CASCADE;
   CREATE SCHEMA public;
   CREATE EXTENSION IF NOT EXISTS vector;
   ```
4. OSS: old objects under `users/{user_id}/` now belong to no account. Delete that prefix, or keep it until the founder decides; the new server never reads them.
5. Deploy the 1.5.0 server. On start it runs the rewritten migrations into the empty `public` schema.
6. Start Hindsight. It recreates its `hindsight` schema; project banks are created as projects turn on their features.
7. Sign in as the first admin, set the Bailian provider settings again, and invite members.
8. Check: `GET /healthz` is OK, the admin console lists no projects, and a test dictation in a new public project with the daily report on shows up in that project's report on the next 30-minute run.

Locally, `cd server && docker compose down -v && make up` does the same.
