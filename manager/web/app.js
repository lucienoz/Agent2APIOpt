(() => {
  const $ = (id) => document.getElementById(id);

  let status = null;
  let pollTimer = null;
  let formDirty = false;
  let logsVisible = false;
  let busy = false;

  async function api(path, options = {}) {
    const opts = { ...options, headers: { ...(options.headers || {}) } };
    if (opts.body !== undefined && typeof opts.body !== "string") {
      opts.body = JSON.stringify(opts.body);
      opts.headers["Content-Type"] = "application/json";
    }
    const resp = await fetch(path, opts);
    let data = null;
    const text = await resp.text();
    try { data = text ? JSON.parse(text) : null; } catch (_) { data = { error: text }; }
    if (!resp.ok) {
      throw new Error((data && data.error) || `HTTP ${resp.status}`);
    }
    return data;
  }

  function showAlert(message, kind = "error") {
    const el = $("alert");
    if (!message) {
      el.classList.add("hidden");
      return;
    }
    el.textContent = message;
    el.className = "alert" + (kind === "ok" ? " ok" : "");
  }

  function fmtTime(value) {
    if (!value) return "—";
    const d = new Date(value);
    if (Number.isNaN(d.getTime())) return value;
    return d.toLocaleString("zh-CN", { hour12: false });
  }

  function populateConfig(cfg) {
    for (const radio of document.querySelectorAll('input[name="channel"]')) {
      radio.checked = radio.value === cfg.channel;
    }
    $("intervalInput").value = cfg.check_interval_hours;
    $("proxyInput").value = cfg.proxy || "";
    $("keepInput").value = cfg.keep_versions;
    $("autoInstallInput").checked = !!cfg.auto_install_on_empty;
  }

  function render() {
    const s = status;
    if (!s) return;

    const gwPrefix = "/app/agent2apiopt";
    if (location.pathname === gwPrefix || location.pathname.startsWith(`${gwPrefix}/`)) {
      $("openBackend").href = `${gwPrefix}/`;
    } else {
      $("openBackend").href = `${location.protocol}//${location.hostname}:${s.backend_port}/`;
    }
    $("currentVersion").textContent = s.current_version || "未安装";
    if (s.current_version) {
      $("currentHint").textContent = s.backend_running
        ? `内核 ${s.backend_version || s.current_version} 运行中，PID ${s.backend_pid || "—"}`
        : (s.backend_error || "内核当前未运行");
    } else {
      $("currentHint").textContent = "尚未安装 Agent2API 内核";
    }

    $("latestVersion").textContent = s.latest_version || "—";
    if (s.last_check_error) {
      $("latestHint").textContent = `检查失败：${s.last_check_error}`;
    } else if (s.last_check_at) {
      $("latestHint").textContent = `上次检查：${fmtTime(s.last_check_at)}`;
    } else {
      $("latestHint").textContent = "尚未检查更新";
    }

    $("backendState").textContent = s.backend_running ? "运行中" : "未运行";
    $("backendHint").textContent = s.backend_running
      ? `监听 ${s.backend_port} 端口`
      : (s.backend_error || "等待内核启动");

    $("shellVersion").textContent = s.shell_version || "—";
    $("archHint").textContent = `架构 ${s.arch} · 管理端口 ${s.manager_port}`;

    const channelBadge = $("channelBadge");
    channelBadge.textContent = s.channel === "beta" ? "Beta 通道" : "稳定版通道";
    channelBadge.className = "badge" + (s.channel === "beta" ? " beta" : "");

    if (!formDirty) populateConfig(s.config);

    const updateAvailable = !!s.update_available;
    const noKernel = !s.current_version;

    $("updateProgress").classList.toggle("hidden", !s.updating);
    $("updateIdle").classList.toggle("hidden", s.updating);
    if (s.updating) {
      $("progressStage").textContent = s.update_stage || "更新中";
      $("progressText").textContent = s.update_progress || "请稍候…";
    }

    let message = "尚未检查更新。";
    if (noKernel && s.latest_version) {
      message = `尚未安装内核，可安装当前通道最新版本 ${s.latest_version}。`;
    } else if (noKernel) {
      message = "尚未安装内核，点击下方按钮获取当前通道最新版本。";
    } else if (updateAvailable && s.latest_version) {
      message = `发现新版本 ${s.latest_version}，当前内核为 ${s.current_version}。`;
    } else if (s.latest_version && s.current_version && s.latest_version !== s.current_version) {
      message = `当前内核 ${s.current_version} 高于 ${s.channel === "beta" ? "Beta" : "稳定"}通道最新版本 ${s.latest_version}，不会自动降级。`;
    } else if (s.latest_version) {
      message = "当前已是最新版本。";
    }
    $("updateMessage").textContent = message;

    const showUpdate = updateAvailable || noKernel;
    const btn = $("updateBtn");
    btn.classList.toggle("hidden", !showUpdate || s.updating || busy);
    btn.textContent = noKernel ? "安装最新内核" : "立即更新";
    btn.disabled = s.updating || busy;
    $("updateHint").textContent = showUpdate && !s.updating
      ? (noKernel ? "安装过程会自动下载、校验并启动内核。" : "仅点击后才会下载并更新。")
      : "";

    const showRelease = !!(s.latest_release && (updateAvailable || noKernel));
    $("releaseBox").classList.toggle("hidden", !showRelease);
    if (showRelease) {
      const r = s.latest_release;
      $("releaseMeta").textContent = `版本 ${r.version}${r.prerelease ? "（预发布）" : ""} · 发布 ${fmtTime(r.published_at)}`;
      $("releaseNotes").textContent = r.notes ? r.notes : "此版本没有提供更新说明。";
    }

    $("lastCheck").textContent = s.last_check_at
      ? `${fmtTime(s.last_check_at)}${s.last_check_error ? "（失败）" : ""}`
      : "—";

    const lu = s.last_update;
    if (!lu) {
      $("lastUpdate").textContent = "—";
      $("lastBackup").textContent = "—";
    } else {
      const from = lu.from_version || "无";
      let text = `${from} → ${lu.version || "?"}：${lu.status === "success" ? "成功" : "失败"}`;
      if (lu.rolled_back) text += "（已回滚旧内核）";
      if (lu.error) text += `，${lu.error}`;
      $("lastUpdate").textContent = `${text}（${fmtTime(lu.finished_at || lu.started_at)}）`;
      $("lastBackup").textContent = lu.backup_dir || "无（当时没有数据库文件）";
    }
    $("dataDir").textContent = s.data_dir;
  }

  async function refreshStatus() {
    try {
      status = await api("api/status");
      render();
      $("checkBtn").disabled = !!(status.updating || busy);
      $("saveConfigBtn").disabled = !!(status.updating || busy);
      return status;
    } catch (err) {
      showAlert(`无法读取管理状态：${err.message}`);
      return null;
    }
  }

  function schedulePoll() {
    clearTimeout(pollTimer);
    const delay = status && status.updating ? 1500 : 8000;
    pollTimer = setTimeout(async () => {
      await refreshStatus();
      schedulePoll();
    }, delay);
  }

  async function onCheck() {
    if (busy) return;
    busy = true;
    showAlert("");
    $("checkBtn").disabled = true;
    try {
      await api("api/check", { method: "POST" });
      showAlert("检查更新完成", "ok");
    } catch (err) {
      showAlert(`检查更新失败：${err.message}`);
    } finally {
      busy = false;
      await refreshStatus();
      schedulePoll();
    }
  }

  async function onUpdate() {
    if (busy) return;
    const noKernel = !status || !status.current_version;
    const target = status && status.latest_version ? status.latest_version : "";
    const prompt = noKernel
      ? `确认下载并安装${target ? " " + target : "最新"}内核？`
      : `确认更新内核到 ${target || "最新版本"}？更新期间 Agent2API 会短暂重启。`;
    if (!window.confirm(prompt)) return;
    busy = true;
    showAlert("");
    try {
      await api("api/update", { method: "POST", body: {} });
      showAlert("更新任务已启动，请等待完成。", "ok");
    } catch (err) {
      showAlert(`启动更新失败：${err.message}`);
    } finally {
      busy = false;
      await refreshStatus();
      schedulePoll();
    }
  }

  async function onSaveConfig() {
    if (busy) return;
    const cfg = {
      channel: (document.querySelector('input[name="channel"]:checked') || {}).value || "stable",
      check_interval_hours: Number($("intervalInput").value),
      initial_check_delay_seconds: status ? status.config.initial_check_delay_seconds : 120,
      proxy: $("proxyInput").value.trim(),
      keep_versions: Number($("keepInput").value),
      auto_install_on_empty: $("autoInstallInput").checked,
    };
    busy = true;
    showAlert("");
    try {
      status = await api("api/config", { method: "PUT", body: cfg });
      formDirty = false;
      showAlert("设置已保存", "ok");
    } catch (err) {
      showAlert(`保存设置失败：${err.message}`);
    } finally {
      busy = false;
      render();
      schedulePoll();
    }
  }

  async function onLogs() {
    logsVisible = !logsVisible;
    const box = $("logsBox");
    box.classList.toggle("hidden", !logsVisible);
    $("logsBtn").textContent = logsVisible ? "收起日志" : "查看日志";
    if (!logsVisible) return;
    box.textContent = "加载中…";
    try {
      const data = await api("api/logs?lines=200");
      box.textContent = (data.lines || []).join("\n") || "暂无日志";
      box.scrollTop = box.scrollHeight;
    } catch (err) {
      box.textContent = `读取日志失败：${err.message}`;
    }
  }

  $("checkBtn").addEventListener("click", onCheck);
  $("updateBtn").addEventListener("click", onUpdate);
  $("saveConfigBtn").addEventListener("click", onSaveConfig);
  $("logsBtn").addEventListener("click", onLogs);
  $("configForm").addEventListener("input", () => { formDirty = true; });
  $("configForm").addEventListener("change", () => { formDirty = true; });

  (async () => {
    await refreshStatus();
    schedulePoll();
  })();
})();
