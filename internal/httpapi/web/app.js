const POLL_MS = 5000;

const state = {
    page: "overview",
    jobs: [],
    loops: [],
    google: [],
    googleStats: { total: 0, available: 0, phase1_ready: 0 },
    googlePage: { index: 0, cursors: [null], nextCursor: "", limit: 100, loading: false },
    roblox: [],
    robloxStats: { total: 0, persistent: 0, harvested: 0, available: 0 },
    proxies: [],
    runners: [],
    downloadLinks: [],
    downloadEditing: null,
    detailJobId: null,
    detailEvents: [],
    busy: false,
    lastLoaded: 0,
    search: { jobs: "", google: "", proxies: "" },
};

const $ = (id) => document.getElementById(id);

let loadRobloxExport = null;

function saveTextFile(filename, text) {
    const url = URL.createObjectURL(new Blob([text], { type: "text/plain;charset=utf-8" }));
    const link = document.createElement("a");
    link.href = url;
    link.download = filename;
    document.body.append(link);
    link.click();
    link.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function el(tag, attrs, children) {
    const node = document.createElement(tag);
    if (attrs) {
        for (const [key, value] of Object.entries(attrs)) {
            if (value === null || value === undefined || value === false) continue;
            if (key === "class") node.className = value;
            else if (key === "text") node.textContent = value;
            else if (key.startsWith("on") && typeof value === "function") {
                node.addEventListener(key.slice(2), value);
            } else if (value === true) node.setAttribute(key, "");
            else node.setAttribute(key, String(value));
        }
    }
    if (children !== undefined && children !== null) {
        for (const child of Array.isArray(children) ? children : [children]) {
            if (child === null || child === undefined || child === false) continue;
            node.appendChild(typeof child === "string" ? document.createTextNode(child) : child);
        }
    }
    return node;
}

async function api(path, options = {}) {
    const init = { method: options.method || "GET", headers: {} };
    if (options.rawBody !== undefined) {
        init.headers["Content-Type"] = "text/plain";
        init.body = options.rawBody;
    } else if (options.body !== undefined) {
        init.headers["Content-Type"] = "application/json";
        init.body = JSON.stringify(options.body);
    }
    if (options.ifMatch) init.headers["If-Match"] = options.ifMatch;
    let response;
    try {
        response = await fetch(path, init);
    } catch (error) {
        throw new Error("Cannot reach the server. Is it running?");
    }
    const text = await response.text();
    let data = null;
    if (text) {
        try {
            data = JSON.parse(text);
        } catch {
            data = text;
        }
    }
    if (!response.ok) {
        const message =
            (data && data.error && (data.error.message || data.error.code)) ||
            `Request failed (${response.status})`;
        const error = new Error(message);
        error.status = response.status;
        error.data = data;
        throw error;
    }
    return { data, etag: response.headers.get("ETag") };
}

function toast(message, bad = false) {
    const node = $("toast");
    node.textContent = message;
    node.classList.toggle("bad", bad);
    node.hidden = false;
    clearTimeout(toast.timer);
    toast.timer = setTimeout(() => {
        node.hidden = true;
    }, 4200);
}

let confirmResolve = null;

function confirmAction(message) {
    const dialog = $("confirm-dialog");
    if (!dialog || typeof dialog.showModal !== "function") return Promise.resolve(window.confirm(message));
    $("confirm-dialog-message").textContent = message;
    dialog.returnValue = "";
    return new Promise((resolve) => {
        if (confirmResolve) confirmResolve(false);
        confirmResolve = resolve;
        dialog.showModal();
    });
}

function fmtTime(value) {
    if (!value) return "—";
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return "—";
    return date.toLocaleString();
}

function shortId(value) {
    if (!value) return "—";
    return String(value).slice(0, 8);
}

function jobLabel(type) {
    switch (type) {
        case "phase1":
            return "Phase 1";
        case "phase2":
            return "Phase 2 only";
        case "phase3_harvest":
            return "Phase 3 + harvest";
        case "phase2_phase3_harvest":
            return "Phase 2 + Phase 3 + harvest";
        case "phase1_phase2_harvest":
            return "Phase 1 + Phase 2 + harvest";
        case "phase1_phase2_phase3_harvest":
            return "Phase 1 + Phase 2 + Phase 3 + harvest";
        case "phase1_phase2":
            return "Phase 1 + Phase 2 (no harvest)";
        default:
            return type || "Job";
    }
}

function stateBadge(value) {
    const state = String(value || "unknown");
    let tone = "";
    if (["succeeded", "available", "connected", "phase1_ready", "harvested"].includes(state)) tone = "ok";
    else if (["failed", "disabled", "disconnected", "canceled"].includes(state)) tone = "bad";
    else if (["queued", "assigned", "running", "reserved", "persistent", "looping"].includes(state)) tone = "warn";
    else if (state === "used") tone = "info";
    const label = state === "persistent" ? "consistent" : state.replace(/_/g, " ");
    return el("span", { class: `badge ${tone}`, text: label });
}

function sortPhase3Runners(runners) {
    return [...runners].sort((a, b) => {
        const connected = Number(Boolean(b.connected)) - Number(Boolean(a.connected));
        if (connected) return connected;
        const ready = Number(b.state === "ready") - Number(a.state === "ready");
        if (ready) return ready;
        const name = String(a.name || "").localeCompare(String(b.name || ""), undefined, {
            numeric: true,
            sensitivity: "base",
        });
        if (name) return name;
        return String(a.id || "").localeCompare(String(b.id || ""));
    });
}

function phase3RunnerRow(runner, onEdit) {
    const connected = Boolean(runner.connected);
    const maintenance = runner.state === "maintenance";
    const connection = connected ? "Đã kết nối" : "Chưa kết nối";
    const actions = [
        el("span", {
            class: `mb-runner-light ${connected ? "is-on" : "is-off"}`,
            role: "img",
            "aria-label": connection,
            title: connection,
        }),
        el("span", {
            class: `badge ${maintenance ? "bad" : "ok"}`,
            text: maintenance ? "Bảo trì" : "Sẵn sàng",
        }),
        el("span", {
            class: "mb-runner-proxy",
            text: `${Number(runner.proxy_count || 0).toLocaleString()} proxy`,
        }),
    ];
    if (typeof onEdit === "function") {
        actions.push(el("button", {
            class: "btn secondary small",
            type: "button",
            text: "Edit",
            onclick: () => onEdit(runner),
        }));
    }
    return el("div", { class: "mb-runner-row" }, [
        el("div", { class: "mb-runner-name", text: runner.name || runner.id || "—", title: runner.name || "" }),
        el("div", { class: "mb-runner-actions mb-runner-p3-actions" }, actions),
    ]);
}

function renderPhase3RunnerList(list, runners, emptyText, onEdit) {
    if (!list) return;
    list.replaceChildren();
    if (!runners || !runners.length) {
        list.appendChild(el("div", { class: "mb-runner-empty", text: emptyText }));
        return;
    }
    for (const runner of sortPhase3Runners(runners)) {
        list.appendChild(phase3RunnerRow(runner, onEdit));
    }
}

function emptyRow(colspan, text) {
    return el("tr", null, el("td", { colspan: String(colspan), class: "empty", text }));
}

function filterRows(rows, query, fields) {
    const needle = query.trim().toLowerCase();
    if (!needle) return rows;
    return rows.filter((row) =>
        fields.some((field) => String(row[field] ?? "").toLowerCase().includes(needle))
    );
}

function accountById(list, id) {
    if (!id) return null;
    return list.find((item) => item.id === id) || null;
}

function googleName(id) {
    const found = accountById(state.google, id);
    return found ? found.email : shortId(id);
}

function runnerName(id) {
    if (!id) return "—";
    const found = accountById(state.runners, id);
    return found ? found.name : shortId(id);
}

function googlePagePath(cursor) {
    const params = new URLSearchParams();
    params.set("limit", String(state.googlePage.limit));
    if ($("google-archived").checked) params.set("include_archived", "true");
    if (cursor) params.set("before", cursor);
    return `/api/v1/google-accounts?${params}`;
}

async function fetchGooglePage(cursor) {
    const { data } = await api(googlePagePath(cursor));
    return data;
}

function resetGooglePager() {
    state.googlePage.index = 0;
    state.googlePage.cursors = [null];
    state.googlePage.nextCursor = "";
}

async function fetchAll() {
    if (state.busy) return false;
    state.busy = true;
    $("refresh").disabled = true;
    try {
        const cursor = state.googlePage.cursors[state.googlePage.index] || "";
        const [jobs, loops, google, googleStats, roblox, robloxStats, proxies, runners, downloads] = await Promise.all([
            api("/api/v1/jobs?limit=500"),
            api("/api/v1/loops"),
            fetchGooglePage(cursor),
            api("/api/v1/google-accounts/summary"),
            api("/api/v1/roblox-accounts?limit=1000"),
            api("/api/v1/roblox-accounts/summary"),
            api("/api/v1/proxies?limit=1000" + archivedQuery("proxies")),
            api("/api/v1/runners"),
            api("/api/v1/download-links"),
        ]);
        state.jobs = jobs.data.items || [];
        state.loops = loops.data.items || [];
        state.google = google.items || [];
        state.googlePage.nextCursor = google.next_cursor || "";
        state.googleStats = googleStats.data || { total: 0, available: 0, phase1_ready: 0 };
        state.roblox = roblox.data.items || [];
        state.robloxStats = robloxStats.data || { total: 0, persistent: 0, harvested: 0, available: 0 };
        state.proxies = proxies.data.items || [];
        state.runners = runners.data.items || [];
        state.downloadLinks = downloads.data.items || [];
        renderAll();
        state.lastLoaded = Date.now();
        setServerState("ok", "Server connected");
        return true;
    } catch {
        const last = state.lastLoaded ? `Last updated ${fmtTime(state.lastLoaded)}` : "No data loaded";
        setServerState("bad", `Refresh failed · ${last}`);
        return false;
    } finally {
        $("refresh").disabled = false;
        state.busy = false;
    }
}

function archivedQuery(kind) {
    const box = $(`${kind}-archived`);
    return box && box.checked ? "&include_archived=true" : "";
}

function setServerState(kind, text) {
    const pill = $("server-state");
    pill.classList.remove("ok", "bad", "warn");
    pill.classList.add(kind);
    $("server-state-text").textContent = text;
}

function renderAll() {
    renderStats();
    renderOverviewJobs();
    renderJobs();
    renderLoops();
    renderRunners();
    renderDownloads();
    renderGoogle();
    renderProxies();
    renderJobFormOptions();
    renderLoopFormOptions();
    if (state.detailJobId) renderDetail();
}

function renderStats() {
    const roblox = state.roblox.filter((r) => !r.deleted_at);
    const proxies = state.proxies.filter((p) => !p.deleted_at);
    const activeJobs = state.jobs.filter((j) => ["queued", "assigned", "running"].includes(j.state));
    const connected = state.runners.filter((r) => r.connected);

    const google = state.googleStats;
    const googleTotal = Number(google.total) || 0;
    const googleAvailable = Number(google.available) || 0;
    const googleReady = Number(google.phase1_ready) || 0;
    $("stat-google").textContent = googleAvailable.toLocaleString();
    $("stat-google-note").textContent = `available of ${googleTotal.toLocaleString()} total · ${googleReady.toLocaleString()} Phase 1 ready`;
    $("google-available-big").textContent = googleAvailable.toLocaleString();
    $("google-page-stats").textContent = `${googleTotal.toLocaleString()} total · ${googleReady.toLocaleString()} Phase 1 ready.`;

    $("stat-roblox").textContent = (Number(state.robloxStats.total) || roblox.length).toLocaleString();
    const persistent = Number(state.robloxStats.persistent) || 0;
    const harvested = Number(state.robloxStats.harvested) || 0;
    $("stat-roblox-note").textContent = `${persistent.toLocaleString()} consistent · ${harvested.toLocaleString()} harvested`;

    $("stat-proxies").textContent = String(proxies.length);
    const enabled = proxies.filter((p) => p.enabled).length;
    $("stat-proxies-note").textContent = `${enabled} enabled`;

    $("stat-runners").textContent = String(connected.length);
    $("stat-runners-note").textContent = `${state.runners.length} registered`;

    $("stat-jobs").textContent = String(activeJobs.length);
    const failed = state.jobs.filter((j) => j.state === "failed").length;
    $("stat-jobs-note").textContent = `${failed} failed among loaded jobs`;
}

function renderOverviewJobs() {
    const body = $("overview-jobs");
    body.replaceChildren();
    const recent = state.jobs.slice(0, 8);
    if (!recent.length) {
        body.appendChild(emptyRow(5, "No jobs yet. Open Jobs to create the first one."));
        return;
    }
    for (const job of recent) {
        body.appendChild(
            el("tr", null, [
                el("td", { text: jobLabel(job.type) }),
                el("td", { text: jobAccountName(job) }),
                el("td", null, stateBadge(job.state)),
                el("td", { text: runnerName(job.runner_id) }),
                el("td", { text: fmtTime(job.created_at) }),
            ])
        );
    }
}

function jobAccountName(job) {
    if (job.google_account_id) return job.google_email || googleName(job.google_account_id);
    if (job.roblox_account_id) {
        if (job.roblox_username) return job.roblox_username;
        const account = accountById(state.roblox, job.roblox_account_id);
        return account ? account.username || shortId(account.id) : shortId(job.roblox_account_id);
    }
    return "—";
}

function renderJobs() {
    const body = $("jobs-body");
    body.replaceChildren();
    const rows = filterRows(state.jobs, state.search.jobs, ["id", "type", "state"]);
    if (!rows.length) {
        body.appendChild(emptyRow(7, "No jobs match."));
        return;
    }
    for (const job of rows) {
        const active = ["queued", "assigned", "running"].includes(job.state);
        const actions = el("div", { class: "row-actions" }, [
            el("button", {
                class: "btn secondary small",
                type: "button",
                text: "Details",
                onclick: () => openJob(job.id),
            }),
            active
                ? el("button", {
                      class: "btn danger small",
                      type: "button",
                      text: "Cancel",
                      onclick: () => cancelJob(job.id),
                  })
                : null,
        ]);
        body.appendChild(
            el("tr", null, [
                el("td", { text: jobLabel(job.type) }),
                el("td", { text: jobAccountName(job) }),
                el("td", null, stateBadge(job.state)),
                el("td", { text: runnerName(job.runner_id) }),
                el("td", { text: fmtTime(job.created_at) }),
                el("td", { text: fmtTime(job.finished_at) }),
                el("td", null, actions),
            ])
        );
    }
}

function renderLoops() {
    const body = $("loops-body");
    body.replaceChildren();
    if (!state.loops.length) {
        body.appendChild(emptyRow(8, "No loops yet. Create one above."));
        return;
    }
    for (const loop of state.loops) {
        const active = !loop.stopped_at;
        const actions = active
            ? el("button", {
                  class: "btn danger small",
                  type: "button",
                  text: "Stop",
                  onclick: () => stopLoop(loop.id),
              })
            : null;
        body.appendChild(
            el("tr", null, [
                el("td", { text: jobLabel("phase1_phase2") }),
                el("td", { text: String(loop.job_count) }),
                el("td", { text: `${loop.interval_minutes} min` }),
                el("td", { text: loop.requested_runner_id ? runnerName(loop.requested_runner_id) : "Automatic" }),
                el("td", { text: active ? fmtTime(loop.next_run_at) : "—" }),
                el("td", { text: fmtTime(loop.last_run_at) }),
                el("td", null, active
                    ? el("span", { class: "badge warn", text: "looping" })
                    : el("span", { class: "badge", text: "stopped" })),
                el("td", null, actions ? el("div", { class: "row-actions" }, [actions]) : null),
            ])
        );
    }
}

function updateLoopSubmit() {
    const count = Number.parseInt($("loop-count").value, 10);
    const interval = Number.parseInt($("loop-interval").value, 10);
    const ok = Number.isInteger(count) && count >= 1 && count <= 100000
        && Number.isInteger(interval) && interval >= 1 && interval <= 10080;
    $("loop-submit").disabled = !ok;
    const googleAvailable = (Number(state.googleStats.available) || 0).toLocaleString();
    const taken = ok
        ? `${count.toLocaleString()} Google account${count === 1 ? "" : "s"}`
        : "a set of available Google accounts";
    $("loop-hint").textContent =
        `Takes ${taken} (${googleAvailable} available now) and reuses the same accounts every cycle. Each cycle adds one normal Phase 1 + Phase 2 job per account.`;
}

function renderLoopFormOptions() {
    fillRunnerSelect($("loop-runner"));
    updateLoopSubmit();
}

async function submitLoop(event) {
    event.preventDefault();
    const count = Number.parseInt($("loop-count").value, 10);
    const interval = Number.parseInt($("loop-interval").value, 10);
    if (!Number.isInteger(count) || count < 1 || count > 100000) {
        return toast("Jobs per cycle must be between 1 and 100000.", true);
    }
    if (!Number.isInteger(interval) || interval < 1 || interval > 10080) {
        return toast("Interval must be between 1 and 10080 minutes.", true);
    }
    const body = { job_count: count, interval_minutes: interval };
    const runner = $("loop-runner").value;
    if (runner) body.requested_runner_id = runner;
    const msg = $("loop-msg");
    msg.textContent = "Starting…";
    msg.className = "inline-msg";
    try {
        const { data } = await api("/api/v1/loops", { method: "POST", body });
        msg.textContent = `Loop started: ${data.job_count} job${data.job_count === 1 ? "" : "s"} every ${data.interval_minutes} minutes.`;
        msg.className = "inline-msg ok";
        toast("Loop started.");
        await fetchAll();
    } catch (error) {
        msg.textContent = error.message;
        msg.className = "inline-msg bad";
    }
}

async function stopLoop(id) {
    if (!(await confirmAction("Stop this loop? No new jobs will be added. Jobs already created keep running."))) return;
    try {
        await api(`/api/v1/loops/${id}/stop`, { method: "POST" });
        toast("Loop stopped.");
        await fetchAll();
    } catch (error) {
        toast(error.message, true);
    }
}

function fillRunnerSelect(select) {
    const keepRunner = select.value;
    select.replaceChildren(el("option", { value: "", text: "Automatic (any runner)" }));
    for (const runner of state.runners) {
        select.appendChild(
            el("option", {
                value: runner.id,
                text: `${runner.name}${runner.connected ? "" : " (offline)"}`,
            })
        );
    }
    if (state.runners.some((r) => r.id === keepRunner)) select.value = keepRunner;
}

function renderJobFormOptions() {
    const type = $("job-type").value;
    fillRunnerSelect($("job-runner"));

    const needsRoblox = type === "phase3_harvest";
    $("job-birthday").hidden = type === "phase1_phase2_harvest";

    const googleAvailable = (Number(state.googleStats.available) || 0).toLocaleString();
    let hint = "";
    if (type === "phase1_phase2_harvest") {
        hint = `Uses available Google accounts (${googleAvailable} available). Signs in, reaches Roblox, saves each account as consistent.`;
    }
    if (type === "phase1_phase2_phase3_harvest") {
        hint = `Uses available Google accounts (${googleAvailable} available). Signs in, reaches Roblox, upgrades the account through the Roblox API, sets its password and saves it as harvested.`;
    }
    if (type === "phase3_harvest") {
        const consistentAvailable = (Number(state.robloxStats.available) || 0).toLocaleString();
        hint = `Uses consistent Roblox accounts (${consistentAvailable} available). Opens each with its saved Phase 2 cookie, upgrades it through the Roblox API, sets its password and saves it as harvested.`;
    }
    $("job-hint").textContent = hint;
    updateJobSubmit();
}

function updateJobSubmit() {
    const count = Number.parseInt($("job-count").value, 10);
    const ok = Number.isInteger(count) && count >= 1 && count <= 100000;
    $("job-submit").disabled = !ok;
}

async function submitJob(event) {
    event.preventDefault();
    const type = $("job-type").value;
    const count = Number.parseInt($("job-count").value, 10);
    if (!Number.isInteger(count) || count < 1 || count > 100000) {
        return toast("Number of jobs must be between 1 and 100000.", true);
    }
    const body = { type, count, payload: {} };
    const runner = $("job-runner").value;
    if (runner) body.requested_runner_id = runner;
    if (type !== "phase1_phase2_harvest") {
        const month = $("job-month").value.trim();
        const day = $("job-day").value.trim();
        const year = $("job-year").value.trim();
        if (month) body.payload.phase3_birth_month = month;
        if (day) body.payload.phase3_birth_day = day;
        if (year) body.payload.phase3_birth_year = year;
    }
    const msg = $("job-msg");
    msg.textContent = "Creating…";
    msg.className = "inline-msg";
    try {
        const { data } = await api("/api/v1/jobs", { method: "POST", body });
        const created = data.created || 0;
        const requested = data.requested || count;
        msg.textContent =
            created === requested
                ? `Created ${created} ${jobLabel(type)} job${created === 1 ? "" : "s"}.`
                : `Created ${created} of ${requested} jobs: inventory ran out.`;
        msg.className = created === requested ? "inline-msg ok" : "inline-msg bad";
        toast(created ? "Jobs created." : "No eligible accounts.", !created);
        await fetchAll();
        if (data.job_ids && data.job_ids.length) openJob(data.job_ids[0]);
    } catch (error) {
        msg.textContent = error.message;
        msg.className = "inline-msg bad";
    }
}

async function openJob(id) {
    state.detailJobId = id;
    setPage("jobs");
    await loadDetail();
}

async function loadDetail() {
    if (!state.detailJobId) return;
    try {
        const [job, events] = await Promise.all([
            api(`/api/v1/jobs/${state.detailJobId}`),
            api(`/api/v1/jobs/${state.detailJobId}/events`),
        ]);
        state.detailJob = job.data;
        state.detailEvents = events.data.items || [];
        renderDetail();
    } catch (error) {
        if (error.status === 404) {
            state.detailJobId = null;
            $("job-detail").hidden = true;
        }
    }
}

function renderDetail() {
    const panel = $("job-detail");
    const job = state.detailJob;
    if (!state.detailJobId || !job) {
        panel.hidden = true;
        return;
    }
    panel.hidden = false;
    panel.replaceChildren();

    const active = ["queued", "assigned", "running"].includes(job.state);
    const head = el("div", { class: "job-detail-head" }, [
        el("h2", { text: `${jobLabel(job.type)} job` }),
        el("div", { class: "row-actions" }, [
            active
                ? el("button", {
                      class: "btn danger small",
                      type: "button",
                      text: "Cancel job",
                      onclick: () => cancelJob(job.id),
                  })
                : null,
            el("button", {
                class: "btn secondary small",
                type: "button",
                text: "Close",
                onclick: () => {
                    state.detailJobId = null;
                    panel.hidden = true;
                },
            }),
        ]),
    ]);
    panel.appendChild(head);

    const kv = el("div", { class: "kv" }, [
        kvItem("State", stateBadge(job.state)),
        kvItem("Account", jobAccountName(job)),
        kvItem("Runner", runnerName(job.runner_id)),
        kvItem("Job ID", el("span", { class: "mono", text: job.id })),
        kvItem("Attempt", String(job.attempt_number || "—")),
        kvItem("Created", fmtTime(job.created_at)),
        kvItem("Started", fmtTime(job.started_at)),
        kvItem("Finished", fmtTime(job.finished_at)),
        job.error_message ? kvItem("Error", `${job.error_code ? job.error_code + ": " : ""}${job.error_message}`) : null,
        job.cancel_requested ? kvItem("Cancel requested", "Yes") : null,
    ]);
    panel.appendChild(kv);

    panel.appendChild(el("h2", { text: "Events" }));
    const table = el("table", { class: "events-table" }, [
        el("thead", null, el("tr", null, [
            el("th", { text: "Time" }),
            el("th", { text: "Level" }),
            el("th", { text: "Message" }),
        ])),
        el("tbody", null, state.detailEvents.length
            ? state.detailEvents.map((event) =>
                  el("tr", null, [
                      el("td", { text: fmtTime(event.created_at) }),
                      el("td", { text: event.level || "info" }),
                      el("td", { text: event.message || "" }),
                  ])
              )
            : emptyRow(3, "No events recorded yet.")),
    ]);
    panel.appendChild(el("div", { class: "table-wrap" }, table));
}

function kvItem(label, value) {
    return el("div", { class: "kv-item" }, [
        el("div", { class: "kv-label", text: label }),
        el("div", { class: "kv-value" }, typeof value === "string" ? value : value),
    ]);
}

async function cancelJob(id) {
    if (!(await confirmAction("Cancel this job? A running browser will be stopped."))) return;
    try {
        await api(`/api/v1/jobs/${id}/cancel`, { method: "POST" });
        toast("Cancel requested.");
        await fetchAll();
        if (state.detailJobId === id) await loadDetail();
    } catch (error) {
        toast(error.message, true);
    }
}

function renderRunners() {
    const body = $("runners-body");
    body.replaceChildren();
    if (!state.runners.length) {
        body.appendChild(emptyRow(7, "No runners connected yet. Start Camoucat Runner and point it at this server."));
        return;
    }
    const sorted = [...state.runners].sort((a, b) => Number(b.connected) - Number(a.connected));
    for (const runner of sorted) {
        const capabilities = (runner.capabilities || []).join(", ") || "—";
        body.appendChild(
            el("tr", null, [
                el("td", null, [
                    el("div", { text: runner.name }),
                    el("div", { class: "mono muted", text: runner.id }),
                ]),
                el("td", null, stateBadge(runner.connected ? "connected" : "disconnected")),
                el("td", { text: runner.os || "—" }),
                el("td", { text: String(runner.active_slots || 0) }),
                el("td", { text: `${Math.round(runner.cpu_percent || 0)}% / ${Math.round(runner.memory_percent || 0)}%` }),
                el("td", { text: capabilities }),
                el("td", { text: fmtTime(runner.last_seen_at) }),
            ])
        );
    }
}

const DOWNLOAD_ROWS = [
    { slot: "runner", name: "Runner", downloadLabel: "Download Runner", docsLabel: "Hướng dẫn chạy runner" },
    { slot: "bypass", name: "Bypass cookie", downloadLabel: "Download Bypass cookie", docsLabel: "Hướng dẫn sử dụng" },
];

function renderDownloadEdit(row, link) {
    const downloadInput = el("input", {
        type: "url",
        required: true,
        spellcheck: "false",
        value: link.download_url,
        placeholder: "https://",
    });
    const docsInput = el("input", {
        type: "url",
        required: true,
        spellcheck: "false",
        value: link.docs_url,
        placeholder: "https://",
    });
    const message = el("span", { class: "inline-msg", role: "status" });
    const save = el("button", { class: "btn primary", type: "submit", text: "Save links" });
    const cancel = el("button", {
        class: "btn secondary",
        type: "button",
        text: "Cancel",
        onclick: () => {
            state.downloadEditing = null;
            renderDownloads();
        },
    });
    const form = el("form", { class: "download-edit", autocomplete: "off" }, [
        el("label", { class: "field" }, [el("span", { text: "Download link" }), downloadInput]),
        el("label", { class: "field" }, [el("span", { text: "Guide link" }), docsInput]),
        el("div", { class: "form-actions" }, [save, cancel, message]),
    ]);
    form.addEventListener("submit", async (event) => {
        event.preventDefault();
        save.disabled = true;
        cancel.disabled = true;
        message.textContent = "Saving…";
        message.className = "inline-msg";
        try {
            const { data } = await api(`/api/v1/download-links/${row.slot}`, {
                method: "PUT",
                body: { download_url: downloadInput.value, docs_url: docsInput.value },
            });
            const index = state.downloadLinks.findIndex((item) => item.slot === row.slot);
            if (index >= 0) state.downloadLinks[index] = data;
            else state.downloadLinks.push(data);
            state.downloadEditing = null;
            renderDownloads();
            toast("Download links updated.");
        } catch (error) {
            save.disabled = false;
            cancel.disabled = false;
            message.textContent = error.message;
            message.className = "inline-msg bad";
        }
    });
    return form;
}

function renderDownloads() {
    const container = $("download-links");
    container.replaceChildren();
    for (const [index, row] of DOWNLOAD_ROWS.entries()) {
        const link = state.downloadLinks.find((item) => item.slot === row.slot);
        if (!link) {
            container.appendChild(el("p", { class: "download-empty", text: `No ${row.name} link configured.` }));
            continue;
        }
        const body = el("div", null, [
            el("h2", { class: "download-name", text: row.name }),
        ]);
        if (state.downloadEditing === row.slot) {
            body.appendChild(renderDownloadEdit(row, link));
        } else {
            body.appendChild(el("div", { class: "form-actions" }, [
                el("a", {
                    class: "btn primary",
                    href: link.download_url,
                    target: "_blank",
                    rel: "noopener noreferrer",
                    text: row.downloadLabel,
                }),
                el("a", {
                    class: "btn secondary",
                    href: link.docs_url,
                    target: "_blank",
                    rel: "noopener noreferrer",
                    text: row.docsLabel,
                }),
                el("button", {
                    class: "btn secondary",
                    type: "button",
                    "aria-label": `Edit ${row.name} links`,
                    text: "Edit links",
                    onclick: () => {
                        state.downloadEditing = row.slot;
                        renderDownloads();
                    },
                }),
            ]));
        }
        container.appendChild(el("article", { class: "download-row" }, [
            el("span", { class: "download-index", text: String(index + 1).padStart(2, "0") }),
            body,
        ]));
    }
}

function renderGoogle() {
    const body = $("google-body");
    const page = state.googlePage;
    body.replaceChildren();
    $("google-newer").disabled = page.loading || page.index === 0;
    $("google-older").disabled = page.loading || !page.nextCursor;
    let info = `Page ${page.index + 1}`;
    if (state.google.length) info += ` · ${state.google.length} rows`;
    if (page.loading) info += " · Loading…";
    $("google-page-info").textContent = info;
    const rows = filterRows(state.google, state.search.google, ["email", "state", "id"]);
    if (!rows.length) {
        body.appendChild(emptyRow(6, state.search.google ? "No Google accounts match on this page." : "No Google accounts on this page."));
        return;
    }
    for (const account of rows) {
        const archived = Boolean(account.deleted_at);
        const toggle =
            account.state === "available" || account.state === "disabled"
                ? el("button", {
                      class: "btn secondary small",
                      type: "button",
                      text: account.state === "disabled" ? "Enable" : "Disable",
                      onclick: () => toggleGoogle(account),
                  })
                : null;
        const actions = el("div", { class: "row-actions" }, [
            toggle,
            el("button", {
                class: "btn secondary small",
                type: "button",
                text: archived ? "Restore" : "Archive",
                onclick: () => archiveItem("google-accounts", account.id, archived),
            }),
        ]);
        body.appendChild(
            el("tr", null, [
                el("td", { text: account.email }),
                el("td", null, [stateBadge(account.state), archived ? el("span", { class: "badge", text: "archived" }) : null]),
                el("td", { text: account.assigned_runner_id ? runnerName(account.assigned_runner_id) : "—" }),
                el("td", { class: "mono", text: account.current_session_id ? shortId(account.current_session_id) : "—" }),
                el("td", { text: fmtTime(account.updated_at) }),
                el("td", null, actions),
            ])
        );
    }
}

async function goGooglePage(direction) {
    const page = state.googlePage;
    if (page.loading) return;
    let targetIndex;
    let cursor;
    if (direction === "older") {
        if (!page.nextCursor) return;
        targetIndex = page.index + 1;
        cursor = page.nextCursor;
    } else {
        if (page.index === 0) return;
        targetIndex = page.index - 1;
        cursor = page.cursors[targetIndex] || "";
    }
    page.loading = true;
    renderGoogle();
    try {
        const data = await fetchGooglePage(cursor);
        page.cursors.length = targetIndex + 1;
        if (targetIndex > 0) page.cursors[targetIndex] = cursor;
        page.index = targetIndex;
        page.nextCursor = data.next_cursor || "";
        state.google = data.items || [];
    } catch (error) {
        toast(error.message, true);
    } finally {
        page.loading = false;
        renderGoogle();
    }
}

async function toggleGoogle(account) {
    const next = account.state === "disabled" ? "available" : "disabled";
    try {
        await api(`/api/v1/google-accounts/${account.id}`, { method: "PATCH", body: { state: next } });
        toast(next === "available" ? "Google account enabled." : "Google account disabled.");
        await fetchAll();
    } catch (error) {
        toast(error.message, true);
    }
}

function renderProxies() {
    const body = $("proxies-body");
    body.replaceChildren();
    const rows = filterRows(state.proxies, state.search.proxies, ["host", "scheme", "username", "id"]);
    if (!rows.length) {
        body.appendChild(emptyRow(5, "No proxies. Import some on the Import page."));
        return;
    }
    for (const proxy of rows) {
        const archived = Boolean(proxy.deleted_at);
        const actions = el("div", { class: "row-actions" }, [
            !archived
                ? el("button", {
                      class: "btn secondary small",
                      type: "button",
                      text: proxy.enabled ? "Disable" : "Enable",
                      onclick: () => toggleProxy(proxy),
                  })
                : null,
            el("button", {
                class: "btn secondary small",
                type: "button",
                text: archived ? "Restore" : "Archive",
                onclick: () => archiveItem("proxies", proxy.id, archived),
            }),
        ]);
        body.appendChild(
            el("tr", null, [
                el("td", { class: "mono", text: `${proxy.scheme}://${proxy.host}:${proxy.port}` }),
                el("td", null, [
                    stateBadge(proxy.enabled && !archived ? "available" : "disabled"),
                    archived ? el("span", { class: "badge", text: "archived" }) : null,
                ]),
                el("td", { text: proxy.username || "—" }),
                el("td", { text: fmtTime(proxy.updated_at) }),
                el("td", null, actions),
            ])
        );
    }
}

async function toggleProxy(proxy) {
    try {
        await api(`/api/v1/proxies/${proxy.id}`, { method: "PATCH", body: { enabled: !proxy.enabled } });
        toast(proxy.enabled ? "Proxy disabled." : "Proxy enabled.");
        await fetchAll();
    } catch (error) {
        toast(error.message, true);
    }
}

function bindRobloxExport() {
    const stateSelect = $("roblox-export-state");
    const load = $("roblox-export-load");
    const download = $("roblox-export-download");
    const textarea = $("roblox-export-text");
    const msg = $("roblox-export-msg");
    const archiveLoad = $("roblox-archive-load");
    const archiveClean = $("roblox-archive-clean");
    const archiveText = $("roblox-archive-text");
    const archiveMsg = $("roblox-archive-msg");
    const countRows = (text) => (text ? text.replace(/\n$/, "").split("\n").length : 0);
    const path = (archive = false) => {
        const params = new URLSearchParams();
        if (stateSelect.value) params.set("state", stateSelect.value);
        if (archive) params.set("archive", "true");
        const query = params.toString();
        return "/api/v1/roblox-accounts/bulk" + (query ? `?${query}` : "");
    };
    let sequence = 0;
    const loadRows = async ({ quiet = false } = {}) => {
        const seq = ++sequence;
        load.disabled = true;
        if (!quiet) {
            msg.textContent = "Loading…";
            msg.className = "inline-msg";
        }
        try {
            const response = await fetch(path());
            if (!response.ok) {
                throw new Error(`Could not load accounts (${response.status}).`);
            }
            const text = await response.text();
            if (seq !== sequence) return null;
            textarea.value = text;
            const rows = countRows(text);
            if (!quiet) {
                msg.textContent = `Loaded ${rows.toLocaleString()} row${rows === 1 ? "" : "s"}.`;
                msg.className = "inline-msg ok";
            }
            return rows;
        } catch (error) {
            if (seq === sequence) {
                msg.textContent = error.message;
                msg.className = "inline-msg bad";
            }
            return null;
        } finally {
            if (seq === sequence) load.disabled = false;
        }
    };
    loadRobloxExport = () => loadRows();
    load.addEventListener("click", () => loadRows());
    stateSelect.addEventListener("change", () => loadRows());
    download.addEventListener("click", async () => {
        download.disabled = true;
        load.disabled = true;
        stateSelect.disabled = true;
        msg.textContent = "Preparing download…";
        msg.className = "inline-msg";
        try {
            const response = await fetch(path(true));
            if (!response.ok) {
                throw new Error(`Could not download accounts (${response.status}).`);
            }
            const text = await response.text();
            const rows = countRows(text);
            if (!rows) {
                msg.textContent = "No accounts in this state to download.";
                msg.className = "inline-msg";
                return;
            }
            saveTextFile("roblox-accounts.txt", text);
            msg.textContent = `Downloaded ${rows.toLocaleString()} row${rows === 1 ? "" : "s"} and moved them to the archive.`;
            msg.className = "inline-msg ok";
            await loadRows({ quiet: true });
            await fetchAll();
        } catch (error) {
            msg.textContent = error.message;
            msg.className = "inline-msg bad";
        } finally {
            download.disabled = false;
            load.disabled = false;
            stateSelect.disabled = false;
        }
    });
    const loadArchive = async ({ quiet = false } = {}) => {
        archiveLoad.disabled = true;
        if (!quiet) {
            archiveMsg.textContent = "Loading…";
            archiveMsg.className = "inline-msg";
        }
        try {
            const response = await fetch("/api/v1/roblox-accounts/bulk?archived=true");
            if (!response.ok) {
                throw new Error(`Could not load archived accounts (${response.status}).`);
            }
            const text = await response.text();
            archiveText.value = text;
            const rows = countRows(text);
            if (!quiet) {
                archiveMsg.textContent = `Loaded ${rows.toLocaleString()} archived row${rows === 1 ? "" : "s"}.`;
                archiveMsg.className = "inline-msg ok";
            }
            return rows;
        } catch (error) {
            archiveMsg.textContent = error.message;
            archiveMsg.className = "inline-msg bad";
            return null;
        } finally {
            archiveLoad.disabled = false;
        }
    };
    archiveLoad.addEventListener("click", () => loadArchive());
    archiveClean.addEventListener("click", async () => {
        if (!(await confirmAction("Clear the cookie stored on every archived Roblox account? Rows and usernames are kept. Active accounts are not changed."))) return;
        archiveClean.disabled = true;
        archiveMsg.textContent = "Cleaning archived cookies…";
        archiveMsg.className = "inline-msg";
        try {
            const { data } = await api("/api/v1/roblox-accounts/clean-cookies", { method: "POST" });
            const cleaned = Number(data && data.cleaned) || 0;
            const loaded = await loadArchive({ quiet: true });
            if (loaded !== null) {
                archiveMsg.textContent = `Cleaned ${cleaned.toLocaleString()} archived cookie${cleaned === 1 ? "" : "s"}.`;
                archiveMsg.className = "inline-msg ok";
            }
        } catch (error) {
            archiveMsg.textContent = error.message;
            archiveMsg.className = "inline-msg bad";
        } finally {
            archiveClean.disabled = false;
        }
    });
}

async function archiveItem(collection, id, currentlyArchived) {
    if (!currentlyArchived && !(await confirmAction("Archive this record? You can restore it later."))) return;
    try {
        await api(`/api/v1/${collection}/${id}${currentlyArchived ? "/restore" : ""}`, {
            method: currentlyArchived ? "POST" : "DELETE",
        });
        toast(currentlyArchived ? "Restored." : "Archived.");
        await fetchAll();
    } catch (error) {
        toast(error.message, true);
    }
}

async function bindImport(formId, endpoint, textId, msgId, errorsId, extraBody) {
    const form = $(formId);
    form.addEventListener("submit", async (event) => {
        event.preventDefault();
        const text = $(textId).value;
        const msg = $(msgId);
        const errors = $(errorsId);
        errors.hidden = true;
        if (!text.trim()) {
            msg.textContent = "Paste at least one row first.";
            msg.className = "inline-msg bad";
            return;
        }
        msg.textContent = "Importing…";
        msg.className = "inline-msg";
        try {
            const body = { text, ...(extraBody ? extraBody() : {}) };
            const { data } = await api(endpoint, { method: "POST", body });
            const parts = [`Imported ${data.imported || 0}`];
            if (data.duplicates) parts.push(`${data.duplicates} duplicates`);
            if (data.invalid) parts.push(`${data.invalid} invalid`);
            msg.textContent = parts.join(" · ") + ".";
            msg.className = "inline-msg ok";
            if (Array.isArray(data.errors) && data.errors.length) {
                errors.hidden = false;
                errors.textContent = data.errors
                    .map((item) => `Line ${item.line}: ${item.message}`)
                    .join("\n");
            } else {
                $(textId).value = "";
            }
            await fetchAll();
        } catch (error) {
            msg.textContent = error.message;
            msg.className = "inline-msg bad";
        }
    });
}

function showBulkErrors(node, errors) {
    if (Array.isArray(errors) && errors.length) {
        node.hidden = false;
        node.textContent = errors.map((item) => `Line ${item.line}: ${item.message}`).join("\n");
    } else {
        node.hidden = true;
        node.textContent = "";
    }
}

async function bindBulk(cfg) {
    const form = $(cfg.form);
    const submit = form.querySelector('button[type="submit"]');
    form.addEventListener("submit", async (event) => {
        event.preventDefault();
        const text = $(cfg.text).value;
        const msg = $(cfg.msg);
        const errors = $(cfg.errors);
        showBulkErrors(errors, []);
        if (!text.trim()) {
            msg.textContent = "Paste at least one row first.";
            msg.className = "inline-msg bad";
            return;
        }
        submit.disabled = true;
        msg.textContent = "Applying…";
        msg.className = "inline-msg";
        try {
            const query = cfg.query ? cfg.query() : "";
            const { data } = await api(cfg.endpoint + query, { method: "POST", rawBody: text });
            const parts = [`Applied ${data.applied || 0}`];
            if (data.invalid) parts.push(`${data.invalid} invalid`);
            msg.textContent = parts.join(" · ") + ".";
            msg.className = "inline-msg ok";
            showBulkErrors(errors, data.errors);
            toast(data.applied ? "Saved." : "No rows changed.");
            await fetchAll();
        } catch (error) {
            const data = error.data || {};
            const parts = [];
            if (typeof data.applied === "number" && data.applied > 0) {
                parts.push(`Applied ${data.applied} before an error`);
            }
            parts.push(error.message);
            msg.textContent = parts.join(" · ") + ".";
            msg.className = "inline-msg bad";
            showBulkErrors(errors, data.errors);
        } finally {
            submit.disabled = false;
        }
    });
    $(cfg.load).addEventListener("click", async () => {
        const textarea = $(cfg.text);
        const msg = $(cfg.msg);
        const errors = $(cfg.errors);
        const load = $(cfg.load);
        if (textarea.value.trim() && !(await confirmAction("Replace the current box with every stored row?"))) return;
        load.disabled = true;
        msg.textContent = "Loading…";
        msg.className = "inline-msg";
        showBulkErrors(errors, []);
        try {
            const response = await fetch(cfg.endpoint);
            if (!response.ok) {
                throw new Error(`Could not load rows (${response.status}).`);
            }
            textarea.value = await response.text();
            msg.textContent = "Loaded all stored rows.";
            msg.className = "inline-msg ok";
        } catch (error) {
            msg.textContent = error.message;
            msg.className = "inline-msg bad";
        } finally {
            load.disabled = false;
        }
    });
}

function setPage(page, push = true) {
    if (!$(`page-${page}`)) page = "overview";
    if (push && state.page !== page) history.pushState(null, "", `#${page}`);
    state.page = page;
    document.querySelectorAll(".page").forEach((section) => {
        section.hidden = section.id !== `page-${page}`;
    });
    document.querySelectorAll(".tab").forEach((tab) => {
        const active = tab.dataset.page === page;
        tab.classList.toggle("active", active);
        if (active) {
            tab.setAttribute("aria-current", "page");
            tab.scrollIntoView({ block: "nearest", inline: "nearest" });
        } else {
            tab.removeAttribute("aria-current");
        }
    });
    window.scrollTo(0, 0);
    if (page === "jobs" && state.detailJobId) loadDetail();
    if (page === "roblox" && loadRobloxExport) loadRobloxExport();
    fetchAll();
}

function hasActiveJobs() {
    return state.jobs.some((job) => ["queued", "assigned", "running"].includes(job.state));
}

async function fetchLive() {
    if (state.busy) return;
    const wasActive = hasActiveJobs();
    state.busy = true;
    try {
        const [jobs, loops, runners] = await Promise.all([
            api("/api/v1/jobs?limit=500"),
            api("/api/v1/loops"),
            api("/api/v1/runners"),
        ]);
        state.jobs = jobs.data.items || [];
        state.loops = loops.data.items || [];
        state.runners = runners.data.items || [];
        const nowActive = hasActiveJobs();
        let refreshedPage = null;
        if ((wasActive || nowActive) && state.page === "proxies") {
            const result = await api("/api/v1/proxies?limit=1000" + archivedQuery("proxies"));
            state.proxies = result.data.items || [];
            refreshedPage = "proxies";
        }
        renderStats();
        renderOverviewJobs();
        renderJobs();
        renderLoops();
        renderRunners();
        renderJobFormOptions();
        renderLoopFormOptions();
        if (refreshedPage === "proxies") renderProxies();
        if (state.detailJobId && ["queued", "assigned", "running"].includes((state.detailJob || {}).state)) {
            await loadDetail();
        }
        setServerState("ok", "Server connected");
    } catch {
        const last = state.lastLoaded ? `Last updated ${fmtTime(state.lastLoaded)}` : "No data loaded";
        setServerState("bad", `Refresh failed · ${last}`);
    } finally {
        state.busy = false;
    }
}

function wire() {
    document.querySelectorAll(".tab").forEach((tab) => {
        tab.addEventListener("click", () => setPage(tab.dataset.page));
    });
    document.querySelectorAll("[data-goto]").forEach((node) => {
        node.addEventListener("click", () => setPage(node.dataset.goto));
    });
    $("refresh").addEventListener("click", () => {
        fetchAll().then((ok) => toast(ok ? "Refreshed." : "Refresh failed. Showing no new data.", !ok));
    });
    $("job-type").addEventListener("change", renderJobFormOptions);
    $("job-count").addEventListener("input", updateJobSubmit);
    $("job-form").addEventListener("submit", submitJob);
    $("loop-count").addEventListener("input", updateLoopSubmit);
    $("loop-interval").addEventListener("input", updateLoopSubmit);
    $("loop-form").addEventListener("submit", submitLoop);

    for (const kind of ["jobs", "google", "proxies"]) {
        $(`search-${kind}`).addEventListener("input", (event) => {
            state.search[kind] = event.target.value;
            if (kind === "jobs") renderJobs();
            if (kind === "google") renderGoogle();
            if (kind === "proxies") renderProxies();
        });
    }
    $("google-archived").addEventListener("change", () => {
        resetGooglePager();
        fetchAll();
    });
    $("proxies-archived").addEventListener("change", () => fetchAll());
    $("google-newer").addEventListener("click", () => goGooglePage("newer"));
    $("google-older").addEventListener("click", () => goGooglePage("older"));

    bindImport("import-google", "/api/v1/google-accounts/import", "google-import-text", "import-google-msg", "import-google-errors");
    bindImport("import-proxies", "/api/v1/proxies/import", "proxy-import-text", "import-proxies-msg", "import-proxies-errors", () => ({
        default_scheme: $("proxy-import-scheme").value,
    }));
    bindImport("import-roblox", "/api/v1/roblox-accounts/import", "roblox-import-text", "import-roblox-msg", "import-roblox-errors", () => ({
        state: $("roblox-import-state").value,
    }));

    bindBulk({
        form: "google-bulk",
        endpoint: "/api/v1/google-accounts/bulk",
        text: "google-bulk-text",
        msg: "google-bulk-msg",
        errors: "google-bulk-errors",
        load: "google-bulk-load",
    });
    bindBulk({
        form: "proxy-bulk",
        endpoint: "/api/v1/proxies/bulk",
        text: "proxy-bulk-text",
        msg: "proxy-bulk-msg",
        errors: "proxy-bulk-errors",
        load: "proxy-bulk-load",
        query: () => {
            const mode = $("proxy-bulk-duplicates").checked ? "add" : "upsert";
            return `?default_scheme=${encodeURIComponent($("proxy-bulk-scheme").value)}&mode=${mode}`;
        },
    });
    bindRobloxExport();

    $("clean-jobs").addEventListener("click", async () => {
        const button = $("clean-jobs");
        if (button.disabled) return;
        if (!(await confirmAction("Delete all succeeded, failed, and canceled jobs and their logs? This cannot be undone. Queued, assigned, and running jobs are kept."))) return;
        const label = button.textContent;
        button.disabled = true;
        button.textContent = "Cleaning…";
        try {
            const { data } = await api("/api/v1/jobs/clean-done", { method: "POST" });
            const detailDone = state.detailJob && ["succeeded", "failed", "canceled"].includes(state.detailJob.state);
            if (detailDone) {
                state.detailJobId = null;
                state.detailJob = null;
                $("job-detail").hidden = true;
            }
            const cleaned = Number(data && data.cleaned) || 0;
            toast(`Cleaned ${cleaned.toLocaleString()} done job${cleaned === 1 ? "" : "s"}.`);
            await fetchAll();
        } catch (error) {
            toast(error.message, true);
        } finally {
            button.textContent = label;
            button.disabled = false;
        }
    });

    $("cancel-all-jobs").addEventListener("click", async () => {
        const button = $("cancel-all-jobs");
        if (button.disabled) return;
        if (!(await confirmAction("Cancel all queued, assigned, and running jobs? Finished jobs are kept."))) return;
        const label = button.textContent;
        button.disabled = true;
        button.textContent = "Canceling…";
        try {
            const { data } = await api("/api/v1/jobs/cancel-all", { method: "POST" });
            const canceled = Number(data && data.canceled) || 0;
            toast(canceled ? `Canceled ${canceled.toLocaleString()} job${canceled === 1 ? "" : "s"}.` : "No active jobs to cancel.");
            await fetchAll();
            if (state.detailJobId) await loadDetail();
        } catch (error) {
            toast(error.message, true);
        } finally {
            button.textContent = label;
            button.disabled = false;
        }
    });

    $("empty-proxies").addEventListener("click", async () => {
        if (!(await confirmAction("Archive every active proxy? Archived proxies are not used by new jobs; restore them from Show archived."))) return;
        try {
            const { data } = await api("/api/v1/proxies/empty", { method: "POST" });
            toast(`Archived ${data.archived || 0} proxies.`);
            await fetchAll();
        } catch (error) {
            toast(error.message, true);
        }
    });

    $("empty-google").addEventListener("click", async () => {
        if (!(await confirmAction("Archive every active Google account? Archived accounts are not used by new jobs; restore them from Show archived. Running jobs keep their account."))) return;
        try {
            const { data } = await api("/api/v1/google-accounts/empty", { method: "POST" });
            resetGooglePager();
            toast(`Archived ${data.archived || 0} Google accounts.`);
            await fetchAll();
        } catch (error) {
            toast(error.message, true);
        }
    });

    $("clear-runners").addEventListener("click", async () => {
        if (!(await confirmAction("Remove all disconnected runners from this list? Their job history is kept."))) return;
        try {
            const { data } = await api("/api/v1/runners/clear-disconnected", { method: "POST" });
            toast(`Cleared ${data.cleared || 0} disconnected runner${data.cleared === 1 ? "" : "s"}.`);
            await fetchAll();
        } catch (error) {
            toast(error.message, true);
        }
    });

    const confirmDialog = $("confirm-dialog");
    if (confirmDialog) {
        confirmDialog.addEventListener("close", () => {
            const resolve = confirmResolve;
            confirmResolve = null;
            const confirmed = confirmDialog.returnValue === "confirm";
            confirmDialog.returnValue = "";
            if (resolve) resolve(confirmed);
        });
        confirmDialog.addEventListener("click", (event) => {
            if (event.target === confirmDialog) confirmDialog.close("cancel");
        });
    }

    document.addEventListener("visibilitychange", () => {
        if (document.visibilityState === "visible") fetchAll();
    });
    setInterval(() => {
        if (document.visibilityState === "visible") fetchLive();
    }, POLL_MS);
}

wire();
renderJobFormOptions();
renderLoopFormOptions();
history.scrollRestoration = "manual";
const restorePage = () => setPage(location.hash.slice(1), false);
window.addEventListener("hashchange", restorePage);
restorePage();
