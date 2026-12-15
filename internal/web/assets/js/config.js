// homelabRPC dashboard - general config load and save, priority picker, reset
  // config is loaded once on page open because the name fields live in the
  // source sections (open by default), secrets are never sent by the server
  // so their inputs stay empty
  const generalMsg = $("general-msg");
  let generalLoaded = false;
  async function loadConfig() {
    if (generalLoaded) return;
    let c;
    try {
      const r = await fetch("/api/config", {cache: "no-store"});
      c = await r.json();
    } catch (e) {
      return; // retry when a section is opened
    }
    generalLoaded = true;
    defaults = c.defaults || {};
    $("cfg-redirect-uri").value = c.discordRedirectUri || "";
    $("cfg-scopes").value = c.discordScopes || "";
    $("cfg-activity-name").value = c.activityName || "";
    $("cfg-jf-watch-name").value = c.jellyfinWatchingName || "";
    $("cfg-jf-listen-name").value = c.jellyfinListeningName || "";
    $("cfg-plex-watch-name").value = c.plexWatchingName || "";
    $("cfg-plex-listen-name").value = c.plexListeningName || "";
    $("cfg-jellyfin-url").value = c.jellyfinUrl || "";
    $("cfg-jellyfin-username").value = c.jellyfinUsername || "";
    $("cfg-plex-url").value = c.plexUrl || "";
    $("cfg-plex-username").value = c.plexUsername || "";
    $("cfg-poll-interval").value = c.pollIntervalSeconds || "";
    $("cfg-art-relay").value = c.artRelay || defaults.artRelay || "off";
    prioRender(c.playbackPriority || defaults.playbackPriority || []);
    $("cfg-jf-show-progress").checked = !!c.showProgress;
    $("cfg-jf-show-paused").checked = !!c.showPaused;
    // empty means "default lines", so the inputs show the default template
    // text instead of sitting blank
    $("cfg-jf-watch-details").value = c.watchDetailsFormat || defaults.watchDetailsFormat || "";
    $("cfg-jf-watch-state").value = c.watchStateFormat || defaults.watchStateFormat || "";
    $("cfg-jf-listen-details").value = c.listenDetailsFormat || defaults.listenDetailsFormat || "";
    $("cfg-jf-listen-state").value = c.listenStateFormat || defaults.listenStateFormat || "";
    $("cfg-jf-listen-art").value = c.listenArt || "album";
    updateArtHint();
    $("cfg-jf-hover").value = c.listenHover || "off";
    $("cfg-jf-badge").value = c.badgeMode || "pause";
    presenceStatusApplied = c.presenceStatus || defaults.presenceStatus || "online";
    $("cfg-presence-status").value = presenceStatusApplied;
    $("cfg-jellyfin-api-key").placeholder = c.jellyfinApiKeySet ? "•••••••• (already set)" : "not set";
  }
  // playback priority: a drag-to-reorder list. the four categories are fixed,
  // only their order is the user's choice. saving hot-applies via /api/settings
  const prioCategories = [
    {key: "jellyfin_watch", label: "jellyfin watching"},
    {key: "jellyfin_listen", label: "jellyfin listening"},
    {key: "plex_watch", label: "plex watching"},
    {key: "plex_listen", label: "plex listening"},
  ];
  const prioList = $("prio-list");
  function prioRender(order) {
    prioList.textContent = "";
    const known = {};
    for (const key of order || []) known[key] = true;
    // stored order first, then any category missing from it
    const cats = [];
    for (const key of order || []) {
      const def = prioCategories.find((c) => c.key === key);
      if (def) cats.push(def);
    }
    for (const def of prioCategories) {
      if (!known[def.key]) cats.push(def);
    }
    for (const def of cats) {
      const row = document.createElement("div");
      row.className = "prio-item";
      row.draggable = true;
      row.dataset.cat = def.key;
      const grip = document.createElement("span");
      grip.className = "grip";
      grip.textContent = "::";
      const label = document.createElement("span");
      label.textContent = def.label;
      row.append(grip, label);
      prioList.append(row);
    }
  }
  let prioDrag = null;
  prioList.addEventListener("dragstart", (e) => {
    prioDrag = e.target.closest(".prio-item");
    if (prioDrag) prioDrag.classList.add("dragging");
    if (e.dataTransfer) e.dataTransfer.effectAllowed = "move";
  });
  prioList.addEventListener("dragend", () => {
    if (prioDrag) prioDrag.classList.remove("dragging");
    prioDrag = null;
  });
  prioList.addEventListener("dragover", (e) => {
    e.preventDefault();
    const over = e.target.closest(".prio-item");
    if (!prioDrag || !over || over === prioDrag) return;
    const rect = over.getBoundingClientRect();
    const after = e.clientY > rect.top + rect.height / 2;
    prioList.insertBefore(prioDrag, after ? over.nextSibling : over);
  });
  bindSettingsSave("prio-save", "prio-msg", () => ({
    playbackPriority: [...prioList.children].map((el) => el.dataset.cat),
  }));

  loadConfig();
  $("general-details").addEventListener("toggle", () => {
    if ($("general-details").open) loadConfig();
  });

  // reset buttons: restore the server-provided default into the input
  let defaults = {};
  document.querySelectorAll(".reset-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      const id = btn.dataset.reset;
      const input = $(id);
      if (!input || !defaults) return;
      switch (id) {
        case "cfg-activity-name": input.value = defaults.activityName || ""; break;
        case "cfg-jf-watch-name": input.value = defaults.jellyfinWatchingName || ""; break;
        case "cfg-jf-listen-name": input.value = defaults.jellyfinListeningName || ""; break;
        case "cfg-plex-watch-name": input.value = defaults.plexWatchingName || ""; break;
        case "cfg-plex-listen-name": input.value = defaults.plexListeningName || ""; break;
        case "cfg-poll-interval": input.value = defaults.pollIntervalSeconds || ""; break;
        case "cfg-redirect-uri": input.value = defaults.discordRedirectUri || ""; break;
        case "cfg-scopes": input.value = defaults.discordScopes || ""; break;
        case "cfg-jf-watch-details": input.value = defaults.watchDetailsFormat || ""; break;
        case "cfg-jf-watch-state": input.value = defaults.watchStateFormat || ""; break;
        case "cfg-jf-listen-details": input.value = defaults.listenDetailsFormat || ""; break;
        case "cfg-jf-listen-state": input.value = defaults.listenStateFormat || ""; break;
      }
      input.focus();
    });
  });

  $("general-save").addEventListener("click", async () => {
    const body = {
      discordRedirectUri: $("cfg-redirect-uri").value.trim(),
      discordScopes: $("cfg-scopes").value.trim(),
      activityName: $("cfg-activity-name").value.trim(),
      artRelay: $("cfg-art-relay").value,
    };
    const pi = $("cfg-poll-interval").value.trim();
    if (pi !== "") body.pollIntervalSeconds = parseInt(pi, 10);
    try {
      const r = await fetch("/api/config", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify(body),
      });
      if (!r.ok) {
        showMsg(generalMsg, await r.text(), false);
        return;
      }
    } catch (e) {
      showMsg(generalMsg, "could not save, server unreachable", false);
      return;
    }
    waitRestart(generalMsg);
  });
