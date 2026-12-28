# codex-web

`codex-web` is a Go and browser integration for Codex App Server. It provides a
protocol client, capability-checked HTTP handlers and framework-free browser
assets for applications that already decide which Codex threads a user may
access.

The repository was extracted from a larger development-workspace application.
Workspace lifecycle and development-session policy remain in `dev-workspace`.

## Go packages

`github.com/aither64/codex-web/codex` connects to one Codex App Server over a
Unix socket. The client covers thread history, messages, queued work, settings,
questions, approvals, interruption and event subscriptions. Its durable
submission ledger prevents an uncertain browser retry from sending the same
message twice. Use `codex.NewWithOptions` when the application needs custom
App Server client identity, developer instructions or durable storage.
`ClientOptions.SubmissionLedgerPath` lets the application place the ledger in
writable persistent state independently of a connect-only or ephemeral socket
directory. Leave it empty to retain the compatibility path beside the socket;
all cooperating processes must select the same path.

`SubmissionDatabasePath` selects indexed SQLite storage and uses those JSON
paths as import sources. See [submission storage and delivery recovery](submission-storage.md)
for the delivery boundary, migration journal and recovery procedure.

`LegacySubmissionLedgerPath` optionally imports an existing ledger when the
selected persistent path is absent. Import holds both ledger locks, validates
the complete old state, and writes it atomically at the new path. The old file
remains. The application must exclude old writers and prevent rollback to a
client that uses the old path; the library cannot coordinate package selection.

`HasActiveGoal` reads persisted goal state without loading the thread. A native
server with goals explicitly disabled reports no active goal; transport errors,
unknown states and mismatched thread IDs remain errors. `ActivateThread` and
`ActivateThreadWithSettings` load the exact retained thread with its policy and
optional model/effort while preserving its persisted working directory and
environment. Loading may start native queued work or an active goal. The
application owns the execution hold and must allow this only after user action.
Use cold history/queue reads while held and withhold event subscriptions and
settings updates, which can otherwise resume a thread.

### First queued assignment

A new member can still be loaded when the application needs to queue its
first assignment. An idle shutdown can leave a settings update waiting on
a thread that has already stopped. For an explicit first assignment, verify
the recipient and exclude concurrent input, queue and goal changes through
the following calls on the same connected client. Stop on any error.

1. Call `PrepareSendWithOptions` with `steered=false`.
2. Call `PinUnstartedThreadForQueue` with the same thread, text, client
   message ID, action and options.
3. Call `QueueWithPolicy` with that thread, text, ID and `options.ThreadPolicy`.
   A loaded thread can start the assignment immediately.

The pin skips a member observed unloaded. If an idle member unloads after
the check, resume can load it again before enqueueing. This is safe only
because the client first verifies that the member has no saved work and
the application holds exclusive admission. A nil error can also mean the
member was ineligible for pinning. Keep the ordinary queue policy and
receipt checks in either case.

### Optional native goals

`GetGoal` passively returns a persisted native goal or nil. Unlike the legacy
boolean `HasActiveGoal`, it reports `ErrGoalsDisabled` separately from an absent
goal. `SetGoal` and `ClearGoal` require trusted `GoalOriginUser` or
`GoalOriginAutomatic`; browser input must never choose that provenance. They
have no operation receipt or caller-visible CAS. A lost or invalid mutation
response reports `ErrGoalOutcomeUnknown`: read current state and reconcile
explicitly, without replaying the write.

`GoalSetParams` updates objective, status and budget independently. Its
`GoalBudgetUpdate{Present: false}` preserves the current allowance;
`{Present: true, Value: nil}` requests the native configured maximum or unlimited
when no maximum exists; a positive value sets the allowance within native
configuration. Existing-goal edits preserve counters and creation time, even
when a complete goal becomes active again. An exhausted goal can remain
`budgetLimited` when resumed. Objective text is trimmed and limited to 4,000
Unicode scalar values. Time usage is telemetry, not a deadline; native token
limits request cooperative wrap-up rather than immediate tool cancellation.
Usage includes native descendants. It excludes threads created independently by
an application.

The native runtime owns continuation. A passive read or browser reconnect must
not resume a thread or replay goal setters. `DecodeGoalNotification` validates
updated/cleared payloads; ordinary thread subscriptions already invalidate on
those notifications, so applications can add `client.goal({signal})` to their
existing single-flight conversation refresh. `client.mutateGoal(change, {signal})`
performs one request. Aborting a request does not prove a mutation was cancelled.

The neutral `backend.Operations.GoalRead` and `GoalWrite` groups and
`conversation.Capabilities.GoalRead` / `GoalWrite` grants are optional and
independent. Nil providers remain unsupported. `GET /goal` returns
`{threadId, goal}` with an explicit null when absent. `POST /goal` accepts
`{action, expectedGoal, objective?, tokenBudget?}`, where action is `edit`,
`pause`, `resume` or `clear`. Fields are exact and unique; routing, provenance,
operation IDs and synthetic revision fields are not accepted. The expected goal
is a semantic draft conflict check over thread, creation time, objective, status
and allowance, not native CAS. Accounting progress does not invalidate a draft.
Manual objective/budget edits require an idle native turn. Errors distinguish
`goal_conflict`, `goal_busy`, `goal_disabled`, `goal_unsupported`,
`goal_unavailable` and `goal_outcome_unknown`; refresh through authorized reads.
To create a goal, send `{action:"create", expectedGoal:null,
expectedThreadId, objective, tokenBudget?}` with an explicit null and the native
thread ID from the last successful read. The thread ID is only a comparison
guard against the independently resolved target, never a routing selector; other
actions reject that field. Creation requires a fresh successful absent-goal read
and a known idle turn. Any existing goal, including a complete one, conflicts.
The adapter sends one user-origin active Set with the requested objective and
only an explicitly supplied budget; omitting it uses the native configured
default. Native continuation may start. This is not CAS against other native
clients, and an unknown write outcome must not be replayed automatically.
No automatic-setting or agent-intent policy is implemented by this contract.

`backend.Operations.GoalDirectory` is a separate, optional backend-neutral
reader for multiple goals. It neither implies nor replaces the singleton
`GoalRead` operation. A consumer must hold its explicit goal-read grant and
resolve the trusted `backend.Identity` on every call. The adapter returns an
opaque observation scope and opaque page continuations. Later pages and selected
objective, blocker or wait reads remain bound to that identity, generation and
scope. Ordinary pages contain metadata only.

An application can opt in to the shared HTTP projection by supplying
`BackendTarget.Operations.GoalDirectory`. `GET /goal?view=directory` reads the
first page and `GET /goal?view=directory&cursor=...` reads one later page. Both
return `{scope,goals,next}`. Counters are signed-64-bit decimal strings and
lineage and `next` use explicit nulls. A selected literal field uses
`GET /goal?view=directory&scope=...&id=...&field=...`. It also requires a
request-scoped `BackendTarget.PresentGoalField`. The handler returns only that
presenter's independently approved value, including an explicit null blocker or
wait. The presenter may redact the text of a field. It must preserve the
distinction between an absent value and a value with text. The handler never
falls back to the singleton operation or exposes an unpresented field. Plain
`GET /goal` and `POST /goal` keep their singleton behavior.

The browser client exposes the negotiated reads as
`client.goalPage({cursor, accounting, signal})` and
`client.goalField({scope, id, field, signal})`. It validates the closed response
shape, opaque tokens, exact selection, row bounds and decimal strings without
converting counters through JavaScript `Number`. Applications own traversal and
selection state: restart from page one after `goal_stale`, discard superseded
chains, and clear observations when their authority or conversation is replaced.
The ordinary read methods neither poll nor fetch fields eagerly.

Directory rows retain exact 32-character lowercase hexadecimal IDs, positive
wording revisions, nonnegative turn counts, lock state and nullable lineage.
The lifecycle statuses include `usage_limited` and `budget_limited`. Pages
contain at most 64 rows. Objective is literal UTF-8 up to 1 MiB. Blocker and
wait are independently nullable and up to 64 KiB when present. Only a
successful non-nil empty first page proves an empty directory.

A page request can add `accounting=true` to include a row's optional
`accounting` object. Omission means the accounting projection is unknown.
In a supplied object, `tokenBudget: null` means unlimited.
`tokensUsed: null` and `activeMs: null` mean unknown. Known counters use
exact decimal strings. `activeMs` measures active milliseconds, with
zero distinct from unknown. Older rows and the seven-field default page
omit the accounting object. Deploy the negotiated client with a reader
that supplies the extended lifecycle states.

A host that supplies `backend.GoalDirectoryObjectiveReader` and an independent
`PresentGoalField` may opt its selected dialog into
`GET /goal?view=directory&accounting=true&objective=auto`. The client method
is `client.goalPageWithObjective({signal})`. This request takes no cursor,
scope, or field selector. Its reply adds an `objective` member to the
accounting page. A paginated or ambiguous page has `objective: null`.
For a complete page the selection prefers a unique active goal, then a
sole unfinished goal, then a sole historical row. The embedded objective
uses the existing `{scope,id,field,value}` shape, with the returned page
scope, that exact row ID, and `field: "objective"`.

The adapter reads the page and at most one objective under the same
trusted observation. It must keep the original field permission,
presentation checks, and publication proof. A stale or denied field fails
the combined request. On `403 goal_field_denied` or an interrupted
combined response, the selected dialog reads the accounting page alone
once with the current conversation grant. Its bounded cold recovery for
expiry or typed unavailability still uses the ordinary page and scoped
field. Set the `goalPageWithObjective` callback only when the serving handler
supports the opt-in operation. Ordinary and paged reads keep their original shape,
and Edit still requests its own scoped original wording. Resume readback
uses the ordinary page and field. A validated receipt gives immediate
acknowledgment, then the current directory supplies the reported status.

The shared selected-details dialog shows the unfinished rows of the current page
and their own actions. It loads authorized objectives and optional blocked
fields from the same directory scope, with at most two selected-field reads
in flight. A combined objective is used directly. History stays separate, and
field loading does not disable a row action. A host may pass
`directory.isWorking` and call the view’s `refreshAccess()` when its current
activity changes or expires. The host still enforces admission for every write.

A matched protected mount can opt in to read steps with `readSteps: true`
and `Capabilities.ReadSteps`. The client sends `X-Workspace-Read-Step: 1`
on a qualified History page or scoped Goal field read. A validated advance
returns a no-store `202` with exactly one `continuation` string, which the
client sends in the same header on the same read. Only an advance renews the
read deadline. The server binds each single-use handle to that read and
rechecks current authority through publication. Terminal responses retain the
operation's usual shape. Mounts without this capability use one-shot reads.

Custom transports for stepped reads must reject redirects before following
them. Pass `redirect: "error"` to Fetch or apply the equivalent policy in
another transport so the continuation stays on the admitted route.

A stepped host with `backend.GoalDirectoryDetailsReader` may also supply
`client.goalPageWithDetails({signal})` to the dialog. After the ordinary
accounting summary shows exactly two unfinished blocked goals on a complete
page, the dialog requests `GET /goal?view=directory&accounting=true&details=auto`.
This returns the accounting page with an ordered `fields` array of
`{scope,id,field,value}` objects. For the blocked pair, both objectives come
first, then both blockers, then both waits, in page order. Other page shapes
use the automatic single-objective rule. The dialog checks the complete bundle
against the displayed scope and rows before using it. A denied or incomplete
bundle supplies no literals. The summary and its actions are available while
the bundle is pending.

Pass the current dialog's abort signal to `goalPageWithDetails({signal})` and
abort it when the dialog closes or loses its scope. That per-call signal
replaces the SDK step timer for this stepped bundle. A client-wide signal can
also cancel the read. Calls without a per-call signal retain the ordinary step
deadline, including clients with a client-wide signal.

An application can independently supply
`BackendTarget.Operations.GoalDirectoryWrite` and the current `GoalWrite`
grant to offer `POST /goal?view=directory`. Use the usual exact-origin
check, fresh trusted identity and conversation mutation lock. Send
`{scope,action,id?,objective?,tokenBudget?}`. The scope comes from the
current directory. Create omits `id`. Edit, pause, resume and clear
require the addressed row ID. Create requires an objective. Edit
accepts a changed objective, budget, or both. The objective uses the
existing 4,000 Unicode-scalar bound. Omitting `tokenBudget` preserves
the existing budget or uses the configured default on create. Explicit
null clears the budget. A positive integer sets it. Pause, resume and
clear accept neither objective nor budget.

The writer must compare the exact scope under action admission at the
effect, including for create, and require complete wording for edit.
It must preserve the identity of the addressed row. A successful response
is `{id,scope}`. A proved no-op can retain the scope. Errors distinguish
denial, disabled, unsupported, unavailable, busy, stale scope, missing
addressed ID and unknown mutation outcome. An outcome error carries no
fresh page, wording or routing information. Observe any changed directory
through its independently authorized read. An uncertain outcome never
triggers an automatic POST.

The shared browser assets export `mountGoalView` for the established Goals
dialog and edit form. Pass an explicit `directory` with `goalPage` to
choose the directory flow. The optional `goalField` and `canReadField`
provide selected field display. To enable writes supply the
`client.mutateGoalDirectory` method and a current `canWrite` check.
Edit additionally requires `readEditObjective` and `canEditObjective`
to obtain the complete, unchanged original wording for the selected row
and scope. A redacted field projection cannot supply that callback.
The host owns the page and grant lifetimes and must call `refreshAccess`
or `invalidate` when they change. The view requests one first page
after an admitted change or stale conflict, preserves dirty draft fields
on conflict and requires an explicit edit against the new scope. It does
not traverse more pages or replay a write. The ordinary singleton
controls continue to use their existing read, edit and Stop behavior.

`CodexGoalOperations(reader, writer, stopper, turns)` constructs only those
optional groups from supplied scoped native providers. Applications keep their
existing verifier, current thread/generation admission and mutation lock. Supply
these groups through `Target.GoalRead`, `GoalWrite` and `Stop`, or expose the
optional native interfaces on the resolved client. The adapter never unwraps a
scoped client to use a global one. Existing implementations of the required
`conversation.Client` interface do not need new methods.

`Client.Interrupt` keeps literal native turn interruption. It does not pause an
active goal. `StopGoal` pauses before interruption and reconciles the native goal;
`StopGoalWithInterrupt` accepts the application's existing scoped interrupt
callback to preserve its retry/cancellation safeguards. That callback runs even
when idle and can return `ErrNoActiveTurn` to identify the idle case. An exhausted
budget's non-active limit state also prevents further goal continuation.

When an optional `backend.Stopper` is supplied, the existing `/interrupt` route
uses it under the Interrupt grant without requiring GoalRead or GoalWrite.
Success returns `goalPaused`, `interrupted` and `idle`. The optional goal snapshot
is omitted unless GoalRead is granted. A partial failure returns
`stop_incomplete` with bounded stage outcomes in the response's `stop` field (`error.stop` in the browser client). It must not be
presented as stopped or retried automatically. Pause alone allows the current
turn to finish, and Clear removes the goal record without interrupting work.
Neither Stop nor goal edits are atomic against an independent native client.
Without a Stopper, legacy `/interrupt` behavior and its `{ok: true}` response
remain unchanged. Goal completion never requests application/session cleanup.

Set `ClientOptions.AllowImplicitResume` to check application execution permission
before subscription loading and reconnect restoration, including watches that
survived a disconnect. The callback reads application state and must not call
the client recursively. A nil callback keeps normal subscription behavior.
Explicit sends and activation remain the application's responsibility.

`TransportError` distinguishes connection failures and request deadlines from
RPC refusals and invalid responses. Applications may retry observations after a
transport failure. A mutation still needs its durable outcome reconciliation.
If a failed request races with caller cancellation, its error chain retains
both causes. Cancellation alone does not establish whether input was sent.

`RPCErrorData(err)` returns a copy of native structured error data through wrapped
errors, with a presence boolean. Missing data and non-RPC errors return false;
explicit JSON `null` remains present. Decode only the fields needed by the
operation and validate their shape. For example, native shutdown admission is
identified by the exact `reason: "serverShuttingDown"` field, never diagnostic
message text. Structured data does not itself authorize retrying a mutation.

`MessageNotSentError` reports a send that never entered its mutation write, or
received an explicit invalid-request, unknown-method or invalid-parameters
refusal. Its saved attempt remains `prepared` and can be retried with the same
identity and options. The client records `submitting` under the connection
writer lock immediately before acquiring a writer. Cancellation during admission
and failure to acquire the writer restore the prepared state before reporting
non-delivery. Failures after writing begins and lost replies retain
`UnknownSendOutcomeError`; missing history cannot establish non-delivery.
Admission atomically rechecks the shared ledger, so another client that already
claimed the same prepared attempt forces reconciliation instead of a second write.
The JSON ledger stays at schema 3. Imported uncertain attempts keep that meaning.

The conversation handler returns `message_not_sent` with `notSent: true` for
the former and `message_delivery_unknown` with `notSent: false` for the latter.
After validation and mutation locking, admitted sends retain the operation's
deadline and observe server shutdown, but browser disconnection does not cancel
dispatch or receipt recording. A lost HTTP reply can therefore be reconciled
using the original message identity.

A cold Send can enter `Queue` before activation. Its `SendReceipt` can carry
`queuedSubmissionId` instead of a turn ID. Subsequent `SendWithOptions` and
`ReconcileSendWithOptions` calls recover that queue/history receipt without
starting another turn or steering. Before cold enqueueing, reconcile any prior
send with the same ID: a lost hot-send reply may already have an accepted
receipt. `Queue` refuses to replace accepted or submitting send outcomes with
new native input. Prepare nonempty send options with
`PrepareSendWithOptions` before queueing so retries retain their exact identity.
App Server queue entries carry text, not per-turn application context; callers
must reject or separately handle context that cannot be represented there.

`RequireSubmissionAttemptsKnown` proves exact message identities and text from
the native queue or started history, without loading a thread. It accepts a
prepared send delegated to that same durable queue identity while retaining its
options and action context. `RequireSubmissionAttemptsResolved` still requires
queued attempts to appear in started history, and accepts those delegated sends
after execution. A prepared send with a queue attempt cannot be discarded as
unsubmitted; successful queue deletion retires both records. Neither proof
substitutes for the application's empty-queue and idle-thread archival checks.

The schema-3 ledger has a 16 MiB limit, including its trailing newline. Reads
and writes reject larger files before changing durable state. Transactions use
an interprocess lock, write a mode-0600 temporary file, sync it, and atomically
replace the ledger. An older client with a 1 MiB reader limit cannot open a
larger ledger even though the schema is unchanged. Stop older writers before
allowing the ledger to grow; recovery after growth needs this version or a
newer compatible reader. Do not truncate the ledger to roll back.

`ThreadSettings.Policy` supplies a persistent thread's role instructions and
`read-only` or `workspace-write` sandbox for explicit start, resume and fork
operations. The client appends role instructions to its common
`ClientOptions.DeveloperInstructions`. Applications with different thread roles
should set `PreserveThreadInstructionsOnResume`: unscoped reads, subscriptions
and reconnects then leave the App Server's persisted instructions intact.
Explicit member assignments can pass the same policy in
`TurnOptions.ThreadPolicy`; it is included in the durable send identity and
reapplied before either a new turn or a steer. `ReconcileThreadInstructions`
refreshes the common policy on an idle thread. Use
`ReconcileThreadInstructionsWithPolicy` to refresh the common policy together
with that thread's application-owned role instructions; it checks that the
thread is idle before resuming it and leaves active turns unchanged.
An application may also bind one host-side stdio MCP tool through
`ThreadPolicy.MCPServer: &ThreadMCPServer{Name, Command, Args, Tool}`. The command
must be a canonical absolute path, the server and tool names must be lowercase
safe identifiers, and arguments must be nonempty. The client emits
`config.mcp_servers` with only that tool enabled, marks the server required, and
sets the tool's approval mode to `approve`. Pass an MCP policy only when its
binding is valid for that destination thread. A tool
whose arguments include the destination thread ID must be omitted from start
and fork, then bound on an explicit resume after the new ID is known and on
each `SendWithOptions` assignment. App Server does not retain MCP configuration
across resume. The application remains responsible for the tool's
authorization and session isolation; this client only binds the tool to a
trusted thread request. Unscoped requests do not acquire a tool.
For queued member work, `StartQueueWithPolicy` rebinds that same policy before
starting the queued turn; ordinary `StartQueue` retains its empty-policy
behavior. Nonempty send options are stored with the durable attempt.
`OriginalSendOptions` retrieves the exact saved options for a matching message
identity, so an application can retry after its default model or effort
changes. The caller must still verify current authority for the thread and
must reject an old policy that is no longer authorized.
`ThreadSettings.ProjectID` selects an immutable project when starting a thread;
`ThreadListOptions.ProjectID` lists that project's threads and rejects results
outside it. A project ID cannot be selected during resume or fork.

`ThreadListOptions.ModelProviders` selects saved threads by model provider. Nil
preserves the App Server's default filter; an explicit empty slice includes all
providers. Retained identity discovery should use the latter when threads can
outlive the provider that created them.

`ThreadListOptions.UseStateDBOnly` asks `ListThreads` to read the Codex state
database without scanning JSONL rollouts to repair thread metadata. It sends
`useStateDbOnly: true` only when enabled; false omits the field and preserves
the server's scan-and-repair behavior. Database-only results can omit threads
or contain stale metadata, so callers that need complete discovery must keep
their full-scan recovery path. The selected Codex build must support this field.

`Client.SendWithOptions`, `PrepareSendWithOptions`,
`SendAttemptedWithOptions`, `ReconcileSendWithOptions`,
`DiscardPreparedSendWithOptions`, and `EnsureInitialMessageWithOptions` accept
`TurnOptions` for a caller-selected App Server model, reasoning effort and
application context. Empty model and effort fields are omitted. Model and
effort are emitted only for an idle `turn/start`; a send that steers an active
turn never changes them. App Server permits application context on both start
and steer, so a nonempty `AdditionalContext` map accompanies the message in
either case. Its entries are keyed by an opaque application source identifier,
must use `Kind: "application"`, and are bounded to 32 entries, 256-byte keys,
64 KiB values and 256 KiB total. Options are canonicalized into the durable
send-attempt identity, so retries and every prepare/reconcile/discard call must
use the original options. An omitted stored digest is the canonical zero
options identity; zero-option activity never writes `optionsDigest`, retaining
schema-3 reader and rollback compatibility. Existing methods remain exact
zero-option wrappers.

`IsPreparedSendWithOptions` returns true only for an existing exact `prepared`
send with no queue attempt. It checks the thread, client message ID, text,
action context and original turn options without changing the ledger or stored
steering intent. `SendAttemptedWithOptions` retains its existing meaning: a
prepared record also counts as an existing attempt.

`RequireSubmissionAttemptsKnownExceptPreparedSend` requires that same exact
preparation and checks every other send, queue attempt and queue deletion under
the existing rules. It holds the per-thread queue lock across both checks and
excludes only the named prepared request. Missing preparation, a changed
identity, accepted or submitting state, and a queue-owned request cannot grant
this exception. Neither method submits, resumes, changes settings or proves
application authority. Callers must keep their shared admission fence across
the proof and any later capture or dispatch, preserving the original UUID,
text, action context and options.

### Manual Daybreak selection

Set `ClientOptions.ManageDaybreak` for a client that manages persistent worker
threads. An application can expose the worker's `ReadThreadSettings` through
`Target.CurrentSettings`. The settings endpoint returns the current model,
reasoning effort and saved Daybreak choice on GET. To change only the
preference, submit `{"daybreakEnabled":true}` or `{"daybreakEnabled":false}`
to the same endpoint while the worker is idle.

If your application applies a saved model when the worker wakes up, pass that
model in `ThreadSettingsUpdate.DaybreakModel` or use `SetThreadDaybreakForModel`
with a pre-write callback. Resolve the saved model on the server. The client
checks access on the thread's provider and writes only the preference. The
response still reports the current native model and effort. Your application
must apply the saved model before the next turn.

The client reads the saved choice from the thread and resolves it against the
model catalog for that provider before starting a turn. A new send retains the
worker's model and effort. Steering continues the active turn. Queue operations
cannot specify an access program, so a worker with Daybreak enabled requires a
direct send. Codex stores the preference per thread. An unset preference leaves
program selection to the provider. Keep the current client when recovering
unsettled submissions written with an explicit turn selection.

### Notices for an exact active turn

`ConditionalSteer(ctx, threadID, cwd, expectedTurnID, text,
clientUserMessageID, actionContext)` sends a notice only to the named active
turn. Supply the trusted thread and canonical absolute directory, an
observed turn ID, nonempty text, and a stable operation-owned message ID and
action context. The method passively verifies the directory and current turn,
then sends `turn/steer` with the native `expectedTurnId` precondition. A turn
that finishes or changes during those reads is refused by native admission.
It never resumes a thread, changes settings, starts a turn or queues input.
Sleeping turns can remain in progress even when native thread status is idle.
Native I/O uses a private connection that never subscribes or restores the
receiver's watches. The receiver still owns durable admission and receipts;
its `ObserverOnly` restriction applies to that connection too.

The saved action identity unambiguously includes the directory, expected turn
and action context. Retries must preserve every argument. Cooperating callers
share durable submission admission; an accepted receipt is returned without
another dispatch. After a possible write, a lost reply, cancellation, invalid
response or receipt-storage failure remains `UnknownSendOutcomeError` until
history proves the same text and message ID in the exact expected turn. Missing
history never permits another dispatch or retargeting. Native message IDs
provide correlation, not duplicate suppression. A receipt establishes transport
acceptance, not model processing or acknowledgement of a safe boundary.

A proven pre-write failure or explicit no-effect protocol refusal returns
`MessageNotSentError` and retains the exact `prepared` identity. Transient
pre-write failures can retry that same target. For a terminal refusal, the
operation owner must first durably save the terminal disposition and complete
original argument identity, then call `DiscardPreparedConditionalSteer` with
those same arguments. Recovery repeats the discard from that terminal record;
the owner must never redispatch a terminal notice. Discard is idempotent when
absent and refuses changed identity, queued, submitting or accepted attempts.
The prepared attempt deliberately blocks submission-idle checks until discarded.
The client cannot make the owner's terminal record and discard one transaction.
Existing JSON and SQLite storage formats are unchanged.

### Failed turns and exact execution context

`ReadTurnState(ctx, threadID)` reads the native thread status and one latest
turn without resuming the thread. Empty history has empty turn fields. Only a
latest `failed` turn with a structured error supplies `TerminalFailure`, whose
`Code` preserves the native string discriminator and whose `Message` is display
text. Unknown or object-valued codes never acquire meaning through text matching.
Intermediate errors and `willRetry` notifications do not prove terminal failure.
The generated Codex 0.163.0 schema defines `serverOverloaded` and `cyberPolicy`;
the embedding application chooses its retry policy.

`TurnState.IsLoadedFailedTurn(expectedTurnID)` returns true only when
`expectedTurnID` is nonempty and matches the latest failed turn, and the raw
native status is `idle` or `systemError`. Codex 0.163.0 can retain `systemError`
after a terminal failure until the next turn starts. `TurnState.Status`
preserves that value. The predicate does not classify the failure or prove
settings, authority, queue or pending-request conditions. Cold, active, unknown
and missing statuses, or a different or nonfailed latest turn, return false.

`ContinueFailedTurn(ctx, threadID, text, stableID, actionContext,
expectedFailedTurnID, options)` starts one visible, nonempty continuation turn.
It first reconciles an exact accepted/submitting ledger identity, even after
new work has changed the thread. A fresh submission requires an already-loaded
thread with no active turn (`idle` or `systemError`), that exact latest failed
turn, no pending requests, an empty native queue and no other unresolved
submission. It never resumes, steers, starts a
queue, updates settings or reapplies policy. Resume could release saved queues
or goals, so it cannot be used to repair a failed continuation preflight.

The application must prove the failed turn's effective settings and unchanged
loaded instructions, MCP binding, execution policy, provider and collaboration
mode. Explicit model, effort and additional context accompany `turn/start`;
`ThreadPolicy` participates in the immutable ledger identity without being
reapplied. Bind the expected failed turn and settings-provenance digest into a
unique action context. Retain the exact context, text, stable ID and options
across restart and reconciliation. Missing proof keeps the task manual.

Submission uses the existing schema-3 ledger. An atomic prepared-to-submitting
claim grants only one cooperating same-ID caller permission to send. Uncertain
outcomes retain `UnknownSendOutcomeError` and can only reconcile the same ID;
absence from a history read does not authorize another submission. Native
acceptance can precede visibility in paginated history. A missing input during
reconciliation keeps a submitting attempt uncertain. Reconciliation must keep
the same immutable identity and must not issue a new submission. A preflight
that loses admission can leave a prepared attempt, which the owner may retire
with `DiscardPreparedSendWithOptions` after proving it was never submitted.

The per-client queue mutex serializes local sends and queue mutations. Every
managed writer must additionally hold the application's shared admission fence
across the entire dispatch. The native `turn/start` protocol has no expected-turn
compare-and-start field. In Codex 0.163.0, a direct `turn/start` can join an
active regular turn and apply supplied settings overrides. `SendReceipt.Steered`
describes the client's chosen RPC path; false does not prove that native
declined implicit steering. This library provides no atomic exclusion or
unchanged-settings guarantee against unmanaged direct native writers.
Continuation does not replay original input or tools, and cannot guarantee
exactly-once external effects from an interrupted task.

`ReadTurnContext(ctx, threadID, turnID)` supplies trusted Go callers with the
exact execution context from a supported native Codex rollout. It verifies the
native session identity and canonical directory, matches `turn_id`, and returns
model, effort, collaboration mode, approval/sandbox policy, approval reviewer
and optional permission profile. Policy JSON uses the native snake-case layout,
including `danger-full-access`, and is validated against supported pinned shapes.
This projection excludes prompts, developer instructions, provider and MCP data;
it is not an HTTP endpoint or a complete source of authorization.

Codex 0.180.0 still writes both the permission profile and the sandbox
policy to the rollout. Its history serializer adds the sandbox policy for
compatibility with earlier readers. A missing sandbox policy fails validation.

Codex 0.174.0, 0.175.0, 0.177.3 and 0.180.0 omit the collaboration mode
for ordinary default-mode turns.
The reader recognizes that omission only when the matching session metadata
identifies one of these versions. Explicit default and plan modes remain supported;
missing modes from older or unknown versions and malformed explicit modes refuse.

The reader shares the rollout-file boundary and record scanner used for display
metadata. It scans a fixed file snapshot with cancellation and a 64 MiB record
limit, so a long turn's context can be found before the display suffix. Memory
is bounded by one record. Missing, conflicting, incomplete, unsupported,
replaced, truncated or concurrently changing context fails closed. A partial
append or changing file may become readable on a later observation. Foreign
inherited contexts before the target session's metadata cannot prove execution.
Consumers must correlate the exact managed message ID/content with that turn
and combine this context with their saved authorized loaded binding. Enqueue-time
defaults and queue disappearance alone cannot prove execution settings. Native
format compatibility must be checked when changing the deployed Codex version.

`Client.CompactAcceptedSendOptions(contextPrefix)` removes stored original
`TurnOptions` only from accepted send attempts whose application-owned action
context starts with that nonempty prefix. It keeps each message digest, action
context, options digest, accepted turn ID and steering flag, so a retry with the
same text, context and options returns the same receipt; changed values still
fail. Prepared and submitting attempts and other contexts retain their options.
Compaction is idempotent. Choose a prefix reserved for application sends, such
as `team:`, and call it before reserving more of those sends. After compaction,
`OriginalSendOptions` cannot recover nonzero options for those accepted sends;
the application must retain and supply the exact options for retries. Browser
send contexts should not be selected because browser recovery may need those
stored options.

`Client.ClearRetiredThreadAttempts(threadID)` removes queue, send and deletion
attempts for one thread after the application has proved that thread is retired.
It does not verify retirement itself and never removes directory operation
markers, including a root thread's retirement marker. Repeating the cleanup is
safe. Active threads must keep their attempts so uncertain submissions can be
recovered.

`EnsureInitialMessageWithOptions` does not itself durably bind options before
an initial `turn/start`. A recovering application must prepublish and retain
the exact binding before that call; the workspace team's Phase 2B creation
flow owns that durable precondition. The first-submission grant also permits an
idle application root whose rollout contains metadata but whose complete turn
history is empty. Native Codex may persist that metadata before the first turn.
Without that grant, empty history still refuses submission; matching initial
history returns success without replaying options. Conflicting or partial
history never authorizes a new initial turn. `HistoryMaterialized` continues to
report rollout-file existence for other lifecycle callers.

Nonblocking user-input requests stay pending by default. Set
`ClientOptions.NonBlockingUserInput` only when the embedding application owns
an explicit automatic-response policy.

Optional asynchronous questions belong to transcript agent messages. Their
`questions` carry stable IDs, titles and suggested options; `delivery` preserves
native message metadata. They have no pending RPC request to answer. User-message
`questionReplies` identify native replies, while `displayText` presents the quoted
question and answer. Raw `text`, client message IDs and digests stay intact for
durable-send reconciliation.

The mounted UI provides controls in the original message and a panel pinned
above the composer. Suggested options use compact radio lists. Unedited questions
select the recommended option, or the first option when none is marked. Select
an option and optionally add text, or choose **Other** for a custom answer. **Send answer**
submits the selected label and text, separated by a blank line. Selecting an
option does not send it. Enter in an answer textarea activates its existing
submit action; Shift+Enter inserts a newline. IME composition, other modified
shortcuts and option controls retain their normal behavior. Holding Enter does
not submit another answer. **Dismiss** removes a question from the panel without
sending a message. Turn completion and accepted ordinary follow-ups also clear
the panel. Unanswered questions remain answerable from the original message;
answered questions show the submitted answer. Drafts survive unpinning and
reloads in browser storage scoped to the conversation and thread.

The panel starts as a narrow bar showing the pending count. Expanding it shows
one question with numbered buttons for direct navigation and previous/next
arrows. Navigation and Collapse preserve drafts
without submitting them. Sending an answer advances to the next remaining
question; the panel disappears when none remain. New questions do not expand it
or move focus. Reloading or changing threads starts collapsed. Inline and panel
controls share the same selection, text and delivery state. Browser storage
retains the complete draft string alongside optional choice/note fields so older
browsers can still recover it.

Custom renderers use `createAsyncQuestions({storage, namespace, send,
acknowledge, canSend, onChange})`. Feed ordered transcript entries and current
thread metadata to `update(snapshot)`, append `inline(entry)` controls to their
source message, and call `renderPinned(container)` from `onChange`. Call
`ordinaryAccepted()` after an ordinary message or queue operation is accepted.
`send({threadId, message, id, retry})` must check the current trusted conversation
and use the ordinary durable message endpoint. `acknowledge(entries)` uses its
existing acknowledgement endpoint. Set `maxMessageBytes` to the handler's message
budget when it differs from the default 48 KiB; the controller checks the complete
encoded reply before submission. Validation rejections keep the answer editable.
Suggestions and free text share native reply
formatting, per-question state and retry identity across both views. Local
storage is required before submission; uncertain delivery exposes **Retry answer**
with the same identity. Canonical transcript replies reconcile other clients.
Set `onPanelEmpty` to return focus to the embedding application's composer when
the last focused question disappears. The callback does not run when focus is
already elsewhere.

Custom question textareas can use `bindQuestionAnswerKeyboard(input, submit)`
with their owning submit button. The binding activates that button on plain
Enter and preserves its validation and delivery path. The mounted pending-request
JSON editor uses the same binding; JSON parsing and server answer validation
still apply.

Pending prompts expose an opaque `token` for each offer. Send that token with
answers, decisions and snoozes through `RespondPrompt`; an expired offer returns
`PromptResponseError`. Its `NotSent` field distinguishes a rejected response
from an uncertain transport outcome. Only retry definitely unsent answers after
restoring and checking the same thread, turn, item and question contents.
The legacy Go response methods remain available to direct callers. HTTP clients
backed by `PromptResponder` must supply tokens; older browser requests receive
`reload_required`. Other implementations retain their existing HTTP contract.

`Client.ReadAccountRateLimits(ctx)` reads current usage with
`account/rateLimits/read`. Its typed result contains the legacy `RateLimits`
snapshot and named `RateLimitsByLimitID` buckets, with nullable windows,
durations and reset times. Match `WindowDurationMins` to identify a window;
primary and secondary positions can represent different durations. `ResetsAt`
is Unix time in seconds. Optional `AccountID`, bucket `Credits` and account-level
`ResetCredits` preserve unreported values. `AvailableCount` is authoritative;
`Credits` may be null or contain only some reset details. Applications authorize
and expose this account-level read separately from the conversation handler.

`Client.ConsumeRateLimitResetCredit(ctx, idempotencyKey, creditID)` redeems one
banked reset through `account/rateLimitResetCredit/consume`. Pass a nonempty,
unique key for one confirmed user action and retain it across uncertain retries.
An empty credit ID asks Codex to choose the next available reset. The method
accepts the outcomes `reset`, `alreadyRedeemed`, `nothingToReset` and `noCredit`;
unknown outcomes fail. Account reads never call this method. Embedding
applications own confirmation, account binding, durable retry records and an
explicit mutation route. The conversation `Client` interface is unchanged.

`github.com/aither64/codex-web/conversation` exposes those operations through
an `http.Handler`. The application supplies a resolver that maps its opaque
conversation ID to a trusted client, thread ID, canonical working directory and
explicit capabilities on every request. Transcript, pending-request and queue
reads have separate capabilities, so a passive view does not expose controls or
unresolved prompts. Browser payloads cannot select a socket, thread or working
directory. Opaque conversation and queue IDs must be valid Unicode between 1
and 256 UTF-8 bytes; `.`, `..`, `/` and NUL are not valid IDs. Mutating
requests require an exact allowed origin, an
application-owned lock shared with other mutations of the same conversation,
and configurable message and request-body limits. Use `NewMutationLock` so a
request waiting for that shared lock can honor its context. Non-streaming
operations have a configurable deadline. An optional shutdown channel closes
event streams promptly. After resolution, the handler asks the App Server to
verify that the
trusted thread is still bound to the trusted working directory before it
performs any operation.

Transcripts expose `latestTurnId` from the newest turn in App Server history,
even when that turn has no rendered items. Consumers offering a plan decision
must require a completed plan entry belonging to that turn; older entries are
history, and a missing turn identity does not establish a current proposal.

Transcript entries can include `timestamp` (RFC3339) and
`timestampApproximate`. Item lifecycle times come from live events and the
bounded local rollout tail, preferring the item start over its completion or
record time. When an item has no available time, a known turn
time is marked approximate; otherwise the timestamp is omitted. This display
metadata does not change stored conversations or require a migration.

Hosts can annotate internal coordination with
`TranscriptEntry.Communication: &codex.TranscriptCommunication{Kind: "team",
From: "sender", To: "recipient"}`. This optional `communication` object is a
presentation hint, not authenticated identity or authorization. The shared
module does not infer team membership from message text.
`transcriptEntryPresentation(entry)` returns `{kind, label, team}`, where kind
is `user`, `agent`, `team`, `event` or `error`. Only `communication.kind: "team"`
selects team presentation; unknown metadata preserves ordinary classification.
Labels include available sender and recipient text and must be inserted as text.

`transcriptEntryVisible(entry, filter = "all")` supports `all`, `messages`,
`team` and `activity`. Messages includes user, agent, reasoning and plan entries
without team or typed activity metadata; Team includes coordination; Activity
includes typed activity and other entries without team metadata. Errors appear
in every view. Unknown filters behave as All. The mounted selector retains each view's scroll position and
keeps entry disclosure state when switching views. Team entries have a distinct
color and identify the sender and recipient when available.

`Target.TransformTranscript` runs before attachment observation, preserving its
existing semantics. Optional `Target.PresentTranscript` runs afterward on both
`thread` and `thread/page`, including when no attachment provider is configured.
An attachment failure returns without presentation. Use this final hook to
render Markdown from `displayText` when present, including an empty string,
or `text` otherwise. Preserve canonical text, attachment identity, message IDs
and digests. Hosts own Markdown generation, sanitization and URL rewriting.
The mounted UI renders typed activity first. For messages, it prefers
host-sanitized `html`, then text with citation links, then plain text. Never put
unsanitized browser input in `html`. Older readers ignore the additive metadata,
and nil hooks preserve existing behavior. No stored format or Codex protocol
change is required.

Search, agent tool calls and agent lifecycle entries also include typed
`activity` data. Their existing `summary` and `details` fields remain available
for other renderers and future protocol fields. `createTranscriptActivity(entry)`
returns the shared DOM body for these entries, or `null` for a generic fallback.
Search links allow HTTP and HTTPS without credentials. Agent identities appear
as text; an event does not authorize access to a child conversation.

Typed activity metadata places an entry in Activity views while preserving its
original message kind. The `displayText` field controls the visible body,
including an explicitly empty body. The canonical `text` remains available for
copying and input receipts. Errors and communication labels keep their existing
precedence.

### Recorded activity

`Client.ReadActivity(ctx, threadID)` reads all paginated turn boundaries and
returns aggregate timing in a fixed-size `ActivitySnapshot`. The latest turn's
`messages` and `toolCalls` count distinct root-thread items regardless of
transcript filters. Messages include assistant message and plan items. Tool
counts exclude outputs, agent lifecycle markers and child tool calls. Activity
reads load full items for the recent 20 turns and only metadata for older turns.
Terminal metadata is cached within the same rollout and invalidated when its
path changes, including after a revert. Each thread backfills independently;
cancelled backfills retain completed pages for the next read. Watches and
active or queued readers keep their history cache until they release it.
Completed unwatched histories are then released. Up to eight incomplete,
unwatched histories remain cached for retry; the oldest idle entry is evicted
when another is added. Ordinary `ReadThread` calls load only the recent 20
turns. Activity history reads accept up to 100,000 turns; this limit does not
remove stored summaries.

`Client.ReadThreadPage(ctx, threadID, cursor)` reads a newest page when `cursor`
is empty, or continues toward older history with the returned `olderCursor`.
Each call consumes at most 100 source items and turn failure rows. Hidden
reasoning items consume a slot, so a page can contain fewer than 100 visible
entries. Entries are chronological within each page. `hasOlder` reports whether
another page is available, including after an empty page caused by itemless
turns. Keep following `olderCursor` to reach older history. Page entries use the
same item normalization, client message identity and digest as `ReadThread`.
The current thread status, settings and `latestTurnId` accompany older pages.

Paging reads turn metadata and turn-filtered item lists. It does not request
full turns or synchronously decode the rollout tail. A page initially uses live
item times or approximate turn times while a bounded background scan fills the
timestamp and collaboration-mode cache. `metadataPending` asks callers to
refresh the page after enrichment. An unknown collaboration mode is omitted;
callers must wait for a known mode before offering mode-dependent plan actions.
The persisted timing cache is disposable, and older items outside the 64 MiB
rollout suffix can retain approximate times. Appending to a rollout parses new
complete records. Replacement, truncation, a same-size edit detected through
mtime, or a change in the previous 4 KiB tail immediately clears the cached
mode and exact times. An
incomplete final record is retried after later growth.

Background consumers that need recent text and turn status can use
`Client.ReadRecentThread`. It reads the same newest page and validates its native
source and connection generation, without retaining a pagination cursor or
starting rollout scans for display timestamps, collaboration mode or citations.
It returns native text and available live or approximate timestamps. Use
`ReadThreadPage` for browser presentation and access to older entries.

The rollout metadata cache expires 60 seconds after its last full suffix scan
began. Cache hits and incremental appends do not extend that age. On expiry, a
page withholds rollout-derived mode and exact times, sets `metadataPending`,
and queues one background rebuild from empty metadata, even when the file has
not changed. Validated settings notifications remain an independent mode
source. A failed or delayed rebuild leaves rollout mode unknown and times
approximate until a later retry succeeds. An earlier in-place edit followed by
an append can escape the small tail probe until expiry; this display cache is
not used as authority for thread mutations. The cache records full rebuild
count, bytes read and elapsed scan time for performance diagnostics. Each
rebuild may read up to the existing 64 MiB rollout suffix.

`GET /codex/conversations/{id}/thread/page` exposes this method when the
resolved client implements the optional `TranscriptPageReader`. An omitted
`cursor` requests the newest page. The handler verifies the trusted thread and
read capability on every request, then applies the ordinary transcript
transform and attachment observation. It rejects other query parameters,
duplicate cursors and malformed tokens with HTTP 400 and
`transcript_cursor_invalid`. Expired or evicted cursors return HTTP 409 and
`transcript_cursor_expired`; a changed thread, connection or rollout returns
HTTP 409 and `transcript_reset_required`. A continuation also resets when its
newest turn was active and then changes status, so a fresh page can include its
final error. Cursors are opaque, local to the
client instance, idle-expiring after 30 minutes and held in a bounded cache
of 256 continuations and 8 MiB. A cursor can be retried without consuming it.
After read authorization, clients without paging return HTTP 501 and
`transcript_paging_unavailable`. The existing `/thread` response remains the
recent 20 full turns. `createConversationClient().threadPage({cursor, signal})`
calls the page route. `mountConversation()` loads the newest page first and offers
**Load older** while a continuation exists. It keeps loaded entries when newer
pages arrive, repairs gaps after missed events, and keeps the visible scroll
position when older entries are added. A missing page route or an explicit
`transcript_paging_unavailable` response falls back to an authorized `/thread`
read; successful fallback is silent. Other HTTP,
timeout, cursor and malformed-response errors do not trigger that fallback.

The composer shows the last confirmed model and reasoning effort with **Edit**.
The dialog saves both values together while the thread is idle. Closing it or
pressing Escape discards edits. Background reads preserve edits while the dialog
is open, and reads started before a successful save cannot replace the saved
pair. An uncertain save rereads the thread without sending a compensating write.

`refreshPolicy` in `conversation/assets/refresh.js` owns resource freshness,
deadlines, retry backoff and notice delays. `createRefreshNotice()` retains the
last successful value during background reads. Initial loading appears after
750 ms, manual loading after 250 ms, and refresh failures after 30 continuous
visible seconds. Hidden tabs and page restoration restart that warning grace.
Access failures and failed user actions appear immediately. Initial and automatic
history repair remain silent while loading; manual older-page reads can show
loading progress and actionable failures in normal document flow. Automatic history
repair retries with capped backoff; manual older-page failures wait for Retry.
Hosts can override individual policy values when mounting a conversation or
creating a notice or sync controller. Domain controllers retain cursor,
generation and mutation-recovery rules.

Custom interfaces can use `readTranscriptPage(client, {signal, cursor, legacy,
expectedThreadId})` for the same page validation and fallback policy, and
`createTranscriptHistory()` to merge newest, older and repair pages. The history
model exposes retained `rows` and `entries`, `olderCursor`, `hasOlder`, `gap`
and `repairCursor`; call `applyNewest`, `applyOlder` or `applyRepair` for each
validated page. `transcriptEntryKey(entry, index, entries)` supplies the stable
key used for item and turn-error rows. The model retains loaded entries in
server order and never treats absence from a newest page as proof of deletion.
After a 409 cursor error, discard traversal tokens while keeping loaded rows
visible. Build an authoritative range from the fresh newest page and its
continuations. Once that range reaches the oldest retained entry or the end of
history, replace the covered rows together; this also removes entries deleted
from the new lineage. The expected thread identity also applies to authorized
legacy `/thread` reads. Capture `repairVersion` with a historical cursor. After
checking that the request still owns the same thread, handle access denial and
any applicable preview source reset before comparing `repairVersion`. Use the
version comparison to discard stale durable results or cursor errors. See
[Optional assistant previews](#optional-assistant-previews) for the preview
retraction rules.

`createTranscriptHistory({keyFor})` accepts an optional
`keyFor(entry, index, entries)` callback for display identity. It uses this key for
merging, deduplication and recovery. By default it uses `transcriptEntryKey`. A
custom key must identify the same entry across overlapping pages and keep distinct
entries separate. Consumers must use the same key when rendering rows. Display
keys do not change native IDs or authorize message operations.

To record time without a browser, create a separate client with
`ClientOptions{ObserverOnly: true, ActivityRecorder: recorder}`. Construct the
recorder with `NewActivityRecorder(path)` using a private directory scoped
to one trusted App Server authority. Subscribe to each authorized root thread,
keep the subscription for the application's monitoring lifetime, and call
`ReadActivity` periodically and after notifications. Coalesce frequent events.
Observer clients never answer requests, reject unsupported requests, apply
developer instructions or change thread settings. The ordinary interactive
client retains its response policy.

During an observed context compaction, the activity snapshot includes
`turnPhase` with the value `compacting`. This is still working time.
The hint applies only to the current turn on a connected observer. A client
that missed the start event leaves it unset.

Observer clients admit at most four connected RPCs at a time. Reads,
subscriptions, reconnect restoration and unsubscribe requests share that
limit. Reconnect uses four workers and replaces pending work when the
connection generation changes. Disconnecting or closing the client cancels
queued work. The observer's ten-second RPC timeout starts after admission;
the caller's context also bounds time spent waiting for a slot.

For a volatile view of native notifications, set `ClientOptions.ObserveEvent`
on that same `ObserverOnly` client. `ObserverEvent` carries `Kind`, `Generation`,
`Sequence`, `ThreadID`, `Method`, `RequestID`, `Params` and `Reason`. The callback
runs synchronously before wakeup coalescing, in read order, with detached ID and
parameter bytes owned by that invocation. It receives server requests too, but
never RPC result bodies. It must do bounded memory-only work: no I/O, client
calls or recursive callbacks. No client mutex is held during the callback.
Clients without this option keep their existing behavior; the option is ignored
on interactive clients.

Event kinds are `connected`, `notification`, `watch-established`,
`watch-removed`, `disconnected`, `closed` and `invalid` (the corresponding
`Observer*` constants). Sequence increases across connection generations.
`watch-established` is emitted by the reader on the successful subscription
reply, before waking its waiter or reading the next frame. A turn start received
before that boundary supplies no continuous coverage. Final local watch removal
and native `thread/closed` invalidate the watch even if no unsubscribe can be
sent. Notifications from a retired generation cannot establish current coverage.
A new generation always begins uncovered. Neither connection readiness nor a
recent event proves that a turn's start was observed.

Frames larger than `ObserverEventLimit` (256 KiB), non-text frames, decode errors
and invalid envelopes emit `invalid` without copying their payload. Read errors
also invalidate observation and are followed by `disconnected`. Only typed
WebSocket normal (1000) and going-away (1001) closes use reason `normal-close`;
EOF, protocol, size and other read errors use `read-error`. This annotation does
not restore coverage or grant readiness, continuation or owner recovery. A prior
invalidation remains in the event sequence. A consumer must
invalidate affected coverage on loss, malformed relevant data or its own bound
overflow; it must handle unknown effect notifications conservatively. The tap
has no event queue, storage or reconnect recovery of its own. Concurrent local
watch retirement and transport lifecycle events are serialized with callbacks;
use the generation on each event when retiring old state.

`ObserverGeneration() (uint64, bool)` reads the current ready connection identity
without making a request. The boolean remains true for a frozen connection and
never asserts coverage. To retain a read-only tail, first stop and join the
application's polling and subscription work, preserving its watch references.
Then call `FreezeObserverWrites(ctx, expectedGeneration)`. It requires an
ObserverOnly client with an event tap, an exact connected ready generation and
no pending RPC. It joins the existing writer serialization and irreversibly
refuses future requests, Ensure, reconnect, resume, unsubscribe and answers.
Rejected writes return `ErrObserverWritesFrozen`; the original reader and
WebSocket control handling continue. An already-frozen exact live generation
can be frozen again. A failed freeze grants no retention guarantee. Call it
without a callback, reducer or store lock held.

Freeze does not close the caller-owned activity recorder. Join its normal
readers and call `ActivityRecorder.Close()` to flush and join disk writers;
subsequent frames cannot restart those writers. Close the retained client when
its tail ends. There is no unfreeze operation: returning to normal observation
requires a new client through the application's ordinary restoration path, and
cannot recover coverage for a turn whose start it missed.

The recorder holds a lifetime lock on that directory. Each thread has an
independent writer, a bounded current checkpoint, and a compact summary file
for each observed turn. Directories use mode `0700`; files use mode `0600`.
Writes are atomic and synced. Slow or failed writes leave their pending time
unclassified without blocking event capture or another thread's writer.
Snapshots use only durable coverage. Recorder caches are released when their
last watch or read ends; summary files remain available for archived threads.

The recorder stores thread and turn identities, namespaced connection IDs,
outstanding request IDs, native item/method identities and blocking categories,
elapsed totals, and coverage
bounds. Resolved requests are removed. It does not store prompts, commands or
answers. At most 128 outstanding requests and 128 turns awaiting compaction
fit in one thread's current state; exceeding a bound makes the affected time
unclassified. Historical summaries have no authority-wide size limit.

`ActivitySnapshot.blockingRequests` optionally projects the current blocking
questions and approvals as identity-only entries: `turnId`, `itemId`, `method`
and `kind` (`userInput` or `approval`). The snapshot supplies `threadId`.
Entries use stable item/method ordering and require a durable, connected waiting
observation of the current in-progress turn. Optional questions, incomplete
identity and unclassified observations are omitted. Resolution, terminal turns
and disconnect remove the projection. These identities grant no response
authority; passive observers still retain no interactive `Prompts()`.

The optional `itemId` and `method` checkpoint fields remain within schema 1.
Older readers ignore them, and older writers may drop them without losing timing
totals. New readers accept their absence and omit identity until fresh native
observation supplies it. Reconnect never restores pending authority from disk.

The application owns the recorder: close observers first, then call
`recorder.Close()`. Closing a client does not close a recorder that other
clients might share. The activity directory is separate from submission
receipts; applications without activity support can ignore it.

Working time is observed root-turn elapsed time outside the union of blocking
questions and approvals, including permission requests. Nonblocking questions
do not pause work. Request resolution from any client, including the terminal,
ends its wait. `workingMs` includes coverage through `observedAtMs`.
`waitingMs` contains closed observed waits inside turns; `betweenTurnsMs`
contains completed gaps between consecutive turns. Add those two values for
total closed user-waiting time. `openWaitingMs` is separate: it describes the
current blocking wait or the time since the latest completed turn while idle.
There is no idle wait before the first own turn.

Use `currentState` (`working`, `waiting`, `idle` or `unclassified`),
`stateSinceMs` and `observedAtMs` for a live display. Browser projections are
display estimates and must not be written back as observation. Disconnects and
restarts end coverage at the last durable checkpoint. Unobserved historical
and offline turn intervals remain in `unclassifiedMs`; they are never assigned
to work. `coverageComplete` and `coverageReason` expose missing coverage, and
`timingApproximate` identifies observation precision. After reconnect during an
ambiguous historical sleep, fresh native active status can establish current work
without requiring a new turn. That evidence belongs only to the current connection
and turn. Existing automatic and blocking waits still take precedence; unknown
intervals before recovery remain unclassified. No historical approval
or question durations are reconstructed from rollout text. Summary coverage
must fit the authoritative turn bounds. Changed or ambiguous bounds remain
unclassified; second-precision completion timestamps discard the observed
partial second after completion.

Fork totals include only own turns proven by the rollout's logical fork cutoff
and visible physical lineage. Reverts preserve this distinction. `scope` is
`thread`, `sinceFork` or `unknown`; an ambiguous or unavailable fork lineage
reports unknown scope with no inherited counters or timers.

The HTTP activity endpoint is optional. Set `Target.Activity` to an
`ActivityProvider` to serve `GET /codex/conversations/{id}/activity` after the
usual trusted-thread check and `Read` capability check. The required `Client`
interface is unchanged. Without a provider the endpoint returns 404. The
browser client exposes `activity()` for applications that enable it. A client
without a recorder still aggregates historical boundaries and explicitly
unclassified turn time, without subscribing or resuming the thread.

Clients can implement optional `PendingRevisionProvider.PendingRevision(threadID)`
to identify changes to the visible pending-request projection. The getter reads
only memory; it performs no native RPC or durable ledger access. The native
client advances the revision before broadcasting request, response, snooze,
notice and connection changes. Revision bookkeeping retires with its watched or pending thread state;
persisted formats remain unchanged.

For an authorized Pending target with this provider, the SSE `ready` event adds
`pendingInvalidation: true`. A changed revision emits the named `pending` event
with `data: update`, alongside the unchanged generic update. Comparing the latest
revision preserves invalidation when generic updates coalesce. Initial reads
and reads after reconnect remain authoritative. Clients without the optional
interface retain the existing stream contract.

The handler also serves `assets/conversation.js`. Import
`createConversationClient()` for the HTTP API, `createDurableSender()` for
response-loss-safe message delivery, or `mountConversation()` for the complete
framework-free interface. The mounted client keeps the same browser operation
ID across a retry for both immediate and queued messages. It fails closed when
durable browser storage is unavailable. Default storage keys retain the HTTP
base path and opaque conversation ID. A custom `conversationPath` instead
binds its retries to that effective endpoint, so pending work cannot silently
move to another server-side target. Aliases that intentionally identify the
same target can pass the same application-owned `durableNamespace`. A send
receipt is cleared only after the matching message is visible in the transcript
and acknowledged by the server. Pass an explicit `capabilities` object when
mounting a restricted interface.
Pending requests and queue reconciliation load separately from the transcript.
Their failures leave the last known controls visible with a retry action. A
pending send is acknowledged only after a matching message is observed in the
retained transcript, including an older page; a partial newest page cannot
prove that the message is absent.

### Optional automatic retry controls

An embedding application can supply `Target.Retry RetryProvider` and grant
`Capabilities.Retry`. The required `Client` interface is unchanged. The trusted
resolver selects the provider and thread on every request. `GET retry` reads
state; `POST retry/enabled` accepts only `{ "enabled": bool }`; `POST retry/cancel`
accepts an empty object. POST uses the existing exact-origin checks, body bounds
and common mutation lock. The provider owns authorization, durable preferences,
cancellation and scheduling; a status read must not start work.

`RetryStatus` contains `enabled`, `class`, `phase`, `attempt`, `nextAttemptAtMs`,
`serverNowMs`, `cyberUsed`, `cyberLimit` and `reason`. Classes are empty,
`capacity` or `cybersecurity`. Phases are `idle`, `scheduled`, `submitting`,
`reconciling`, `running`, `cancelled`, `exhausted` or `blocked`. Times are Unix
milliseconds; no deadline is JSON null. `attempt` counts automatic submissions
in this chain. `cyberUsed` counts possible submissions in the rolling window,
including uncertain outcomes; `cyberLimit` is 30. Reasons must be safe public
text within 1024 bytes. Responses contain no sockets, options or routing data.

Set browser `capabilities.retry: true` to mount Auto retry, status/countdown and
Cancel retry below the transcript. The default is false, preserving existing
embeddings. An absent provider/capability hides the optional controls. Custom
interfaces can use `mountRetryControls(element, {client})` and
`retryStatusText(state, serverNowMs)`. The returned controller has `refresh()`
and `destroy()`. `createConversationClient()` adds `retry()`,
`setRetryEnabled(enabled)` and `cancelRetry()`.

Countdowns use the server deadline and elapsed browser monotonic time after
receipt, so clock skew does not change the displayed delay. Visible controls
poll state and refresh on focus/restoration. Hidden/unmounted controls cancel
reads and timers. The browser never dispatches a continuation. Lost mutation
replies trigger a status read rather than another automatic write. Cancel retry
stops future attempts in the current chain without disabling the preference;
disabling also cancels it. Neither operation can retract a request already sent.
Use the existing Stop control to interrupt a running turn. Re-enabling must
consume the current failure as a baseline instead of reviving it. These semantics
are enforced by the application provider, independently of an open browser tab.

### Optional retry activity notice

`Target.RetryActivity RetryActivityProvider` and `Capabilities.RetryActivity`
enable a separate optional activity API. The required `Client` interface and
the existing `RetryProvider` controls remain unchanged. The trusted resolver
selects the provider and thread for every request. `GET retry/activity` reads
the current or latest chain; `POST retry/now` and `POST retry/stop` each accept
only `{ "token": "..." }`. POST retains exact-origin checks, payload bounds
and the common mutation lock. Tokens compare server-owned action identities;
they grant no authorization. The provider owns admission, durable cancellation
and scheduling. Reads must not start work. Retry now accelerates the saved
scheduled attempt; Stop retrying stops this chain without changing preferences
or interrupting a running turn. Neither action retracts an accepted request.

`RetryActivityStatus` contains `serverNowMs` and a nullable `activity`. Null means
there is no notice. Activity contains `chainKey`, `class`, `phase`,
`confirmedStarts`, `unconfirmed`, `countQuality`, `startedAtMs`, `elapsedMs`,
`timingQuality`, `finishedAtMs`, `nextAttemptAtMs`, `outcome`, `reason`,
`retryNowToken` and `stopToken`. Classes are `capacity` or `cybersecurity`;
phases are `scheduled`, `submitting`, `reconciling`, `running` or `terminal`.
Terminal outcomes are `success`, `stopped`, `exhausted`, `superseded` or
`blocked`. Times are Unix milliseconds and elapsed time is milliseconds.
Metrics are nonnegative safe JSON integers. An unavailable count is null;
unavailable timing has null start and elapsed values. Quality is `exact`,
`partial` or `unavailable`. `confirmedStarts` counts confirmed native starts,
while `unconfirmed` separately records zero or one uncertain submission.
Preparation, polls and clicks are not confirmed starts. Missing historical
metrics must remain partial or unavailable. Terminal elapsed time is frozen.
Reasons must be safe public text within 1024 UTF-8 bytes; raw native data,
prompts and execution options do not belong in this DTO. Opaque chain keys and
action tokens contain 1 to 256 ASCII letters, digits, underscores or hyphens.
An empty action token means that control is unavailable.

Provider errors use `RetryActivityError{Code: ...}` with `RetryActionStale` or
`RetryReloadRequired` (HTTP 409), or `RetryActivityUnavailable` (HTTP 503).
Unknown provider failures return a fixed unavailable response without exposing
their diagnostics. Stale actions require a fresh observation; reload-required
responses require a page reload. Clients must never fall back to Send.

`createConversationClient()` supplies `retryActivity()`, `retryNow(token)` and
`stopRetry(token)`. Mount `mountRetryActivity(footer, {client, conversationKey})`
explicitly; the returned controller provides `refresh()` and `destroy()`.
The footer belongs inside the application's transcript viewport, after its
message list and above the composer. The renderer owns only footer children;
the host retains message rendering, scrolling and anchors. Include
`conversation.css`. A hidden or dismissed notice reserves no height or margin.
The legacy `mountConversation()` retry controls are configured separately.

The notice retains confirmed counts and elapsed time during a running retry,
shows an uncertain start separately, and labels partial or unavailable metrics.
Countdown and exact active elapsed time use server observations plus monotonic
browser time. Terminal elapsed time stays frozen. Countdown ticks do not create
submissions or repeated screen-reader announcements. Visible notices poll and
refresh on focus/restoration; hidden pages suspend reads and timers. Refreshes
coalesce, and destroyed controllers ignore late responses. A lost action reply
triggers a read without repeating the POST. Destroy the controller before
mounting a different conversation.

Dismissal is browser-local, keyed by the exact conversation and chain pair.
Each dismissed result remains hidden independently, including after another
chain is dismissed or an older observation arrives. Reload preserves dismissal
when localStorage is available. If storage fails, dismissal still works for
this page, including conversation remounts. A new chain or different
conversation remains independent.
Dismissal performs no backend operation or preference change.

`submissionFailurePresentation(error)` returns `{message, uncertain}` for inline
delivery errors. Only explicit `error.notSent === true` establishes an unsent
message. Transport failures, HTTP 502/503/504, aborts and unknown errors remain
uncertain. The helper preserves the error and performs no request, retry,
storage change or receipt acknowledgement. The mounted composer retains input
and the original durable attempt on failure; a previously observed message or
accepted receipt takes precedence over a lost response. Retry that original
submission through the durable sender rather than generating a new identity.
The notice belongs to the original conversation, thread, attempt and action.
Acceptance or observation of that attempt clears the notice; unrelated
confirmations leave it unchanged. Clearing the notice does not remove a durable
retry record.
Changed draft text or attachment selections remain intact during reconciliation.

`formatTranscriptTimestamp(entry)` supplies the mounted interface's local clock
label, full timestamp tooltip and local calendar date for custom renderers.
It returns `text`, `title`, `dateTime`, `dateKey`, `dateLabel` and `approximate`.
Use nonempty `dateKey` changes to insert date separators without changing entry
order. Missing times return `Time unavailable` and empty date fields.
An optional second argument accepts `locales` and `timeZone`; the default is
the browser's locale and time zone, with a 24-hour clock.

`transcriptEntryCopyText(entry)` returns message Markdown, command and output,
file paths and patches, or other activity summaries and details. It reads the
entry's source fields, including loaded content hidden by a custom renderer.
`createTranscriptCopyButton(entry)` returns a native button using that helper
and the Clipboard API. Its copy icon changes briefly to a check or error icon;
accessible labels and tooltips report `Copied` or `Copy failed`. It
has the `codex-entry-copy` class and `data-copy-state` (`idle`, `copied` or
`error`) for styling. Create it with the current entry whenever the transcript
updates. The mounted interface places this button and the timestamp in a
bottom-right footer on every entry.

`createCopyButton({text, getText, label})` supplies the same control for other
content. Pass a string or callback as `text`, or a `getText` callback evaluated
on click. `getText` takes precedence. Set `label` to describe what is copied;
it defaults to `Copy`. The shared control uses the `codex-copy-button` class.

The client returned by `createConversationClient()` carries its effective
endpoint identity into `createDurableSender()` and `mountConversation()`. A
caller supplying that client does not have to repeat its path options; explicit
sender options must resolve to the same durable identity. A custom client that
does not come from `createConversationClient()` must supply a `basePath`,
`conversationPath` or `durableNamespace` when durable sending is enabled.

Custom interfaces can use `createConversationSync({eventsPath, read, apply,
onStateChange})` for conversation recovery. `read(signal)` returns a snapshot;
`apply(snapshot, {signal, isCurrent})` renders it. Check `isCurrent()` after
asynchronous rendering steps before changing the interface. The controller
provides `refresh()`, coalesced `scheduleRefresh(delay)`, `retry()`, and
`destroy()`. Call `destroy()` when unmounting. `live: false` disables background
polling and streaming; `eventStream: false` selects snapshot polling only.

A refresh cycle has a 35-second deadline and cancels unfinished sibling work
when it settles. A read adapter using `readConversationSteps()` may pass
the `renewDeadline` callback from `read(signal, {renewDeadline})` as its
`onAdvance` callback. This renews the deadline only while that read owns the
current cycle. The controller refreshes on reconnection,
focus, visibility, pageshow and network restoration, and every 60 seconds while
visible. It retries failures with backoff and detects stalled advertised
heartbeats. The event endpoint emits `ready` with `heartbeatIntervalMs: 20000`
and named `heartbeat` events every 20 seconds. The browser allows two advertised
intervals plus five seconds before treating a stream as stale. Existing message notifications
keep their format. Servers without this advertisement use snapshot polling.

Hidden documents close their stream, cancel current snapshot reads and stop
retry and watch timers. Returning to a visible document or restoring a page
starts one current recovery cycle. Late responses and callbacks from retired
cycles cannot replace data or change a newer cycle's status. These browser
changes leave the server observer, session execution and unsent drafts intact.

`createConversationSync()` also accepts `onPendingInvalidation()` and exposes
read-only `pendingInvalidationSupported`. The getter resets when the stream
closes and becomes true only after the current `ready` event advertises support.
The callback runs only for a named pending hint from that current stream.
With this capability, ordinary output respects the mounted UI's 15-second
pending-read freshness budget. Actual pending hints, local responses, manual
retry and reconnection force a fresh read. Invalidations during a current read
coalesce into one successor, and the older result cannot restore stale controls.
Without the capability, generic updates retain pending refresh behavior.
A due timer also refreshes controls when output stops. Pending and queue panels
retain their last rows while hidden and start fresh reads when restored. Current
deadline failures still show the normal retry notice.

GET client methods accept an optional `{signal}` and have a 35-second request
deadline. `reconcileQueue({signal})` also accepts cancellation; other mutation
methods retain their existing behavior. Cancellation of a request does not
prove that a server-side mutation failed. Keep normal durable receipt recovery.
`onStateChange` receives `status`, `lastSuccessAt`, `error`, and `httpStatus`.
`renderConnectionStatus(element, state, retry)` displays a connection notice
separately from conversation activity and leaves message controls usable.

Applications with a custom interface can use `createDurableAttemptStore()` as
the same verified persistence boundary. It supports a fixed compatibility key
or multiple attempts under an application-owned prefix, including application
context in the encoded attempt, and verifies every storage write and removal.
`createConversationClient()` also accepts an application-owned absolute
`conversationPath` when an existing endpoint must be retained during a
compatibility window.

Create one interactive `codex.Client` per App Server socket and share it within
an application process; use a separate observer for activity recording. Each
submission-ledger transaction takes an interprocess lock and
reloads the durable state before reading or updating it, so lifecycle tools can
cooperate with a long-lived server without losing attempts. Applications must
still serialize same-conversation App Server mutations through the shared
mutation lock supplied to the handler.

Applications can opt into prompt attachments with `Target.Attachments`. The
`AttachmentProvider` freezes a prompt from authorized file IDs before Send or
Queue, then decorates transcript and queue entries with `displayText` and
`attachments`. It must preserve the original `text` and submission digest.
Applications own storage, authorization, retention and safe deletion.

Attachment-aware queue deletion also requires `QueueDeletionCompleter`, which
`codex.Client` implements. Its completion callback updates the provider before
forgetting the durable deletion attempt. Editable browser surfaces use `POST /queue/reconcile` under the ordinary
mutation authority and lock before reading the queue. Recovery finishes only
recorded cancellations whose entries are already absent; it never deletes a
remaining entry. `GET /queue` does not perform cancellation recovery. Failed completion can therefore recover after a reload or restart.
`RequireSubmissionAttemptsResolved` reports pending deletions without changing
them. Retry a remaining deletion through its owning queue surface.

`NewUploadHandler` serves an application's `UploadStore` beneath an exact
HTTPS origin and base path. It supports file creation, offset and SHA-256 checked
chunks, completion, deletion and download. Each request resolves its scope
independently; eight chunk requests can transfer concurrently. Upload requests
have a two-minute deadline. Downloads use attachment disposition and stream
without loading the whole file. The store supplies limits and must enforce them
atomically across concurrent requests.

The shared `uploads.js` module exports `mountUploads`, `createUploadClient` and
`renderAttachments`. Serve `uploads.js` beside `conversation.js` and include
`uploads.css` when using a custom composer. `mountConversation` accepts an
optional `uploadBasePath`; custom clients pass attachment IDs to `message` as
its fourth argument, or `queueMessage` as its third. Durable sender `send` and
`queue` accept IDs as their second argument. A reload retains selection metadata;
resuming an incomplete upload requires reselecting and verifying the file.
Failed selections remain removable after a reload. Never-started and rejected
creations are removed locally; an uncertain creation is retried with the same
client identity before deleting its server file. Stores must recover existing
client identities before applying stricter rules to new uploads, and reject
creation with HTTP 400 or 413 only when that request did not create an upload. Other
errors retain the uncertain outcome. When deletion returns 404, an authorized
listing must confirm the file is absent or deleted before the browser clears its
selection. Hosts may use 404 for a temporarily unavailable scope. Browser storage
must confirm the updated draft before the card disappears; an already deleted
file cannot become ready again while its card awaits local removal.

`createUploadClient().list({signal})` accepts cancellation. Metadata GETs have a
ten-second deadline and preserve body-read cancellation; malformed successful
JSON is an error. File writes retain their existing outcome and retry rules.

`mountUploads()` loads metadata with one current read and capped retry backoff.
An HTTP 423 from the collection GET keeps file status pending and retries the
read on that backoff. Hosts should reserve that status for known contention on
the current scope. It supplies no listing and leaves the selection intact.
Brief network failures, timeouts, temporary 404s, rate limits and server
errors retry silently. If a read still fails after 30 seconds in the visible
composer, the error appears with **Retry file status**. Access errors
(401 and 403) appear immediately. Hiding the document cancels only
metadata reads and their retry timer; returning to a visible document or
restoring the page starts a fresh read. Hosts with a tabbed composer can start
with `metadataActive: false` and use `setMetadataActive(active)` to suspend and
resume the metadata read as the composer is selected. The last selection and
transfer receipts remain intact, and an older listing cannot undo a newer
selection, removal or transfer result. A successful retry updates composer readiness without reloading,
including when no files are selected. Draft-storage and configuration failures
remain visible and do not trigger write retries. Metadata recovery never repeats
upload creation, chunks, completion, deletion or message submission.

Upload names are untrusted display metadata. Render them as text, serialize
prompt references as JSON, and derive storage paths from application-generated
identities. Download responses use MIME filename encoding and attachment
disposition. Upload creation accepts at most 4096 bytes of valid UTF-8 JSON;
the store owns filename and file-size policy.
`mountUploads(root, options)` renders draft cards, a selection summary and errors
in `root`. The summary shows the selected file count and full total size in
binary units, plus the completed count while any file is unfinished. Completion
requires server acknowledgement. Paused, failed, missing and deleted selections
remain in the total until removed. A file awaiting removal stays selected; a
failed removal does not undo its completed upload. The summary is separate from
errors and does not change submission readiness. It disappears with an empty
selection. Submitted files are cleared from the composer without deleting them.
Pass `options.pasteTarget` to attach clipboard Files from a textarea's paste
event. File items take precedence over the clipboard file list, so browsers that
expose both attach each file once. Plain text and HTML retain native paste
behavior, including mixed text/file pastes. Clipboard text, URLs and paths do
not become files. Pasted files follow the same limits, upload retry and readiness
checks as selected or dropped files.
Pasted names are numbered from one before the last extension, for example
`image-1.png` and `image-2.png`. Extensionless names and dotfiles append the number.
Each original name has its own sequence under `storageKey`; counters survive
submission, removal and reload, and existing catalogue names seed the sequence.
Generated stems are shortened at Unicode boundaries to fit 255 UTF-8 bytes.
Selected and dropped names are preserved. Reselect the original file to resume
a numbered upload; its assigned name and upload identity stay the same.
The existing draft array retains optional `sourceName` metadata, and counters
use a separate `.clipboard-numbers` key in the same storage. Older bundles can
read these drafts, but require the file's assigned name when resuming a transfer.
Pass `options.controlsRoot` to put its + attachment menu beside your form actions;
omit it to keep everything in `root`. A separate empty card root is hidden.
`destroy()` removes the component's controls and listeners while preserving
adjacent host actions. The menu uses the browser's Popover API.

`cmd/codex-web-example` is a standalone reference application. It accepts a
trusted Unix socket, thread ID and working directory on the command line and
serves the reusable browser client on loopback. It rejects non-loopback listen
addresses and browser origins and is not an authenticated remote deployment.
Applications exposing the handler beyond a trusted local browser must provide
their own authentication before granting conversation capabilities.

## Conversation backend adapters

`conversation.NewBackendHandler(conversation.BackendOptions)` serves the same
routes and browser assets through independent types in `conversation/backend`.
The leaf package uses only the standard library. It contains presentation
values, operation interfaces and outcome/error types, without a native client,
runtime launcher or persistence implementation.

Implement `BackendResolver.ResolveBackend(ctx, request)` (or use
`BackendResolverFunc`) to return a trusted `BackendTarget` for every request.
The target contains:

- `Identity`: adapter kind, stable application scope, adapter-owned conversation
  ID, canonical directory and current execution generation. These are server
  values. A generation change must not create a new submission identity.
- `Operations`: independently nullable operation groups. `Verify` is required;
  the other groups describe supported reads, sends, queues, settings, responses,
  watches and observations. A missing group does not grant permission.
- `Capabilities`: the application's authorization grants, with its shared
  `MutationLock` and optional `Release` callback. Support and permission are
  checked separately. Unsupported neutral operations fail before dispatch.
- Optional `LookupSend`: an application-authorized passive reconciliation
  callback for the original `retry:true` message attempt. Its presence does
  not authorize fresh input.
- Optional model catalog, transcript presentation and attachment-preparation
  hooks, plus the existing application-owned retry providers.

The handler checks exact origins before resolving, validates the trusted target,
verifies it within the existing request budget and locks mutations before
dispatch. `Release` covers the complete request, including event streams.
Browser input cannot select a backend, native path, socket, scope or generation.
The compatibility JSON spelling `threadId` identifies the adapter's opaque
conversation; it does not require a Codex UUID. Neutral history cursors are opaque
strings of 1 to 5462 ASCII URL-safe characters (`A-Z`, `a-z`, `0-9`, `_`, `-`).
The raw query is bounded to 16393 bytes before parsing. Only one nonempty
`cursor` parameter is allowed; omit it for the newest page. The legacy
`NewHandler` keeps its exact 32-character cursor and 256-byte raw-query limits.
Adapters return `transcript_cursor_invalid` for malformed positions and
`transcript_reset_required` for a valid position whose history or identity changed;
an adapter with expiring positions can return `transcript_cursor_expired`.
Page identity, authorization and the 100-entry response bound remain unchanged.

Use `backend.SendRequest` to receive the original submission ID, prepared
message, host action context and retry intent. Return `Accepted` only with
acceptance evidence, `NotSubmitted` only with positive proof that dispatch did
not occur, or `Unknown` while the original outcome remains uncertain. Accepted
input need not have finished executing. Only positively unsubmitted attempts
may be retryable. Empty or unrecognized outcomes fail without granting resend
permission. The handler supplies no deduplication or recovery store; the
adapter must preserve immutable input and its original receipt across restarts.

When a target sets `BackendTarget.LookupSend`, the handler routes plain-mode
`retry:true` messages to passive recovery, even when `Capabilities.Send` is
false. The original text attempt uses `LookupSend`. A separate request-scoped
`LookupSendAttachments` callback enables recovery with the original ordered,
distinct attachment IDs and canonical caption, including an empty caption for
a file-only attempt. The adapter matches those inputs and the saved selection
against its retained attempt, then observes the original receipt. Recovery
never prepares, claims or hashes payloads. File retries require the separate
callback. A failed passive lookup never falls through to
`Operations.Send` on a failed lookup. `Accepted` requires a receipt for the same
browser attempt. The handler returns the receipt as supplied. `Pending` returns
`409 message_pending` with that attempt ID and an empty delivery mode. Targets
that omit `LookupSend` keep their existing send and retry behavior.

Backends that advertise `InputDelivery` accept `delivery: "steer"` or
`delivery: "followUp"` on message requests. Omitting `delivery` preserves the
backend's existing send behavior. A `409 message_pending` response with
`pending: true`, the original `clientUserMessageId` and matching `delivery`
confirms that the native runtime queued the input. It does not confirm delivery
or supply a turn ID. Keep the original message ID, text, attachments and delivery
mode while the adapter reconciles the pending operation.

An adapter can offer `BackendTarget.LookupDelivery` for text-only
`retry:true` requests with either delivery mode. This callback is independent
of fresh `Send` and `InputDelivery` capability. It checks the original mode,
message and saved selection before returning the original receipt or its
pending or unknown state. The handler rejects attachments before preparation
on this path, including on fresh mode sends to the same target. If a target
provides only `LookupSend`, mode-bearing retries are refused. Targets that
provide neither callback retain their existing delivery behavior.

`Operations.QueueRead` can expose backend-scoped, opaque queue entry IDs.
`QueueEntry.Editable` is optional and true only when the adapter permits
replacement of the displayed entry. A target can opt in to
`POST queue/mutate` with `Capabilities.QueueMutate` and
`Operations.QueueMutate`. Supply `action` as `edit` or `withdraw`, the
displayed `queuedSubmissionId`, a fresh `clientUserMessageId` and `retry: false`.
Send `message` for an edit and omit it for withdrawal.
`client.mutateQueue(attempt, {signal})` calls the same route.
Save the exact attempt before posting. To check delivery, resend it with
`retry: true` only. The optional `LookupQueueMutation` callback observes that
attempt independently of the current list and fresh mutation permissions.
Both paths use the message delivery outcomes. A 202 receipt must identify
the original browser attempt. The legacy queue writer, DELETE, reconcile
and start operations retain their separate capabilities.

`Page`, `Respond`, `PendingRevision`, `QueueCompletion` and `Activity` are
separate optional groups. Missing paging returns 501; missing activity returns
404. Token-bearing responses never fall back to unbound response methods.
Attachment-aware queue deletion requires completion support so the application
can retire attachment references before forgetting the deletion receipt.
New neutral targets without reconciliation support return 501; the old
constructor retains its attachment-free reconciliation acknowledgement.

`Operations.ProviderInfo` optionally implements `ReadProvider(ctx, Identity)` for the scoped `GET provider` route. The handler uses the current resolver, the `Read` grant and request cancellation; an absent operation returns 404. The browser reads it with `client.provider({signal})`. A response can retain provider and account identity when usage is unavailable. Omit unavailable numeric values rather than reporting zero, and never return endpoint URLs, credentials, private paths or credential hashes.

The legacy `Target.ProviderInfo` field forwards the same optional support. It does not change `Client` or the existing global provider endpoints.

### Optional assistant previews

A verified, read-authorized `PageReader` can set
`backend.TranscriptPage.AssistantPreview` on the newest page. The response
includes the entire current provisional set alongside the durable `entries`.
The adapter must hold publication authority through the response and provide
already authorized, redacted text. An overlay does not grant any operation.
The following overlay contains a single clipped item.

```json
{
  "generation": "opaque_scope",
  "revision": 7,
  "items": [{"itemId": "response/0", "text": "Good morning", "clipped": true}]
}
```

`generation` is an opaque token of 1–128 ASCII letters, digits, underscores,
or hyphens. Change it when source or publication authority changes or resets.
`revision` is a positive JavaScript-safe integer. It increases within a
generation as the set changes. Repeating a revision identifies the same set.
`items: []` explicitly retracts all previews. Omitting `assistantPreview`
also clears any visible previews when the newest response is current. The
adapter must omit the field or refuse the request when preview authority is
unavailable, and must discard results from revoked sources.

Each item uses the exact unique ID of its eventual `agentMessage` with no
`turnId`. IDs may be up to 256 UTF-8 bytes and must be nonempty and free of
control characters. Each text may be up to 16 KiB of UTF-8. The overlay has a
100-item and 512 KiB encoded JSON limit. Optional `clipped: true` marks a
bounded preview. Only the application's existing `PresentTranscript` hook
can add `html` for the preview. It must sanitize the rendered Markdown before
returning it. Without that decoration, or when it exceeds the wire limit, the
browser renders plain text.

Older and repair pages continue to update durable history through the opaque
cursor and carry no overlay. The legacy `thread` response also omits previews.
Cursor expiry can leave the newest preview visible. Reset, authority loss
and removal clear provisional rows. A matching durable row takes precedence
over its preview, while historical rows keep their existing occurrence keys.

`mountConversation` presents previews automatically. Custom embeddings can
keep reading `history.entries` and `history.rows` for durable consumers, and
use `history.displayRows` for presentation. Capture `history.previewVersion`
before the newest request and pass it as the third argument to
`history.applyNewest(page, now, version)`. A `null` update means the response
is obsolete and the embedding should skip applying it.

Capture `history.previewSourceVersion` with an Older or repair request. It
changes when the history is cleared or a known preview generation is replaced.
`history.clearAssistantPreview()` removes the display and fences outstanding
newest responses, even when the overlay is already empty. It retains the
last-known source for pending historical reads. For example, an event stream
disconnect can clear the display while Older remains in flight. If a fresh
newest page returns the same generation, a reset from that Older read still
applies.

For an outstanding request that still owns the current thread, clear previews
on a 401, 403 or 404 regardless of source version. On
`transcript_reset_required`, clear previews if the captured source version
still matches. When a different source has been established, its previews
remain visible. Handle these clears before checking the durable
`repairVersion`. Render the retraction immediately and request a fresh newest
snapshot. Cursor expiry only invalidates the applicable durable cursor.

`readTranscriptPage` calls `onPageFallback` after a newest-page 404 or
paging-unavailable 501 and before the authorized legacy read. Check that the
read still owns the view and its captured `previewVersion` matches. Then clear
and repaint, and use the resulting version for that same request. On
suspension, cancel outstanding reads, clear the overlay and require a fresh
newest read on resume. On thread replacement or
teardown, retire the previous view's callbacks, cancel outstanding reads and
clear its history or discard it along with the presentation. Existing
terminal-only embeddings can keep using the durable rows and the existing
call signatures.

### Worker provider selection

`Operations.WorkerProvider` is an optional `backend.WorkerProviderClient` group;
the legacy `Target.WorkerProvider` forwards the same group without extending
`Client`. Grant `Capabilities.WorkerProvider` separately from transcript reads or
model settings. A missing group returns HTTP 501 with
`worker_provider_unsupported`; a missing grant returns 403. Support is an adapter
capability. Temporary provider failure does not remove support or select another
backend. Existing read-only provider information and settings routes retain their
contracts.

The shared handler and browser client expose:

| Route below the opaque conversation | Adapter method | Browser method |
| --- | --- | --- |
| `GET worker-provider` | `ReadWorkerProvider(ctx, Identity)` | `workerProvider({signal})` |
| `GET worker-provider/models?providerId=ID` | `WorkerProviderModels(ctx, Identity, ID)` | `workerProviderModels(ID, {signal})` |
| `POST worker-provider` | `ChangeWorkerProvider(ctx, Identity, change)` | `changeWorkerProvider(change, {signal})` |
| `GET worker-provider/operation?operationId=UUID` | `ReadWorkerProviderOperation(ctx, Identity, UUID)` | `workerProviderOperation(UUID, {signal})` |

`WorkerProviderState` contains the confirmed `revision`, `providerId`,
`defaultProviderId`, `inherited`, `model`, `reasoningEffort` and available
`choices: [{id, label}]`. Empty model/effort means unknown, not permission to use
a default. The opaque revision must cover the original worker incarnation,
effective selection/binding, authoritative model/effort and session/workspace
defaults affecting inheritance. A binding counter alone is insufficient.
Read results may omit an unavailable current provider from the choices without
pretending another provider is selected.

Only `GET worker-provider` can include `observations`. The optional object
can include local profile readiness, a frozen fallback tuple or null for
fallback off, the last completed route, and fallback Daybreak status.
Missing readiness or route evidence is omitted. The last completed route
comes from the live worker and can differ from its next-turn selection.
These observations have no effect on revisions, changes or operation receipts.

An empty `defaultProviderId` means the worker requires an explicit provider. In
this case `inherited` must be false, and `providerId`, `model` and
`reasoningEffort` must each contain a nonblank value. The handler supplies no
defaults.

A change contains a stable UUID `operationId`, `expectedRevision` and either
`providerId` or `inherit: true`. Optional `model` and `reasoningEffort` are pointer
fields in Go: omission preserves the authoritative current value, while explicit
empty/blank strings or null values are invalid. Model and effort changes are
explicit manual settings; applications implementing automatic routing must preserve the proven
source effort. The adapter resolves opaque worker identity and provider IDs to
trusted configuration, validates the complete target tuple and commits settings
and routing together. Browser input must never contain a native thread, socket,
endpoint, credential reference, working directory or source-settings authority.
The target-model read is authorized against that same worker and provider catalog
and returns ordinary picker choices without changing routing. The adapter can
reuse its existing provider catalog reader; shared UI does not implement native
provider mechanics.

Every request resolves and authorizes the current worker before any operation
lookup. The adapter reconciles a duplicate operation's original immutable request
and result before comparing its old revision with the current one. Reusing the
ID with changed intent returns `operation_conflict`; a new stale request returns
`stale_revision`. The shared handler deliberately does not perform an early
current-revision comparison. It retains origin, body-bound, identity verification,
request cancellation and mutation admission checks. The application owns the
outer switch locks and durable journal; return promptly after admission rather
than waiting for another turn while holding the HTTP mutation lock.

`WorkerProviderOperation` has `operationId`, `requested` (the original change),
`state`, optional public `reason` and optional confirmed `applied` state. States
are `pending`, `waiting`, `running`, `completed`, `failed`, `recovery_required` and
`cancelled`. Pending POSTs return 202; other results return 200. `completed`
requires the confirmed applied selection and all required settings projections.
Acceptance is not completion. Failure or cancellation does not imply rollback;
retain any committed destination and expose ordinary recovery. Once native intent
exists, lost HTTP acknowledgement keeps the same operation ID and immutable
request; it never authorizes a replacement switch.

When `applied.defaultProviderId` is empty, a completed operation must have the
same provider ID in `requested` and `applied`. Any model or reasoning effort in
`requested` must also match `applied`. For omitted settings, the adapter
verifies the applied values against the settings it recorded for the original
request. Leave those fields out of `requested`.

`backend.WorkerProviderError` maps bounded pre-admission dispositions
`stale_revision`/`operation_conflict` to 409, `invalid_target` to 400,
`operation_not_found` to 404 and `provider_unavailable` to 503. Unknown errors use
the existing fixed unavailable response. Public reasons, labels and requested or
applied fields must not include native IDs/paths, endpoint URLs or credentials.
Adapters preserve private causes separately and retain recovery records across
restarts. This interface adds no persistence schema or automatic fallback engine.

### Exact target model discovery

`Client.ListModels` keeps the ordinary picker request (`includeHidden: false`,
default configured provider). Trusted application callers can use
`ListModelsWithOptions(ctx, ModelListOptions{ModelProvider: providerID,
IncludeHidden: true})` for a configured target. Provider and visibility stay
unchanged through all cursor pages; malformed or repeated cursors fail. Native
Codex 0.172.0 supports this `modelProvider` argument. Other versions must validate
the exact generated request schema before using it. This call does not mutate
thread selection and is not exposed as an unrestricted browser catalog.

Use the returned `Model.Model` field for exact target identity, not display name
or `Model.ID`. `ResolveForkThreadSettings(models, source, requested)` already
requires one exact match and supported explicit reasoning effort. Passing the
proven source effort and only a replacement model preserves that effort, even
when the destination's default differs. Missing source effort, absent/duplicate
models and unsupported effort fail instead of substituting defaults. Hidden
metadata discovery does not prove live entitlement or successful inference;
applications must hold unavailable targets before native effects and verify
actual availability within their own authorized rollout.

`ProviderMetrics.Credits` carries reported credit availability and unlimited
flags, plus an optional string balance. It preserves false flags and reported
zero balances without parsing or rounding. A nil balance means no balance was
reported; an absent credits snapshot means no credit information was reported.
`ProviderUsage` continues to describe the read's availability and staleness.

`NewHandler(Options)` and the existing exported `Client`, `Target`, optional
interfaces, retry and upload APIs remain source-compatible. The legacy adapter
runs `TransformTranscript`, attachment observation and `PresentTranscript` on
the original native transcript/page before one forward projection. It preserves
private native citation metadata and callback order; attachment failure prevents
presentation. Queue observation likewise precedes projection. Neutral targets
can supply their own typed transcript callbacks; storage-specific decoration
belongs in their readers. The separate `NewUploadHandler` API is unchanged.

The legacy adapter retains the original native send/reconciliation behavior,
including retry preflight. The `SendAttempted` boolean is not an acceptance
result. Native typed delivery and prompt errors retain their causes through
adaptation, while the browser receives the existing bounded status/code fields.
This adapter layer does not change native protocol, catalog or receipt formats.

### Application-owned durable deliveries

Applications can expose a separate inbox through the optional
`backend.DurableDeliveries` provider and `Capabilities.DurableDelivery` capability.
Existing `message`, native `queue`, `SendResult` and `message_pending` contracts
remain unchanged. An unsupported inbox returns HTTP 501 with
`durable_delivery_unavailable`; it cannot select another backend.

`GET deliveries` returns a version-1 collection with opaque scope and selection,
`canEnqueue`, supported `deliveryModes`, display settings and outstanding or
actionable statuses. Reading saved statuses can remain authorized when new
admission is unavailable. The handler validates the provider's complete collection,
bounded to 20 outstanding entries and 100 recent terminal or retired entries,
before omitting successful `sent` entries. `GET deliveries/:clientUserMessageId`
still returns the original status and receipt, including for successful or older
inputs. An absent collection entry does not authorize resending.

`POST deliveries` accepts `{version: 1, clientUserMessageId, message,
attachmentIds, delivery, selection}`. The application derives the selection
digest from its saved target, settings and policy. It validates and pins files,
then rechecks local authority before committing the original immutable request.
Repeating the same request creates or retrieves that request, including after
response loss. Changed text, file order, mode or selection under the same ID
conflicts. IDs retain their exact lowercase UUID or compact 32-hex spelling.

HTTP 202 returns a `DeliveryStatus`, rather than a native receipt. Its `state` is
`queued`, `dispatching`, `pending`, `sent`, `not_sent` or `unknown`. Only `sent`
contains an exact native receipt. Queued acknowledges durable
application ownership; pending acknowledges native enqueue. Neither confirms
native consumption or completed execution. A confirmed `not_sent` result permits
an explicit new submission; `unknown` requires checking the original ID. The
provider retains unresolved records and duplicate-detection identities across
restarts, independently of browser tabs. It owns ordering, native dispatch claims,
pre-effect authority checks, recovery and attachment retention.

The optional `retired: true` field is valid only with `state: "unknown"` and no receipt.
The application may persist it only after its original receipt owner proves an
explicit retirement. It releases the ordering barrier and outstanding capacity
for distinct later inputs. The original remains Unknown, keeps its immutable
request and duplicate-detection identity, and is never dispatched again. Ordinary
Unknown continues to block. Exact-ID lookup remains available for retired entries
outside the recent window.

A definitive refusal before queue admission uses `DeliveryError.NotQueued`, a
`DeliveryNotQueuedProof` containing version 1, authenticated scope and the entire
canonical request. The provider must commit that negative identity in the same
transactional authority used by admission. Admit and Reject first resolve the
existing admitted or refused identity; changed requests conflict. A refused ID
can never enter the queue, including after restart or a late original POST.
The HTTP handler exposes `notQueued: true` and `proof` only after checking the
scope and exact submitted request. Authentication, authorization, syntax, storage
and transport errors alone do not establish this proof.

Resolve these routes separately from native operations. Their required verifier
authorizes local scope, and their mutation lock serializes local admission only.
Before the durable acknowledgement, they must not acquire a native-effect lock,
load or inspect a native worker, or read native history. The application performs
fresh execution authorization before any later native effect. The handler leaves
persistence and background dispatch to the application.

The shared client exposes `deliveries`, `delivery(id)` and `admitDelivery(input)`.
`createDurableDeliverySender` uses the existing verified browser store and exact
endpoint namespace, with an additional scope binding. It saves the original
request before POST and recovers a lost admission reply using that same request.
Only a matching complete negative proof clears a refused browser admission. The
draft and files remain for a later explicit Send with the current selection and
a new ID. A boolean alone, mismatched proof or generic error retains the original
saved request. The helper never automatically sends a replacement.

The mounted composer retains its selected scope and digest separately from status
polling. A changed digest blocks a new Send even when visible settings are
unchanged. Reload the page, or complete an explicit settings/mode save followed by
a fresh same-scope confirmation, to use a new selection. Failed or late reads
cannot confirm it. Saved original requests retain their existing recovery path.

`mountDeliveryStatuses` displays outstanding or actionable inputs with their status
and available actions. Call `present(status)` to validate a POST result against
the mounted scope, then `refresh()` to read the authoritative collection. Validated
`sent` results leave the list immediately; successful entries from older servers
are also hidden. This behavior does not depend on loaded history or browser
memory. Stored receipts and sending behavior are unchanged. Acceptance confirms
the input, not completion of the assistant's response. An older in-flight read
cannot overwrite the presented result. `destroy()` prevents late reads from
updating the view.

`observeTranscript(entries, scope, threadId)` remains a no-op returning `false`
for existing consumers. New consumers do not need to call it.

`mountConversation` opts in with `capabilities.durableDelivery: true`, preserving
legacy pending attempts on their original endpoint. It clears only an unchanged
submitted draft after the server owns the input; later edits remain intact.
The native `/message` retry contract remains unchanged: a missing original native
receipt does not authorize enqueueing a replacement.

## Development

Run the package checks with:

```sh
nix flake check --print-build-logs
```

The App Server protocol is experimental. This repository validates its request
corpus against committed protocol fixtures. Applications that package a Codex
binary must also validate this source against schemas generated by the exact
Codex build they deploy.

### Native state upgrade fixture

The tagged `TestNativeStateUpgrade0164To0165` checks the selected 0.164 to
0.165 upgrade with the same fixture described below. Its exact new native
SHA-256 is `647b0157e6472a793e0a0bd45bc44ef8ade673b6d8f3db4118260acda4976652`.
The retained `TestNativeStateUpgrade0163To0164` checks one disposable native
state transition from Codex 0.163.0 to 0.164.0. It uses synthetic Responses
traffic, private home and working directories, and client receipt storage. It
starts only one native version at a time. The upgrade phase checks that old
messages, project and thread identities, held queue order and send receipts
survive the upgrade. It then checks new messages and a fork across another
0.164 restart.

Set `CODEX_UPGRADE_OLD_BINARY` and `CODEX_UPGRADE_NEW_BINARY` to absolute
executable paths, with their exact `CODEX_UPGRADE_OLD_SHA256` and
`CODEX_UPGRADE_NEW_SHA256`. Hashes must match the reviewed values in the fixture;
missing or different binaries fail this explicitly selected test.
`CODEX_UPGRADE_CLIENT_REVISION` must identify the exact reviewed client commit.
Set `CODEX_UPGRADE_OLD_PROVENANCE` and `CODEX_UPGRADE_NEW_PROVENANCE` to the
corresponding source/patch receipt identities. These values are retained with
the result; the verification owner must supply them from actual package evidence.

After final independent review, run in the repository's Nix environment:

```sh
go test -mod=readonly -tags=codex_integration ./codex \
  -run '^TestNativeStateUpgrade0163To0164$' -count=1 -timeout=180s -v
```

Before probing the old reader, the fixture stops and joins 0.164 and copies
its complete private home and SQLite client receipts, including sidecars, to a
separate evidence directory. It then runs 0.163 last against the same original
path, performs public cold reads without inference, and records state-file
changes. The test prints the retained evidence directory. Upgrade and old-reader
results are separate; successful cold reads do not establish old-version write,
mixed-version or downgrade safety. Recovery remains forward-only.

## Ephemeral utility turns

`Client.RunEphemeralTurn(ctx, EphemeralTurnOptions)` provides the strict
utility contract for Codex 0.163.0. `Client.RunPromptedEphemeralTurn(ctx,
EphemeralTurnOptions)` provides a separate naming contract for raw Codex 0.164.0
and 0.165.0. The prompted helper also accepts the 0.172 and 0.177 Luna catalogs
described below. Each native release requires its own experimental schema
and native checks.
Both return `EphemeralTurnResult{Text: ...}` for one completed final answer and
share the bounded private runner, sink, fixed restrictions and cleanup/retry
proof. These Go APIs accept trusted application inputs; no browser route selects
their socket, paths, model or restriction settings.

Native tools can remain advertised and available under the prompted contract.
It makes no guarantee about native tool registration, tool attempts or their
effects. Naming instructions must treat only the supplied request as data,
prohibit tools, file reads, commands, browsing, delegation and questions, and
require only the name JSON. Those instructions guide the model; they are not
an enforced security boundary. Both entry points still reject interactive server
requests and questions through their private sink. Do not give naming a workspace
cwd, attachments or team context. The consuming runtime verifies the exact native
executable; the strict 0.163 contract is not supported on raw 0.164.

`ModelProvider` optionally selects a trusted provider ID on `thread/start`.
The helper requires the server to confirm that provider before `turn/start`;
a missing or different provider fails with `ErrEphemeralServer` without sending
the prompt for inference. An empty value uses the native server's default.
Callers with their own provider selection must resolve and pass it on each call.

The strict 0.163.0 profiles use `Effort: "low"`, with either
`Model: "gpt-6-luna"` or `Model: "gpt-5.5"`. Prompted naming accepts the retained
0.164.0/0.165.0 catalog or the exact 0.172.0 or 0.177.3 resource. It supports only
`Model: "gpt-6-luna"` with `Effort: "low"` or `Effort: "high"`. Each requires its
matching immutable catalog below. Other pairs fail with
`ErrEphemeralSettings` before connecting. The server's `model/list` must also
advertise the exact requested
effort before the helper creates a thread; it never substitutes another effort.
The caller runs a dedicated utility App Server with the selected profile
catalog at startup. The profile must use direct tool mode. The helper cannot
certify an arbitrary daemon. Model names and `model/list` alone do not
establish tool mode: an ordinary dynamic catalog can refresh that hidden field.

Options require one of those exact pairs, explicit nonempty `Instructions`,
UTF-8 text `Input`, and a JSON-object `OutputSchema`. `Directory` is an empty,
canonical absolute directory owned by the application user, with mode 0700 and
a private parent, outside workspace/project trees. `InstructionFile` is a
separate canonical absolute regular mode-0600 file in private application
state outside that cwd. It must have one hard link and cannot be a symlink. Write
exactly `[]byte(codex.EphemeralInstructionFileContent)` to this unique per-call
file and keep its path and bytes unchanged through teardown. The helper verifies
the exact length and bytes before connecting, with a bounded read. Empty,
whitespace-only, altered, unreadable or unsafe files fail with the static
isolation error. A neutral filename such as `instructions.txt` is suitable;
the API imposes no filename convention.
The application provisions and removes its scratch state; the helper creates
no files. Keep project configuration, AGENTS and skills out of that state.
Empty-file callers of this unreleased API must update together with the provider
dependency; there is no legacy empty-file fallback.

`ModelCatalogFile` is a canonical absolute regular read-only file containing
the selected profile catalog, at most 1 MiB. GPT-5.5 uses the full unchanged
original Codex 0.163.0 catalog, SHA-256
`943ca7fe1d19ed019054158303f0dbbd80b3bef43b3aa425a71aa7cb3fb52c2b`.
GPT-6 Luna uses `codex/ephemeral_luna_models.json`, SHA-256
`049042aaadcf2f19722fa1e893f926d2bdbd4d0ff092d80704ff4256e2a45fb1`.
It contains the original Luna metadata
with `tool_mode` set to `direct`, `experimental_supported_tools` emptied and
`use_responses_lite` set to `false`. Full and derived catalog bytes are identical
in Codex 0.163.0 and 0.164.0; their separate provenance records describe that
shared content. Codex 0.165 adds only GPT-6.1 Terra to the full catalog
(SHA-256 `1384625c0b6b3e67d3c60da29becea2b017f2c283fc1e2d05b8edafb4698eb10`);
its derived Luna resource remains byte-identical. The strict full-catalog fixture
remains at 0.163.

For 0.172 and 0.174, the prompted helper accepts the separate
`codex/ephemeral_luna_models_0172.json`: 62,432 bytes, SHA-256
`8e13505e9735049a6fd25579d30525bb8c3a1d016b00d9a0cdf98d804fa579b8`.
It derives from upstream tag `rust-v0.172.0`, commit
`3d86e43b075adeba2193ec5c22ac92f55afd82e6`, whose full catalog is 667,893 bytes,
SHA-256 `d50b6749506d97e5f334dbabcb666eb1689f423cf3e88cfabdcf3c536b873068`.
Upstream tag `rust-v0.174.0`, commit
`2d42293d1d32079068f1e4ed8aa70fdbf146ec01`, has the same full and derived
catalog bytes, so it reuses this resource and has separate provenance.
The same three transformations preserve all other selected-source Luna metadata,
including its updated priority and model messages. The refresh helper verifies
both exact catalogs before writing the new resource and provenance. It leaves
strict and retained prompted catalogs and provenance unchanged. Only the prompted
helper admits this new resource; strict model/catalog pairs remain unchanged.

Codex 0.177.3 adds GPT-6.3 Astra and changes Luna's priority. The full catalog
from upstream commit `58a34cdec07973026e933ce8ee6d436df11d22b9` is 738,512 bytes,
SHA-256 `46a084eb29fd60c0c70794695f30cf0a427f02622e5c5888001bd010de64d8cb`.
The same three transformations produce `codex/ephemeral_luna_models_0177.json`,
62,432 bytes, SHA-256
`6ee3502083c2d11d597e370823db0ea850a77c56b621d9ea07fff7e87214814a`.
Only the prompted helper accepts this additional catalog.
Codex 0.180.0 (commit `cc8ab2ea5654c15673ca3095fee461c88429a0c3`)
has the same full catalog and uses the same derived Luna file.

Hash validation proves catalog content, not the native release, tool behavior or
model availability. The consuming runtime must select and verify its exact
executable. Source checks and fake transports do not establish native naming
compatibility; 0.172 and 0.174 require their matching experimental-schema and
native checks. The
retained 0.163/0.164 native fixtures use the standard Responses shape. Strict
0.163 requires top-level `tools: []` and no
`additional_tools` input role; the prompted 0.164 fixture records actual native
tool schemas. Both releases send explicit base
instructions as the first developer message in `input`, rather than a top-level
`instructions` field. The native fixture checks that exact role, position and
text independently of ordinary user input. The derived Luna metadata removes
the model-selected code executor, async questions and clock selection; it does
not remove every native 0.164 tool. Catalogs are bound to their model; they
cannot be interchanged. Normal conversation catalogs remain unchanged.
GPT-5.5 availability
depends on the provider; ChatGPT sign-in no longer offers it after its
[retirement](https://developers.openai.com/codex/models/).
Supply an immutable resource for the utility daemon's entire lifetime; resolve
package links before passing its path. This public metadata file does not use
the private instruction file's ownership, mode-0600 or hard-link rules. Missing,
writable, oversized or mismatched contents fail with the static isolation
error before connection.

Launch the pinned native utility App Server with
`-c 'model_catalog_json="<canonical-catalog-path>"'` before `app-server`,
and use `--strict-config`.
That startup setting selects the native static models manager. Do not set it
only in thread config or write it into user config after startup: those paths
cannot replace an existing dynamic manager. Before thread creation, the helper
requires `config/read` to return the exact catalog path and
`origins["model_catalog_json"].name.type == "sessionFlags"`.
`includeLayers` remains false; origins are still present. User/project origins,
missing metadata and managed overrides that obscure the startup origin fail
closed. No caller-supplied hash, config map or assertion bypasses this check.

The context must have a finite deadline. Input is limited to 64 KiB;
instructions and schema to 16 KiB each; final text to 16 KiB. Each JSON frame is
limited to 256 KiB, the call to 256 envelopes and 1 MiB of received JSON, and
provisional completion/error events to 32. JSON depth/node limits and duplicate-key
rejection apply to schemas and consumed envelopes. Model discovery permits at
most eight pages of 100 entries, with bounded nonrepeating cursors. Overflow,
missing settings and model substitution fail the call.

Each call copies only the trusted socket and client identity into a new private
connection. It uses the existing initialization and generation-bound transport,
then captures effective config and managed requirements, verifies the requested
model/effort, and starts one ephemeral thread/turn. It does not copy parent
instructions, roots, observers, activity recording, watchers, question timers
or submission state. It does not use normal Send/Resume/Subscribe/history
helpers, reconnect, repeat a turn or adopt an uncertain thread.

The fixed policy in `codex/ephemeral_policy.json` disables file/command/image,
web/app/MCP/skill/plugin, delegation, memory/goal and hook tools. Both starts
supply empty execution environments and runtime roots, read-only sandboxing and
never approval, plus explicit instructions and both private instruction-file
overrides. The pinned server loads both files before applying instruction
precedence and rejects empty contents. `EphemeralInstructionFileContent` is
`"Preserve the current utility task and its explicit instructions.\n"`. Explicit
base instructions remain authoritative. The fixed file text supplies the compact
prompt when the empty inline `compact_prompt` is trimmed away; compaction remains
available. Both private overrides replace inherited model and compact-file text.
The application owns the file and must keep it unchanged throughout the call.
Configured MCP names are captured once for the private cwd and disabled as
literal nested map keys, including names with dots. Unreadable inventories,
conflicting managed requirements and required hooks fail before inference.
The helper has no caller-controlled config/tool options.

Global user instructions remain trusted serving-instance policy. Operators
must pause/stop naming through existing service/package procedures before
changing MCP configuration; fresh calls then capture all newly configured
names. This boundary does not cover deliberate administrator reconfiguration
during a call. No shared config lease or Codex-home rewrite is performed.

The private sink rejects server requests before ordinary prompt admission,
activity, notices or timers. An actual question request receives JSON-RPC
`-32601` with the fixed message
`Questions are unavailable for ephemeral utility turns`; other requests receive
a fixed unsupported-request error. Either fails the utility. Metadata-driven
async questions are started/completed agent-message notifications with no
request ID: they immediately fail the utility without a fabricated reply or UI
admission. A later answer cannot restore success. The supported original Direct
profile and fixed restrictions expose no model tools, including clock, async
questions or JavaScript exec/wait. A hidden tool dispatch must still fail at
the native registry; an empty advertised list alone is not isolation proof.

Success requires the exact connection generation, thread and turn, successful
`turn/completed`, and exactly one completed agent message with explicit
`phase: final_answer`. Commentary and streamed partial text are excluded; an
unknown/missing phase is an error. Duplicate evidence for the same final item is
accepted only when its ID/text agree. Conflicting final items fail.

An owned `error` notification with boolean `willRetry: true` is native retry
progress. The helper keeps waiting on the same turn and original deadline;
it neither interrupts nor starts another attempt. Error notifications require
the pinned `ErrorNotification` shape, including an error object with a string
message and exact thread/turn identities. Early errors share the bounded
provisional event buffer until the start response confirms identity. An error's
IDs cannot authorize success or a fresh start. Malformed or foreign errors
fail closed. Remote messages and diagnostic details never enter returned errors.

`CanRetryEphemeralTurn(err)` reports whether a failed call carries private proof
of a transient failure, stopped execution and successful cleanup. It follows
caller error wrapping and preserves the existing `errors.Is` categories;
bare `ErrEphemeralServer` and unknown errors return false. The helper itself
still makes one call. Applications own any fresh attempt, its cap, backoff and
original absolute deadline.

Terminal retry candidates are `serverOverloaded`, `internalServerError`, and
typed `httpConnectionFailed`, `responseStreamConnectionFailed` or
`responseStreamDisconnected` with absent/null status or HTTP 408, 500, 502, 503
or 504. `responseTooManyFailedAttempts` requires one of those explicit status
codes. Code `other` also qualifies when its message is exactly
`stream disconnected before completion: Codex is at capacity, please try again later`.
`IsCapacityFailure(code, message)` recognizes this exact pair and typed
`serverOverloaded`. It does not normalize text or reclassify other permanent,
quota/rate-limit, unknown or stream failures. Classification does not rewrite
the raw native error, prove stopped execution or authorize a retry. A typed
temporary dial failure before thread creation can qualify too. A missing runtime
cannot.

After `willRetry: false`, a transient candidate waits for the exact owned
`turn/completed` with failed/interrupted status before teardown can authorize
a fresh call. An exact failed completion can also supply its own classification.
A later successful completion cannot restore a terminally failed attempt.

Once a turn has settled, contradictory or malformed turn or item events and
interactive question metadata permanently revoke that call's retry eligibility.
A duplicate failed completion preserves eligibility only if its validated status,
error and item evidence agree. JSON key order and unrelated timestamps do not
matter.

The helper detaches the private connection at the matching generation, then
closes it and waits for its reader within the original cleanup deadline. It
validates frames already read before making the final success or retry decision.
After a connection starts, an unexpected disconnect, missing reader or failed
join prevents retry.

An error event, interrupt acknowledgement, unsubscribe or socket close alone
does not prove stopped execution. Lost start replies, ambiguous ownership,
cleanup failure and cancellation/deadline expiry always prevent retry.

The helper reserves at most 250 ms within the original deadline for cleanup.
It interrupts only an owned exact turn on failure, unsubscribes only a known
exact thread, and always closes the private connection. A turn with confirmed
completion and acknowledged start needs no interrupt. After issuing its one
turn/start, a matching early turn or item notification may establish the turn
ID for interruption if the response is lost. That identity cannot authorize
success; foreign or contradictory identities prohibit interruption. Unsubscribe
alone does not stop an active turn. Cleanup never extends the caller's hard
deadline or archives/deletes persisted threads. A lost start response returns
an error. `ErrEphemeralIsolation`, `ErrEphemeralSettings`,
`ErrEphemeralProtocol` and `ErrEphemeralServer` carry static safe messages;
caller cancellation/deadline remains detectable with `errors.Is`. Unsubscribe
does not promise immediate native thread unload. CodeModeOnly models are
excluded because their yielded cells can survive completed turns and the pinned
public protocol has no scoped stop/join operation for them.

Native ephemeral mode omits resumable conversation storage. Codex's separate
SQLite diagnostic logger can retain plaintext utility input and thread/turn
identities in `logs_2.sqlite`. Codex 0.164.0 uses the configured SQLite home
unless `log_dir` is explicitly configured without a managed `sqlite_home`
requirement; in that case, diagnostic logs use `log_dir`. The helper keeps
that local logger enabled. Codex 0.163 prunes rows older than ten days at
startup. Codex 0.164 maintenance immediately prunes the current log database and
any existing legacy log databases, then repeats periodically. It starts with a
ten-day retention window and shortens that window when occupied pages exceed
64 MiB. SQLite reuses freed pages, so this is neither a file-size
limit nor a guaranteed erasure deadline.
Application operational logs and normal conversation history have separate
retention contracts.

Fake-transport tests verify client behavior, not model-action isolation.
`test/codex_protocol_contract.py` includes every literal utility call site and
consumed shape. Separately validate fixed restriction keys/types with
`test/codex_ephemeral_config_contract.py` against the exact candidate's
`codex-rs/core/config.schema.json`.

After mandatory independent review, the tagged
`TestEphemeralProtocolIntegration` exercises strict Codex 0.163, and
`TestPromptedEphemeralProtocolIntegration` exercises prompted raw Codex 0.164.
Both use a local mock of the built-in OpenAI Responses provider and retain the
binary's model catalog and built-in provider capabilities. The mock returns HTTP 426 for valid
WebSocket upgrades, so the native server selects its supported HTTP Responses
fallback. Plain GET remains 404; inference must reach the mock through real
POST requests. This covers native HTTP/SSE behavior. Successful WebSocket
framing, continuation caching, reconnects and hostile tool delivery over
WebSockets require separate coverage. Release verification also requires a
positive model call using the serving instance's unchanged transport settings.

The control conversation must prove sentinel/tool eligibility. The strict
fixture inspects empty advertised schemas and hostile dispatch, including
rejected clock and async-question names. The prompted fixture records the
actual tool schemas and does not require absent native handlers or run the
strict hostile-dispatch assertions. Separate labelled controls temporarily enable
actual-ID questions to verify rejection and cancellation. The fixture also
checks early events, cancellation/disconnect and an ordinary concurrent client.
The lost-turn control holds synthetic inference open while withholding the
turn/start response. It requires exact interruption using an identity observed
by the helper and actual provider cancellation. The disconnect control cuts the
private transport after a matching live provider request is held. It requires
`ErrEphemeralServer`, no retry, completed proxy cleanup and ordinary-client
continuity within the original call budget. Provider-stop
observations are recorded separately: socket closure does not prove inference
stopped, and IDs seen only by the proxy give the helper no cancellation authority.
The fixture must still stop and join its owned native processes.

The fixture inspects pinned-source goal/memory stores and persistent synthetic
state, using private Linux user/network/mount/PID namespaces with nftables egress
restricted to the mock provider. The test process is namespace init. It verifies that private
ownership before each namespace-wide signal, waits for both native process
owners, then reaps adopted descendants until ECHILD proves the domain empty.
An ordinary completed turn can leave background writers, so the fixture proves
ordinary eligibility before this stop/join boundary, restarts the same profiles
and home, reads the persisted control thread, and captures one seeded baseline.
Persistence inspection permits rows only in the exact native diagnostic table
after validating its pinned schema. Markers in other tables or files still fail;
goal and memory records retain their full equality checks.
It cannot silently fall back to host networking or deterministic-only completion.

Explicit invocation requires absolute `CODEX_EPHEMERAL_TEST_BINARY`, its reviewed
`CODEX_EPHEMERAL_TEST_SHA256`, exact `CODEX_EPHEMERAL_TEST_SOURCE` (`codex-rs`),
and executable paths `CODEX_EPHEMERAL_TEST_IP`, `CODEX_EPHEMERAL_TEST_NFT` and
`CODEX_EPHEMERAL_TEST_SQLITE`. The host must permit unprivileged namespaces and
the private firewall/mount operations. Missing prerequisites or a different
binary fail the test. These fixture prerequisites are not production runtime
dependencies. Run the non-model ownership control first in the repository Nix
environment after review. It verifies detached and orphaned descendants in two
start/stop cycles. Proceed to the native protocol fixture only if it passes:

```sh
go test -mod=readonly -tags=codex_integration ./codex \
  -run '^TestEphemeralNamespaceOwnershipIntegration$' -count=1 -timeout=180s
go test -mod=readonly -tags=codex_integration ./codex \
  -run '^TestEphemeralProtocolIntegration$' -count=1 -timeout=180s
```

A passing schema or fake-transport check does not authorize live use. Record the
exact binary/profile/model identities and the selected contract's executed
acceptance evidence before enabling a deployment that uses either helper.

For strict 0.163 Luna profile acceptance, run that same native hostile-dispatch
suite with
`CODEX_EPHEMERAL_TEST_MODEL=gpt-6-luna` and `CODEX_EPHEMERAL_TEST_CATALOG` set to
the canonical immutable `codex/ephemeral_luna_models.json` path from the reviewed
provider revision. The default invocation retains the original GPT-5.5 profile.
Both runs must prove empty tool exposure and rejection of model-emitted calls;
fake-client tests do not establish native dispatch isolation.

For prompted naming, select the reviewed raw 0.164 binary/hash/source with the
same namespace prerequisites. Set `CODEX_EPHEMERAL_TEST_MODEL=gpt-6-luna` and
`CODEX_EPHEMERAL_TEST_CATALOG` to the canonical immutable Luna catalog. After the
namespace ownership control passes, run:

```sh
go test -mod=readonly -tags=codex_integration ./codex \
  -run '^TestPromptedEphemeralProtocolIntegration$' -count=1 -timeout=180s
```

For raw 0.165 use `TestPromptedEphemeral0165ProtocolIntegration` with that
release's exact binary/hash/source and the same immutable Luna catalog. The
0.164 selector remains available for retained installations.

For the selected packaged 0.172 binary, use
`TestPromptedEphemeral0172ProtocolIntegration`. It requires executable SHA-256
`f73aeb0f2b64a1b8ad9b45705722ad9fd34fc1a59ea3ed08460a010766fc7dcd`
and exact version output `codex-cli 0.172.0`. Supply its matching source through
`CODEX_EPHEMERAL_TEST_SOURCE`; the fixture checks the full source catalog hash
documented above. Set `CODEX_EPHEMERAL_TEST_MODEL=gpt-6-luna` and
`CODEX_EPHEMERAL_TEST_CATALOG` to the canonical immutable
`codex/ephemeral_luna_models_0172.json`. This selector requires the exact
62,432-byte 0.172 catalog; retained older Luna catalogs cannot satisfy it.
The namespace, tool and ownership prerequisites remain the same. Before running
it, validate the full consumed-protocol corpus against experimental schemas
generated by that exact executable, and the fixed config policy against its
matching source. Those checks establish protocol and configuration compatibility;
native naming, provider behavior and tool effects still require their own
executed acceptance evidence.

For the selected packaged 0.174 binary, use
`TestPromptedEphemeral0174ProtocolIntegration`. It requires executable SHA-256
`76b6b93cf41c2733651133b109914e6cccb80a5e782564ee26e7c39e7590a186`
and exact version output `codex-cli 0.174.0`. Supply the matching source and the
same immutable `codex/ephemeral_luna_models_0172.json` resource. The fixture
checks the exact 0.174 source catalog hash and all retained namespace, ownership,
request and teardown prerequisites. Generate and validate the 0.174 experimental
schemas and matching config policy before running the native selector.

For the packaged 0.175 executable, run
`TestPromptedEphemeral0175ProtocolIntegration` with the same catalog and
the matching 0.175 source and experimental schemas. The fixture checks version
`codex-cli 0.175.0` and SHA-256
`27c5550bc39d2f4a424cc5ab9220392c2e54bca4f0ebe56dc06b9fe802e87b59`.

For Codex 0.177.3, select `TestPromptedEphemeral0177ProtocolIntegration` with
the 0.177.3 source, experimental schemas and `ephemeral_luna_models_0177.json`.
It requires `codex-cli 0.177.3` and executable SHA-256
`a7a026cc54e2270db709f2e2f4420eb62c3e2fc3000c077b3044127e49abcfd8`.

For Codex 0.180.0, use `TestPromptedEphemeral0180ProtocolIntegration`
with the 0.180.0 source and experimental schemas. Use the same
`ephemeral_luna_models_0177.json` catalog. The executable must report
`codex-cli 0.180.0` and have SHA-256
`6c6ce675ad79835782c8fc18ec73e381977859a5ecc02b3d15b8d5fe1212e813`.

This fixture checks fixed-request defenses, actual tool-schema observation,
owned final output, native retry progress, terminal retry proof, question
rejection, cancellation and namespace/process teardown. It does not establish
model adherence to naming instructions with a real provider or native tool-effect
isolation. The consuming application's positive naming canary uses its exact
packaged child and instructions within its original naming deadline.

### Native provider-fork reference fixture

`TestNativeProviderFork0172` exercises ordinary A-to-B-to-A history forks through
the real client and the official complete Codex 0.172.0 musl release. Each fork
creates a new native thread ID. Synthetic Responses endpoints inspect inherited
user and assistant messages in model requests, provider routing while another A
conversation runs, paginated history and retained settings. The fixture also
checks provider mismatch on a loaded same-ID resume and invalid or in-progress cutoffs,
managed provider requirements, and continuation after a same-version restart.
It stops at the first unexpected failure.

Each fresh root receives one public `Client.SetName` call with its private
fixture name: `N172 A0`, `N172 Aother` or `N172 managed-A`. Naming is an explicit
metadata operation; persisting a rollout alone does not establish its metadata
index. After acknowledgement, the fixture requires the exact thread ID, working
directory and saved name, paginated history mode, and successful, explicitly
empty turns and items pages. A lost or failed naming response or failed validation
stops the fixture before sending, without retry. Every marked turn then uses
ordinary `Send`, and later history checks still require pagination. This private
initialization does not establish the production portal's fresh-send or
uncertain-result recovery compatibility.

For a B override on the still-loaded A root, the fixture requires the client's
exact requested-B/effective-A mismatch and undecoded result. Provider counts,
complete history, thread identity, settings and policy must remain unchanged
across the request. Before and after lifecycle observations use `thread/resume`
with only `threadId` and `excludeTurns`, so they do not reapply expected settings.
This covers a loaded rejoin; cold-resume behavior needs separate evidence.
The unavailable-provider case uses `thread/fork` to exercise native configuration
resolution and requires the exact invalid-request error. Other native refusal
checks retain their strict error requirements.

To check a requirement that fixes the provider to A, the fixture requests B once
through `config.model_provider` and omits top-level `modelProvider`. This supported
configuration form lets the same public client decode the native response and
its exact child ID. The response must identify a new, nonancestor child of the
requested source with provider A, the requested model, `high` effort, the same
working directory, `never` approval and read-only sandboxing.

The fixture reads that child's complete paginated history and compares it with
the source. Source identity, settings, policy, history and provider counts must
remain unchanged. It sends nothing to the child. An error, uncertain reply or
failed read stops the check without searching stored threads or retrying. The
separate top-level client guard and native refusal checks remain required.

This fixture tests upstream behavior. Acceptance of a consuming workspace's
package and portal binding/recovery behavior requires separate checks against
its selected packaged runtime. Packaging fixes from numtide/llm-agents.nix remain
compatible with that requirement; custom Codex provider, TUI or settings behavior
changes are outside this fixture's reference contract. It invokes neither the
daemon/updater commands nor a real model service.

Supply absolute `CODEX_PROVIDER_FORK_PACKAGE`, `CODEX_PROVIDER_FORK_BINARY`
(the package's `bin/codex`) and `CODEX_PROVIDER_FORK_IP` paths, the measured
`CODEX_PROVIDER_FORK_SHA256`, the exact reviewed
`CODEX_PROVIDER_FORK_CLIENT_REVISION`, and nonempty artifact
`CODEX_PROVIDER_FORK_PROVENANCE`. The reference archive SHA256 is
`40e15ab97830b71a642a4b7328ca4c301bf0b5e0faafe68aaa6e1a94b04ff15f`;
its `bin/codex` SHA256 is
`ad83b94c093f0cdd8176a6bc8005a461bdf23a759863e157d40f562b8a9d664d`.
Retain the complete package and record its acquisition and signature-verification
status. Matching digests alone do not establish signature verification.
Missing prerequisites fail the selected test rather than skip it.

Run the quick controls in the repository's Nix environment before independent
review:

```sh
go test -mod=readonly -tags=codex_integration ./codex -run '^TestNativeProviderFork0172Projection$' -count=1
go test -mod=readonly -tags=codex_integration ./codex -run '^TestEphemeralIntegrationNamespace(OwnershipGuard|Stop)$' -count=1
```

After the required review, run the native fixture:

```sh
go test -mod=readonly -tags=codex_integration ./codex -run '^TestNativeProviderFork0172$' -count=1 -timeout=180s -v
```

The fixture reuses private user, network, mount and PID namespaces, a private
`/etc`, synthetic homes and an allowlisted child environment. Only loopback is
enabled. Its native context has a 150-second deadline, individual RPCs and turns
have 20 seconds, and startup has 10 seconds. Cleanup joins native process owners
and reaps the namespace within the existing stop bound. Test output records
phases, settings, thread IDs, request counts and process-join evidence; private
synthetic request captures remain at the printed path. Pure assertion controls
test the fixture's validation, not native semantics. This fixture does not cover
queue, tool or goal transfer, terminal reattachment, downgrade or portal recovery.

## Web citations

Assistant transcript entries can include `citations` and `citationsPending`.
Each citation has `start` and `end` offsets into the original `text`, measured
in UTF-8 bytes, and zero or more `sources` with `url`, `title` and a message-local
`number`. `unavailable` marks a missing source; `incomplete` marks an unfinished
token. The original `text` is never rewritten. Consumers without citation support
can ignore these optional fields.

The client recognizes web-tool citation tokens outside Markdown code and reads
source records from MCP results, including `_meta.raw_messages` records of type
`sonic_webpage`. It does not require output-text annotations. Only absolute HTTP
and HTTPS destinations without embedded credentials are accepted. Sources sharing
the same URL share a number within the message.

`codex.CitationMarkdown` substitutes ordinary numbered Markdown links for the
normalized spans. Applications must sanitize their rendered HTML. The browser
exports `createCitationMessage` for DOM rendering and `citationCopyText` for
copying Markdown links; the standard conversation view and Copy message control
use these helpers. Code examples and unrelated private-use characters remain
literal. Completed references without sources show `[source unavailable]`.

Missing sources are recovered asynchronously through passive paginated history,
starting before the cited message and continuing through earlier turns. Lookup
workers yield after bounded work and continue on subsequent reads. Cache entries
are scoped to the thread, connection generation and rollout identity; they are
not durable state and require no migration. A pending lookup reports
`citationsPending`; the standard browser retries the affected page with backoff.
Hosts using a custom transcript view should retry pages with pending references
and merge updated entries by their existing turn/item identities.

### Application-owned delivery v2

An application can negotiate `Capabilities.DurableDeliveryV2` and provide
`Operations.DeliveriesV2` for the scoped delivery routes. The application
advertises its capability to the browser. The browser can use
`deliveriesV2`, `deliveryV2`, `admitDeliveryV2`, and `dropDeliveryV2`
on the existing conversation client. After obtaining the stable inbox scope,
pass it as the `scope` option to bind subsequent results. V1 applications
continue using their existing provider, capability, and response format.

V2 POST takes the captured `clientUserMessageId`, `message`, ordered
`attachmentIds`, `selection`, `mode`, and `version: 2`. Modes are `send`,
`steer`, or `queue`. Only `steer` takes a `turnId` and it must retain the
original turn. Completion of a successful admission returns HTTP 202 after
the provider has acknowledged durable storage. An exact repeat reconciles
the original request. A transport or storage error leaves that outcome
unconfirmed.

V2 collection GET publishes `canEnqueue`, the current admission
`selection` when allowed, and supported `modes`. Its `entries` are ordered
by the saved `sequence` and include up to 20 outstanding plus 100 recent
terminal outcomes. Collection and exact-ID GET are passive. Status includes
scope, UUID, sequence, mode and state. A `sent` result includes the exact
native `eventKind` and `eventSequence`, with applicable `turnId` or
`queueId`. A sent Queue receipt for `future_turn_queued` may omit
`queueId` when its positive `eventSequence` proves the original creation.
Use that sequence to match the receipt to the original Queue entry. The
current Queue read supplies the ID for editing or removing an entry.
Status omits saved input and private diagnostic details.

DELETE of an exact delivery ID competes with issuance in the provider's
durable store. A withdrawal returns `withdrawn`, retaining a tombstone
even if the original admission has yet to arrive. This early tombstone has
no mode. When issue has already won, DELETE returns the actual saved status.
