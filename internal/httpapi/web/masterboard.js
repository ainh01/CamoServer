(() => {
    let busy = false;
    let lastMoney = null;
    let refreshTimer = null;
    const inflight = { money: false, google: false, roblox: false };
    const POLL_INTERVALS = { money: 10000, google: 5000, bins: 2000 };
    let settingsLoaded = false;
    let settingsSaving = false;
    let phase3Runners = [];
    let phase3Snapshots = new Map();
    let editingRunnerId = null;
    let editorState = null;
    let runnerSaving = false;
    let phase3Enabled = null;
    let phase3Toggling = false;
    let lastSnapshotSeq = 0;
    let proxySlotMode = "backup";
    let proxySlotBusy = false;
    let proxySlots = normalizeProxySlots([]);
    let splitProxyBusy = false;

    function mbVisible() {
        const page = $("page-masterboard");
        return page && !page.hidden && document.visibilityState === "visible";
    }

    function renderPhase3Toggle() {
        const button = $("mb-phase3-toggle");
        if (!button) return;
        if (phase3Enabled === null) {
            button.textContent = "—";
            button.className = "btn secondary mb-phase3-toggle-btn";
            button.disabled = true;
            button.setAttribute("aria-pressed", "false");
            return;
        }
        button.textContent = phase3Enabled ? "Bật" : "Tắt";
        button.className = `btn secondary mb-phase3-toggle-btn ${phase3Enabled ? "on" : "off"}`;
        button.disabled = phase3Toggling;
        button.setAttribute("aria-pressed", String(phase3Enabled));
    }

    async function loadPhase3Toggle() {
        try {
            const { data } = await api("/api/v3/queue");
            phase3Enabled = !Boolean(data && data.paused);
        } catch (error) {
            phase3Enabled = null;
        }
        renderPhase3Toggle();
    }

    async function togglePhase3() {
        if (phase3Enabled === null || phase3Toggling) return;
        const enable = !phase3Enabled;
        phase3Toggling = true;
        renderPhase3Toggle();
        try {
            const { data } = await api(enable ? "/api/v3/queue/resume" : "/api/v3/queue/pause", { method: "POST" });
            phase3Enabled = !Boolean(data && data.paused);
            toast(phase3Enabled ? "Đã bật tạo acc Phase 3." : "Đã tắt tạo acc Phase 3.");
            await loadBoard();
        } catch (error) {
            toast(error.message, true);
        } finally {
            phase3Toggling = false;
            renderPhase3Toggle();
        }
    }

    function renderMoney() {
        const valueEl = $("mb-money-value");
        const metaEl = $("mb-money-meta");
        if (!valueEl || !metaEl) return;
        if (lastMoney === null) {
            valueEl.textContent = "—";
            return;
        }
        const formatted = Number(lastMoney.money).toLocaleString("vi-VN", {
            minimumFractionDigits: 0,
            maximumFractionDigits: 0,
        });
        valueEl.replaceChildren(document.createTextNode(formatted + " "));
        const unit = el("small", { text: "VND" });
        valueEl.appendChild(unit);
        metaEl.replaceChildren();
    }

    function renderSettings(settings) {
        const buy = $("mb-auto-buy");
        const reg = $("mb-auto-reg");
        const target = $("mb-phase3-target");
        const cost = $("mb-cost-optimized");
        const costOn = settings.cost_optimized !== false;
        if (cost) cost.checked = costOn;
        if (buy) {
            if (document.activeElement !== buy) buy.value = Number(settings.auto_buy_below || 0);
            buy.disabled = costOn;
            const label = buy.closest(".mb-threshold");
            if (label) label.classList.toggle("is-disabled", costOn);
        }
        if (reg) {
            if (document.activeElement !== reg) reg.value = Number(settings.auto_reg_below || 0);
            reg.disabled = costOn;
            const label = reg.closest(".mb-threshold");
            if (label) label.classList.toggle("is-disabled", costOn);
        }
        if (target && document.activeElement !== target) target.value = Number(settings.phase3_target ?? 100);
    }

    async function loadSettings() {
        try {
            const { data } = await api("/api/v1/masterboard/settings");
            settingsLoaded = true;
            renderSettings(data || {});
        } catch (error) {
            settingsLoaded = false;
        }
    }

    async function saveSettings() {
        if (!settingsLoaded || settingsSaving) return;
        const buy = Number($("mb-auto-buy").value || 0);
        const reg = Number($("mb-auto-reg").value || 0);
        const target = Number($("mb-phase3-target").value || 0);
        const cost = $("mb-cost-optimized").checked;
        if (!Number.isInteger(buy) || buy < 0 || !Number.isInteger(reg) || reg < 0 || !Number.isInteger(target) || target < 0) {
            toast("Ngưỡng phải là số nguyên không âm.", true);
            return;
        }
        settingsSaving = true;
        try {
            const { data } = await api("/api/v1/masterboard/settings", {
                method: "PUT",
                body: { auto_buy_below: buy, auto_reg_below: reg, phase3_target: target, cost_optimized: cost },
            });
            renderSettings(data || {});
        } catch (error) {
            toast(error.message, true);
        } finally {
            settingsSaving = false;
        }
    }

    function countProxyLines(text) {
        return text ? text.split(/\r\n|\r|\n/).filter((line) => line.trim() !== "").length : 0;
    }

    function parseProxyLines(text) {
        return text
            .split(/\r\n|\r|\n/)
            .map((line) => line.trim())
            .filter((line) => line !== "");
    }

    function updateProxyCount(text) {
        const label = $("mb-runner-proxy-count");
        if (label) label.textContent = `— ${countProxyLines(text).toLocaleString()} dòng`;
    }

    function runnerFromSnapshot(snap, existing) {
        const cfg = snap.config || {};
        const runtime = snap.runtime || {};
        const proxies = Array.isArray(cfg.proxies) ? cfg.proxies : [];
        return {
            ...(existing || {}),
            id: snap.runner_id || (existing && existing.id),
            name: cfg.name || "",
            state: cfg.state === "maintenance" ? "maintenance" : "ready",
            workers: Number(cfg.worker_limit || 1),
            slot_limit: Number(cfg.worker_limit || 1),
            active_slots: Number(runtime.active_jobs || 0),
            connected: Boolean(runtime.connected),
            proxy_count: proxies.length,
            config_revision: Number(snap.config_revision || 0),
            sync: snap.sync || { status: "confirmed" },
            runtime,
            last_seen_at: runtime.last_seen_at,
            cpu_percent: runtime.cpu_percent || 0,
            memory_percent: runtime.memory_percent || 0,
        };
    }

    function currentEditorSnapshot() {
        if (!editorState) return null;
        return editorState.latest || editorState.confirmed || null;
    }

    function editorServerChanged(snap) {
        const confirmed = editorState.confirmed;
        return !confirmed ||
            Number(snap.config_revision || 0) !== Number(confirmed.config_revision || 0) ||
            JSON.stringify(snap.config || {}) !== JSON.stringify(confirmed.config || {});
    }

    function renderEditorMeta() {
        const meta = $("mb-runner-meta");
        if (!meta || !editorState) return;
        const snap = currentEditorSnapshot();
        if (!snap) {
            meta.textContent = "—";
            return;
        }
        const cfg = snap.config || {};
        const runtime = snap.runtime || {};
        const sync = snap.sync || {};
        let syncText = "Đã đồng bộ";
        if (editorState.pendingOpId) syncText = "Applying on Admin…";
        else if (sync.status === "pending") syncText = "Applying on Admin…";
        else if (sync.status === "failed") syncText = `Lỗi: ${sync.error || "apply failed"}`;
        const active = Number(runtime.active_jobs || 0);
        const limit = Number(cfg.worker_limit || 1);
        const drain = active > limit ? " — draining; no new assignments" : "";
        meta.textContent =
            `Runner ID: ${snap.runner_id} · ${runtime.connected ? "Đã kết nối" : "Chưa kết nối"} · ` +
            `Worker limit: ${limit} · Active jobs: ${active}${drain} · ` +
            `Proxy: ${(cfg.proxies || []).length.toLocaleString()} · Revision: ${snap.config_revision} · ${syncText}`;
    }

    function renderEditorConflict() {
        const conflict = $("mb-runner-conflict");
        if (!conflict) return;
        if (!editorState || !editorState.serverChanged || !editorState.dirty) {
            conflict.hidden = true;
            conflict.textContent = "";
            return;
        }
        const snap = editorState.latest || editorState.confirmed;
        const cfg = snap && snap.config ? snap.config : {};
        conflict.hidden = false;
        conflict.textContent =
            `Server configuration changed—reload/review required. ` +
            `Server: ${cfg.name} / ${cfg.state === "maintenance" ? "maintenance" : "ready"} / ` +
            `${cfg.worker_limit} workers / ${(cfg.proxies || []).length} proxy (revision ${snap.config_revision}).`;
    }

    function populateEditorForm(cfg) {
        if (!editorState || !cfg) return;
        editorState.populating = true;
        $("mb-runner-name").value = cfg.name || "";
        $("mb-runner-state").value = cfg.state === "maintenance" ? "maintenance" : "ready";
        const workers = Number(cfg.worker_limit || 1);
        $("mb-runner-workers").value = String(Number.isInteger(workers) && workers >= 1 && workers <= 10 ? workers : 1);
        const proxyField = $("mb-runner-proxy");
        proxyField.value = Array.isArray(cfg.proxies) ? cfg.proxies.join("\n") : "";
        updateProxyCount(proxyField.value);
        editorState.populating = false;
    }

    function markEditorDirty() {
        if (!editorState || editorState.populating || editorState.pendingOpId) return;
        editorState.dirty = true;
        renderEditorConflict();
    }

    async function openRunnerEditor(runner) {
        const dialog = $("mb-runner-dialog");
        if (!dialog || !runner) return;
        editingRunnerId = runner.id;
        editorState = {
            runnerId: runner.id,
            baseRevision: Number(runner.config_revision || 0),
            confirmed: phase3Snapshots.get(runner.id) || null,
            latest: phase3Snapshots.get(runner.id) || null,
            dirty: false,
            serverChanged: false,
            pendingOpId: null,
            populating: false,
        };
        $("mb-runner-name").value = runner.name || "";
        $("mb-runner-state").value = runner.state === "maintenance" ? "maintenance" : "ready";
        const workers = Number(runner.workers ?? runner.slot_limit ?? 2);
        $("mb-runner-workers").value = String(Number.isInteger(workers) && workers >= 1 && workers <= 10 ? workers : 2);
        const proxyField = $("mb-runner-proxy");
        proxyField.value = "Đang tải proxy…";
        proxyField.disabled = true;
        $("mb-runner-save").disabled = true;
        $("mb-runner-save").textContent = "Save";
        const conflict = $("mb-runner-conflict");
        if (conflict) conflict.hidden = true;
        updateProxyCount(proxyField.value);
        if (typeof dialog.showModal === "function" && !dialog.open) dialog.showModal();
        try {
            const { data } = await api(`/api/v3/runners/${runner.id}/snapshot`);
            if (!editorState || editingRunnerId !== runner.id) return;
            const snap = data;
            phase3Snapshots.set(snap.runner_id, snap);
            editorState.confirmed = snap;
            editorState.latest = snap;
            editorState.baseRevision = Number(snap.config_revision || 0);
            populateEditorForm(snap.config || {});
            renderEditorMeta();
        } catch (error) {
            if (!editorState || editingRunnerId !== runner.id) return;
            proxyField.value = "";
            toast(error.message, true);
        } finally {
            if (editorState && editingRunnerId === runner.id) {
                proxyField.disabled = false;
                $("mb-runner-save").disabled = false;
                updateProxyCount(proxyField.value);
                proxyField.scrollTop = 0;
                renderEditorMeta();
                renderEditorConflict();
                $("mb-runner-name").focus();
                $("mb-runner-name").select();
            }
        }
    }

    function closeRunnerEditor() {
        const dialog = $("mb-runner-dialog");
        editingRunnerId = null;
        editorState = null;
        const conflict = $("mb-runner-conflict");
        if (conflict) conflict.hidden = true;
        const save = $("mb-runner-save");
        if (save) {
            save.disabled = false;
            save.textContent = "Save";
        }
        if (dialog && dialog.open) dialog.close();
    }

    function reloadEditorFromServer() {
        if (!editorState) return;
        const snap = editorState.latest || phase3Snapshots.get(editorState.runnerId) || editorState.confirmed;
        if (!snap) return;
        editorState.confirmed = snap;
        editorState.latest = snap;
        editorState.baseRevision = Number(snap.config_revision || 0);
        editorState.dirty = false;
        editorState.serverChanged = false;
        editorState.pendingOpId = null;
        populateEditorForm(snap.config || {});
        renderEditorMeta();
        renderEditorConflict();
        const save = $("mb-runner-save");
        if (save) {
            save.disabled = false;
            save.textContent = "Save";
        }
    }

    function applyRunnerSnapshot(snap) {
        if (!snap || !snap.runner_id) return;
        phase3Snapshots.set(snap.runner_id, snap);
        const existing = phase3Runners.find((runner) => runner.id === snap.runner_id);
        const mapped = runnerFromSnapshot(snap, existing);
        if (existing) {
            phase3Runners = phase3Runners.map((runner) => runner.id === snap.runner_id ? mapped : runner);
        } else {
            phase3Runners = [...phase3Runners, mapped];
        }
        renderRunners("mb-runners-phase3", phase3Runners, "Chưa có runner Phase 3.");
        if (!editorState || editorState.runnerId !== snap.runner_id) return;
        editorState.latest = snap;
        if (editorState.pendingOpId) {
            const sync = snap.sync || {};
            if (sync.operation_id === editorState.pendingOpId) {
                if (sync.status === "confirmed") {
                    const savedName = snap.config && snap.config.name ? snap.config.name : "";
                    editorState.confirmed = snap;
                    editorState.latest = snap;
                    editorState.baseRevision = Number(snap.config_revision || 0);
                    editorState.pendingOpId = null;
                    editorState.serverChanged = false;
                    editorState.dirty = false;
                    populateEditorForm(snap.config || {});
                    renderEditorMeta();
                    renderEditorConflict();
                    closeRunnerEditor();
                    loadBoard();
                    window.dispatchEvent(new CustomEvent("phase3-runner-updated"));
                    toast(`Đã lưu runner ${savedName}.`);
                    return;
                }
                if (sync.status === "failed") {
                    editorState.pendingOpId = null;
                    editorState.serverChanged = editorServerChanged(snap);
                    const save = $("mb-runner-save");
                    if (save) {
                        save.disabled = false;
                        save.textContent = "Save";
                    }
                    renderEditorMeta();
                    renderEditorConflict();
                    toast(sync.error || "Không áp dụng được cấu hình runner.", true);
                    return;
                }
            }
        }
        const changedOnServer = editorServerChanged(snap);
        if (!editorState.dirty) {
            if (!editorState.pendingOpId && (changedOnServer || Number(snap.config_revision || 0) >= editorState.baseRevision)) {
                editorState.confirmed = snap;
                editorState.baseRevision = Number(snap.config_revision || 0);
                editorState.serverChanged = false;
                populateEditorForm(snap.config || {});
            }
        } else if (changedOnServer) {
            editorState.serverChanged = true;
        }
        renderEditorMeta();
        renderEditorConflict();
    }

    function connectRunnerEvents() {
        if (typeof EventSource === "undefined") return;
        const source = new EventSource("/api/v3/events");
        source.addEventListener("snapshot", (event) => {
            let payload;
            try {
                payload = JSON.parse(event.data);
            } catch (error) {
                return;
            }
            if (!payload || !payload.snapshot) return;
            const seq = Number(payload.seq || 0);
            if (seq && seq < lastSnapshotSeq) return;
            if (seq) lastSnapshotSeq = seq;
            applyRunnerSnapshot(payload.snapshot);
        });
    }

    async function saveRunner(event) {
        event.preventDefault();
        if (!editingRunnerId || !editorState || runnerSaving) return;
        if (editorState.pendingOpId) return;
        const name = $("mb-runner-name").value.trim();
        const state = $("mb-runner-state").value;
        const workers = Number($("mb-runner-workers").value);
        const text = $("mb-runner-proxy").value;
        if (!name) {
            toast("Tên runner không được để trống.", true);
            return;
        }
        if (!Number.isInteger(workers) || workers < 1 || workers > 10) {
            toast("Số lượng worker phải từ 1 đến 10.", true);
            return;
        }
        const proxyLines = parseProxyLines(text);
        if (proxyLines.length > 100000) {
            toast(`Tối đa 100000 proxy cho mỗi runner, hiện có ${proxyLines.length.toLocaleString()} dòng.`, true);
            return;
        }
        const saveButton = $("mb-runner-save");
        runnerSaving = true;
        saveButton.disabled = true;
        try {
            const { data } = await api(`/api/v3/runners/${editingRunnerId}/config`, {
                method: "POST",
                body: {
                    base_revision: editorState.baseRevision,
                    origin: "board",
                    name,
                    state,
                    worker_limit: workers,
                    proxies: proxyLines,
                },
            });
            const operation = data.operation || {};
            const pendingSnapshot = data.snapshot || null;
            editorState.pendingOpId = operation.operation_id || null;
            editorState.dirty = true;
            if (pendingSnapshot) {
                editorState.latest = pendingSnapshot;
                phase3Snapshots.set(pendingSnapshot.runner_id, pendingSnapshot);
            }
            saveButton.textContent = "Applying on Admin…";
            saveButton.disabled = true;
            renderEditorMeta();
            applyRunnerSnapshot(pendingSnapshot || {
                runner_id: editingRunnerId,
                config_revision: editorState.baseRevision,
                config: { name, state, worker_limit: workers, proxies: proxyLines },
                runtime: (currentEditorSnapshot() || {}).runtime || {},
                sync: { status: "pending", operation_id: operation.operation_id || null, error: "" },
            });
        } catch (error) {
            const payload = error.data || {};
            const current = payload.current_snapshot || payload.snapshot || null;
            if (current && current.runner_id === editingRunnerId) {
                editorState.latest = current;
                phase3Snapshots.set(current.runner_id, current);
                applyRunnerSnapshot(current);
            }
            if (error.status === 409 || (error.data && error.data.error && error.data.error.code === "revision_conflict")) {
                editorState.serverChanged = true;
                renderEditorConflict();
            }
            toast(error.message, true);
            saveButton.disabled = false;
            saveButton.textContent = "Save";
        } finally {
            runnerSaving = false;
            if (!editorState || editingRunnerId !== editorState.runnerId || !editorState.pendingOpId) {
                saveButton.disabled = false;
                if (saveButton.textContent === "Applying on Admin…") saveButton.textContent = "Save";
            }
        }
    }

    function normalizeProxySlots(items) {
        const bySlot = new Map((items || []).map((item) => [Number(item.slot), item]));
        return [1, 2, 3, 4, 5].map((slot) => {
            const found = bySlot.get(slot) || {};
            return {
                slot,
                saved_at: found.saved_at || null,
                runner_count: Number(found.runner_count || 0),
                proxy_count: Number(found.proxy_count || 0),
            };
        });
    }

    function renderProxySlots() {
        const list = $("mb-proxy-slot-list");
        if (!list) return;
        list.replaceChildren();
        for (const slot of proxySlots) {
            const saved = Boolean(slot.saved_at);
            const detail = saved
                ? `${slot.runner_count.toLocaleString()} runner · ${slot.proxy_count.toLocaleString()} proxy · ${fmtTime(slot.saved_at)}`
                : "Trống";
            const button = el("button", {
                class: `btn ${proxySlotMode === "backup" ? "primary" : "secondary"} small`,
                type: "button",
                text: proxySlotMode === "backup" ? "Save" : "Load",
            });
            button.disabled = proxySlotBusy || (proxySlotMode === "load" && !saved);
            button.addEventListener("click", () => {
                if (proxySlotMode === "backup") saveProxySlot(slot.slot);
                else loadProxySlot(slot.slot);
            });
            list.appendChild(
                el("div", { class: "mb-proxy-slot-row" }, [
                    el("div", { class: "mb-proxy-slot-info" }, [
                        el("div", { class: "mb-proxy-slot-name", text: `Slot ${slot.slot}` }),
                        el("div", { class: "mb-proxy-slot-detail", text: detail }),
                    ]),
                    button,
                ])
            );
        }
    }

    async function fetchProxySlots() {
        const { data } = await api("/api/v3/runner-proxy-slots");
        proxySlots = normalizeProxySlots((data && data.items) || []);
    }

    function closeProxySlotDialog() {
        const dialog = $("mb-proxy-slot-dialog");
        if (dialog && dialog.open) dialog.close();
    }

    async function openProxySlotDialog(mode) {
        const dialog = $("mb-proxy-slot-dialog");
        if (!dialog) return;
        proxySlotMode = mode === "load" ? "load" : "backup";
        $("mb-proxy-slot-title").textContent = proxySlotMode === "load" ? "Load proxy" : "Backup proxy";
        $("mb-proxy-slot-meta").textContent = proxySlotMode === "load"
            ? "Chọn slot để tải proxy vào các runner Phase 3 đang online."
            : "Chọn slot để lưu proxy hiện tại của các runner Phase 3 đang online.";
        proxySlots = normalizeProxySlots([]);
        proxySlotBusy = true;
        renderProxySlots();
        if (typeof dialog.showModal === "function" && !dialog.open) dialog.showModal();
        try {
            await fetchProxySlots();
        } catch (error) {
            toast(error.message, true);
        } finally {
            proxySlotBusy = false;
            renderProxySlots();
        }
    }

    async function saveProxySlot(slot) {
        if (proxySlotBusy) return;
        proxySlotBusy = true;
        renderProxySlots();
        try {
            const { data } = await api(`/api/v3/runner-proxy-slots/${slot}`, { method: "PUT" });
            const saved = data || {};
            toast(`Đã backup proxy vào slot ${slot} (${Number(saved.runner_count || 0)} runner online, ${Number(saved.proxy_count || 0)} proxy).`);
            await fetchProxySlots();
        } catch (error) {
            toast(error.message, true);
        } finally {
            proxySlotBusy = false;
            renderProxySlots();
        }
    }

    async function loadProxySlot(slot) {
        if (proxySlotBusy) return;
        const target = proxySlots.find((item) => item.slot === slot);
        if (!target || !target.saved_at) return;
        proxySlotBusy = true;
        renderProxySlots();
        try {
            const { data } = await api(`/api/v3/runner-proxy-slots/${slot}/load`, { method: "POST" });
            const applied = Number((data && data.applied) || 0);
            const unchanged = Number((data && data.unchanged) || 0);
            const failed = Number((data && data.failed) || 0);
            closeProxySlotDialog();
            if (failed) {
                const first = data && Array.isArray(data.errors) && data.errors.length ? `: ${data.errors[0]}` : "";
                toast(`Load proxy slot ${slot}: ${applied} runner đã gửi, ${failed} lỗi${first}`, true);
            } else if (!applied && !unchanged) {
                toast(`Không có runner Phase 3 nào online trong slot ${slot}.`);
            } else {
                const unchangedText = unchanged ? `, ${unchanged} runner không đổi` : "";
                toast(`Đã gửi load proxy slot ${slot} tới ${applied} runner online${unchangedText}.`);
            }
            loadBoard();
            window.dispatchEvent(new CustomEvent("phase3-runner-updated"));
        } catch (error) {
            toast(error.message, true);
        } finally {
            proxySlotBusy = false;
            renderProxySlots();
        }
    }

    function updateSplitProxyCount() {
        const label = $("mb-proxy-split-count");
        if (label) label.textContent = `— ${countProxyLines($("mb-proxy-split-text").value).toLocaleString()} dòng`;
    }

    function closeSplitProxyDialog() {
        const dialog = $("mb-proxy-split-dialog");
        if (dialog && dialog.open) dialog.close();
    }

    function setSplitProxyBusy(value) {
        splitProxyBusy = value;
        $("mb-proxy-split-apply").disabled = value;
        $("mb-proxy-split-text").disabled = value;
        $("mb-proxy-split-close").disabled = value;
        $("mb-proxy-split-apply").textContent = value ? "Applying…" : "Apply";
    }

    function openSplitProxyDialog() {
        const dialog = $("mb-proxy-split-dialog");
        if (!dialog) return;
        $("mb-proxy-split-text").value = "";
        updateSplitProxyCount();
        setSplitProxyBusy(false);
        if (typeof dialog.showModal === "function" && !dialog.open) dialog.showModal();
        $("mb-proxy-split-text").focus();
    }

    async function applySplitProxy(event) {
        event.preventDefault();
        if (splitProxyBusy) return;
        const text = $("mb-proxy-split-text").value;
        if (!countProxyLines(text)) {
            toast("Hãy paste ít nhất một proxy.", true);
            return;
        }
        setSplitProxyBusy(true);
        try {
            const { data } = await api("/api/v3/runner-proxies/split", { method: "POST", body: { text } });
            const runners = Number((data && data.runners) || 0);
            const proxies = Number((data && data.proxies) || 0);
            const applied = Number((data && data.applied) || 0);
            const unchanged = Number((data && data.unchanged) || 0);
            const failed = Number((data && data.failed) || 0);
            closeSplitProxyDialog();
            if (failed) {
                const first = data && Array.isArray(data.errors) && data.errors.length ? `: ${data.errors[0]}` : "";
                toast(`Split proxy: ${applied} runner đã gửi, ${failed} lỗi${first}`, true);
            } else {
                const unchangedText = unchanged ? `, ${unchanged} runner không đổi` : "";
                toast(`Đã chia ${proxies} proxy (shuffle) cho ${runners} runner online: ${applied} đã gửi${unchangedText}.`);
            }
            loadBoard();
            window.dispatchEvent(new CustomEvent("phase3-runner-updated"));
        } catch (error) {
            toast(error.message, true);
        } finally {
            setSplitProxyBusy(false);
        }
    }

    function renderRunners(listId, runners, emptyText) {
        if (listId === "mb-runners-phase3") {
            renderPhase3RunnerList($(listId), runners, emptyText, openRunnerEditor);
            return;
        }
        const list = $(listId);
        if (!list) return;
        list.replaceChildren();
        if (!runners.length) {
            list.appendChild(el("div", { class: "mb-runner-empty", text: emptyText }));
            return;
        }
        for (const runner of sortPhase3Runners(runners)) {
            list.appendChild(
                el("div", { class: "mb-runner-row" }, [
                    el("div", { class: "mb-runner-name", text: runner.name || runner.id || "—", title: runner.name || "" }),
                    el("div", { class: "mb-runner-actions" }, [
                        stateBadge(runner.connected ? "connected" : "disconnected"),
                    ]),
                ])
            );
        }
    }

    function renderGoogleBin(google) {
        const googleEl = $("mb-google-bin");
        if (googleEl) googleEl.textContent = Number(google.available || 0).toLocaleString();
    }

    function renderRobloxBins(roblox) {
        const phase2El = $("mb-phase2-bin");
        const phase3El = $("mb-phase3-bin");
        if (phase2El) phase2El.textContent = Number(roblox.persistent || 0).toLocaleString();
        if (phase3El) phase3El.textContent = Number(roblox.harvested || 0).toLocaleString();
    }

    async function refreshMoney() {
        if (inflight.money) return;
        inflight.money = true;
        try {
            const { data } = await api("/api/v1/masterboard/money");
            const previous = lastMoney === null ? null : Number(lastMoney.money);
            const next = data || null;
            const changed = previous !== null && next !== null && Number(next.money) !== previous;
            lastMoney = next;
            renderMoney();
            if (changed) refreshGoogle();
        } catch (error) {
            const metaEl = $("mb-money-meta");
            if (metaEl && lastMoney === null) {
                metaEl.replaceChildren(el("span", { class: "mb-money-error", text: error.message }));
            }
        } finally {
            inflight.money = false;
        }
    }

    async function refreshGoogle() {
        if (inflight.google) return;
        inflight.google = true;
        try {
            const { data } = await api("/api/v1/google-accounts/summary");
            renderGoogleBin(data || {});
        } catch (error) {
        } finally {
            inflight.google = false;
        }
    }

    async function refreshRobloxBins() {
        if (inflight.roblox) return;
        inflight.roblox = true;
        try {
            const { data } = await api("/api/v1/roblox-accounts/summary");
            renderRobloxBins(data || {});
        } catch (error) {
        } finally {
            inflight.roblox = false;
        }
    }

    async function loadBoard() {
        if (busy) return;
        busy = true;
        try {
            const [phase2RunnersResult, phase3RunnersResult] = await Promise.allSettled([
                api("/api/v1/runners"),
                api("/api/v3/runners"),
                loadSettings(),
                loadPhase3Toggle(),
                refreshMoney(),
                refreshGoogle(),
                refreshRobloxBins(),
            ]);
            const phase2Runners = phase2RunnersResult.status === "fulfilled" ? ((phase2RunnersResult.value.data || {}).items || []) : [];
            const loadedPhase3Runners = phase3RunnersResult.status === "fulfilled" ? ((phase3RunnersResult.value.data || {}).items || []) : [];
            if (phase3RunnersResult.status === "fulfilled") {
                phase3Runners = loadedPhase3Runners.map((runner) => {
                    const snap = phase3Snapshots.get(runner.id);
                    return snap ? runnerFromSnapshot(snap, runner) : runner;
                });
            }
            renderRunners("mb-runners-phase2", phase2Runners, "Chưa có runner Phase 2.");
            renderRunners("mb-runners-phase3", phase3Runners, "Chưa có runner Phase 3.");
        } finally {
            busy = false;
        }
    }

    async function downloadPhase3() {
        const button = $("mb-phase3-download");
        if (!button || button.disabled) return;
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
            toast(`Downloaded ${lines.toLocaleString()} account${lines === 1 ? "" : "s"}; downloaded accounts left the harvested bin and no longer count toward the Phase 3 target, so replacement jobs may be copied.`);
        } catch (error) {
            toast(error.message, true);
        } finally {
            button.disabled = false;
            loadBoard();
        }
    }

    function scheduleRefresh() {
        clearTimeout(refreshTimer);
        refreshTimer = setTimeout(() => {
            if (mbVisible()) loadBoard();
            scheduleRefresh();
        }, 30000);
        setInterval(() => {
            if (mbVisible()) refreshMoney();
        }, POLL_INTERVALS.money);
        setInterval(() => {
            if (mbVisible()) refreshGoogle();
        }, POLL_INTERVALS.google);
        setInterval(() => {
            if (mbVisible()) {
                refreshRobloxBins();
            }
        }, POLL_INTERVALS.bins);
    }

    $("mb-auto-buy").addEventListener("change", saveSettings);
    $("mb-auto-reg").addEventListener("change", saveSettings);
    $("mb-phase3-target").addEventListener("change", saveSettings);
    $("mb-cost-optimized").addEventListener("change", saveSettings);
    $("mb-phase3-download").addEventListener("click", downloadPhase3);
    $("mb-phase3-toggle").addEventListener("click", togglePhase3);
    $("mb-proxy-backup").addEventListener("click", () => openProxySlotDialog("backup"));
    $("mb-proxy-load").addEventListener("click", () => openProxySlotDialog("load"));
    $("p3-proxy-backup").addEventListener("click", () => openProxySlotDialog("backup"));
    $("p3-proxy-load").addEventListener("click", () => openProxySlotDialog("load"));
    $("mb-proxy-slot-close").addEventListener("click", closeProxySlotDialog);
    $("mb-proxy-slot-dialog").addEventListener("click", (event) => {
        if (event.target === $("mb-proxy-slot-dialog")) closeProxySlotDialog();
    });
    $("mb-proxy-split").addEventListener("click", openSplitProxyDialog);
    $("p3-proxy-split").addEventListener("click", openSplitProxyDialog);
    $("mb-proxy-split-close").addEventListener("click", closeSplitProxyDialog);
    $("mb-proxy-split-form").addEventListener("submit", applySplitProxy);
    $("mb-proxy-split-text").addEventListener("input", updateSplitProxyCount);
    $("mb-proxy-split-dialog").addEventListener("click", (event) => {
        if (event.target === $("mb-proxy-split-dialog")) closeSplitProxyDialog();
    });
    $("mb-runner-cancel").addEventListener("click", closeRunnerEditor);
    $("mb-runner-form").addEventListener("submit", saveRunner);
    $("mb-runner-reload").addEventListener("click", reloadEditorFromServer);
    $("mb-runner-name").addEventListener("input", markEditorDirty);
    $("mb-runner-state").addEventListener("change", markEditorDirty);
    $("mb-runner-workers").addEventListener("change", markEditorDirty);
    $("mb-runner-proxy").addEventListener("input", () => {
        updateProxyCount($("mb-runner-proxy").value);
        markEditorDirty();
    });
    $("mb-runner-dialog").addEventListener("click", (event) => {
        if (event.target === $("mb-runner-dialog")) closeRunnerEditor();
    });
    document.querySelectorAll('.tab[data-page="masterboard"], a[data-goto="masterboard"]').forEach((node) => {
        node.addEventListener("click", () => loadBoard());
    });
    window.addEventListener("hashchange", () => {
        if (location.hash === "#masterboard") loadBoard();
    });
    if (location.hash === "#masterboard") loadBoard();
    window.openPhase3RunnerEditor = openRunnerEditor;
    connectRunnerEvents();
    scheduleRefresh();
})();
