# Submission storage and delivery recovery

`ClientOptions.SubmissionDatabasePath` enables SQLite storage for send, queue,
deletion and retirement records. Cooperating clients must select the same
database and predecessor paths. Clients without this option continue using the
schema-3 JSON ledger at `SubmissionLedgerPath`.

SQLite uses WAL mode and full synchronization. Ordinary transactions load the
requested attempt or thread through an index. Network requests run outside
database transactions. Applications acknowledge or retire accepted receipts;
unresolved attempts are never removed by age. `ExportSubmissionAttempts` returns
a consistent schema-3 snapshot of one thread, independently of the backend.

Clients serialize first-connection WAL setup and schema initialization through a
private `<database>.lock` file. The context-aware lock is released before
predecessor-ledger migration locks, ordinary transactions or native requests.
Open connections do not reacquire it for normal operations.

## Delivery boundaries

A send reserves its exact text digest, action context and options before
dispatch. It claims the prepared attempt immediately before requesting a
WebSocket writer. Durable admission can consume the remaining deadline, so the
client checks cancellation again after that transaction.

Cancellation there, or failure to acquire the writer, proves that the operation
handed no message bytes to the writer. The client restores `prepared` before
reporting `MessageNotSentError`. SQLite admission claims prevent an older
operation from resetting a newer claim. Failed restoration leaves the outcome
uncertain.

Once writing begins, transport failure can leave delivery uncertain. The client
checks native history for the original identity and retains the attempt when
acceptance is not visible. Native client IDs provide correlation, not duplicate
suppression. Missing history cannot authorize another native submission.

`ConditionalSteer` uses this same store and write admission with the expected
turn and trusted directory bound into its action identity. It only steers that
turn and never activates idle work. Its known-unsent attempt stays prepared;
the owning operation records the original identity and terminal disposition
durably before calling `DiscardPreparedConditionalSteer`. A crash between those
steps is recovered by repeating that exact discard, never by dispatching the
terminal notice again. Submitting and accepted attempts cannot be discarded.
See [exact-turn notices](reference.md#notices-for-an-exact-active-turn).

`MessageNotSentError.Retryable` identifies transient connection or admission
failures. Protocol refusals remain unsent but need a corrected request. HTTP
responses expose `retryable` beside `code` and `notSent`. Browser retries reuse
the saved identity, back off from 250 ms to five seconds, and wait while the page
is hidden or unavailable. Uncertain attempts retain their receipt and status
check. Retries leave current drafts alone.

`DeliveryObserver` receives stage durations, identities and failure flags without
input text or turn options. Observers must return promptly and must not call the
client recursively. `TestCancellationDuringDurableAdmissionRemainsRetryable`
tests cancellation after the durable claim. `BenchmarkSubmissionStoreLookup`
compares the backends using synthetic retained receipts.

## Bounded history discovery

`FindMessageIdentity` checks a client ID and canonical text against all native
item pages without constructing display transcripts. It returns only the native
turn/item identity and never imports a submission receipt or infers original
options. Applications can compare this evidence across provider-fork ancestors
while retaining their own receipt ownership rules. Incomplete or conflicting
history returns an error, never proof of absence. This read does not grant
execution admission or protect against unmanaged concurrent native writers.

`FindMessageIdentityResumable` provides the same read-only result for local
persisted rollouts. It builds a disposable index of native user-message IDs and
text digests, shared across different submission IDs on the same thread. Each
lookup revalidates native metadata, connection generation and the rollout file,
then refreshes native pages through the previously verified head. Canceled
backfills retain validated pages; partial reads never establish absence. Source
replacement, truncation or changed lineage invalidates the index. No options or
receipts are imported, and duplicate identities or changed text remain errors.
This avoids rescanning an entire provider lineage for every new message.

`AdvanceMessageIdentityIndex` warms that same in-memory index on an already
ready client with a local persisted rollout. Each call uses the caller's
context and commits at most one validated native item page under the thread's
queue lock. A successful incomplete call has made progress. A successful
complete call means the hint is warm. After the same client reconnects, a
call under the current ready connection starts at the first page if the
rollout identity and saved prefix still validate. A changed rollout, a stale
read scope or cancellation returns an error. The caller supplies only the
trusted thread identity. Completion leaves absence, receipts and send
admission to the usual exact lookup and send checks, including a fresh
native head.

`SendAttemptedWithOptionsResumable` is an opt-in alternative to
`SendAttemptedWithOptions` for callers whose context cannot cover a mature
thread's full history. An incomplete call returns an error, including the
original cancellation or transport cause. The next explicit call on the same
client and exact thread/message/text/action/options continues after completed,
validated pages. The method never captures, queues, resumes or sends input.

`SendAttemptedWithOptionsIndexed` adds an opt-in for callers checking successive
messages on one thread. It requires a nonempty client message ID. The same
locked walk collects native message identities while checking the exact attempt.
A completed negative can retain that index for the next lookup. A later miss
still requires a current source and a fresh head check through the previous
anchor. An indexed hit uses the original exact receipt proof. An input
discovered during the head check is matched against the original text and its
older neighbor, including across page boundaries. The durable attempt and queue
checks still run before and after the proof.

Hints retain cursors, validation identities, text digests and receipt-matching
state. The client keeps up to 256 hints in total, including at most one shared
index and one indexed exact checkpoint per thread, and expires idle hints after
30 minutes. An interrupted refresh of the shared index stays shared until it
finds an exact match. An exact checkpoint keeps its thread, message ID, text,
action and options. A new client or eviction restarts discovery. Rollout identity, connection generation, file replacement or
truncation, and the saved prefix-tail check validate continuation. A materialized
local rollout is required. The client keeps this state in memory and performs
discovery only when a caller requests it.

A negative requires the complete history and a fresh head catch-up through the
saved anchor. Reusing a completed negative still checks source identity, appended
items and the durable ledger. A queue-only identity requires ordinary send
reconciliation and returns an unknown-outcome error rather than absence.
Prepared, submitting and accepted sends retain the existing attempt semantics.
An exact history match imports its accepted receipt through the same atomic
store path as the original method, including adjacent-item steer classification.
These methods provide no execution admission or protection against unmanaged
concurrent native writers. Callers retain their existing capture, permission,
preparation and send ordering after a complete negative.

## Upgrade from schema-3 JSON

Exclude predecessor writers through the application's package transition before
starting new clients. Native conversation processes can continue running.

The first database access locks both configured JSON paths. It validates and
imports the primary ledger, or its legacy fallback when the primary is absent,
and preserves private, checksum-named backups beside the persistent database. Send states,
options, queue attempts, deletion intents and retirement markers survive import.

The import transaction records its phase with the imported data. Initialization
then publishes schema-4 SQLite fences at the JSON paths. Older clients refuse
those files. The database becomes ready after all fences exist. Retrying resumes
an interrupted publication, including after a volatile predecessor disappears
across reboot. A missing imported source requires its checksummed persistent
backup. Changed predecessor contents or database identities stop recovery
without replacing records. If a backup remains before the import journal commits
and all predecessors are absent, initialization refuses an empty import. Restore
the authoritative predecessor under writer exclusion before retrying; checksum
names alone cannot select an unreferenced snapshot. Once ready, the database is
authoritative. Under the predecessor locks, initialization validates present
fences and restores absent
ones without reimporting records. Unexpected present files still stop recovery.

The database schema is version 1. Keep the database, WAL, shared-memory files,
backups and fences in private application state. Preserve the database and WAL
together for an offline copy; use SQLite backup facilities for an online copy.

After migration, recover forward with a compatible package. Restoring an older
JSON backup discards newer receipts and can permit duplicate delivery.
Applications must enforce this boundary in their package transition policy.
