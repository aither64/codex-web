const statusLabels = {
  active: "Active", paused: "Paused", blocked: "Blocked", complete: "Complete",
  usageLimited: "Usage limit reached", budgetLimited: "Goal budget reached",
};

export const validGoalSnapshot = value => Boolean(value && typeof value.threadId === "string" && value.threadId &&
  (value.goal === null || value.goal && value.goal.threadId === value.threadId &&
    typeof value.goal.objective === "string" && value.goal.objective.trim() &&
    Object.hasOwn(statusLabels, value.goal.status) &&
    (value.goal.tokenBudget === null || Number.isSafeInteger(value.goal.tokenBudget) && value.goal.tokenBudget > 0) &&
    ["tokensUsed", "timeUsedSeconds", "createdAt", "updatedAt"].every(key =>
      Number.isFinite(value.goal[key]) && value.goal[key] >= 0)));

export const sameGoalIntent = (a, b) => a && b && ["threadId", "objective", "status", "tokenBudget", "createdAt"].every(key => a[key] === b[key]);
const validObjective = value => value.trim() && Array.from(value.trim()).length <= 4000;

const directoryStatuses = {...statusLabels, completed: statusLabels.complete, cancelled: "Cancelled", replaced: "Replaced",
  usage_limited: statusLabels.usageLimited, budget_limited: statusLabels.budgetLimited};
const resumableGoals = new Set(["paused", "blocked", "usage_limited", "budget_limited"]);
const goalChangeConflict = "The goal changed. Review the current goal and your draft before trying again.";
const goalChangeUnknown = "Could not confirm the change. Review the current goal before trying again.";
const resumeAccepted = "Resume accepted. Checking the goal’s status…";
const resumeUnverified = "Resume accepted. Couldn’t verify the goal’s current status.";
const directoryResumeUnknown = "Couldn’t confirm the Resume request.";
const goalWorkingHint = "Wait for the current turn to finish before changing the goal.";
const goalDirectoryReadDeadlines = new WeakSet();
const goalObjectiveReadInterruptions = new WeakSet();
const advancingGoalReadFailures = new WeakSet();

export function newGoalDirectoryReadDeadline() {
  const error = new Error("Conversation request timed out");
  goalDirectoryReadDeadlines.add(error);
  return error;
}

export function newGoalObjectiveReadInterruption(cause) {
  const error = new Error(cause?.message, {cause});
  goalObjectiveReadInterruptions.add(error);
  return error;
}

export function markAdvancingGoalReadFailure(error) {
  if (error instanceof Error) advancingGoalReadFailures.add(error);
}

function directoryActionAvailable(action, row) {
  if (!row) return false;
  switch (action) {
    case "edit": return !row.locked;
    case "pause": return row.status === "active";
    case "resume": return resumableGoals.has(row.status);
    case "clear": return !["completed", "cancelled", "replaced"].includes(row.status);
    default: return false;
  }
}

function directoryObjective(input) {
  const objective = input.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");
  return objective && objective.length <= 8000 && !/[\u0000\uD800-\uDFFF]/u.test(objective) &&
    Array.from(objective).length <= 4000 ? objective : null;
}

function goalAccounting(row) {
  const values = row.accounting;
  const format = value => BigInt(value).toLocaleString();
  const elapsed = values?.activeMs == null ? null : BigInt(values.activeMs) / 1000n;
  return [
    !values ? "Token budget unknown" : values.tokenBudget === null ? "No goal token budget" : `${format(values.tokenBudget)} tokens`,
    values?.tokensUsed == null ? "Token usage unknown" : `${format(values.tokensUsed)} tokens used`,
    elapsed === null ? "Active time unknown" : elapsed === 1n ? "Active for 1 second" : `Active for ${elapsed.toLocaleString()} seconds`,
  ];
}
function renderGoalDetails(get, goal) {
  get("details").hidden = !goal;
  get("state").textContent = goal?.status ?? "";
  get("tokens").textContent = !goal ? "" : goal.tokensUsed == null ? "Token usage unknown" :
    `${goal.tokensUsed.toLocaleString()} tokens used`;
  get("budget").textContent = goal?.budgetUnknown ? "Token budget unknown" :
    goal?.tokenBudget == null ? "No goal token budget" : `${goal.tokenBudget.toLocaleString()} tokens`;
  get("time").textContent = !goal ? "" : goal.seconds == null ? "Active time unknown" : `${goal.seconds.toLocaleString()} seconds`;
}

const directoryFields = {objective: "Objective", blocker: "Blocker", wait_for: "Waiting for"};

function unfinishedGoal(row) {
  return !["completed", "cancelled", "replaced"].includes(row.status);
}

export function automaticGoalSelection(page) {
  if (!page || page.next !== null) return null;
  const unfinished = page.goals.filter(unfinishedGoal);
  const active = unfinished.filter(row => row.status === "active");
  return active.length === 1 ? active[0] :
    unfinished.length === 1 ? unfinished[0] : page.goals.length === 1 ? page.goals[0] : null;
}

export function blockedGoalPair(page) {
  if (!page || page.next !== null) return null;
  const rows = page.goals.filter(unfinishedGoal);
  return rows.length === 2 && rows.every(row => row.status === "blocked") ? rows : null;
}

function mountGoalDirectory(document, get, isCurrent, directory, confirm) {
  const strip = get("strip"), dialog = get("dialog"), closeButton = get("close");
  if (typeof directory.goalPage !== "function") { strip.hidden = true; return; }
  const title = get("title"), details = get("details"), status = get("status"), objective = get("objective");
  const selectedDetails = directory.selectedDetails === true;
  const element = (tag, text = "") => {
    const node = document.createElement(tag);
    node.textContent = text;
    return node;
  };
  const button = text => {
    const node = element("button", text);
    node.type = "button";
    node.className = "quiet";
    return node;
  };
  const option = (id, text) => {
    const node = element("option", text);
    node.value = id;
    return node;
  };
  const value = objective;
  const editBase = selectedDetails && element("p");
  if (editBase) editBase.className = "goal-text";
  const next = button("Next"), reload = selectedDetails ? null : button("Reload goals");
  if (reload) closeButton.before(next, reload);
  if (selectedDetails) dialog.classList.add("codex-goal-directory");
  else Object.assign(closeButton.parentElement.style, {position: "sticky", bottom: "0", zIndex: "1", background: "var(--panel)"});
  strip.textContent = title.textContent = "Goals";
  title.tabIndex = -1;
  for (const id of ["set", "edit-form", "management-hint", "idle-hint", "edit-cancel", "save", "edit", "pause", "resume", "clear"]) {
    const node = get(id);
    if (node) node.hidden = true;
  }
  const form = get("edit-form"), draft = get("draft"), budgetMode = get("budget-mode"), budget = get("budget-draft");
  const set = get("set"), edit = get("edit"), save = get("save"), cancel = get("edit-cancel");
  const actions = Object.fromEntries(["pause", "resume", "clear"].map(action => [action, get(action)]));
  const writing = Boolean(form && draft && budgetMode && budget && set && edit && save && cancel &&
    typeof directory.mutateGoalDirectory === "function" && typeof directory.canWrite === "function");
  const defaultBudget = writing && budgetMode.querySelector('option[value="default"]');
  const defaultBudgetLabel = defaultBudget?.textContent;
  const unknownBudget = writing && option("unchanged", "Token budget unknown");
  if (writing) {
    closeButton.before(set);
    budgetMode.append(unknownBudget);
  }
  const fieldSupported = typeof directory.goalField === "function" && typeof directory.canReadField === "function";
  const fields = fieldSupported || writing || selectedDetails ? element("div") : null;
  const goal = fields && !selectedDetails ? element("select") : null;
  const field = fieldSupported && !selectedDetails ? element("select") : null;
  const showField = field ? button("Show field") : null;
  const label = (name, control) => {
    const node = element("label", name);
    node.append(control);
    return node;
  };
  const fieldLabel = field && label("Field", field);
  const goalLabel = goal && label("Goal", goal);
  const goalEntries = selectedDetails && element("div");
  const history = selectedDetails ? element("details") : null;
  const historyEntries = selectedDetails && element("div");
  const notice = selectedDetails && element("div");
  const readOnly = selectedDetails && element("p", "You can view goals, but you can’t change them.");
  const idleHint = selectedDetails && get("idle-hint");
  if (goalEntries) {
    goalEntries.className = "codex-goal-entries";
    history.append(element("summary", "Goal history"), historyEntries);
    status.before(notice);
    notice.append(status);
    readOnly.className = "muted";
    objective.before(readOnly, goalEntries, history, next);
  }
  if (fields) {
    fields.className = selectedDetails ? "codex-goal-field" : "stack";
    if (goalLabel) fields.append(goalLabel);
    value.tabIndex = 0;
    if (field) {
      field.append(...Object.entries(directoryFields).map(([id, name]) => option(id, name)));
      fields.append(fieldLabel, showField, value);
    }
    if (editBase) fields.append(editBase);
    details.after(fields);
  }

  const scrollport = selectedDetails ? element("div") : dialog;
  if (selectedDetails) {
    const footer = closeButton.parentElement;
    scrollport.className = "codex-goal-scrollport";
    for (const child of [...dialog.children]) {
      if (child !== footer) scrollport.append(child);
    }
    footer.before(scrollport);
    if (idleHint) {
      idleHint.textContent = goalWorkingHint;
      footer.before(idleHint);
    }
  }

  let page = null, pending = null, retired = false, reloadNeeded = false;
  let fieldRetired = false, fieldFeedback = false, showingEditObjective = false;
  let editing = null, preferredID = "", changing = null, writeRetired = false, editRetired = false;
  let staleGoalID = "", resumeChecking = "";
  const entries = new Map();
  let selectedID = "", fieldReads = null, continuation = false;
  const visibleEntries = new Set();
  const observeEntry = goalEntries && typeof document.defaultView?.IntersectionObserver === "function" ?
    new document.defaultView.IntersectionObserver(changes => {
      for (const change of changes) {
        if (change.isIntersecting) visibleEntries.add(change.target);
        else visibleEntries.delete(change.target);
      }
      if (fieldReads) advanceFields(fieldReads);
    }, {root: scrollport}) : null;
  const available = () => !retired && !document.hidden && isCurrent();
  const feedback = (text, forField = false) => {
    fieldFeedback = forField;
    status.textContent = text;
    status.hidden = !text;
  };
  function clearValue() {
    showingEditObjective = false;
    if (editBase) {
      editBase.textContent = "";
      editBase.hidden = true;
    }
    value.textContent = "";
    value.hidden = true;
  }
  function retireField(message = "") {
    // The callback observes the original field grant. A new grant requires
    // a new mount, even if the directory itself is still current.
    fieldRetired = true;
    if (selectedDetails) editRetired = true;
    if (!message && fieldReads?.resume) message = "Couldn’t load the objective.";
    stopFields({clearObjective: true});
    if (pending?.selection) {
      pending.controller.abort();
      pending = null;
    }
    if (document.activeElement === field || document.activeElement === showField ||
        document.activeElement === value ||
        (selectedDetails || !writing) && fields?.contains(document.activeElement) ||
        selectedDetails && [...entries.values()].some(entry => entry.text === document.activeElement ||
          entry.items.blocker.value === document.activeElement || entry.items.wait_for.value === document.activeElement)) {
      title.focus({preventScroll: true});
    }
    if (fieldLabel) fieldLabel.hidden = showField.hidden = true;
    if (!showingEditObjective) clearValue();
    if (goalEntries) renderEntries();
    if (fieldFeedback || message) feedback(message, true);
  }
  function fieldAllowed() {
    if (!fieldSupported || fieldRetired) return false;
    if (directory.canReadField() === true) return true;
    retireField();
    return false;
  }
  const selectionID = () => selectedDetails ? selectedID : goal?.value;
  const chosen = () => page?.goals.find(row => row.id === selectionID());
  const working = () => selectedDetails && directory.isWorking?.() === true;
  const canWrite = () => writing && !writeRetired && directory.canWrite() === true;
  const canEdit = () => !editRetired && typeof directory.readEditObjective === "function" && directory.canEditObjective?.() === true;
  function clearDraft() {
    editing = null;
    if (showingEditObjective) clearValue();
    if (!writing) return;
    draft.value = budget.value = "";
    budgetMode.value = "default";
  }
  function checkWriteAccess() {
    if (!writing) return;
    if (editing?.action === "edit" && !canEdit()) clearDraft();
    if (pending?.edit && (!canWrite() || !canEdit())) {
      pending.controller.abort();
      pending = null;
    }
    const writable = canWrite();
    if (changing && (!writable || changing.action === "edit" && !canEdit())) {
      const {action} = changing;
      changing.controller.abort();
      changing = null;
      reloadNeeded = true;
      if (editing) editing.unknown = true;
      feedback(selectedDetails && action === "resume" ? directoryResumeUnknown : goalChangeUnknown);
    }
    if (!writable) {
      if (showingEditObjective) clearValue();
      if (editing) editing.scope = null;
    }
  }
  function draftChange() {
    if (!editing) return null;
    const change = {};
    if (editing.action === "create" || editing.objectiveChanged && draft.value !== editing.objective) {
      const objective = directoryObjective(draft.value);
      if (objective === null) return null;
      if (editing.action === "create" || objective !== editing.objective) change.objective = objective;
    }
    if (budgetMode.value === "custom" && (editing.action === "create" || editing.budgetChanged)) {
      const value = budget.value;
      if (budget.validity?.badInput || !/^([1-9][0-9]*)$/.test(value)) return null;
      if (value !== editing.budget) {
        const amount = Number(value);
        if (!Number.isSafeInteger(amount)) return null;
        change.tokenBudget = amount;
      }
    } else if (budgetMode.value === "default" && editing.action === "edit" && editing.budgetChanged &&
      (editing.budget != null || !editing.budgetKnown)) {
      change.tokenBudget = null;
    }
    return Object.keys(change).length ? change : null;
  }
  function canRefreshEdit(row) {
    return selectedDetails && reloadNeeded && editing?.action === "edit" && !editing.scope &&
      (!page || row?.id === editing.id);
  }
  function controls() {
    const current = available();
    // A background tab suspends reads and clears the dialog. Keep the
    // last button layout until the visible page checks its scope again.
    if (!document.hidden || retired) strip.hidden = !current;
    // A hidden tab or another seat suspends this view. The policy callback
    // includes that scope check, so only call it for the current view.
    const readField = current && fieldAllowed();
    const row = chosen();
    if (fieldReads?.afterEdit && pending !== fieldReads.afterEdit && !reloadNeeded) {
      fieldReads.afterEdit = null;
      advanceFields(fieldReads);
    }
    if (fields) {
      fields.hidden = !current || (selectedDetails ? !showingEditObjective :
        !(writing || readField) || !page?.goals.length);
      if (goal) goal.disabled = Boolean(changing || pending && !pending.selection || editing?.scope);
    }
    if (field) {
      fieldLabel.hidden = showField.hidden = !readField;
      field.disabled = Boolean(changing || pending && !pending.selection);
      // Keep focus on the initiating button while the guarded read is busy.
      showField.setAttribute("aria-disabled", String(Boolean(pending || changing)));
    }
    if (writing) {
      if (current) checkWriteAccess();
      const writable = current && canWrite() && (selectedDetails || !reloadNeeded);
      const busy = Boolean(pending || changing || selectedDetails && reloadNeeded);
      const addressed = editing?.action === "edit" && editing.id === row?.id;
      set.hidden = !writable || selectedDetails &&
        (!page || page.next != null || continuation || page.goals.some(unfinishedGoal)) ||
        Boolean(editing && (editing.scope || editing.unknown || editing.action !== "create"));
      set.disabled = !page || busy || working();
      const refreshEdit = canRefreshEdit(row);
      edit.hidden = selectedDetails || !writable || !canEdit() || !refreshEdit && (!directoryActionAvailable("edit", row) ||
        Boolean(editing && (editing.scope || !selectedDetails && editing.unknown || !addressed)));
      edit.disabled = Boolean(pending || changing || selectedDetails && reloadNeeded && !refreshEdit);
      for (const [action, node] of Object.entries(actions)) {
        if (!node) continue;
        node.hidden = selectedDetails || !writable || Boolean(editing) || !directoryActionAvailable(action, row);
        node.disabled = busy;
      }
      const custom = budgetMode.value === "custom";
      form.hidden = !editing;
      draft.disabled = budgetMode.disabled = Boolean(changing);
      budget.disabled = Boolean(changing) || !custom;
      budget.required = custom;
      const editBudget = editing?.action === "edit";
      if (defaultBudget) defaultBudget.textContent = editBudget ? "No goal token budget" : defaultBudgetLabel;
      unknownBudget.hidden = !editBudget || editing.budgetKnown;
      if (get("budget-custom")) get("budget-custom").hidden = !custom;
      if (get("budget-default-hint")) get("budget-default-hint").hidden = custom || editBudget;
      if (editBudget && !custom) budgetMode.removeAttribute("aria-describedby");
      else budgetMode.setAttribute("aria-describedby", custom ? "goal-budget-hint" : "goal-budget-default-hint");
      save.hidden = cancel.hidden = !editing;
      save.disabled = !writable || busy || working() || !page || editing?.scope !== page.scope || !draftChange() ||
        editing?.action === "edit" && (!addressed || row.locked || !canEdit());
      if (idleHint) idleHint.hidden = !writable || !working() || save.hidden && set.hidden;
      cancel.disabled = Boolean(changing);
      closeButton.disabled = Boolean(changing);
    }
    if (goalEntries) {
      readOnly.hidden = !current || !page?.goals.length || canWrite();
      renderEntries();
    }
    next.hidden = page?.next == null;
    next.disabled = Boolean(pending || changing || selectedDetails && reloadNeeded);
    if (reload) {
      reload.disabled = Boolean(pending || changing);
      reload.hidden = !reloadNeeded;
    }
  }
  function entryControl(entry, action) {
    if (disabledAction(entry, action) || entry.controls[action].hidden) return;
    const {row} = entry;
    if (action === "edit") {
      selectedID = row.id;
      void editSelected();
    } else if (action !== "clear" || confirmClear()) {
      void mutate(action, row);
    }
  }

  function disabledAction(entry, action) {
    if (!dialog.open || !page?.goals.includes(entry.row) || !canWrite() || pending || changing || !available()) return true;
    return (reloadNeeded && !(action === "edit" && canRefreshEdit(entry.row))) ||
      (working() && action !== "pause");
  }

  function makeEntry() {
    const node = element("section"), title = element("h3");
    node.className = "codex-goal-entry";
    const summary = element("div"), state = element("dl"), facts = element("dl"), accounting = element("dl");
    summary.className = "codex-goal-entry-summary";
    state.className = "codex-goal-entry-state";
    facts.className = "codex-goal-entry-details";
    accounting.className = "codex-goal-entry-accounting";
    const items = Object.fromEntries(Object.entries({
      state: "Status", tokens: "Token usage", budget: "Token budget", time: "Time spent",
      blocker: directoryFields.blocker, wait_for: directoryFields.wait_for,
      parent: "Parent goal", replacedBy: "Replaced by",
    }).map(([key, label]) => {
      const pair = element("div"), value = element("dd");
      if (key === "blocker" || key === "wait_for") value.className = "goal-text";
      pair.append(element("dt", label), value);
      const section = key === "state" ? state : ["tokens", "budget", "time"].includes(key) ? accounting : facts;
      section.append(pair);
      return [key, {pair, value}];
    }));
    const text = element("p"), hint = element("p"), buttons = element("div");
    text.className = "goal-text";
    hint.className = "muted";
    hint.setAttribute("role", "status");
    buttons.className = "dialog-actions codex-selected-goal-actions";
    const entry = {node, title, text, facts, items, hint, controls: {}, values: {}};
    for (const action of ["resume", "pause", "edit", "clear"]) {
      const control = button(action[0].toUpperCase() + action.slice(1));
      if (action === "clear") control.className = "danger";
      control.addEventListener("click", () => entryControl(entry, action));
      entry.controls[action] = control;
      buttons.append(control);
    }
    summary.append(state, buttons, hint);
    node.append(title, text, summary, facts, accounting);
    return entry;
  }

  function renderEntries() {
    for (const entry of entries.values()) {
      const {row, text, items, controls: actions} = entry;
      const checking = resumeChecking === row.id;
      const account = directory.accounting === true ? row.accounting : null;
      renderGoalDetails(key => key === "details" ? entry.facts : items[key].value, {
        status: checking ? "" : row.locked ? `${directoryStatuses[row.status]} · Locked` : directoryStatuses[row.status],
        tokensUsed: account?.tokensUsed == null ? null : BigInt(account.tokensUsed),
        tokenBudget: account?.tokenBudget == null ? null : BigInt(account.tokenBudget),
        budgetUnknown: !account,
        seconds: account?.activeMs == null ? null : BigInt(account.activeMs) / 1000n,
      });
      items.state.pair.hidden = checking;
      const word = entry.values.objective;
      const objectiveText = word?.value ?? (word?.failed ? "Couldn’t load the objective." :
        fieldReads ? "Loading objective…" : "");
      if (text.textContent !== objectiveText) text.textContent = objectiveText;
      text.hidden = !text.textContent;
      text.tabIndex = word?.value ? 0 : -1;
      for (const field of ["blocker", "wait_for"]) {
        const {pair, value} = items[field], result = entry.values[field];
        pair.hidden = checking || row.status !== "blocked" || !result && (!fieldReads || fieldRetired) ||
          field === "wait_for" && result?.value === null;
        const reason = pair.hidden ? "" : result?.failed ? (field === "blocker" ?
          "Couldn’t load the blocker." : "Couldn’t load what this goal is waiting for.") :
          result ? result.value ?? "No reason recorded" : "Loading…";
        if (value.textContent !== reason) value.textContent = reason;
        value.tabIndex = result?.value ? 0 : -1;
      }
      for (const key of ["parent", "replacedBy"]) {
        const {pair, value} = items[key];
        pair.hidden = !row[key];
        value.textContent = row[key] ? entries.get(row[key])?.title.textContent || "Saved goal" : "";
      }
      const addressed = editing?.action === "edit" && editing.id === row.id;
      for (const [action, control] of Object.entries(actions)) {
        const eligible = action === "edit" ? canEdit() && (canRefreshEdit(row) ||
          directoryActionAvailable(action, row) && (!editing || addressed && !editing.scope)) :
          !editing && directoryActionAvailable(action, row);
        control.hidden = !canWrite() || !eligible;
        control.disabled = disabledAction(entry, action);
      }
      const busyHint = !working() ? "" : !actions.resume.hidden ?
        "The lead is working. You can resume this goal when the turn ends." :
        (!idleHint || idleHint.hidden) && (!actions.edit.hidden || !actions.clear.hidden) ? goalWorkingHint : "";
      if (entry.hint.textContent !== busyHint) entry.hint.textContent = busyHint;
      entry.hint.hidden = !busyHint;
    }
  }

  function updateEntries(rows, previous, resume) {
    const ids = new Set(rows.map(row => row.id));
    for (const [id, entry] of entries) {
      if (ids.has(id)) continue;
      observeEntry?.unobserve(entry.node);
      visibleEntries.delete(entry.node);
      if (entry.node.contains(status)) notice.append(status);
      entry.node.remove();
      entries.delete(id);
    }
    const groups = new Map([[goalEntries, []], [historyEntries, []]]);
    const canKeepText = resume && fieldAllowed();
    for (const [index, row] of rows.entries()) {
      let entry = entries.get(row.id);
      if (!entry) {
        entry = makeEntry();
        entries.set(row.id, entry);
        observeEntry?.observe(entry.node);
      }
      if (page.scope !== previous?.scope || entry.row?.revision !== row.revision || entry.row?.status !== row.status) {
        const keep = canKeepText && resume.id === row.id && entry.row?.revision === row.revision &&
          row.status !== "replaced" && row.replacedBy === null;
        entry.values = keep && entry.values.objective?.value ? {objective: entry.values.objective} : {};
      }
      entry.row = row;
      entry.title.textContent = `Goal ${index + 1}`;
      entry.node.setAttribute("aria-label", entry.title.textContent);
      const group = unfinishedGoal(row) ? goalEntries : historyEntries;
      if (entry.node.parentElement !== group) group.append(entry.node);
      groups.get(group).push(entry.node);
    }
    for (const [group, nodes] of groups) {
      let before = group.firstElementChild;
      for (const node of nodes) {
        if (node !== before) group.insertBefore(node, before);
        before = node.nextElementSibling;
      }
    }
    history.hidden = groups.get(historyEntries).length === 0;
    if (!rows.length) history.open = false;
    const addressed = resume && entries.get(resume.id);
    if (resume && (!addressed || !unfinishedGoal(addressed.row))) notice.append(status);
  }

  function stopFields({clearObjective = false} = {}) {
    fieldReads?.controller.abort();
    fieldReads = null;
    for (const entry of entries.values()) {
      if (clearObjective) entry.values = {};
      else {
        delete entry.values.blocker;
        delete entry.values.wait_for;
      }
    }
  }

  function readFields({recovery, resume, message, focus, bundle}) {
    if (!dialog.open || !available() || !page || reloadNeeded || pending && !pending.edit || !fieldAllowed()) return;
    // A recovered Edit reads and proves its base first. Its fresh page still
    // owns the same display queue, even if the Edit is cancelled.
    fieldReads = {controller: new AbortController(), page, started: new Set(), active: 0,
      recovery, resume, message, focus, afterEdit: pending, bundle: bundle && blockedGoalPair(page)};
    renderEntries();
    advanceFields(fieldReads);
  }

  function advanceFields(reading) {
    if (reading !== fieldReads || reading.afterEdit || !available() || !dialog.open || !fieldAllowed()) return;
    if (reading.bundle) {
      if (!reading.active) void readBundle(reading);
      return;
    }
    // A scroll can change which queued fields start next without cancelling
    // a passive reader that is already answering for the admitted page.
    const visible = reading.page.goals.map(row => entries.get(row.id)).filter(entry =>
      entry && (unfinishedGoal(entry.row) || history.open) && (!observeEntry || visibleEntries.has(entry.node)));
    for (const field of ["objective", "blocker", "wait_for"]) {
      for (const entry of visible) {
        if (reading.active >= 2) return;
        if (field !== "objective" && entry.row.status !== "blocked") continue;
        const key = `${entry.row.id}:${field}`;
        const previous = entry.values[field];
        if (reading.started.has(key) || previous?.scope === reading.page.scope && !previous.failed) continue;
        reading.started.add(key);
        reading.active++;
        void readEntryField(reading, entry, field);
      }
    }
  }

  const unavailable = error => !advancingGoalReadFailures.has(error) &&
    (goalDirectoryReadDeadlines.has(error) || error.status === 503 && error.code === "goal_unavailable");

  async function readBundle(reading) {
    const {controller: {signal}, page: source, bundle: pair, recovery, message, focus} = reading;
    const current = () => reading === fieldReads && !signal.aborted && dialog.open && available() &&
      page === source && fieldAllowed();
    const selections = Object.keys(directoryFields).flatMap(field => pair.map(row => ({row, field})));
    for (const {row, field} of selections) reading.started.add(`${row.id}:${field}`);
    reading.active++;
    try {
      const result = await directory.goalPageWithDetails({signal});
      if (!current()) return;
      const rows = blockedGoalPair(result);
      const keys = ["id", "status", "revision", "locked", "parent", "replacedBy"];
      if (result.scope !== source.scope || !rows ||
          !pair.every((row, index) => keys.every(key => row[key] === rows[index][key]))) {
        throw Object.assign(new Error(), {status: 409, code: "goal_stale"});
      }
      if (!Array.isArray(result.fields) || result.fields.length !== selections.length ||
          !result.fields.every((item, index) => {
            const {row, field} = selections[index];
            return item && item.scope === source.scope && item.id === row.id && item.field === field &&
              (typeof item.value === "string" && item.value.length > 0 || field !== "objective" && item.value === null);
          })) throw new Error();
      for (const item of result.fields) {
        entries.get(item.id).values[item.field] = {scope: source.scope, value: item.value};
      }
    } catch (error) {
      if (!current()) return;
      if (error.status === 404 && error.code === "conversation_scope_retired" ||
          error.status === 401 || error.status === 403 && error.code !== "goal_field_denied") {
        invalidate();
        return;
      }
      if (error.status === 403 && error.code === "goal_field_denied") {
        retireField();
        controls();
        return;
      }
      if (error.status === 409 && error.code === "goal_stale") {
        if (editing) editing.scope = null;
        staleGoalID = selectedID;
        reloadNeeded = true;
        if (pending?.edit) { pending.controller.abort(); pending = null; }
        stopFields({clearObjective: true});
        if (!recovery) void read({recovery: true, message, focus, bundle: true});
        else {
          feedback("Couldn’t load the current goal.");
          controls();
        }
        return;
      }
      for (const {row, field} of selections) {
        entries.get(row.id).values[field] = {scope: source.scope, failed: true};
      }
    } finally {
      if (reading === fieldReads) {
        reading.active--;
        reading.bundle = null;
        renderEntries();
        advanceFields(reading);
      }
    }
  }

  async function readEntryField(reading, entry, field) {
    const {resume, recovery, message, focus, page: source} = reading;
    const {signal} = reading.controller, {row} = entry;
    const selection = {scope: source.scope, id: row.id, field, signal};
    const current = () => reading === fieldReads && !signal.aborted && dialog.open && available() &&
      page === source && entry.row === row && fieldAllowed();
    try {
      let result;
      try { result = await directory.goalField(selection); }
      catch (error) {
        if (field !== "objective" || !unavailable(error) || !current()) throw error;
        result = await directory.goalField(selection);
      }
      if (!current()) return;
      if (result?.scope !== source.scope || result.id !== row.id || result.field !== field ||
          (field === "objective" ? typeof result.value !== "string" || !result.value :
            result.value !== null && typeof result.value !== "string")) throw new Error();
      entry.values[field] = {scope: source.scope, value: result.value};
    } catch (error) {
      if (!current()) return;
      if (error.status === 404 && error.code === "conversation_scope_retired") { invalidate(); return; }
      if (error.status === 401 || error.status === 403) {
        retireField(resume ? "Couldn’t load the objective." : "");
        controls();
        return;
      }
      if (error.status === 409 && error.code === "goal_stale" || error.status === 404 && error.code === "goal_missing") {
        if (editing) editing.scope = null;
        staleGoalID = selectedID;
        reloadNeeded = true;
        const restart = resume ? error.code === "goal_stale" && !resume.restarted : !recovery || pending?.edit;
        if (pending?.edit) { pending.controller.abort(); pending = null; }
        if (resume) resumeChecking = resume.id;
        stopFields({clearObjective: !restart});
        if (restart) {
          if (resume) { resume.restarted = true; resume.staleScope = source.scope; }
          void read({recovery: true, resume, message, focus});
        } else {
          feedback(resume ? resumeUnverified : error.code === "goal_missing" ?
            "This goal is no longer available." : "Couldn’t load the current goal.");
          controls();
        }
        return;
      }
      entry.values[field] = {scope: source.scope, failed: true};
      if (resume?.id === row.id && field === "objective") feedback("Couldn’t load the objective.", true);
    } finally {
      if (reading === fieldReads) {
        reading.active--;
        renderEntries();
        advanceFields(reading);
      }
    }
  }

  function showPage(result, cursor, {resume} = {}) {
    const previous = page;
    page = result;
    continuation = cursor !== undefined;
    const rows = result?.goals ?? [];
    if (!selectedDetails) details.replaceChildren(...rows.map(row => {
      const pair = element("div"), id = element("dt", row.id);
      id.className = "goal-text";
      const description = element("dd");
      description.append(element("div", row.locked ? `${directoryStatuses[row.status]} · Locked` : directoryStatuses[row.status]));
      if (row.parent !== null) description.append(element("div", `Parent ${row.parent}`));
      if (row.replacedBy !== null) description.append(element("div", `Replaced by ${row.replacedBy}`));
      if (directory.accounting === true) description.append(...goalAccounting(row).map(text => element("div", text)));
      pair.append(id, description);
      return pair;
    }));
    details.hidden = rows.length === 0;
    if (goal) {
      goal.replaceChildren(...rows.map(row => option(row.id, row.id)));
      if (staleGoalID) {
        // A fresh directory can contain a different goal in the same position.
        goal.value = staleGoalID;
        if (goal.value === staleGoalID) staleGoalID = "";
      } else if (rows.some(row => row.id === preferredID)) goal.value = preferredID;
    } else if (selectedDetails) {
      const desired = staleGoalID || preferredID || selectedID;
      const only = automaticGoalSelection(result);
      selectedID = rows.some(row => row.id === desired) ? desired :
        !desired && !continuation ? only?.id ?? "" : "";
      if (selectedID === staleGoalID) staleGoalID = "";
      details.hidden = objective.hidden = true;
      updateEntries(rows, previous, resume);
    }
    if (field) field.value = "objective";
    clearValue();
  }
  function clear(keepEdit = false) {
    pending?.controller.abort();
    pending = null;
    changing?.controller.abort();
    changing = null;
    if (keepEdit && selectedDetails && editing?.action === "edit" && available() && canWrite() && canEdit()) {
      editing.scope = null;
    } else {
      clearDraft();
    }
    preferredID = editing?.id ?? "";
    staleGoalID = "";
    stopFields({clearObjective: true});
    reloadNeeded = false;
    resumeChecking = "";
    showPage(null);
    feedback("");
    controls();
  }
  function close() {
    clear();
    if (dialog.open) dialog.close();
  }
  function refreshAccess() {
    if (!available()) close();
    else controls();
  }
  function invalidate() {
    retired = true;
    close();
    document.removeEventListener("visibilitychange", refreshAccess);
    document.defaultView?.removeEventListener("pagehide", close);
    observeEntry?.disconnect();
  }

  // The negotiated client validates structure and owns the read deadline.
  // Keep the initiating page, cut and field attached to this dialog read.
  async function read({cursor, selection, message = "", initial = false, recovery = false, focus,
    editDraft, resume, bundle = initial} = {}) {
    if (!dialog.open || !available() || pending || changing) return;
    if (selection && reloadNeeded) return;
    if (selection && !fieldAllowed()) { controls(); return; }
    if (!selection) stopFields();
    const previous = page, controller = new AbortController(), request = {controller, selection};
    const {signal} = controller;
    pending = request;
    if (!selectedDetails) reloadNeeded = false;
    clearValue();
    if (resume && !selection) {
      resumeChecking = resume.id;
      feedback(resumeAccepted);
    } else {
      feedback(selection ? "Loading field…" : initial ? "Loading goal…" : "", Boolean(selection));
    }
    controls();
    if (signal.aborted) return;
    const current = () => pending === request && dialog.open && page === previous && !signal.aborted &&
      (!selection || selectionID() === selection.id && field.value === selection.field);
    let loadedPage = false, withObjective = false, accountingOnly = false, interruptedObjective = false, refresh = false;
    try {
      let result;
      if (selection) {
        result = await directory.goalField({...selection, signal});
      } else {
        const options = {cursor, signal, ...(directory.accounting === true ? {accounting: true} : {})};
        try {
          withObjective = initial && selectedDetails && directory.accounting === true &&
            !preferredID && !selectedID && !editing && typeof directory.goalPageWithObjective === "function" && fieldAllowed();
          result = await (withObjective ? directory.goalPageWithObjective({signal}) : directory.goalPage(options));
        } catch (error) {
          const fieldDenied = withObjective && error.status === 403 && error.code === "goal_field_denied";
          interruptedObjective = withObjective && goalObjectiveReadInterruptions.has(error);
          accountingOnly = fieldDenied || interruptedObjective;
          if (!current() || !available() ||
              !(accountingOnly || selectedDetails && (recovery || initial) && unavailable(error))) throw error;
          if (fieldDenied) {
            editRetired = true;
            retireField();
          }
          if (accountingOnly) recovery = true;
          withObjective = false;
          result = await directory.goalPage(options);
        }
      }
      if (!current()) return;
      if (!available()) { close(); return; }
      if (selection) {
        if (!fieldAllowed()) { controls(); return; }
        if (!result || result.scope !== selection.scope || result.id !== selection.id || result.field !== selection.field) throw new Error();
        feedback(result.value === null ? "No value." : "", true);
        value.textContent = result.value ?? "";
        value.hidden = result.value === null;
      } else {
        if (cursor !== undefined && (result.scope !== previous.scope || result.next === cursor)) {
          throw Object.assign(new Error(), {code: "goal_stale"});
        }
        if (resume?.staleScope && resume.staleScope === result.scope) {
          reloadNeeded = true;
          stopFields({clearObjective: true});
          feedback(resumeUnverified);
          return;
        }
        reloadNeeded = false;
        resumeChecking = "";
        showPage(result, cursor, {resume});
        loadedPage = true;
        const field = result.objective;
        const entry = field && entries.get(field.id);
        if (withObjective && entry && chosen()?.id === field.id && result.scope === field.scope &&
            field.field === "objective" && typeof field.value === "string" && field.value && fieldAllowed()) {
          entry.values.objective = {scope: field.scope, value: field.value};
        }
        const notice = typeof message === "function" ? message(result) : message;
        if (accountingOnly && result.goals.length) feedback("Couldn’t load the objective.", true);
        else feedback(notice || (cursor === undefined && !result.goals.length ? "No goal set" : ""));
        if (!selectedDetails || initial) scrollport.scrollTop = 0;
      }
    } catch (error) {
      if (!current()) return;
      if (!available()) { close(); return; }
      if (error.status === 404 && error.code === "conversation_scope_retired" ||
          selectedDetails && !selection && (error.status === 401 || error.status === 403)) {
        invalidate();
        return;
      }
      if (selection && !fieldAllowed()) {
        if (resume) feedback("Couldn’t load the objective.", true);
        controls();
        return;
      }
      if (selection && (error.status === 401 || error.status === 403)) {
        retireField("Couldn’t load the goal field.");
        controls();
      } else if (selectedDetails && (error.code === "goal_stale" ||
        selection && error.code === "goal_missing")) {
        if (editing) editing.scope = null;
        staleGoalID = selection?.id ?? selectedID;
        reloadNeeded = true;
        refresh = resume ? error.status === 409 && error.code === "goal_stale" && !resume.restarted : !recovery;
        if (refresh && resume) {
          resume.restarted = true;
          resume.staleScope = selection?.scope;
        }
        if (!refresh) {
          stopFields({clearObjective: true});
          if (resume) resumeChecking = resume.id;
          feedback(error.code === "goal_missing" ? "This goal is no longer available." :
            resume ? resumeUnverified : "Couldn’t load the current goal.");
        }
      } else if (selection && error.status === 404 && error.code === "goal_missing") {
        feedback("This goal is no longer available.", true);
      } else if (selection && error.code !== "goal_stale") {
        feedback("Couldn’t load the goal field.", true);
      } else {
        if (editing) editing.scope = null;
        if (selection) staleGoalID = selection.id;
        if (!selectedDetails) showPage(null);
        reloadNeeded = true;
        const notice = selectedDetails && recovery ? (typeof message === "function" ? message() : message) : "";
        if (resume) stopFields({clearObjective: true});
        feedback(resume ? resumeUnverified :
          notice || (error.code === "goal_stale" ? "The goal list changed." : "Couldn’t load the goal."));
      }
    } finally {
      if (pending === request) {
        pending = null;
        controls();
        if (refresh) void read({recovery: true, message, focus, editDraft, resume});
        else {
          const retryEdit = loadedPage && editDraft && editing === editDraft && chosen()?.id === editDraft.id &&
            directoryActionAvailable("edit", chosen()) && canWrite() && canEdit();
          if (retryEdit) void editSelected({refreshed: true});
          if (loadedPage && selectedDetails && !accountingOnly) readFields({recovery, resume, message, focus,
            bundle: bundle && typeof directory.goalPageWithDetails === "function"});
          if (!retryEdit && available() && dialog.open) restoreGoalFocus(focus);
        }
      }
    }
  }

  function restoreGoalFocus(focus) {
    if (!focus || document.activeElement !== document.body) return;
    const target = focus.isConnected && !focus.closest("[hidden]") && !focus.disabled ? focus : title;
    target.focus({preventScroll: true});
  }

  function openDraft(action, id, objective = "") {
    const row = chosen();
    const previous = editing;
    const account = action === "edit" ? row.accounting : null;
    editing = {action, id, scope: page.scope, objective, budget: account?.tokenBudget ?? null,
      budgetKnown: Boolean(account), budgetChanged: previous?.budgetChanged === true,
      objectiveChanged: previous?.objectiveChanged === true};
    if (!editing.objectiveChanged) draft.value = objective;
    if (!editing.budgetChanged) {
      budget.value = editing.budget ?? "";
      budgetMode.value = editing.budget !== null ? "custom" :
        action === "edit" && !editing.budgetKnown ? "unchanged" : "default";
    }
    controls();
    draft.focus();
  }

  async function editSelected({refreshed = false} = {}) {
    const row = chosen();
    if (pending || changing || working() || !dialog.open || !canWrite() || !canEdit() || !available()) return;
    if (canRefreshEdit(row)) {
      void read({recovery: true, editDraft: editing});
      return;
    }
    if (!directoryActionAvailable("edit", row) || reloadNeeded ||
        editing && (editing.scope || !selectedDetails && editing.unknown || editing.action !== "edit" || row.id !== editing.id)) return;
    const scope = page.scope, id = row.id;
    if (goalEntries) entries.get(id)?.node.append(status);
    const controller = new AbortController(), request = {controller, edit: true};
    pending = request;
    controls();
    feedback("Loading field…");
    let refresh = false;
    try {
      const result = await directory.readEditObjective({scope, id, field: "objective", signal: controller.signal});
      if (pending !== request || !dialog.open || !available() || !canWrite() || !canEdit() ||
          reloadNeeded || page?.scope !== scope || chosen()?.id !== id) return;
      if (result.scope !== scope || result.id !== id || result.field !== "objective" ||
          typeof result.value !== "string" || !result.value.length) throw new Error();
      feedback("");
      if (refreshed && fieldAllowed()) {
        const entry = entries.get(id);
        if (entry) entry.values.objective = {scope, value: result.value};
      }
      if (editing?.objectiveChanged) {
        showingEditObjective = true;
        const base = editBase || value;
        base.textContent = result.value;
        base.hidden = false;
      }
      openDraft("edit", id, result.value);
    } catch (error) {
      if (pending !== request || !available()) return;
      if (error.status === 404 && error.code === "conversation_scope_retired") { invalidate(); return; }
      if (error.status === 403) {
        editRetired = true;
        clearDraft();
        feedback("Couldn’t load the objective for editing.");
      } else if (error.code === "goal_stale" || error.code === "goal_missing") {
        if (editing) editing.scope = null;
        staleGoalID = id;
        if (selectedDetails) refresh = true;
        else showPage(null);
        reloadNeeded = true;
        feedback(error.code === "goal_stale" ? "The goal list changed." : "This goal is no longer available.");
      } else {
        feedback("Couldn’t load the objective for editing.");
      }
    } finally {
      if (pending === request) {
        pending = null;
        controls();
        if (refresh) void read({recovery: true, message: status.textContent});
      }
    }
  }

  const confirmClear = () => confirm("Clear this goal? Current work will continue. Use Stop to pause the goal and interrupt the current turn.");

  async function mutate(action, row = chosen()) {
    const creating = action === "create", withDraft = creating || action === "edit";
    if (!page || pending || changing || reloadNeeded || !available() || !canWrite() ||
        working() && action !== "pause" || !creating && !page.goals.includes(row) ||
        (withDraft ? editing?.action !== action || editing.scope !== page.scope : editing) ||
        !creating && !directoryActionAvailable(action, row) ||
        action === "edit" && (!canEdit() || row.id !== editing.id)) return;
    const fields = withDraft ? draftChange() : {};
    if (!fields) return;
    const change = {scope: page.scope, action, ...(!creating ? {id: row.id} : {}), ...fields};
    const controller = new AbortController(), request = {controller, action};
    const {signal} = controller;
    const focus = selectedDetails && dialog.contains(document.activeElement) ? document.activeElement : null;
    stopFields();
    if (!creating) selectedID = row.id;
    if (goalEntries) (entries.get(row?.id)?.node ?? notice).append(status);
    changing = request;
    let message = "", refresh = false, resume;
    const current = () => changing === request && !signal.aborted && dialog.open && available() &&
      canWrite() && (action !== "edit" || canEdit());
    feedback("Saving…");
    controls();
    try {
      const result = await directory.mutateGoalDirectory(change, {signal});
      if (!current()) return;
      if (typeof result?.scope !== "string" || typeof result.id !== "string" || change.id && result.id !== change.id) throw new Error();
      preferredID = selectedDetails && action === "clear" ? "" : result.id;
      clearDraft();
      refresh = true;
      if (action === "resume") {
        if (selectedDetails) {
          fieldAllowed();
          resume = {id: result.id, restarted: false};
        }
        message = observed => {
          // Automatic work can advance the directory after the exact Resume
          // receipt. Only the addressed row on this fresh page can confirm it.
          const row = (selectedDetails || observed?.scope === result.scope) && observed?.goals.find(goal => goal.id === result.id);
          if (row?.status === "active") return "Goal resumed.";
          if (selectedDetails && row) return directoryStatuses[row.status];
          if (row) return "The goal could not be activated. Check its current status and budget.";
          return selectedDetails ? "Couldn’t confirm that the goal resumed." : "Goal saved.";
        };
      } else {
        message = withDraft ? "Goal saved." : action === "clear" ?
          "Goal cleared. Current work was not interrupted." : "Goal paused. The current turn may still be running.";
      }
    } catch (error) {
      if (!current()) return;
      if (error.status === 404 && error.code === "conversation_scope_retired") { invalidate(); return; }
      if (error.status === 403 || selectedDetails && error.status === 401) {
        writeRetired = true;
        if (selectedDetails) clearDraft();
      }
      if (editing) editing.scope = null;
      preferredID = change.id ?? "";
      if (error.code === "goal_stale" || error.code === "goal_missing") {
        refresh = true;
        if (selectedDetails) staleGoalID = change.id ?? "";
        message = error.code === "goal_stale" ? goalChangeConflict : "This goal is no longer available.";
      } else {
        reloadNeeded = true;
        refresh = selectedDetails && error.status !== 401 && error.status !== 403;
        if (editing && error.code !== "goal_busy" && error.status !== 403) editing.unknown = true;
        message = error.code === "goal_busy" ?
          selectedDetails ? goalWorkingHint :
            "Wait for the current turn to finish before editing the goal." :
          selectedDetails && action === "resume" ? directoryResumeUnknown : goalChangeUnknown;
      }
    } finally {
      if (changing === request) {
        changing = null;
        // A fresh observation is never a retry. Require the user to reopen
        // a draft against the same addressed row after a conflict.
        if (!selectedDetails) showPage(null);
        controls();
        if (refresh && available()) {
          if (!selectedDetails) title.focus({preventScroll: true});
          void read({message, recovery: selectedDetails, focus, resume});
        } else feedback(message);
      }
    }
  }

  if (writing) {
    set.addEventListener("click", () => {
      if (set.hidden || !page || !available() || !canWrite() || pending || changing || reloadNeeded || working() ||
          editing && (editing.scope || editing.unknown || editing.action !== "create")) return;
      feedback("");
      openDraft("create");
    });
    edit.addEventListener("click", () => { void editSelected(); });
    cancel.addEventListener("click", () => {
      if (changing) return;
      if (selectedDetails && pending?.edit) {
        pending.controller.abort();
        pending = null;
      }
      clearDraft();
      controls();
      title.focus({preventScroll: true});
    });
    budgetMode.addEventListener("change", () => { if (editing) editing.budgetChanged = true; controls(); });
    draft.addEventListener("input", () => { if (editing) editing.objectiveChanged = true; controls(); });
    budget.addEventListener("input", () => { if (editing) editing.budgetChanged = true; controls(); });
    form.addEventListener("submit", event => { event.preventDefault(); if (editing) void mutate(editing.action); });
    for (const action of ["pause", "resume"]) actions[action]?.addEventListener("click", () => { void mutate(action); });
    actions.clear?.addEventListener("click", () => {
      if (canWrite() && !pending && !changing && !editing && !reloadNeeded &&
          directoryActionAvailable("clear", chosen()) && confirmClear()) void mutate("clear");
    });
  }

  strip.addEventListener("click", () => {
    if (!available() || dialog.open) return;
    clear(selectedDetails);
    dialog.showModal();
    title.focus();
    void read({initial: true});
  });
  next.addEventListener("click", () => {
    if (page?.next == null || pending || changing || selectedDetails && reloadNeeded || !available()) return;
    if (editing) editing.scope = null;
    title.focus();
    void read({cursor: page.next});
  });
  reload?.addEventListener("click", () => {
    if (!reloadNeeded || pending || changing || !available()) return;
    title.focus();
    void read();
  });
  if (fields) {
    const selectionChanged = goalChanged => {
      if (changing || pending && !pending.selection) return;
      preferredID = selectionID();
      pending?.controller.abort();
      pending = null;
      clearValue();
      if (goalChanged) {
        staleGoalID = "";
      }
      feedback("");
      controls();
    };
    goal?.addEventListener("change", () => selectionChanged(true));
    field?.addEventListener("change", () => selectionChanged(false));
    showField?.addEventListener("click", () => {
      if (chosen() && Object.hasOwn(directoryFields, field.value)) {
        void read({selection: {scope: page.scope, id: selectionID(), field: field.value}});
      }
    });
  }
  history?.addEventListener("toggle", () => {
    if (history.open && fieldReads) advanceFields(fieldReads);
  });
  closeButton.addEventListener("click", () => {
    clear(selectedDetails);
    if (dialog.open) dialog.close();
  });
  dialog.addEventListener("cancel", event => {
    if (changing) event.preventDefault();
    else clear(selectedDetails);
  });
  dialog.addEventListener("close", () => {
    if (dialog.open) return;
    clear(selectedDetails);
    if (available()) strip.focus();
  });
  document.addEventListener("visibilitychange", refreshAccess);
  document.defaultView?.addEventListener("pagehide", close);
  clear();
  return {refreshAccess, invalidate};
}

// Conversation sync owns background reads and cancellation. User actions use
// the scoped callbacks; the view has no timer or native continuation loop.
export function mountGoalView({document, isCurrent, directory, canWrite = () => false, readGoal, writeGoal, onSettled = () => {}, confirm = () => false, reload = () => globalThis.location.reload()}) {
  const get = id => document.getElementById(`goal-${id}`);
  if (directory) return mountGoalDirectory(document, get, isCurrent, directory, confirm);
  const strip = get("strip"), dialog = get("dialog"), set = get("set");
  const form = get("edit-form"), draft = get("draft"), budget = get("budget-draft");
  const budgetMode = get("budget-mode");
  let snapshot = null, error = "", notice = "", retired = false, idle = false, busy = false, epoch = 0;
  let mode = null, editGoal = null, createThreadId = "", operation = null;
  let reloadRequired = false;
  const current = () => !retired && isCurrent();
  const canAct = () => current() && canWrite() && !busy && !error && Boolean(snapshot?.goal);
  const canCreate = () => current() && canWrite() && !busy && !error && idle && snapshot?.goal === null;
  const customBudget = () => budgetMode.value === "custom";
  const draftBudget = () => customBudget() ? Number(budget.value) : null;
  const validDraft = () => validObjective(draft.value) && (!customBudget() || budget.value.trim() && !budget.validity?.badInput && Number.isSafeInteger(draftBudget()) && draftBudget() > 0);
  const clearEdit = () => { mode = null; editGoal = null; createThreadId = ""; if (draft) draft.value = ""; if (budget) budget.value = ""; budgetMode.value = "default"; };
  function render() {
    const goal = snapshot?.goal;
    if (reloadRequired) {
      strip.removeAttribute("aria-haspopup"); strip.removeAttribute("aria-controls");
    } else {
      strip.setAttribute("aria-haspopup", "dialog"); strip.setAttribute("aria-controls", "goal-dialog");
    }
    strip.hidden = !goal && !error && !reloadRequired;
    if (set) { set.hidden = retired || snapshot?.goal !== null; set.disabled = !canCreate(); }
    get("summary").textContent = reloadRequired ? "Conversation changed. Reload this page." : goal?.objective || "Information unavailable";
    strip.title = reloadRequired ? get("summary").textContent : error || goal?.objective || "";
    if (get("warning")) get("warning").hidden = !error || !goal;
    get("objective").textContent = goal?.objective || "";
    renderGoalDetails(get, goal && {...goal, status: statusLabels[goal.status], seconds: Math.floor(goal.timeUsedSeconds)});
    get("status").textContent = notice || error;
    get("status").hidden = !notice && !error;
    for (const action of ["edit", "pause", "resume", "clear"]) {
      const button = get(action);
      if (!button) continue;
      button.hidden = !goal || !canWrite() || Boolean(mode) ||
        action === "pause" && goal.status !== "active" ||
        action === "resume" && !["paused", "blocked", "usageLimited", "budgetLimited"].includes(goal.status);
      button.disabled = !canAct() || action === "edit" && !idle;
    }
    if (form) {
      form.hidden = !mode;
      const custom = customBudget();
      draft.disabled = budgetMode.disabled = busy;
      budget.disabled = busy || !custom; budget.required = custom;
      get("budget-custom").hidden = !custom;
      get("budget-default-hint").hidden = custom;
      budgetMode.setAttribute("aria-describedby", custom ? "goal-budget-hint" : "goal-budget-default-hint");
      get("save").hidden = get("edit-cancel").hidden = !mode;
      get("save").disabled = !(mode === "create" ? canCreate() && snapshot.threadId === createThreadId : canAct()) || !idle || !validDraft();
      get("edit-cancel").disabled = busy;
      get("idle-hint").hidden = !goal || !canWrite() || idle;
    }
    get("close").hidden = Boolean(mode);
    get("close").disabled = busy;
    if (!goal && !error && !notice && !mode && dialog.open) dialog.close();
  }
  async function mutate(action) {
    const creating = action === "create";
    if (creating ? !canCreate() || snapshot.threadId !== createThreadId || !validDraft() :
        !canAct() || action === "edit" && (!idle || !validDraft())) return;
    const expected = creating ? null : action === "edit" ? editGoal : snapshot.goal;
    const expectedThreadId = creating ? createThreadId : expected.threadId;
    const change = creating ? {expectedThreadId, objective: draft.value.trim(),
      ...(draftBudget() === null ? {} : {tokenBudget: draftBudget()})} : action === "edit" ? {objective: draft.value.trim(),
      ...(draftBudget() === editGoal.tokenBudget ? {} : {tokenBudget: draftBudget()})} : {};
    busy = true; ++epoch; operation = new AbortController(); notice = "Saving…"; render();
    try {
      const fresh = await readGoal({signal: operation.signal});
      if (!current()) return;
      if (!validGoalSnapshot(fresh) || fresh.threadId !== expectedThreadId) throw new Error("Goal information is unavailable.");
      snapshot = fresh;
      if (creating ? fresh.goal !== null : !sameGoalIntent(expected, fresh.goal)) {
        if (editGoal && fresh.goal) editGoal = fresh.goal;
        notice = "The goal changed. Review the current goal and your draft before trying again.";
        return;
      }
      if (!canWrite() || (creating || action === "edit") && !idle) throw new Error("Goal information is unavailable.");
      const saved = await writeGoal({action, expectedGoal: fresh.goal, ...change}, {signal: operation.signal});
      if (!current()) return;
      if (!validGoalSnapshot(saved) || saved.threadId !== expectedThreadId || creating && !saved.goal) throw new Error("Could not confirm the change.");
      snapshot = saved; error = "";
      if (creating || action === "edit") { clearEdit(); notice = "Goal saved."; }
      else if (action === "clear") notice = "Goal cleared. Current work was not interrupted.";
      else if (action === "pause") notice = saved.goal?.status === "active" ? "The goal is still active. Check its current status." :
        saved.goal?.status === "paused" ? "Goal paused. The current turn may still be running." : "The goal is not active. The current turn may still be running.";
      else notice = saved.goal?.status === "active" ? "Goal resumed." : "The goal could not be activated. Check its current status and budget.";
    } catch (failure) {
      if (!current()) return;
      notice = failure.code === "goal_busy" ? "Wait for the current turn to finish before editing the goal." :
        failure.code === "goal_conflict" ? "The goal changed. Review the current goal and your draft before trying again." :
        "Could not confirm the change. Review the current goal before trying again.";
      try {
        const fresh = await readGoal({signal: operation.signal});
        if (!current()) return;
        if (!validGoalSnapshot(fresh) || fresh.threadId !== expectedThreadId) throw new Error("Invalid goal snapshot");
        snapshot = fresh; error = "";
        if (editGoal && fresh.goal) editGoal = fresh.goal;
      } catch (_) { error = "Goal information is unavailable."; }
    } finally {
      busy = false; operation = null; ++epoch;
      if (current()) { render(); onSettled(); }
    }
  }
  strip.addEventListener("click", () => {
    if (reloadRequired) { reloadRequired = false; strip.disabled = true; reload(); }
    else if (current()) dialog.showModal();
  });
  set?.addEventListener("click", () => {
    if (!canCreate()) return;
    clearEdit(); mode = "create"; createThreadId = snapshot.threadId;
    notice = ""; render(); dialog.showModal(); draft.focus();
  });
  get("close").addEventListener("click", () => dialog.close());
  dialog.addEventListener("cancel", event => { if (busy) event.preventDefault(); });
  dialog.addEventListener("close", () => {
    clearEdit(); notice = ""; render();
    if (current()) (!strip.hidden ? strip : set && !set.hidden ? set : document.getElementById("message-form")?.querySelector("textarea"))?.focus();
  });
  get("edit")?.addEventListener("click", () => {
    if (!canAct() || !idle) return;
    mode = "edit"; editGoal = snapshot.goal; draft.value = editGoal.objective; budget.value = String(editGoal.tokenBudget ?? "");
    budgetMode.value = editGoal.tokenBudget === null ? "default" : "custom";
    notice = ""; render(); draft.focus();
  });
  get("edit-cancel")?.addEventListener("click", () => {
    if (!busy) dialog.close();
  });
  budgetMode.addEventListener("change", render);
  for (const field of [draft, budget]) field?.addEventListener("input", render);
  form?.addEventListener("submit", event => { event.preventDefault(); if (mode) void mutate(mode); });
  for (const action of ["pause", "resume"]) get(action)?.addEventListener("click", () => { void mutate(action); });
  get("clear")?.addEventListener("click", () => {
    if (canAct() && confirm("Clear this goal? Current work will continue. Use Stop to pause the goal and interrupt the current turn.")) void mutate("clear");
  });
  render();
  return {
    capture: () => epoch,
    hasActiveGoal: () => current() && snapshot?.goal?.status === "active",
    refreshAccess: render,
    apply(observation, options = {}) {
      if (!current() || busy || observation?.epoch !== undefined && observation.epoch !== epoch) return;
      idle = options.idle === true;
      if (observation?.error || !validGoalSnapshot(observation?.snapshot) || snapshot && observation.snapshot.threadId !== snapshot.threadId) {
        error = snapshot?.goal ? "Goal information could not be refreshed. The last confirmed goal is shown." : "Goal information is unavailable.";
      } else {
        snapshot = observation.snapshot;
        error = "";
      }
      render();
    },
    invalidate(options = {}) {
      reloadRequired = options.reloadRequired === true;
      retired = true; ++epoch; operation?.abort(); snapshot = null; error = notice = ""; clearEdit();
      render();
      if (dialog.open) dialog.close();
    },
  };
}
