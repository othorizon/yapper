# Projects, not a team pool, decide who sees what

Team memory used to be one pool: every dictation went to a shared team bank unless the speaker turned off "share to team" or the app was on a per-person blacklist, and an AI pass guessed what was work. We replaced that with projects. Every dictation and item lives in one project (public, invite-only or private) or in Unassigned, which no other member can see. Memory banks, daily reports and overviews all belong to a project and are switched on per project. Who can read something now follows from where its owner put it, not from a filter's guess or a setting buried in preferences, so there is no team bank, no "don't include in memory" switch and no app blacklist. Binding an app to Unassigned does the blacklist's job.

## Considered options

- **Keep the team pool and add projects as tags.** Rejected: two overlapping access models, and a dictation could leak to the whole team through a filter miss.
- **Make Unassigned team-visible by default.** Rejected: old and unconfigured captures would go to everyone without the speaker ever choosing that.

## Consequences

- "Private" means private from other members. The admin console sees all data; members are told this when they sign in.
- The light work/non-work filter still runs on dictations that go into a project. It protects people from their own mistakes; it does not set the boundary.
- Hindsight has one bank per project (`project_{id}`), so deleting a project or moving a dictation out of one is a bank-level clean-up, not a tag filter.
- We shipped this as a clean break (1.5.0): the test server was wiped and no team-pool data was migrated, because nothing was in production yet.
