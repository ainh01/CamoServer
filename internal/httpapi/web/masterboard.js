(() => {
    let busy = false;
    let lastMoney = null;
    let refreshTimer = null;
    let settingsLoaded = false;
    let settingsSaving = false;
    let phase3Runners = [];
    let editingRunnerId = null;
    let runnerSaving = false;
    let phase3Enabled = null;
    let phase3Toggling = false;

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
        if (buy && document.activeElement !== buy) buy.value = Number(settings.auto_buy_below || 0);
        if (reg && document.activeElement !== reg) reg.value = Number(settings.auto_reg_below || 0);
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
        if (!Number.isInteger(buy) || buy < 0 || !Number.isInteger(reg) || reg < 0 || !Number.isInteger(target) || target < 0) {
            toast("Ngưỡng phải là số nguyên không âm.", true);
            return;
        }
        settingsSaving = true;
        try {
            const { data } = await api("/api/v1/masterboard/settings", {
                method: "PUT",
                body: { auto_buy_below: buy, auto_reg_below: reg, phase3_target: target },
            });
            renderSettings(data || {});
        } catch (error) {
            toast(error.message, true);
        } finally {
            settingsSaving = false;
        }
    }

    function sortedRunners(runners) {
        return [...runners].sort((a, b) => {
            const online = Number(Boolean(b.connected)) - Number(Boolean(a.connected));
            if (online) return online;
            const aTime = a.created_at ? new Date(a.created_at).getTime() : Number.POSITIVE_INFINITY;
            const bTime = b.created_at ? new Date(b.created_at).getTime() : Number.POSITIVE_INFINITY;
            if (aTime !== bTime) return aTime - bTime;
            return String(a.id || "").localeCompare(String(b.id || ""));
        });
    }

    function countProxyLines(text) {
        return text ? text.split(/\r\n|\r|\n/).filter((line) => line.trim() !== "").length : 0;
    }

    function updateProxyCount(text) {
        const label = $("mb-runner-proxy-count");
        if (label) label.textContent = `— ${countProxyLines(text).toLocaleString()} dòng`;
    }

    async function openRunnerEditor(runner) {
        const dialog = $("mb-runner-dialog");
        if (!dialog || !runner) return;
        editingRunnerId = runner.id;
        $("mb-runner-name").value = runner.name || "";
        $("mb-runner-state").value = runner.state === "maintenance" ? "maintenance" : "ready";
        const workers = Number(runner.workers ?? runner.slot_limit ?? 2);
        $("mb-runner-workers").value = String(Number.isInteger(workers) && workers >= 0 && workers <= 10 ? workers : 2);
        const proxyField = $("mb-runner-proxy");
        proxyField.value = "Đang tải proxy…";
        proxyField.disabled = true;
        $("mb-runner-save").disabled = true;
        updateProxyCount(proxyField.value);
        if (typeof dialog.showModal === "function" && !dialog.open) dialog.showModal();
        try {
            const { data } = await api(`/api/v3/runners/${runner.id}/proxies`);
            proxyField.value = data.text || "";
        } catch (error) {
            proxyField.value = "";
            toast(error.message, true);
        } finally {
            proxyField.disabled = false;
            $("mb-runner-save").disabled = false;
            updateProxyCount(proxyField.value);
            proxyField.scrollTop = 0;
        }
        $("mb-runner-name").focus();
        $("mb-runner-name").select();
    }

    function closeRunnerEditor() {
        const dialog = $("mb-runner-dialog");
        editingRunnerId = null;
        if (dialog && dialog.open) dialog.close();
    }

    async function saveRunner(event) {
        event.preventDefault();
        if (!editingRunnerId || runnerSaving) return;
        const name = $("mb-runner-name").value.trim();
        const state = $("mb-runner-state").value;
        const workers = Number($("mb-runner-workers").value);
        const text = $("mb-runner-proxy").value;
        if (!name) {
            toast("Tên runner không được để trống.", true);
            return;
        }
        const proxyCount = countProxyLines(text);
        if (proxyCount > 100000) {
            toast(`Tối đa 100000 proxy cho mỗi runner, hiện có ${proxyCount.toLocaleString()} dòng.`, true);
            return;
        }
        const saveButton = $("mb-runner-save");
        runnerSaving = true;
        saveButton.disabled = true;
        try {
            const { data } = await api(`/api/v3/runners/${editingRunnerId}`, {
                method: "PUT",
                body: { name, state, workers, proxies: text },
            });
            phase3Runners = phase3Runners.map((runner) => runner.id === data.id ? data : runner);
            renderRunners("mb-runners-phase3", phase3Runners, "Chưa có runner Phase 3.");
            closeRunnerEditor();
            await loadBoard();
            toast(`Đã lưu runner ${data.name}.`);
        } catch (error) {
            toast(error.message, true);
        } finally {
            runnerSaving = false;
            saveButton.disabled = false;
        }
    }

    function renderRunners(listId, runners, emptyText) {
        const list = $(listId);
        if (!list) return;
        list.replaceChildren();
        if (!runners.length) {
            list.appendChild(el("div", { class: "mb-runner-empty", text: emptyText }));
            return;
        }
        for (const runner of sortedRunners(runners)) {
            const actions = [stateBadge(runner.connected ? "connected" : "disconnected")];
            if (listId === "mb-runners-phase3") {
                const maintenance = runner.state === "maintenance";
                actions.push(el("span", {
                    class: `badge ${maintenance ? "bad" : "ok"}`,
                    text: maintenance ? "Bảo trì" : "Sẵn sàng",
                }));
                actions.push(el("button", {
                    class: "btn secondary small",
                    type: "button",
                    text: "Edit",
                    onclick: () => openRunnerEditor(runner),
                }));
            }
            list.appendChild(
                el("div", { class: "mb-runner-row" }, [
                    el("div", { class: "mb-runner-name", text: runner.name || runner.id || "—", title: runner.name || "" }),
                    el("div", { class: "mb-runner-actions" }, actions),
                ])
            );
        }
    }

    function renderBin(google, roblox, phase3) {
        const googleEl = $("mb-google-bin");
        const googleMeta = $("mb-google-meta");
        const phase2El = $("mb-phase2-bin");
        const phase2Meta = $("mb-phase2-meta");
        const phase3El = $("mb-phase3-bin");
        const phase3Meta = $("mb-phase3-meta");
        if (googleEl) googleEl.textContent = Number(google.available || 0).toLocaleString();
        if (googleMeta) googleMeta.textContent = `Lưu trữ: ${Number(google.archived || 0).toLocaleString()}`;
        if (phase2El) phase2El.textContent = Number(roblox.persistent || 0).toLocaleString();
        if (phase2Meta) phase2Meta.textContent = `Lưu trữ: ${Number(roblox.phase2_bin || 0).toLocaleString()}`;
        if (phase3El) phase3El.textContent = Number(roblox.harvested_total || 0).toLocaleString();
        if (phase3Meta) {
            const pending = Number(phase3.pending_download || 0).toLocaleString();
            const failed = (Number(phase3.failed || 0) + Number(phase3.canceled || 0)).toLocaleString();
            phase3Meta.textContent = `Chưa tải: ${pending} · Lỗi/Hủy: ${failed}`;
        }
    }

    async function loadBoard() {
        if (busy) return;
        busy = true;
        try {
            const [moneyResult, googleResult, robloxResult, phase3Result, phase2RunnersResult, phase3RunnersResult] = await Promise.allSettled([
                api("/api/v1/masterboard/money"),
                api("/api/v1/google-accounts/summary"),
                api("/api/v1/roblox-accounts/summary"),
                api("/api/v3/summary"),
                api("/api/v1/runners"),
                api("/api/v3/runners"),
                loadSettings(),
                loadPhase3Toggle(),
            ]);
            const google = googleResult.status === "fulfilled" ? (googleResult.value.data || {}) : {};
            const roblox = robloxResult.status === "fulfilled" ? (robloxResult.value.data || {}) : {};
            const phase3 = phase3Result.status === "fulfilled" ? (phase3Result.value.data || {}) : {};
            const phase2Runners = phase2RunnersResult.status === "fulfilled" ? ((phase2RunnersResult.value.data || {}).items || []) : [];
            const loadedPhase3Runners = phase3RunnersResult.status === "fulfilled" ? ((phase3RunnersResult.value.data || {}).items || []) : [];
            if (phase3RunnersResult.status === "fulfilled") phase3Runners = loadedPhase3Runners;
            renderBin(google, roblox, phase3);
            renderRunners("mb-runners-phase2", phase2Runners, "Chưa có runner Phase 2.");
            renderRunners("mb-runners-phase3", phase3Runners, "Chưa có runner Phase 3.");

            if (moneyResult.status === "fulfilled") {
                lastMoney = moneyResult.value.data || null;
                renderMoney();
            } else {
                const metaEl = $("mb-money-meta");
                if (metaEl) {
                    metaEl.replaceChildren(el("span", { class: "mb-money-error", text: moneyResult.reason.message }));
                }
            }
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
            toast(`Downloaded ${lines.toLocaleString()} account${lines === 1 ? "" : "s"}; downloaded accounts left the pending bin and stay counted toward the Phase 3 target.`);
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
    }

    $("mb-auto-buy").addEventListener("change", saveSettings);
    $("mb-auto-reg").addEventListener("change", saveSettings);
    $("mb-phase3-target").addEventListener("change", saveSettings);
    $("mb-phase3-download").addEventListener("click", downloadPhase3);
    $("mb-phase3-toggle").addEventListener("click", togglePhase3);
    $("mb-runner-cancel").addEventListener("click", closeRunnerEditor);
    $("mb-runner-form").addEventListener("submit", saveRunner);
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
    scheduleRefresh();
})();
