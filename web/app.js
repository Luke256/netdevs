(() => {
  const state = {
    scannedMap: new Map(), // ip -> Device
    knownMap: new Map(),   // mac -> KnownDevice
    scanFilter: "all",
    scanQuery: "",
    knownFilter: "all",
    knownQuery: "",
    eventSource: null,
    isScanning: false,
    expiresAt: null,
    expiryTimer: null,
    editingMac: null,
    recentlyAddedIps: new Set(),
  };

  const els = {
    liveDot: document.getElementById("liveDot"),
    subnetBadge: document.getElementById("subnetBadge"),
    ouiMeta: document.getElementById("ouiMeta"),
    updateOuiBtn: document.getElementById("updateOuiBtn"),
    themeSwitcher: document.getElementById("themeSwitcher"),
    scanTabCount: document.getElementById("scanTabCount"),
    knownTabCount: document.getElementById("knownTabCount"),
    scanBtn: document.getElementById("scanBtn"),
    scanSpinner: document.getElementById("scanSpinner"),
    scanBtnText: document.getElementById("scanBtnText"),
    scanStatusText: document.getElementById("scanStatusText"),
    cacheBadge: document.getElementById("cacheBadge"),
    scanProgressBar: document.getElementById("scanProgressBar"),
    scanErrorBanner: document.getElementById("scanErrorBanner"),
    statTotal: document.getElementById("statTotal"),
    statKnown: document.getElementById("statKnown"),
    statUnknown: document.getElementById("statUnknown"),
    statTracked: document.getElementById("statTracked"),
    scanSearch: document.getElementById("scanSearch"),
    scanFilters: document.getElementById("scanFilters"),
    scanTableBody: document.getElementById("scanTableBody"),
    knownSearch: document.getElementById("knownSearch"),
    knownFilters: document.getElementById("knownFilters"),
    knownTableBody: document.getElementById("knownTableBody"),
    addKnownBtn: document.getElementById("addKnownBtn"),
    deviceModal: document.getElementById("deviceModal"),
    modalTitle: document.getElementById("modalTitle"),
    modalCloseBtn: document.getElementById("modalCloseBtn"),
    modalCancelBtn: document.getElementById("modalCancelBtn"),
    modalDeleteBtn: document.getElementById("modalDeleteBtn"),
    modalSaveBtn: document.getElementById("modalSaveBtn"),
    modalError: document.getElementById("modalError"),
    deviceForm: document.getElementById("deviceForm"),
    inputMac: document.getElementById("inputMac"),
    inputLabel: document.getElementById("inputLabel"),
    inputTracked: document.getElementById("inputTracked"),
    toastContainer: document.getElementById("toastContainer"),
  };

  function escapeHtml(str) {
    return String(str ?? "")
      .replaceAll("&", "&amp;")
      .replaceAll("<", "&lt;")
      .replaceAll(">", "&gt;")
      .replaceAll('"', "&quot;")
      .replaceAll("'", "&#39;");
  }

  function ipToNumber(ip) {
    const parts = String(ip).split(".");
    if (parts.length !== 4) return Number.MAX_SAFE_INTEGER;
    return parts.reduce((acc, part) => (acc * 256) + (parseInt(part, 10) || 0), 0);
  }

  function formatTimestamp(unixSec) {
    if (!unixSec) return "未取得";
    return new Date(unixSec * 1000).toLocaleString("ja-JP", {
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
    });
  }

  function showToast(message, type = "success") {
    const el = document.createElement("div");
    el.className = `toast ${type}`;
    el.textContent = message;
    els.toastContainer.appendChild(el);
    setTimeout(() => el.remove(), 3200);
  }

  async function apiFetch(url, options = {}) {
    const resp = await fetch(url, {
      headers: { "Content-Type": "application/json", ...(options.headers || {}) },
      ...options,
    });
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      throw new Error(data.error || `HTTP ${resp.status}`);
    }
    return data;
  }

  // --- Theme ---
  const THEME_STORAGE_KEY = "netdevs_theme";
  const lightMedia = window.matchMedia("(prefers-color-scheme: light)");

  function getThemePref() {
    try {
      const saved = localStorage.getItem(THEME_STORAGE_KEY);
      if (saved === "light" || saved === "dark" || saved === "system") {
        return saved;
      }
    } catch {}
    return "system";
  }

  function applyTheme(pref) {
    const resolved = pref === "system" ? (lightMedia.matches ? "light" : "dark") : pref;
    document.documentElement.dataset.theme = resolved;
    if (els.themeSwitcher) {
      els.themeSwitcher.querySelectorAll("[data-theme-pref]").forEach((btn) => {
        const active = btn.dataset.themePref === pref;
        btn.classList.toggle("active", active);
        btn.setAttribute("aria-pressed", String(active));
      });
    }
  }

  if (els.themeSwitcher) {
    els.themeSwitcher.addEventListener("click", (e) => {
      const btn = e.target.closest("[data-theme-pref]");
      if (!btn) return;
      const pref = btn.dataset.themePref;
      try {
        localStorage.setItem(THEME_STORAGE_KEY, pref);
      } catch {}
      applyTheme(pref);
    });
  }

  lightMedia.addEventListener("change", () => {
    if (getThemePref() === "system") {
      applyTheme("system");
    }
  });

  applyTheme(getThemePref());

  // --- Tabs ---
  document.querySelectorAll(".tab").forEach((btn) => {
    btn.addEventListener("click", () => {
      const target = btn.dataset.tab;
      document.querySelectorAll(".tab").forEach((t) => {
        const active = t.dataset.tab === target;
        t.classList.toggle("active", active);
        t.setAttribute("aria-selected", String(active));
      });
      document.querySelectorAll(".panel").forEach((p) => {
        p.classList.toggle("active", p.id === `panel-${target}`);
      });
    });
  });

  // --- Info & OUI ---
  function renderOUIStatus(oui) {
    if (!oui || oui.count === 0) {
      els.ouiMeta.textContent = "OUI: 未取得（更新ボタンで取得）";
      return;
    }
    const updated = oui.updated_at ? ` / 更新: ${formatTimestamp(oui.updated_at)}` : "";
    els.ouiMeta.textContent = `OUI: ${oui.count.toLocaleString()}件${updated}`;
  }

  async function loadInfo() {
    try {
      const info = await apiFetch("/api/info");
      els.subnetBadge.textContent = info.subnet || "-";
      renderOUIStatus(info.oui);
    } catch (err) {
      els.ouiMeta.textContent = "サーバー情報取得失敗";
    }
  }

  els.updateOuiBtn.addEventListener("click", async () => {
    els.updateOuiBtn.disabled = true;
    els.updateOuiBtn.textContent = "更新中...";
    try {
      const res = await apiFetch("/api/oui/update", { method: "POST" });
      renderOUIStatus({ count: res.count, updated_at: res.updated_at });
      if (res.not_modified) {
        showToast("OUIデータベースは最新です");
      } else {
        showToast(`OUIデータベースを更新しました (${res.count.toLocaleString()}件)`);
        await loadKnownDevices();
      }
    } catch (err) {
      showToast(`OUI更新エラー: ${err.message}`, "error");
    } finally {
      els.updateOuiBtn.disabled = false;
      els.updateOuiBtn.textContent = "OUI更新";
    }
  });

  // --- SSE Scan ---
  function setScanningUI(scanning) {
    state.isScanning = scanning;
    els.scanBtn.disabled = scanning;
    els.scanSpinner.classList.toggle("hidden", !scanning);
    els.scanBtnText.textContent = scanning ? "スキャン中..." : "スキャン実行";
    els.liveDot.classList.toggle("scanning", scanning);
  }

  function updateCacheCountdown() {
    if (!state.expiresAt) {
      els.cacheBadge.classList.add("hidden");
      return;
    }
    const remainingSec = Math.ceil((state.expiresAt.getTime() - Date.now()) / 1000);
    if (remainingSec > 0) {
      els.cacheBadge.textContent = `キャッシュ有効: 残り ${remainingSec}秒`;
      els.cacheBadge.classList.remove("hidden");
    } else {
      els.cacheBadge.textContent = "キャッシュ期限切れ（次回新規スキャン）";
      els.cacheBadge.classList.remove("hidden");
      if (state.expiryTimer) {
        clearInterval(state.expiryTimer);
        state.expiryTimer = null;
      }
    }
  }

  function startExpiryCountdown(isoStr) {
    if (state.expiryTimer) {
      clearInterval(state.expiryTimer);
      state.expiryTimer = null;
    }
    if (!isoStr) {
      state.expiresAt = null;
      els.cacheBadge.classList.add("hidden");
      return;
    }
    state.expiresAt = new Date(isoStr);
    updateCacheCountdown();
    state.expiryTimer = setInterval(updateCacheCountdown, 1000);
  }

  function applyStatusPayload(st, isDone = false) {
    if (!st) return;
    if (st.expires_at) {
      startExpiryCountdown(st.expires_at);
    }

    els.scanProgressBar.classList.remove("pending");

    if (isDone || st.phase === "done") {
      els.scanProgressBar.style.width = "100%";
      const found = state.scannedMap.size;
      const cacheTag = st.cached ? "（キャッシュ応答）" : "";
      els.scanStatusText.textContent = `スキャン完了 · ${found}台検出 ${cacheTag}`.trim();
      return;
    }

    if (st.phase === "scanning_udp") {
      const total = st.udp_total || 1;
      const sent = st.udp_sent || 0;
      const pct = Math.min(85, Math.round((sent / total) * 85));
      els.scanProgressBar.style.width = `${Math.max(4, pct)}%`;
      els.scanStatusText.textContent = `UDP送信 & ARP並行調査中 (${sent} / ${total}) · ${state.scannedMap.size}台検出`;
    } else if (st.phase === "resolving_pending") {
      els.scanProgressBar.classList.add("pending");
      els.scanProgressBar.style.width = "92%";
      els.scanStatusText.textContent = `PENDING応答待ち (残り ${st.pending_count}件) · ${state.scannedMap.size}台検出`;
    }
  }

  function closeScanStream() {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
  }

  function startScan() {
    closeScanStream();
    state.scannedMap.clear();
    state.recentlyAddedIps.clear();
    els.scanErrorBanner.classList.add("hidden");
    els.scanProgressBar.style.width = "3%";
    els.scanStatusText.textContent = "スキャン接続中...";
    setScanningUI(true);
    renderScanTable();

    const es = new EventSource("/api/scan/stream");
    state.eventSource = es;

    es.addEventListener("status", (ev) => {
      const st = JSON.parse(ev.data);
      applyStatusPayload(st, false);
    });

    es.addEventListener("device", (ev) => {
      const dev = JSON.parse(ev.data);
      const isNew = !state.scannedMap.has(dev.ip);
      // Sync with latest local knownMap in case user edited while streaming
      const known = state.knownMap.get(dev.mac);
      if (known) {
        dev.is_known = true;
        dev.label = known.label;
        dev.is_tracked = known.is_tracked;
      }
      state.scannedMap.set(dev.ip, dev);
      if (isNew) {
        state.recentlyAddedIps.add(dev.ip);
        setTimeout(() => state.recentlyAddedIps.delete(dev.ip), 1200);
      }
      renderScanTable();
      renderKnownTable();
    });

    es.addEventListener("done", (ev) => {
      const st = JSON.parse(ev.data);
      closeScanStream();
      setScanningUI(false);
      applyStatusPayload(st, true);
      renderScanTable();
      renderKnownTable();
    });

    es.addEventListener("error", (ev) => {
      if (ev.data) {
        try {
          const payload = JSON.parse(ev.data);
          els.scanErrorBanner.textContent = `スキャンエラー: ${payload.message || "不明なエラー"}`;
          els.scanErrorBanner.classList.remove("hidden");
          els.scanStatusText.textContent = "スキャン失敗";
        } catch {
          els.scanStatusText.textContent = "ストリームエラー";
        }
      } else if (state.isScanning) {
        els.scanErrorBanner.textContent = "サーバーとのSSE接続が切断されました。";
        els.scanErrorBanner.classList.remove("hidden");
        els.scanStatusText.textContent = "接続切断";
      }
      closeScanStream();
      setScanningUI(false);
      renderScanTable();
    });
  }

  els.scanBtn.addEventListener("click", startScan);

  function renderScanTable() {
    const all = Array.from(state.scannedMap.values()).sort(
      (a, b) => ipToNumber(a.ip) - ipToNumber(b.ip)
    );

    const knownCount = all.filter((d) => d.is_known).length;
    const unknownCount = all.length - knownCount;
    const trackedCount = all.filter((d) => d.is_tracked).length;

    els.scanTabCount.textContent = String(all.length);
    els.statTotal.textContent = String(all.length);
    els.statKnown.textContent = String(knownCount);
    els.statUnknown.textContent = String(unknownCount);
    els.statTracked.textContent = String(trackedCount);

    const q = state.scanQuery.trim().toLowerCase();
    const filtered = all.filter((d) => {
      if (state.scanFilter === "known" && !d.is_known) return false;
      if (state.scanFilter === "unknown" && d.is_known) return false;
      if (state.scanFilter === "tracked" && !d.is_tracked) return false;
      if (q) {
        const hay = `${d.ip} ${d.mac} ${d.vendor} ${d.label}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });

    if (filtered.length === 0) {
      const msg = state.isScanning
        ? "デバイスを探索中..."
        : all.length === 0
          ? "オンラインのデバイスが見つかりませんでした"
          : "条件に一致するデバイスがありません";
      els.scanTableBody.innerHTML = `<tr><td colspan="6" class="empty-cell">${escapeHtml(msg)}</td></tr>`;
      return;
    }

    els.scanTableBody.innerHTML = filtered
      .map((d) => {
        const badges = [];
        if (d.is_known) {
          badges.push(`<span class="badge badge-known">Known</span>`);
        } else {
          badges.push(`<span class="badge badge-unknown">Unknown</span>`);
        }
        if (d.is_tracked) {
          badges.push(`<span class="badge badge-tracked">Tracked</span>`);
        }
        if (d.is_random_mac) {
          badges.push(`<span class="badge badge-random">Random MAC</span>`);
        }

        const rowClass = state.recentlyAddedIps.has(d.ip) ? ' class="row-new"' : "";
        const actionLabel = d.is_known ? "編集" : "登録";
        const actionClass = d.is_known ? "btn-secondary" : "btn-primary";
        const labelHtml = d.label
          ? escapeHtml(d.label)
          : `<span class="muted">-</span>`;

        return `<tr${rowClass}>
          <td class="mono">${escapeHtml(d.ip)}</td>
          <td class="mono"><span class="mac-copy" data-copy="${escapeHtml(d.mac)}" title="クリックでコピー">${escapeHtml(d.mac)}</span></td>
          <td>${escapeHtml(d.vendor || "Unknown")}</td>
          <td>${labelHtml}</td>
          <td><div class="badges">${badges.join("")}</div></td>
          <td class="col-actions">
            <button class="btn ${actionClass} btn-sm" data-open-modal="${escapeHtml(d.mac)}" type="button">${actionLabel}</button>
          </td>
        </tr>`;
      })
      .join("");
  }

  // --- Known Devices ---
  async function loadKnownDevices() {
    try {
      const data = await apiFetch("/api/known-devices");
      state.knownMap.clear();
      for (const dev of data.devices || []) {
        state.knownMap.set(dev.mac, dev);
      }
      syncKnownIntoScanned();
      renderKnownTable();
      renderScanTable();
    } catch (err) {
      showToast(`Knownデバイス取得失敗: ${err.message}`, "error");
    }
  }

  function syncKnownIntoScanned() {
    for (const dev of state.scannedMap.values()) {
      const known = state.knownMap.get(dev.mac);
      if (known) {
        dev.is_known = true;
        dev.label = known.label;
        dev.is_tracked = known.is_tracked;
        if (known.vendor) dev.vendor = known.vendor;
      } else {
        dev.is_known = false;
        dev.label = "";
        dev.is_tracked = false;
      }
    }
  }

  function findOnlineIPByMac(mac) {
    for (const dev of state.scannedMap.values()) {
      if (dev.mac === mac) return dev.ip;
    }
    return null;
  }

  function renderKnownTable() {
    const all = Array.from(state.knownMap.values());
    els.knownTabCount.textContent = String(all.length);

    const q = state.knownQuery.trim().toLowerCase();
    const filtered = all.filter((d) => {
      if (state.knownFilter === "tracked" && !d.is_tracked) return false;
      if (state.knownFilter === "untracked" && d.is_tracked) return false;
      if (q) {
        const hay = `${d.mac} ${d.label} ${d.vendor}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });

    if (filtered.length === 0) {
      const msg = all.length === 0
        ? "Knownデバイスはまだ登録されていません"
        : "条件に一致するデバイスがありません";
      els.knownTableBody.innerHTML = `<tr><td colspan="6" class="empty-cell">${escapeHtml(msg)}</td></tr>`;
      return;
    }

    els.knownTableBody.innerHTML = filtered
      .map((d) => {
        const onlineIP = findOnlineIPByMac(d.mac);
        const statusBadge = onlineIP
          ? `<span class="badge badge-known mono">Online (${escapeHtml(onlineIP)})</span>`
          : `<span class="badge badge-offline">Offline</span>`;
        const vendorCell = d.is_random_mac
          ? `<span class="badge badge-random">Random MAC</span>`
          : escapeHtml(d.vendor || "Unknown");
        const labelHtml = d.label
          ? `<strong>${escapeHtml(d.label)}</strong>`
          : `<span class="muted">(ラベルなし)</span>`;

        return `<tr>
          <td>${labelHtml}</td>
          <td class="mono"><span class="mac-copy" data-copy="${escapeHtml(d.mac)}" title="クリックでコピー">${escapeHtml(d.mac)}</span></td>
          <td>${vendorCell}</td>
          <td>${statusBadge}</td>
          <td>
            <label class="switch" title="Tracked切替">
              <input type="checkbox" data-toggle-tracked="${escapeHtml(d.mac)}" ${d.is_tracked ? "checked" : ""}>
              <span class="slider"></span>
            </label>
          </td>
          <td class="col-actions">
            <div class="action-btns">
              <button class="btn btn-secondary btn-sm" data-open-modal="${escapeHtml(d.mac)}" type="button">編集</button>
              <button class="btn btn-danger btn-sm" data-delete-mac="${escapeHtml(d.mac)}" type="button">削除</button>
            </div>
          </td>
        </tr>`;
      })
      .join("");
  }

  // --- Modal ---
  function openDeviceModal(mac = null) {
    els.modalError.classList.add("hidden");
    const existing = mac ? state.knownMap.get(mac) : null;

    if (existing) {
      state.editingMac = existing.mac;
      els.modalTitle.textContent = "Known デバイス編集";
      els.inputMac.value = existing.mac;
      els.inputMac.readOnly = true;
      els.inputLabel.value = existing.label || "";
      els.inputTracked.checked = Boolean(existing.is_tracked);
      els.modalDeleteBtn.classList.remove("hidden");
    } else if (mac) {
      state.editingMac = null;
      els.modalTitle.textContent = "検出デバイスを Known 登録";
      els.inputMac.value = mac;
      els.inputMac.readOnly = true;
      els.inputLabel.value = "";
      els.inputTracked.checked = true;
      els.modalDeleteBtn.classList.add("hidden");
    } else {
      state.editingMac = null;
      els.modalTitle.textContent = "Known デバイス登録";
      els.inputMac.value = "";
      els.inputMac.readOnly = false;
      els.inputLabel.value = "";
      els.inputTracked.checked = true;
      els.modalDeleteBtn.classList.add("hidden");
    }

    els.deviceModal.classList.remove("hidden");
    setTimeout(() => {
      (els.inputMac.readOnly ? els.inputLabel : els.inputMac).focus();
    }, 30);
  }

  function closeDeviceModal() {
    els.deviceModal.classList.add("hidden");
    state.editingMac = null;
  }

  els.addKnownBtn.addEventListener("click", () => openDeviceModal(null));
  els.modalCloseBtn.addEventListener("click", closeDeviceModal);
  els.modalCancelBtn.addEventListener("click", closeDeviceModal);
  els.deviceModal.addEventListener("click", (e) => {
    if (e.target === els.deviceModal) closeDeviceModal();
  });

  els.deviceForm.addEventListener("submit", async (e) => {
    e.preventDefault();
    els.modalError.classList.add("hidden");
    const mac = els.inputMac.value.trim();
    const label = els.inputLabel.value.trim();
    const is_tracked = els.inputTracked.checked;

    els.modalSaveBtn.disabled = true;
    try {
      const data = await apiFetch("/api/known-devices", {
        method: "POST",
        body: JSON.stringify({ mac, label, is_tracked }),
      });
      state.knownMap.set(data.device.mac, data.device);
      syncKnownIntoScanned();
      renderKnownTable();
      renderScanTable();
      closeDeviceModal();
      showToast(`保存しました (${data.device.label || data.device.mac})`);
    } catch (err) {
      els.modalError.textContent = err.message;
      els.modalError.classList.remove("hidden");
    } finally {
      els.modalSaveBtn.disabled = false;
    }
  });

  async function deleteKnownDevice(mac) {
    const target = state.knownMap.get(mac);
    const display = target?.label ? `${target.label} (${mac})` : mac;
    if (!confirm(`${display} をKnownデバイスから削除しますか？`)) {
      return;
    }

    try {
      await apiFetch(`/api/known-devices/${encodeURIComponent(mac)}`, {
        method: "DELETE",
      });
      state.knownMap.delete(mac);
      syncKnownIntoScanned();
      renderKnownTable();
      renderScanTable();
      closeDeviceModal();
      showToast(`削除しました (${display})`);
    } catch (err) {
      showToast(`削除エラー: ${err.message}`, "error");
    }
  }

  els.modalDeleteBtn.addEventListener("click", () => {
    if (state.editingMac) deleteKnownDevice(state.editingMac);
  });

  // --- Delegated Click & Input Events ---
  document.addEventListener("click", (e) => {
    const modalBtn = e.target.closest("[data-open-modal]");
    if (modalBtn) {
      openDeviceModal(modalBtn.dataset.openModal);
      return;
    }

    const delBtn = e.target.closest("[data-delete-mac]");
    if (delBtn) {
      deleteKnownDevice(delBtn.dataset.deleteMac);
      return;
    }

    const copyEl = e.target.closest("[data-copy]");
    if (copyEl && navigator.clipboard) {
      navigator.clipboard.writeText(copyEl.dataset.copy).then(() => {
        showToast(`コピーしました: ${copyEl.dataset.copy}`);
      });
    }
  });

  els.knownTableBody.addEventListener("change", async (e) => {
    const toggle = e.target.closest("[data-toggle-tracked]");
    if (!toggle) return;
    const mac = toggle.dataset.toggleTracked;
    const existing = state.knownMap.get(mac);
    if (!existing) return;

    const nextTracked = toggle.checked;
    try {
      const data = await apiFetch(`/api/known-devices/${encodeURIComponent(mac)}`, {
        method: "PUT",
        body: JSON.stringify({
          label: existing.label,
          is_tracked: nextTracked,
        }),
      });
      state.knownMap.set(data.device.mac, data.device);
      syncKnownIntoScanned();
      renderScanTable();
      showToast(`${existing.label || mac}: Tracked を ${nextTracked ? "ON" : "OFF"} にしました`);
    } catch (err) {
      toggle.checked = !nextTracked;
      showToast(`更新エラー: ${err.message}`, "error");
    }
  });

  els.scanSearch.addEventListener("input", (e) => {
    state.scanQuery = e.target.value;
    renderScanTable();
  });

  els.scanFilters.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-filter]");
    if (!btn) return;
    state.scanFilter = btn.dataset.filter;
    els.scanFilters.querySelectorAll(".filter-btn").forEach((b) => {
      b.classList.toggle("active", b === btn);
    });
    renderScanTable();
  });

  els.knownSearch.addEventListener("input", (e) => {
    state.knownQuery = e.target.value;
    renderKnownTable();
  });

  els.knownFilters.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-filter]");
    if (!btn) return;
    state.knownFilter = btn.dataset.filter;
    els.knownFilters.querySelectorAll(".filter-btn").forEach((b) => {
      b.classList.toggle("active", b === btn);
    });
    renderKnownTable();
  });

  // --- Boot ---
  async function init() {
    await Promise.all([loadInfo(), loadKnownDevices()]);
    startScan();
  }

  init();
})();
