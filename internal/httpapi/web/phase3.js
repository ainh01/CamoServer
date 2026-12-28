(() => {
    const p3 = {
        jobs: [],
        runners: [],
        summary: {},
        state: "",
        query: "",
        detailId: null,
        detailJob: null,
        detailEvents: [],
        detailRequest: 0,
        paused: false,
        queueBusy: false,
        busy: false,
        total: 0,
        page: 0,
        pageSize: 100,
        consistent: null,
    };

    const p3Api = (path, options) => api(`/api/v3${path}`, options);

    function p3Summary() {
        const queued = ["queued", "assigned", "running"].reduce(
            (sum, key) => sum + (Number(p3.summary[key]) || 0),
            0
        );
        const order = [
            ["Queue", queued],
            ["Succeeded", Number(p3.summary.succeeded) || 0],
            ["Failed", Number(p3.summary.failed) || 0],
        ];
        const box = $("p3-stats");
        box.replaceChildren();
        for (const [label, count] of order) {
            box.appendChild(
                el("div", { class: "stat p3-stat" }, [
                    el("span", { class: "stat-label", text: label }),
                    el("span", { class: "stat-value", text: count.toLocaleString() }),
                ])
            );
        }
    }

    function p3RenderConsistent() {
        const count = p3.consistent;
        $("p3-consistent").textContent =
            count === null
                ? "Phase 2 consistent accounts in storage: —"
                : `Phase 2 consistent accounts in storage: ${Number(count).toLocaleString()}`;
    }

    function p3RenderPager() {
        const total = Number(p3.total) || 0;
        const pages = Math.max(1, Math.ceil(total / p3.pageSize));
        const start = total ? p3.page * p3.pageSize + 1 : 0;
        const end = Math.min(total, (p3.page + 1) * p3.pageSize);
        $("p3-page-prev").disabled = p3.page <= 0;
        $("p3-page-next").disabled = p3.page + 1 >= pages;
        $("p3-page-info").textContent = total
            ? `${start.toLocaleString()}–${end.toLocaleString()} of ${total.toLocaleString()} · page ${p3.page + 1} of ${pages}`
            : "0 jobs";
    }

    function p3RunnerName(id) {
        if (!id) return "—";
        const runner = p3.runners.find((item) => item.id === id);
        return runner ? runner.name : shortId(id);
    }

    function p3RenderQueue() {
        const button = $("p3-pause");
        button.textContent = p3.paused ? "Resume queue" : "Pause queue";
        button.title = p3.paused
            ? "Queue is paused: runners receive no new jobs. Resume to continue assigning."
            : "Pause the queue: running jobs finish, no new jobs are assigned.";
        button.disabled = p3.queueBusy;
    }

    function p3RenderRunnerOptions() {
        const select = $("p3-runner");
        const current = select.value;
        select.replaceChildren(el("option", { value: "", text: "Automatic (any runner)" }));
        for (const runner of p3.runners) {
            select.appendChild(
                el("option", {
                    value: runner.id,
                    text: runner.connected ? runner.name : `${runner.name} (disconnected)`,
                })
            );
        }
        if (current && p3.runners.some((runner) => runner.id === current)) {
            select.value = current;
        }
    }

    function p3RenderJobs() {
        const body = $("p3-jobs-body");
        body.replaceChildren();
        if (!p3.jobs.length) {
            body.appendChild(emptyRow(8, "No jobs match."));
            return;
        }
        for (const job of p3.jobs) {
            const active = ["queued", "assigned", "running"].includes(job.state);
            const actions = el("div", { class: "row-actions" }, [
                el("button", {
                    class: "btn secondary small",
                    type: "button",
                    text: "Details",
                    onclick: () => p3Open(job.id),
                }),
                active
                    ? el("button", {
                          class: "btn danger small",
                          type: "button",
                          text: "Cancel",
                          onclick: () => p3Cancel(job.id),
                      })
                    : null,
                !active && job.state === "failed"
                    ? el("button", {
                          class: "btn secondary small",
                          type: "button",
                          text: "Retry",
                          onclick: () => p3Retry(job.id),
                      })
                    : null,
                !active
                    ? el("button", {
                          class: "btn danger small",
                          type: "button",
                          text: "Delete",
                          onclick: () => p3Delete(job.id),
                      })
                    : null,
            ]);
            const error = job.error_message || job.error_code || "";
            body.appendChild(
                el("tr", null, [
                    el("td", { text: job.roblox_username || "—" }),
                    el("td", null, stateBadge(job.state)),
                    el("td", { text: p3RunnerName(job.runner_id) }),
                    el("td", { text: `${job.attempt_number || 0}/${job.max_attempts || 0}` }),
                    el("td", { text: error || "—" }),
                    el("td", { text: fmtTime(job.created_at) }),
                    el("td", { text: fmtTime(job.finished_at) }),
                    el("td", null, actions),
                ])
            );
        }
    }

    function p3RenderRunners() {
        const body = $("p3-runners-body");
        body.replaceChildren();
        if (!p3.runners.length) {
            body.appendChild(emptyRow(6, "No Phase 3 runner connected yet."));
            return;
        }
        const sorted = [...p3.runners].sort((a, b) => Number(b.connected) - Number(a.connected));
        for (const runner of sorted) {
            body.appendChild(
                el("tr", null, [
                    el("td", null, [
                        el("div", { text: runner.name }),
                        el("div", { class: "mono muted", text: runner.id }),
                    ]),
                    el("td", null, [
                        stateBadge(runner.connected ? "connected" : "disconnected"),
                        el("span", {
                            class: `badge ${runner.state === "maintenance" ? "bad" : "ok"}`,
                            text: runner.state === "maintenance" ? "Bảo trì" : "Sẵn sàng",
                        }),
                    ]),
                    el("td", { text: `${runner.active_slots || 0} of ${runner.slot_limit || 1}` }),
                    el("td", {
                        text: `${Math.round(runner.cpu_percent || 0)}% / ${Math.round(runner.memory_percent || 0)}%`,
                    }),
                    el("td", { text: fmtTime(runner.last_seen_at) }),
                    el("td", { text: `${Number(runner.proxy_count || 0).toLocaleString()} proxy` }),
                ])
            );
        }
    }

    function p3RenderDetail() {
        const panel = $("p3-detail");
        const job = p3.detailJob;
        if (!p3.detailId || !job) {
            panel.hidden = true;
            return;
        }
        panel.hidden = false;
        panel.replaceChildren();
        const active = ["queued", "assigned", "running"].includes(job.state);
        panel.appendChild(
            el("div", { class: "job-detail-head" }, [
                el("h2", { text: "Phase 3 job" }),
                el("div", { class: "row-actions" }, [
                    active
                        ? el("button", {
                              class: "btn danger small",
                              type: "button",
                              text: "Cancel job",
                              onclick: () => p3Cancel(job.id),
                          })
                        : null,
                    job.state === "failed"
                        ? el("button", {
                              class: "btn secondary small",
                              type: "button",
                              text: "Retry",
                              onclick: () => p3Retry(job.id),
                          })
                        : null,
                    el("button", {
                        class: "btn secondary small",
                        type: "button",
                        text: "Close",
                        onclick: () => {
                            p3.detailRequest++;
                            p3.detailId = null;
                            p3.detailJob = null;
                            p3.detailEvents = [];
                            panel.hidden = true;
                        },
                    }),
                ]),
            ])
        );
        panel.appendChild(
            el("div", { class: "kv" }, [
                kvItem("State", stateBadge(job.state)),
                kvItem("Username", job.roblox_username || "—"),
                kvItem("Runner", p3RunnerName(job.runner_id)),
                kvItem("Job ID", el("span", { class: "mono", text: job.id })),
                kvItem("Attempt", `${job.attempt_number || 0} of ${job.max_attempts || 0}`),
                kvItem("Finish acc", job.finish_acc ? "Yes" : "No"),
                kvItem("Created", fmtTime(job.created_at)),
                kvItem("Started", fmtTime(job.started_at)),
                kvItem("Finished", fmtTime(job.finished_at)),
                job.error_message
                    ? kvItem("Error", `${job.error_code ? job.error_code + ": " : ""}${job.error_message}`)
                    : null,
            ])
        );
        panel.appendChild(el("h2", { text: "Events" }));
        const table = el("table", { class: "events-table" }, [
            el("thead", null, el("tr", null, [
                el("th", { text: "Time" }),
                el("th", { text: "Level" }),
                el("th", { text: "Message" }),
            ])),
            el("tbody", null, p3.detailEvents.length
                ? p3.detailEvents.map((event) =>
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

    function p3Render() {
        p3Summary();
        p3RenderConsistent();
        p3RenderPager();
        p3RenderQueue();
        p3RenderRunnerOptions();
        p3RenderJobs();
        p3RenderRunners();
        if (p3.detailId) p3RenderDetail();
    }

    async function p3LoadDetail() {
        const id = p3.detailId;
        if (!id) return;
        const request = ++p3.detailRequest;
        try {
            const [job, events] = await Promise.all([
                p3Api(`/jobs/${id}`),
                p3Api(`/jobs/${id}/events`),
            ]);
            if (request !== p3.detailRequest || id !== p3.detailId) return;
            p3.detailJob = job.data;
            p3.detailEvents = events.data.items || [];
            p3RenderDetail();
        } catch (error) {
            if (request !== p3.detailRequest || id !== p3.detailId) return;
            if (error.status === 404) {
                p3.detailId = null;
                p3.detailJob = null;
                p3.detailEvents = [];
                $("p3-detail").hidden = true;
            }
        }
    }

    async function p3Open(id) {
        p3.detailId = id;
        p3.detailJob = null;
        p3.detailEvents = [];
        $("p3-detail").hidden = true;
        await p3LoadDetail();
        $("p3-detail").scrollIntoView({ block: "start" });
    }

    async function p3Load() {
        if (p3.busy) {

            p3.again = true;
            return;
        }
        p3.busy = true;
        try {
            const offset = p3.page * p3.pageSize;
            const params = new URLSearchParams({
                limit: String(p3.pageSize),
                offset: String(offset),
            });
            if (p3.state) params.set("state", p3.state);
            if (p3.query) params.set("q", p3.query);
            const [summary, queue, runners, jobs, consistent] = await Promise.all([
                p3Api("/summary"),
                p3Api("/queue"),
                p3Api("/runners"),
                p3Api(`/jobs?${params}`),
                api("/api/v1/roblox-accounts/summary"),
            ]);
            p3.summary = summary.data || {};
            p3.paused = Boolean(queue.data && queue.data.paused);
            p3.runners = runners.data.items || [];
            p3.jobs = jobs.data.items || [];
            p3.total = Number(jobs.data.total ?? p3.jobs.length) || 0;
            p3.consistent = Number(consistent.data && consistent.data.persistent) || 0;
            if (p3.page > 0 && offset >= p3.total) {
                p3.page = Math.max(0, Math.floor((Math.max(p3.total, 1) - 1) / p3.pageSize));
                p3.again = true;
                return;
            }
            p3Render();
            if (p3.detailId) await p3LoadDetail();
        } catch (error) {
            toast(error.message, true);
        } finally {
            p3.busy = false;
        }
        if (p3.again) {
            p3.again = false;
            await p3Load();
        }
    }

    function p3SetMsg(text, tone) {
        const msg = $("p3-msg");
        msg.textContent = text;
        msg.className = `inline-msg${tone ? " " + tone : ""}`;
    }

    async function p3Copy() {
        p3SetMsg("Copying…", "");
        try {
            const body = { max_attempts: 1, finish_acc: $("p3-finish-acc").checked };
            const runnerId = $("p3-runner").value;
            if (runnerId) body.runner_id = runnerId;
            const rawLimit = $("p3-limit").value.trim();
            if (rawLimit !== "") body.limit = Number(rawLimit);
            const { data } = await p3Api("/jobs/copy-consistent", {
                method: "POST",
                body,
            });
            p3SetMsg(`Copied ${data.copied || 0} consistent account${data.copied === 1 ? "" : "s"} to Phase 3 and removed them from consistent.`, "ok");
            await p3Load();
        } catch (error) {
            p3SetMsg(error.message, "bad");
        }
    }

    async function p3ToggleQueue() {
        if (p3.queueBusy) return;
        p3.queueBusy = true;
        p3RenderQueue();
        const wantPaused = !p3.paused;
        try {
            const { data } = await p3Api(wantPaused ? "/queue/pause" : "/queue/resume", { method: "POST" });
            p3.paused = Boolean(data && data.paused);
            toast(p3.paused ? "Queue paused — no new jobs will be assigned." : "Queue resumed.");
            await p3Load();
        } catch (error) {
            toast(error.message, true);
        } finally {
            p3.queueBusy = false;
            p3RenderQueue();
        }
    }

    async function p3Cancel(id) {
        if (!confirm("Cancel this job?")) return;
        try {
            await p3Api(`/jobs/${id}/cancel`, { method: "POST" });
            toast("Job canceled.");
            await p3Load();
        } catch (error) {
            toast(error.message, true);
        }
    }

    async function p3Retry(id) {
        try {
            await p3Api(`/jobs/${id}/retry`, { method: "POST" });
            toast("Job queued for one more attempt.");
            await p3Load();
        } catch (error) {
            toast(error.message, true);
        }
    }

    async function p3Delete(id) {
        if (!confirm("Delete this job and its events? This cannot be undone.")) return;
        try {
            await p3Api(`/jobs/${id}`, { method: "DELETE" });
            if (p3.detailId === id) {
                p3.detailRequest++;
                p3.detailId = null;
                p3.detailJob = null;
                p3.detailEvents = [];
                $("p3-detail").hidden = true;
            }
            toast("Job deleted.");
            await p3Load();
        } catch (error) {
            toast(error.message, true);
        }
    }

    async function p3Clean() {
        if (!confirm("Delete all succeeded, failed and canceled Phase 3 jobs? This cannot be undone. Queued and active jobs are kept.")) return;
        try {
            const { data } = await p3Api("/jobs/clean-done", { method: "POST" });
            if (p3.detailJob && ["succeeded", "failed", "canceled"].includes(p3.detailJob.state)) {
                p3.detailRequest++;
                p3.detailId = null;
                p3.detailJob = null;
                p3.detailEvents = [];
                $("p3-detail").hidden = true;
            }
            p3.page = 0;
            const cleaned = Number(data && data.cleaned) || 0;
            toast(`Cleaned ${cleaned.toLocaleString()} done job${cleaned === 1 ? "" : "s"}.`);
            await p3Load();
        } catch (error) {
            toast(error.message, true);
        }
    }

    async function p3Export() {
        const button = $("p3-export");
        if (button.disabled) return;
        button.disabled = true;
        try {
            const response = await fetch("/api/v3/jobs/export");
            if (!response.ok) throw new Error(`Download failed (${response.status})`);
            const text = await response.text();
            const lines = text.split("\n").filter((line) => line.trim()).length;
            if (!lines) {
                toast("No Phase 3 accounts to download.");
                return;
            }
            saveTextFile("phase3-succeeded.txt", text);
            toast(`Downloaded ${lines.toLocaleString()} account${lines === 1 ? "" : "s"}; downloaded accounts left the pending bin and stay counted toward the Phase 3 target.`);
        } catch (error) {
            toast(error.message, true);
        } finally {
            button.disabled = false;
            await p3Load();
        }
    }

    function p3Visible() {
        const page = $("page-phase3");
        return page && !page.hidden && document.visibilityState === "visible";
    }

    let searchTimer = null;
    $("p3-copy").addEventListener("click", p3Copy);
    $("p3-pause").addEventListener("click", p3ToggleQueue);
    $("p3-export").addEventListener("click", p3Export);
    $("p3-clean").addEventListener("click", p3Clean);
    $("p3-page-prev").addEventListener("click", () => {
        if (p3.page <= 0) return;
        p3.page--;
        p3Load();
    });
    $("p3-page-next").addEventListener("click", () => {
        if ((p3.page + 1) * p3.pageSize >= p3.total) return;
        p3.page++;
        p3Load();
    });
    $("p3-state").addEventListener("change", () => {
        p3.state = $("p3-state").value;
        p3.page = 0;
        p3Load();
    });
    $("p3-search").addEventListener("input", () => {
        p3.query = $("p3-search").value.trim();
        p3.page = 0;
        clearTimeout(searchTimer);
        searchTimer = setTimeout(p3Load, 200);
    });
    document.querySelectorAll('.tab[data-page="phase3"], a[data-goto="phase3"]').forEach((node) => {
        node.addEventListener("click", () => p3Load());
    });
    window.addEventListener("hashchange", () => {
        if (location.hash === "#phase3") p3Load();
    });
    if (location.hash === "#phase3") p3Load();
    setInterval(() => {
        if (p3Visible()) p3Load();
    }, POLL_MS);
})();
