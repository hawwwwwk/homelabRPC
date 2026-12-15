// homelabRPC dashboard - inline messages, per-section settings saves, restart waiting
  const showMsg = (el, txt, ok) => {
    el.textContent = txt;
    el.className = ok ? "saved-message" : "error-message";
    el.style.display = "";
    if (el._timer) clearTimeout(el._timer);
    if (ok) el._timer = setTimeout(() => { el.style.display = "none"; }, 2000);
  };

  let queuedSettingsSave = Promise.resolve();
  function bindSettingsSave(buttonId, messageId, readFields) {
    const message = $(messageId);
    $(buttonId).addEventListener("click", () => {
      const body = JSON.stringify(readFields());
      queuedSettingsSave = queuedSettingsSave.then(async () => {
        try {
          const r = await fetch("/api/settings", {
            method: "POST",
            headers: {"Content-Type": "application/json"},
            body,
          });
          if (!r.ok) {
            showMsg(message, await r.text(), false);
            return;
          }
          const status = await r.json();
          settingsRevision++;
          renderStatus(status);
          showMsg(message, "saved!", true);
        } catch (e) {
          showMsg(message, "could not save, server unreachable", false);
        }
      });
    });
  }

  // template inputs show the default text. saving it unchanged means "use
  // the source default", so an empty template is stored instead
  const fmtVal = (id, def) => {
    const v = $(id).value.trim();
    return v === (def || "") ? "" : v;
  };
  bindSettingsSave("art-save", "art-msg", () => ({
    artPreference: $("art-pref").value,
    jellyfinWatchingName: $("cfg-jf-watch-name").value.trim(),
    watchDetailsFormat: fmtVal("cfg-jf-watch-details", defaults.watchDetailsFormat),
    watchStateFormat: fmtVal("cfg-jf-watch-state", defaults.watchStateFormat),
  }));
  bindSettingsSave("jf-listen-save", "jf-listen-msg", () => ({
    jellyfinListeningName: $("cfg-jf-listen-name").value.trim(),
    listenDetailsFormat: fmtVal("cfg-jf-listen-details", defaults.listenDetailsFormat),
    listenStateFormat: fmtVal("cfg-jf-listen-state", defaults.listenStateFormat),
    listenArt: $("cfg-jf-listen-art").value,
    listenHover: $("cfg-jf-hover").value,
  }));
  // the artist photo caveat only applies when artist mode is selected
  const updateArtHint = () => {
    $("cfg-jf-listen-art-hint").style.display = $("cfg-jf-listen-art").value === "artist" ? "" : "none";
  };
  $("cfg-jf-listen-art").addEventListener("change", updateArtHint);
  updateArtHint();
  bindSettingsSave("plex-watch-save", "plex-watch-msg", () => ({
    plexWatchingName: $("cfg-plex-watch-name").value.trim(),
  }));
  bindSettingsSave("plex-listen-save", "plex-listen-msg", () => ({
    plexListeningName: $("cfg-plex-listen-name").value.trim(),
  }));
  bindSettingsSave("jf-presence-save", "jf-presence-msg", () => ({
    showProgress: $("cfg-jf-show-progress").checked,
    showPaused: $("cfg-jf-show-paused").checked,
    badgeMode: $("cfg-jf-badge").value,
  }));
  // the status picker sits under the live preview and applies on change:
  // one control, no save button. on failure it snaps back to the value the
  // server actually has so the ui never lies about what's published
  let presenceStatusApplied = "online";
  $("cfg-presence-status").addEventListener("change", () => {
    const msg = $("presence-status-msg");
    const sel = $("cfg-presence-status");
    queuedSettingsSave = queuedSettingsSave.then(async () => {
      try {
        const r = await fetch("/api/settings", {
          method: "POST",
          headers: {"Content-Type": "application/json"},
          body: JSON.stringify({presenceStatus: sel.value}),
        });
        if (!r.ok) {
          showMsg(msg, await r.text(), false);
          sel.value = presenceStatusApplied;
          return;
        }
        const status = await r.json();
        settingsRevision++;
        renderStatus(status);
        presenceStatusApplied = sel.value;
        showMsg(msg, "saved!", true);
      } catch (e) {
        showMsg(msg, "could not save, server unreachable", false);
        sel.value = presenceStatusApplied;
      }
    });
  });

  // saving general-level config restarts the server. poll until it's back
  async function waitRestart(msgEl) {
    showMsg(msgEl, "saved, restarting server...", true);
    for (let i = 0; i < 60; i++) {
      await new Promise((res) => setTimeout(res, 1000));
      try {
        await fetch("/api/status", {cache: "no-store"});
        location.reload();
        return;
      } catch (e) { /* still restarting */ }
    }
    showMsg(msgEl, "server still restarting, reload manually", false);
  }

  // jellyfin connection fields live in the jellyfin section now, but still
  // save through /api/config (env-level values, restart required)
  $("jf-conn-save").addEventListener("click", async () => {
    const body = {
      jellyfinUrl: $("cfg-jellyfin-url").value.trim(),
      jellyfinApiKey: $("cfg-jellyfin-api-key").value,
      jellyfinUsername: $("cfg-jellyfin-username").value.trim(),
    };
    try {
      const r = await fetch("/api/config", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify(body),
      });
      if (!r.ok) {
        showMsg($("jf-conn-msg"), await r.text(), false);
        return;
      }
    } catch (e) {
      showMsg($("jf-conn-msg"), "could not save, server unreachable", false);
      return;
    }
    waitRestart($("jf-conn-msg"));
  });

  // same deal for plex: the url/username overrides save through /api/config.
  // the token is only ever set by the sign-in flow above
  $("plex-conn-save").addEventListener("click", async () => {
    const body = {
      plexUrl: $("cfg-plex-url").value.trim(),
      plexUsername: $("cfg-plex-username").value.trim(),
    };
    try {
      const r = await fetch("/api/config", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify(body),
      });
      if (!r.ok) {
        showMsg($("plex-conn-msg"), await r.text(), false);
        return;
      }
    } catch (e) {
      showMsg($("plex-conn-msg"), "could not save, server unreachable", false);
      return;
    }
    waitRestart($("plex-conn-msg"));
  });
