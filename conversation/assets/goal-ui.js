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
  const value = selectedDetails ? element("p") : objective;
  if (selectedDetails) value.className = "goal-text";
  const next = button("Next"), reload = button("Reload goals");
  closeButton.before(next, reload);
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
  const selectedButtons = selectedDetails ? [edit, ...Object.values(actions)].filter(Boolean) : [];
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
  const savedGoals = selectedDetails ? element("section") : null;
  const savedRows = selectedDetails && element("ul");
  const savedStatus = selectedDetails && element("p");
  const selectedActions = selectedDetails && element("div");
  const fieldButtons = new Map(selectedDetails && fieldSupported ?
    ["blocker", "wait_for"].map(key => [key, button(directoryFields[key])]) : []);
  const fieldActions = fieldButtons.size ? element("div") : null;
  if (savedGoals) {
    savedGoals.className = "codex-saved-goals";
    savedRows.setAttribute("aria-label", "Saved goals");
    savedStatus.setAttribute("role", "status");
    savedGoals.append(element("h3", "Saved goals"), savedStatus, savedRows, next);
    selectedActions.className = "dialog-actions codex-selected-goal-actions";
    closeButton.parentElement.before(selectedActions, savedGoals);
  }
  if (fields) {
    fields.className = selectedDetails ? "codex-goal-field" : "stack";
    if (goalLabel) fields.append(goalLabel);
    value.tabIndex = 0;
    if (field) {
      field.append(...Object.entries(directoryFields).map(([id, name]) => option(id, name)));
      fields.append(fieldLabel, showField, value);
    }
    if (selectedDetails) {
      if (fieldActions) {
        fieldActions.className = "codex-goal-field-actions";
        fieldActions.append(...fieldButtons.values());
        fields.append(fieldActions);
      }
      fields.append(value);
    }
    details.after(fields);
  }

  const relations = new Map();
  if (selectedDetails) {
    for (const [name, label] of [["parent", "Parent goal"], ["replacedBy", "Replaced by"]]) {
      const pair = element("div"), description = element("dd");
      pair.append(element("dt", label), description);
      details.append(pair);
      relations.set(name, {pair, description});
    }
  }
  let page = null, pending = null, retired = false, reloadNeeded = false;
  let fieldRetired = false, fieldFeedback = false, showingEditObjective = false;
  let editing = null, preferredID = "", changing = null, writeRetired = false, editRetired = false;
  let confirmedObjective = null, objectiveReload = false, staleGoalID = "";
  const savedEntries = new Map();
  let selectedID = "", browsing = null, continuation = false;
  const available = () => !retired && !document.hidden && isCurrent();
  const feedback = (text, forField = false) => {
    fieldFeedback = forField;
    status.textContent = text;
    status.hidden = !text;
  };
  function clearValue() {
    showingEditObjective = false;
    value.textContent = "";
    value.hidden = true;
  }
  function showObjective(text = "") {
    if (!selectedDetails) return;
    const row = chosen();
    if (confirmedObjective && (confirmedObjective.scope !== page?.scope || confirmedObjective.id !== row?.id)) {
      confirmedObjective = null;
    }
    objective.textContent = row ? confirmedObjective?.value ?? text : "";
    objective.hidden = !objective.textContent;
  }
  function retireField(message = "") {
    // The callback observes the original field grant. A new grant requires
    // a new mount, even if the directory itself is still current.
    fieldRetired = true;
    if (pending?.selection) {
      pending.controller.abort();
      pending = null;
    }
    if (document.activeElement === field || document.activeElement === showField ||
        document.activeElement === value ||
        (selectedDetails || !writing) && fields?.contains(document.activeElement)) {
      title.focus({preventScroll: true});
    }
    if (fieldLabel) fieldLabel.hidden = showField.hidden = true;
    if (!showingEditObjective) clearValue();
    confirmedObjective = null;
    clearSavedNames();
    objectiveReload = false;
    showObjective();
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
      changing.controller.abort();
      changing = null;
      reloadNeeded = true;
      if (editing) editing.unknown = true;
      feedback(goalChangeUnknown);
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
  function controls() {
    const current = available();
    strip.hidden = !current;
    // A hidden tab or another seat suspends this view. The policy callback
    // includes that scope check, so only call it for the current view.
    const readField = current && fieldAllowed();
    const row = chosen();
    if (fields) {
      fields.hidden = !current || (selectedDetails ? !row || !readField ||
        (!fieldActions || row.status !== "blocked") && value.hidden :
        !(writing || readField) || !page?.goals.length);
      if (fieldActions) fieldActions.hidden = row?.status !== "blocked";
      if (goal) goal.disabled = Boolean(changing || pending && !pending.selection || editing?.scope);
    }
    if (savedGoals) {
      savedGoals.hidden = !current || !page?.goals.length ||
        Boolean(chosen() && page.goals.length === 1 && page.next == null && !continuation);
      savedRows.inert = Boolean(reloadNeeded || changing || pending && !pending.selection || editing?.scope);
    }
    if (field) {
      fieldLabel.hidden = showField.hidden = !readField;
      field.disabled = Boolean(changing || pending && !pending.selection);
      // Keep focus on the initiating button while the guarded read is busy.
      showField.setAttribute("aria-disabled", String(Boolean(pending || changing)));
    }
    for (const control of fieldButtons.values()) {
      control.setAttribute("aria-disabled", String(Boolean(pending || changing)));
    }
    if (writing) {
      if (current) checkWriteAccess();
      const writable = current && canWrite() && !reloadNeeded, busy = Boolean(pending || changing);
      const addressed = editing?.action === "edit" && editing.id === row?.id;
      set.hidden = !writable || selectedDetails && page &&
        (page.next != null || continuation || page.goals.some(unfinishedGoal)) ||
        Boolean(editing && (editing.scope || editing.unknown || editing.action !== "create"));
      set.disabled = !page || busy;
      edit.hidden = !writable || !directoryActionAvailable("edit", row) || !canEdit() ||
        Boolean(editing && (editing.scope || editing.unknown || !addressed));
      edit.disabled = busy;
      for (const [action, node] of Object.entries(actions)) {
        if (!node) continue;
        node.hidden = !writable || Boolean(editing) || !directoryActionAvailable(action, row);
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
      save.disabled = !writable || busy || !page || editing?.scope !== page.scope || !draftChange() ||
        editing?.action === "edit" && (!addressed || row.locked || !canEdit());
      cancel.disabled = Boolean(changing);
      closeButton.disabled = Boolean(changing);
    }
    if (selectedActions) {
      const separate = !savedGoals.hidden;
      if (selectedButtons.length && separate !== (selectedButtons[0].parentElement === selectedActions)) {
        if (separate) selectedActions.append(...selectedButtons);
        else reload.before(...selectedButtons);
      }
      selectedActions.hidden = !separate || !selectedButtons.some(button => !button.hidden);
    }
    next.hidden = page?.next == null;
    next.disabled = reload.disabled = Boolean(pending || changing);
    reload.hidden = !reloadNeeded && !objectiveReload;
  }
  function showSelectedDetails() {
    if (!selectedDetails) return;
    const row = chosen();
    const account = directory.accounting === true ? row?.accounting : null;
    for (const [id, entry] of savedEntries) entry.item.hidden = id === row?.id;
    renderGoalDetails(get, row && {
      status: row.locked ? `${directoryStatuses[row.status]} · Locked` : directoryStatuses[row.status],
      tokensUsed: account?.tokensUsed == null ? null : BigInt(account.tokensUsed),
      tokenBudget: account?.tokenBudget == null ? null : BigInt(account.tokenBudget),
      budgetUnknown: !account,
      seconds: account?.activeMs == null ? null : BigInt(account.activeMs) / 1000n,
    });
    for (const [name, {pair, description}] of relations) {
      const linked = row?.[name];
      pair.hidden = !linked;
      description.textContent = linked ? savedEntries.get(linked)?.value ?? "Saved goal" : "";
    }
    showObjective();
  }
  function readSelectedObjective() {
    const row = chosen();
    if (!selectedDetails || !row) return;
    if (!fieldAllowed()) { feedback("Couldn’t load the objective.", true); return; }
    void read({selection: {scope: page.scope, id: row.id, field: "objective"}, preview: true});
  }
  function unfinishedGoal(row) {
    return !["completed", "cancelled", "replaced"].includes(row.status);
  }
  function clearSavedNames() {
    browsing?.abort();
    browsing = null;
    for (const entry of savedEntries.values()) {
      entry.value = null;
      entry.select.textContent = "Saved goal";
    }
    if (savedStatus) savedStatus.textContent = "";
    for (const [name, {description}] of relations) {
      description.textContent = chosen()?.[name] ? "Saved goal" : "";
    }
  }
  function setSavedName(id, value) {
    const entry = savedEntries.get(id);
    if (!entry) return;
    entry.value = value;
    entry.select.textContent = value;
    for (const [name, {description}] of relations) {
      if (chosen()?.[name] === id) description.textContent = value;
    }
  }
  function selectSavedGoal(row) {
    if (!page?.goals.includes(row) || !available() || reloadNeeded ||
        changing || pending && !pending.selection || editing?.scope) return;
    const value = fieldAllowed() ? savedEntries.get(row.id).value : null;
    browsing?.abort();
    browsing = null;
    pending?.controller.abort();
    pending = null;
    selectedID = preferredID = row.id;
    staleGoalID = "";
    confirmedObjective = value === null ? null : {scope: page.scope, id: row.id, value};
    objectiveReload = false;
    clearValue();
    showSelectedDetails();
    feedback("");
    title.focus({preventScroll: true});
    controls();
    if (value === null) readSelectedObjective();
    else void readSavedNames();
  }
  async function readSavedNames() {
    if (savedGoals.hidden || browsing || pending || changing || reloadNeeded || !page || !available()) return;
    if (!fieldAllowed()) { savedStatus.textContent = "Couldn’t load the objectives."; return; }
    const previous = page, controller = new AbortController();
    const {signal} = controller;
    browsing = controller;
    savedStatus.textContent = "Loading objectives…";
    let failed = false;
    try {
      for (const [id, entry] of savedEntries) {
        if (entry.value !== null || id === selectionID()) continue;
        const selection = {scope: previous.scope, id, field: "objective"};
        let value;
        try {
          if (confirmedObjective?.scope === selection.scope && confirmedObjective.id === id) value = confirmedObjective.value;
          else {
            const result = await directory.goalField({...selection, signal});
            if (result?.scope !== selection.scope || result.id !== selection.id || result.field !== selection.field ||
                typeof result.value !== "string" || !result.value.length) throw new Error();
            value = result.value;
          }
        } catch (error) {
          if (signal.aborted || page !== previous || !available() || !fieldAllowed()) return;
          if (error.status === 404 && error.code === "conversation_scope_retired") { invalidate(); return; }
          if (error.status === 401 || error.status === 403) {
            retireField();
            savedStatus.textContent = "Couldn’t load the objectives.";
            return;
          }
          if (error.code === "goal_stale" || error.code === "goal_missing") {
            clearSavedNames();
            reloadNeeded = true;
            confirmedObjective = null;
            showObjective();
            feedback("The goal list changed.");
            controls();
            return;
          }
          failed = true;
          continue;
        }
        if (signal.aborted || page !== previous || !available() || !fieldAllowed()) return;
        setSavedName(id, value);
      }
      savedStatus.textContent = failed ? "Couldn’t load all objectives." : "";
    } finally {
      if (browsing === controller) browsing = null;
    }
  }
  function showPage(result, cursor) {
    clearSavedNames();
    savedEntries.clear();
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
      const desired = staleGoalID || preferredID;
      const unfinished = rows.filter(unfinishedGoal);
      const active = unfinished.filter(row => row.status === "active");
      const current = active.length === 1 ? active[0] : unfinished.length === 1 ? unfinished[0] : null;
      selectedID = rows.some(row => row.id === desired) ? desired :
        !staleGoalID && !continuation && result?.next == null ? current?.id ?? "" : "";
      if (selectedID === staleGoalID) staleGoalID = "";
      const candidates = active.length ? active : unfinished;
      const listed = [...candidates, ...rows.filter(row => !candidates.includes(row))];
      savedRows.replaceChildren(...listed.map(row => {
        const entry = element("li"), select = button("Saved goal");
        select.classList.add("goal-text");
        select.addEventListener("click", () => selectSavedGoal(row));
        const rowStatus = directoryStatuses[row.status];
        entry.append(select, element("span", row.locked ? `${rowStatus} · Locked` : rowStatus));
        savedEntries.set(row.id, {item: entry, select, value: null});
        return entry;
      }));
    }
    if (field) field.value = "objective";
    clearValue();
    showSelectedDetails();
  }
  function clear() {
    pending?.controller.abort();
    pending = null;
    changing?.controller.abort();
    changing = null;
    clearDraft();
    preferredID = staleGoalID = "";
    confirmedObjective = null;
    reloadNeeded = objectiveReload = false;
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
  }

  // The negotiated client validates structure and owns the read deadline.
  // Keep the initiating page, cut and field attached to this dialog read.
  async function read({cursor, selection, message = "", preview = false, initial = false} = {}) {
    if (!dialog.open || !available() || pending || changing) return;
    if (selection && reloadNeeded) return;
    if (selection && !fieldAllowed()) { controls(); return; }
    if (!selection && browsing) { browsing.abort(); browsing = null; }
    const previous = page, controller = new AbortController(), request = {controller, selection, preview};
    const {signal} = controller;
    const selectedObjective = selectedDetails && selection?.field === "objective";
    pending = request;
    reloadNeeded = false;
    if (!selection || selectedObjective) objectiveReload = false;
    clearValue();
    if (selectedObjective) showObjective("Loading objective…");
    feedback(selection && !selectedObjective ? "Loading field…" : initial ? "Loading goal…" : "", Boolean(selection));
    controls();
    if (signal.aborted) return;
    const current = () => pending === request && dialog.open && page === previous && !signal.aborted &&
      (!selection || selectionID() === selection.id &&
        (preview || selectedDetails || field.value === selection.field));
    const unavailable = error => error.status === 503 && error.code === "goal_unavailable";
    let loadedPage = false;
    try {
      let result;
      if (selection) {
        try {
          result = await directory.goalField({...selection, signal});
        } catch (error) {
          if (!selectedObjective || !unavailable(error) || !current() || !available() || !fieldAllowed()) throw error;
          result = await directory.goalField({...selection, signal});
        }
      } else {
        result = await directory.goalPage({cursor, signal, ...(directory.accounting === true ? {accounting: true} : {})});
      }
      if (!current()) return;
      if (!available()) { close(); return; }
      if (selection) {
        if (!fieldAllowed()) { controls(); return; }
        if (!result || result.scope !== selection.scope || result.id !== selection.id || result.field !== selection.field) throw new Error();
        if (selectedObjective) {
          if (typeof result.value !== "string" || !result.value.length) throw new Error();
          confirmedObjective = {scope: selection.scope, id: selection.id, value: result.value};
          setSavedName(selection.id, result.value);
          showObjective();
        }
        if (!preview) {
          feedback(result.value === null ? "No value." : "", true);
          if (!selectedObjective) {
            value.textContent = result.value ?? "";
            value.hidden = result.value === null;
          }
        }
      } else {
        if (cursor !== undefined && (result.scope !== previous.scope || result.next === cursor)) {
          throw Object.assign(new Error(), {code: "goal_stale"});
        }
        showPage(result, cursor);
        loadedPage = true;
        const notice = typeof message === "function" ? message(result) : message;
        feedback(notice || (cursor === undefined && !result.goals.length ? "No goal set" : ""));
        dialog.scrollTop = 0;
      }
    } catch (error) {
      if (!current()) return;
      if (!available()) { close(); return; }
      if (error.status === 404 && error.code === "conversation_scope_retired") { invalidate(); return; }
      if (selection && !fieldAllowed()) { controls(); return; }
      if (selection && (error.status === 401 || error.status === 403)) {
        retireField(selectedObjective ? "Couldn’t load the objective." : "Couldn’t load the goal field.");
        controls();
      } else if (selectedObjective && error.code !== "goal_stale" && error.code !== "goal_missing") {
        if (!unavailable(error) && !(error instanceof TypeError)) confirmedObjective = null;
        showObjective();
        objectiveReload = true;
        feedback("Couldn’t load the objective.", true);
      } else if (selection && error.status === 404 && error.code === "goal_missing") {
        if (selectedObjective) {
          confirmedObjective = null;
          showObjective();
          staleGoalID = selection.id;
          reloadNeeded = true;
        }
        feedback("This goal is no longer available.", true);
      } else if (selection && error.code !== "goal_stale") {
        feedback("Couldn’t load the goal field.", true);
      } else {
        if (editing) editing.scope = null;
        if (selection) staleGoalID = selection.id;
        showPage(null);
        reloadNeeded = true;
        feedback(error.code === "goal_stale" ? "The goal list changed." : "Couldn’t load the goal.");
      }
    } finally {
      if (pending === request) {
        pending = null;
        controls();
        if (loadedPage) readSelectedObjective();
        if (savedGoals && (loadedPage || selectedObjective)) void readSavedNames();
      }
    }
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

  async function editSelected() {
    const row = chosen();
    if (!directoryActionAvailable("edit", row) || pending || changing || reloadNeeded ||
        !canWrite() || !canEdit() || !available() ||
        editing && (editing.scope || editing.unknown || editing.action !== "edit" || row.id !== editing.id)) return;
    const scope = page.scope, id = row.id;
    const controller = new AbortController(), request = {controller, edit: true};
    pending = request;
    controls();
    feedback("Loading field…");
    try {
      const result = await directory.readEditObjective({scope, id, field: "objective", signal: controller.signal});
      if (pending !== request || !available() || !canWrite() || !canEdit() ||
          page?.scope !== scope || chosen()?.id !== id) return;
      if (result.scope !== scope || result.id !== id || result.field !== "objective" ||
          typeof result.value !== "string" || !result.value.length) throw new Error();
      feedback("");
      if (editing?.objectiveChanged) {
        showingEditObjective = true;
        value.textContent = result.value;
        value.hidden = false;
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
        showPage(null);
        reloadNeeded = true;
        feedback(error.code === "goal_stale" ? "The goal list changed." : "This goal is no longer available.");
      } else {
        feedback("Couldn’t load the objective for editing.");
      }
    } finally {
      if (pending === request) {
        pending = null;
        controls();
      }
    }
  }

  async function mutate(action) {
    const row = chosen(), creating = action === "create", withDraft = creating || action === "edit";
    if (!page || pending || changing || reloadNeeded || !available() || !canWrite() ||
        (withDraft ? editing?.action !== action || editing.scope !== page.scope : editing) ||
        !creating && !directoryActionAvailable(action, row) ||
        action === "edit" && (!canEdit() || row.id !== editing.id)) return;
    const fields = withDraft ? draftChange() : {};
    if (!fields) return;
    const change = {scope: page.scope, action, ...(!creating ? {id: row.id} : {}), ...fields};
    const controller = new AbortController(), request = {controller, action};
    const {signal} = controller;
    changing = request;
    let message = "", refresh = false;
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
        message = observed => {
          const row = observed.scope === result.scope && observed.goals.find(goal => goal.id === result.id);
          return !row ? "Goal saved." : row.status === "active" ? "Goal resumed." :
            "The goal could not be activated. Check its current status and budget.";
        };
      } else {
        message = withDraft ? "Goal saved." : action === "clear" ?
          "Goal cleared. Current work was not interrupted." : "Goal paused. The current turn may still be running.";
      }
    } catch (error) {
      if (!current()) return;
      if (error.status === 404 && error.code === "conversation_scope_retired") { invalidate(); return; }
      if (error.status === 403) writeRetired = true;
      if (editing) editing.scope = null;
      preferredID = change.id ?? "";
      if (error.code === "goal_stale" || error.code === "goal_missing") {
        refresh = true;
        message = error.code === "goal_stale" ? goalChangeConflict : "This goal is no longer available.";
      } else {
        reloadNeeded = true;
        if (editing && error.code !== "goal_busy" && error.status !== 403) editing.unknown = true;
        message = error.code === "goal_busy" ? "Wait for the current turn to finish before editing the goal." : goalChangeUnknown;
      }
    } finally {
      if (changing === request) {
        changing = null;
        // A fresh observation is never a retry. Require the user to reopen
        // a draft against the same addressed row after a conflict.
        showPage(null);
        controls();
        if (refresh && available()) {
          title.focus({preventScroll: true});
          void read({message});
        } else feedback(message);
      }
    }
  }

  if (writing) {
    set.addEventListener("click", () => {
      if (set.hidden || !page || !available() || !canWrite() || pending || changing || reloadNeeded ||
          editing && (editing.scope || editing.unknown || editing.action !== "create")) return;
      feedback("");
      openDraft("create");
    });
    edit.addEventListener("click", () => { void editSelected(); });
    cancel.addEventListener("click", () => { if (!changing) { clearDraft(); controls(); title.focus({preventScroll: true}); } });
    budgetMode.addEventListener("change", () => { if (editing) editing.budgetChanged = true; controls(); });
    draft.addEventListener("input", () => { if (editing) editing.objectiveChanged = true; controls(); });
    budget.addEventListener("input", () => { if (editing) editing.budgetChanged = true; controls(); });
    form.addEventListener("submit", event => { event.preventDefault(); if (editing) void mutate(editing.action); });
    for (const action of ["pause", "resume"]) actions[action]?.addEventListener("click", () => { void mutate(action); });
    actions.clear?.addEventListener("click", () => {
      if (canWrite() && !pending && !changing && !editing && !reloadNeeded &&
          directoryActionAvailable("clear", chosen()) && confirm("Clear this goal? Current work will continue. Use Stop to pause the goal and interrupt the current turn.")) void mutate("clear");
    });
  }

  strip.addEventListener("click", () => {
    if (!available() || dialog.open) return;
    clear();
    dialog.showModal();
    title.focus();
    void read({initial: true});
  });
  next.addEventListener("click", () => {
    if (page?.next == null || pending || changing || !available()) return;
    if (editing) editing.scope = null;
    title.focus();
    void read({cursor: page.next});
  });
  reload.addEventListener("click", () => {
    if ((!reloadNeeded && !objectiveReload) || pending || changing || !available()) return;
    title.focus();
    if (objectiveReload) readSelectedObjective();
    else void read();
  });
  if (fields) {
    const selectionChanged = goalChanged => {
      if (changing || pending && !pending.selection) return;
      if (!goalChanged && pending?.preview) return;
      preferredID = selectionID();
      pending?.controller.abort();
      pending = null;
      clearValue();
      if (goalChanged) {
        confirmedObjective = null;
        staleGoalID = "";
        objectiveReload = false;
        showSelectedDetails();
      }
      feedback("");
      controls();
      if (goalChanged) readSelectedObjective();
    };
    goal?.addEventListener("change", () => selectionChanged(true));
    field?.addEventListener("change", () => selectionChanged(false));
    showField?.addEventListener("click", () => {
      if (chosen() && Object.hasOwn(directoryFields, field.value)) {
        void read({selection: {scope: page.scope, id: selectionID(), field: field.value}});
      }
    });
  }
  for (const [field, control] of fieldButtons) control.addEventListener("click", () => {
    if (chosen()?.status === "blocked") {
      void read({selection: {scope: page.scope, id: selectionID(), field}});
    }
  });
  closeButton.addEventListener("click", close);
  dialog.addEventListener("cancel", event => { if (changing) event.preventDefault(); else clear(); });
  dialog.addEventListener("close", () => {
    if (dialog.open) return;
    clear();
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
