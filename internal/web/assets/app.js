(() => {
  "use strict";

  const $ = (id) => document.getElementById(id);

  const state = {
    mode: "bundle",
    root: "",
    files: [],
    selected: new Set(),
    git: { isGit: false, branch: "", baseRefs: [] },
    lastPack: null,
    activeChunkIndex: 0,
    browseTarget: "source",
    browseState: { currentPath: "", parentPath: "", homeDir: "", roots: [] },
    pendingOverwritePayload: null,
  };

  function initTheme() {
    const saved = localStorage.getItem("packdesk-theme");
    applyTheme(saved === "carbon" ? "carbon" : "aluminum");
  }

  function applyTheme(theme) {
    const isCarbon = theme === "carbon";
    if (isCarbon) {
      document.documentElement.setAttribute("data-theme", "carbon");
    } else {
      document.documentElement.removeAttribute("data-theme");
    }
    $("theme-toggle").setAttribute("aria-pressed", String(isCarbon));
    $("theme-label").textContent = isCarbon ? "Aluminum light" : "Carbon dark";
    localStorage.setItem("packdesk-theme", theme);
  }

  function formatBytes(n) {
    if (!n || n <= 0) return "0 B";
    if (n < 1024) return `${n} B`;
    if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
    return `${(n / (1024 * 1024)).toFixed(2)} MiB`;
  }

  function setStatus(id, message, isError = false) {
    const el = $(id);
    if (!message) {
      el.hidden = true;
      el.textContent = "";
      el.classList.remove("error");
      return;
    }
    el.hidden = false;
    el.textContent = message;
    el.classList.toggle("error", isError);
  }

  async function apiGet(url) {
    const res = await fetch(url, {
      headers: { "X-PackDesk-Request": "1" },
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new Error(data.error || `Request failed (${res.status})`);
    }
    return data;
  }

  async function apiPost(url, payload) {
    const res = await fetch(url, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "X-PackDesk-Request": "1",
      },
      body: JSON.stringify(payload),
    });
    const data = await res.json().catch(() => ({}));
    return { ok: res.ok, status: res.status, data };
  }

  function updateTelemetry() {
    let bytes = 0;
    let tokens = 0;
    for (const f of state.files) {
      if (state.selected.has(f.path)) {
        bytes += f.sizeBytes;
        tokens += f.tokensEst;
      }
    }
    $("stat-scanned").textContent = String(state.files.length);
    $("stat-selected").textContent = String(state.selected.size);
    $("stat-bytes").textContent = formatBytes(bytes);
    $("stat-tokens").textContent = `~${tokens.toLocaleString()}`;
    if (state.lastPack) {
      $("stat-hits").textContent = state.lastPack.redacted ? String((state.lastPack.hits || []).length) : "off";
    } else {
      $("stat-hits").textContent = "—";
    }
  }

  function filteredFiles() {
    const q = $("file-filter").value.trim().toLowerCase();
    if (!q) return state.files;
    return state.files.filter((f) => f.path.toLowerCase().includes(q));
  }

  function renderFileList() {
    const list = $("file-list");
    list.textContent = "";
    const items = filteredFiles();
    if (state.files.length === 0) {
      const p = document.createElement("p");
      p.className = "empty-state";
      p.textContent = state.root ? "No readable text files matched the current filters." : "Choose a local folder and press Scan to list readable text files.";
      list.appendChild(p);
      updateTelemetry();
      return;
    }
    if (items.length === 0) {
      const p = document.createElement("p");
      p.className = "empty-state";
      p.textContent = "No files match the current filter.";
      list.appendChild(p);
      updateTelemetry();
      return;
    }

    const frag = document.createDocumentFragment();
    for (const f of items) {
      const row = document.createElement("label");
      row.className = "file-row";

      const cb = document.createElement("input");
      cb.type = "checkbox";
      cb.checked = state.selected.has(f.path);
      cb.addEventListener("change", () => {
        if (cb.checked) state.selected.add(f.path);
        else state.selected.delete(f.path);
        updateTelemetry();
      });

      const name = document.createElement("span");
      name.className = "file-path";
      name.textContent = f.path;
      name.title = f.path;

      const meta = document.createElement("span");
      meta.className = "file-meta";
      meta.textContent = `${formatBytes(f.sizeBytes)} · ~${f.tokensEst}`;

      row.append(cb, name, meta);
      frag.appendChild(row);
    }
    list.appendChild(frag);
    updateTelemetry();
  }

  function renderGitState() {
    const badge = $("git-badge");
    const refSelect = $("diff-base-ref");
    refSelect.textContent = "";
    if (!state.root) {
      badge.hidden = true;
      return;
    }
    badge.hidden = false;
    if (!state.git || !state.git.isGit) {
      badge.textContent = "not a git repo";
      const opt = document.createElement("option");
      opt.value = "";
      opt.textContent = "(unavailable)";
      refSelect.appendChild(opt);
      return;
    }
    badge.textContent = state.git.branch ? `git: ${state.git.branch}` : "git repo";
    for (const ref of state.git.baseRefs || []) {
      const opt = document.createElement("option");
      opt.value = ref;
      opt.textContent = ref;
      refSelect.appendChild(opt);
    }
  }

  function switchMode(mode) {
    state.mode = mode;
    const labels = {
      bundle: "Context Bundle",
      diff: "Diff Review",
      chunk: "Chunk Export",
    };
    document.querySelectorAll('[role="tab"]').forEach((tab) => {
      const active = tab.dataset.mode === mode;
      tab.setAttribute("aria-selected", String(active));
      tab.tabIndex = active ? 0 : -1;
    });
    $("output-heading").textContent = labels[mode];
    $("panel-output").setAttribute("aria-labelledby", `tab-${mode}`);
    $("opts-bundle").hidden = mode !== "bundle";
    $("opts-diff").hidden = mode !== "diff";
    $("opts-chunk").hidden = mode !== "chunk";
    $("export-filename-group").hidden = mode === "chunk";
    if (mode === "diff" && $("export-filename").value === "packdesk-bundle.md") {
      $("export-filename").value = "packdesk-diff.md";
    } else if (mode === "bundle" && $("export-filename").value === "packdesk-diff.md") {
      $("export-filename").value = "packdesk-bundle.md";
    }
    renderChunkBar();
  }

  async function scanDirectory() {
    const root = $("root-input").value.trim();
    if (!root) {
      setStatus("scan-status", "Enter or browse to a local directory path.", true);
      return;
    }
    $("scan-btn").disabled = true;
    setStatus("scan-status", "Scanning directory (read-only)...");
    try {
      const { ok, data } = await apiPost("/api/scan", {
        root,
        respectGitignore: $("opt-gitignore").checked,
        skipDefaultDirs: $("opt-default-dirs").checked,
        skipLockfiles: $("opt-lockfiles").checked,
        skipHidden: $("opt-hidden").checked,
        maxFileBytes: Number($("opt-max-size").value),
      });
      if (!ok) {
        throw new Error(data.error || "Scan failed");
      }
      state.root = data.scan.root;
      $("root-input").value = state.root;
      if (!$("export-dir").value.trim()) {
        $("export-dir").value = state.root;
      }
      state.files = data.scan.files || [];
      state.selected = new Set(state.files.map((f) => f.path));
      state.git = data.git || { isGit: false, baseRefs: [] };
      state.lastPack = null;

      const s = data.scan.stats;
      const skips = [];
      if (s.skippedIgnored) skips.push(`${s.skippedIgnored} gitignored`);
      if (s.skippedDefaultDir) skips.push(`${s.skippedDefaultDir} default dirs`);
      if (s.skippedLockfile) skips.push(`${s.skippedLockfile} lockfiles`);
      if (s.skippedBinary) skips.push(`${s.skippedBinary} binary`);
      if (s.skippedOversize) skips.push(`${s.skippedOversize} oversize`);
      if (s.skippedHidden) skips.push(`${s.skippedHidden} hidden`);
      if (s.truncated) skips.push("truncated at limit");
      $("skip-summary").textContent = skips.length ? `Skipped: ${skips.join(", ")}` : "No files skipped";

      renderGitState();
      renderFileList();
      setStatus("scan-status", `Scanned ${s.totalFiles} files (${formatBytes(s.totalBytes)}, ~${s.totalTokensEst.toLocaleString()} tokens est.).`);
    } catch (err) {
      setStatus("scan-status", err.message, true);
    } finally {
      $("scan-btn").disabled = false;
    }
  }

  function buildPackPayload(includePreview) {
    return {
      mode: state.mode,
      root: state.root || $("root-input").value.trim(),
      files: Array.from(state.selected),
      redact: $("opt-redact").checked,
      includeTree: $("opt-tree").checked,
      includePreview,
      maxFileBytes: Number($("opt-max-size").value),
      diffScope: $("diff-scope").value,
      baseRef: $("diff-base-ref").value,
      includeContext: $("diff-context").checked,
      chunkMaxTokens: Number($("chunk-budget").value),
      chunkPrefix: $("chunk-prefix").value.trim(),
    };
  }

  async function generatePreview() {
    setStatus("export-status", "");
    const payload = buildPackPayload(true);
    if (!payload.root) {
      setStatus("export-status", "Scan a project directory first.", true);
      return;
    }
    try {
      const { ok, data } = await apiPost("/api/pack", payload);
      if (!ok) {
        throw new Error(data.error || "Failed to generate output");
      }
      state.lastPack = data;
      state.activeChunkIndex = 0;
      renderPackOutput();
      updateTelemetry();
    } catch (err) {
      setStatus("export-status", err.message, true);
    }
  }

  function renderChunkBar() {
    const bar = $("chunk-bar");
    bar.textContent = "";
    const chunks = state.lastPack && state.lastPack.mode === "chunk" ? (state.lastPack.chunks || []) : [];
    if (state.mode !== "chunk" || chunks.length === 0) {
      bar.hidden = true;
      return;
    }
    bar.hidden = false;
    chunks.forEach((ch, idx) => {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "chunk-btn";
      btn.setAttribute("aria-pressed", String(idx === state.activeChunkIndex));
      btn.textContent = `${ch.filename} (${formatBytes(ch.bytes)}, ~${ch.tokensEst})`;
      btn.addEventListener("click", () => {
        state.activeChunkIndex = idx;
        renderChunkBar();
        $("preview-output").textContent = ch.content;
      });
      bar.appendChild(btn);
    });
  }

  function renderPackOutput() {
    const out = state.lastPack;
    if (!out) return;

    $("output-meta").textContent = `${formatBytes(out.totalBytes)} · ~${out.tokensEst.toLocaleString()} tokens est.`;

    const warnBox = $("warnings-box");
    if (out.warnings && out.warnings.length > 0) {
      warnBox.hidden = false;
      warnBox.textContent = out.warnings.join(" | ");
    } else {
      warnBox.hidden = true;
      warnBox.textContent = "";
    }

    renderChunkBar();
    if (out.mode === "chunk" && out.chunks && out.chunks.length > 0) {
      const active = out.chunks[state.activeChunkIndex] || out.chunks[0];
      $("preview-output").textContent = active.content;
    } else {
      $("preview-output").textContent = out.content || "(empty output)";
    }

    const rPanel = $("redaction-panel");
    const rList = $("redaction-list");
    rList.textContent = "";
    const hits = out.hits || [];
    if (out.redacted && hits.length > 0) {
      rPanel.hidden = false;
      $("redaction-summary").textContent = `${hits.length} secret match(es) redacted in output (inspect before exporting)`;
      const compMap = new Map();
      for (const c of out.lineComparisons || []) {
        compMap.set(`${c.file}:${c.line}`, c);
      }
      const frag = document.createDocumentFragment();
      for (const h of hits) {
        const card = document.createElement("div");
        card.className = "hit-item";
        const head = document.createElement("div");
        head.className = "hit-head";
        head.textContent = `${h.file}:${h.line} — ${h.rule} → ${h.placeholder}`;
        card.appendChild(head);

        const comp = compMap.get(`${h.file}:${h.line}`);
        if (comp) {
          const before = document.createElement("div");
          before.className = "hit-line";
          before.textContent = `- ${comp.original}`;
          const after = document.createElement("div");
          after.className = "hit-line after";
          after.textContent = `+ ${comp.redacted}`;
          card.append(before, after);
        } else {
          const prev = document.createElement("div");
          prev.className = "hit-line after";
          prev.textContent = h.preview;
          card.appendChild(prev);
        }
        frag.appendChild(card);
      }
      rList.appendChild(frag);
    } else {
      rPanel.hidden = true;
    }
  }

  async function copyOutput() {
    if (!state.lastPack) {
      setStatus("export-status", "Generate a preview before copying.", true);
      return;
    }
    const text =
      state.lastPack.mode === "chunk" && state.lastPack.chunks && state.lastPack.chunks[state.activeChunkIndex]
        ? state.lastPack.chunks[state.activeChunkIndex].content
        : state.lastPack.content;

    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(text);
      } else {
        const ta = document.createElement("textarea");
        ta.value = text;
        ta.style.position = "fixed";
        ta.style.left = "-9999px";
        document.body.appendChild(ta);
        ta.select();
        const ok = document.execCommand("copy");
        ta.remove();
        if (!ok) {
          throw new Error("Clipboard write blocked by browser");
        }
      }
      setStatus("export-status", `Copied ${formatBytes(text.length)} to clipboard.`);
    } catch (err) {
      setStatus("export-status", `Copy failed: ${err.message}. Select the preview text and copy manually.`, true);
    }
  }

  async function runExport(overwrite) {
    const outputDir = $("export-dir").value.trim();
    if (!outputDir) {
      setStatus("export-status", "Choose an export folder first.", true);
      return;
    }
    const payload = {
      ...buildPackPayload(false),
      outputDir,
      filename: $("export-filename").value.trim(),
      overwrite: Boolean(overwrite),
    };
    if (!payload.root) {
      setStatus("export-status", "Scan a project directory first.", true);
      return;
    }
    $("export-btn").disabled = true;
    try {
      const { ok, status, data } = await apiPost("/api/export", payload);
      if (status === 409 && data.needsOverwrite) {
        state.pendingOverwritePayload = payload;
        const ul = $("overwrite-list");
        ul.textContent = "";
        for (const name of data.existing || []) {
          const li = document.createElement("li");
          li.textContent = name;
          ul.appendChild(li);
        }
        $("overwrite-modal").showModal();
        return;
      }
      if (!ok) {
        throw new Error(data.error || "Export failed");
      }
      const written = data.export.written || [];
      setStatus("export-status", `Wrote ${written.length} file(s) (${formatBytes(data.export.bytes)}) to ${data.export.outputDir}.`);
    } catch (err) {
      setStatus("export-status", err.message, true);
    } finally {
      $("export-btn").disabled = false;
    }
  }

  async function openBrowseModal(target) {
    state.browseTarget = target;
    $("browse-title").textContent = target === "export" ? "Select export folder" : "Select project folder";
    const startPath = target === "export" ? $("export-dir").value.trim() : $("root-input").value.trim();
    $("browse-modal").showModal();
    await loadBrowse(startPath);
  }

  async function loadBrowse(path) {
    const showHidden = $("browse-hidden").checked;
    const params = new URLSearchParams();
    if (path) params.set("path", path);
    if (showHidden) params.set("showHidden", "true");
    try {
      const data = await apiGet(`/api/browse?${params.toString()}`);
      state.browseState = data;
      $("browse-current-path").textContent = data.currentPath || "";
      $("browse-up").disabled = !data.parentPath;

      const rootsEl = $("browse-roots");
      rootsEl.textContent = "";
      for (const r of data.roots || []) {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "button compact";
        b.textContent = r;
        b.addEventListener("click", () => loadBrowse(r));
        rootsEl.appendChild(b);
      }

      const warn = $("browse-warning");
      if (data.warning) {
        warn.hidden = false;
        warn.textContent = data.warning;
      } else {
        warn.hidden = true;
      }

      const list = $("browse-list");
      list.textContent = "";
      if (!data.directories || data.directories.length === 0) {
        const empty = document.createElement("p");
        empty.className = "empty-state";
        empty.textContent = "No subdirectories here.";
        list.appendChild(empty);
      } else {
        for (const d of data.directories) {
          const btn = document.createElement("button");
          btn.type = "button";
          btn.className = "browse-item";
          const label = document.createElement("span");
          label.textContent = d.name;
          btn.appendChild(label);
          if (d.hasGit) {
            const tag = document.createElement("span");
            tag.className = "browse-tag";
            tag.textContent = "git";
            btn.appendChild(tag);
          }
          btn.addEventListener("click", () => loadBrowse(d.path));
          list.appendChild(btn);
        }
      }
    } catch (err) {
      $("browse-warning").hidden = false;
      $("browse-warning").textContent = err.message;
    }
  }

  function bindEvents() {
    $("theme-toggle").addEventListener("click", () => {
      const next = document.documentElement.getAttribute("data-theme") === "carbon" ? "aluminum" : "carbon";
      applyTheme(next);
    });

    $("scan-form").addEventListener("submit", (e) => {
      e.preventDefault();
      scanDirectory();
    });

    $("file-filter").addEventListener("input", renderFileList);
    $("select-all-btn").addEventListener("click", () => {
      for (const f of filteredFiles()) state.selected.add(f.path);
      renderFileList();
    });
    $("clear-all-btn").addEventListener("click", () => {
      for (const f of filteredFiles()) state.selected.delete(f.path);
      renderFileList();
    });

    const tabs = Array.from(document.querySelectorAll('[role="tab"]'));
    tabs.forEach((tab, idx) => {
      tab.addEventListener("click", () => switchMode(tab.dataset.mode));
      tab.addEventListener("keydown", (e) => {
        if (e.key === "ArrowRight") {
          const next = tabs[(idx + 1) % tabs.length];
          next.focus();
          switchMode(next.dataset.mode);
        } else if (e.key === "ArrowLeft") {
          const prev = tabs[(idx - 1 + tabs.length) % tabs.length];
          prev.focus();
          switchMode(prev.dataset.mode);
        }
      });
    });

    $("opt-redact").addEventListener("change", () => {
      $("redact-led").classList.toggle("signal", $("opt-redact").checked);
      $("redact-led").classList.toggle("off", !$("opt-redact").checked);
    });

    $("diff-scope").addEventListener("change", () => {
      $("diff-ref-wrap").hidden = $("diff-scope").value !== "base";
    });

    $("generate-btn").addEventListener("click", generatePreview);
    $("generate-diff-btn").addEventListener("click", generatePreview);
    $("generate-chunk-btn").addEventListener("click", generatePreview);
    $("copy-btn").addEventListener("click", copyOutput);
    $("export-btn").addEventListener("click", () => runExport(false));

    $("browse-source-btn").addEventListener("click", () => openBrowseModal("source"));
    $("browse-export-btn").addEventListener("click", () => openBrowseModal("export"));
    $("browse-close").addEventListener("click", () => $("browse-modal").close());
    $("browse-cancel").addEventListener("click", () => $("browse-modal").close());
    $("browse-up").addEventListener("click", () => {
      if (state.browseState.parentPath) loadBrowse(state.browseState.parentPath);
    });
    $("browse-home").addEventListener("click", () => {
      if (state.browseState.homeDir) loadBrowse(state.browseState.homeDir);
    });
    $("browse-hidden").addEventListener("change", () => loadBrowse(state.browseState.currentPath));
    $("browse-select").addEventListener("click", () => {
      const chosen = state.browseState.currentPath;
      if (chosen) {
        if (state.browseTarget === "export") {
          $("export-dir").value = chosen;
        } else {
          $("root-input").value = chosen;
          $("browse-modal").close();
          scanDirectory();
          return;
        }
      }
      $("browse-modal").close();
    });

    $("overwrite-cancel").addEventListener("click", () => {
      state.pendingOverwritePayload = null;
      $("overwrite-modal").close();
    });
    $("overwrite-confirm").addEventListener("click", async () => {
      const pending = state.pendingOverwritePayload;
      state.pendingOverwritePayload = null;
      $("overwrite-modal").close();
      if (pending) {
        await runExport(true);
      }
    });
  }

  async function boot() {
    initTheme();
    bindEvents();
    try {
      const meta = await apiGet("/api/meta");
      if (meta.url) {
        $("listener").textContent = meta.url.replace(/^https?:\/\//, "");
      }
      if (meta.defaultDir) {
        $("root-input").value = meta.defaultDir;
        $("export-dir").value = meta.defaultDir;
      }
    } catch (err) {
      setStatus("scan-status", `Could not reach PackDesk server: ${err.message}`, true);
    }
  }

  boot();
})();
