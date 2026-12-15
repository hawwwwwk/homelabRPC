// homelabRPC dashboard - plex pin sign-in and discord device-flow sign-in
  // plex sign in: pin flow. the page asks the server for a code, shows it so
  // the user can approve it at plex.tv, then polls until the account is
  // authorized and a server is picked. all state lives on the server, so this
  // just mirrors it and can resume after a reload.
  const plexUI = {
    start: $("plex-signin-start"),
    signout: $("plex-signout"),
    msg: $("plex-signin-msg"),
    pending: $("plex-signin-pending"),
    code: $("plex-signin-code"),
    pendingMsg: $("plex-signin-pending-msg"),
    authorized: $("plex-signin-authorized"),
    user: $("plex-signin-user"),
    serverList: $("plex-server-list"),
    serverUri: $("plex-server-uri"),
    connect: $("plex-signin-connect"),
    connectThrob: $("plex-signin-connect-throb"),
    connectMsg: $("plex-signin-connect-msg"),
  };
  let plexServersById = {};
  let plexSignInLink = "";
  let plexPollTimer = null;
  let plexPollFails = 0;

  function plexStopPolling() {
    if (plexPollTimer) { clearTimeout(plexPollTimer); plexPollTimer = null; }
  }
  function plexSetLink(link) {
    // ignore empty: a poll response without a link must not wipe the one we
    // already have, or the open button stops working
    if (link) plexSignInLink = link;
  }
  function plexShowPending() {
    plexStopPolling();
    plexPollFails = 0;
    plexUI.pending.style.display = "";
    plexUI.authorized.style.display = "none";
    plexUI.start.disabled = true;
    plexUI.pendingMsg.textContent = "waiting for you to approve...";
  }
  function plexShowAuthorized(v) {
    plexStopPolling();
    plexUI.pending.style.display = "none";
    plexUI.authorized.style.display = "";
    plexUI.start.disabled = true;
    const u = v.user ? (v.user.name || v.user.email) : "";
    plexUI.user.textContent = u ? "signed in as " + u : "";
    plexUI.serverList.replaceChildren();
    plexServersById = {};
    (v.servers || []).forEach((svc, i) => {
      plexServersById[svc.id] = svc;
      const row = document.createElement("div");
      row.className = "server-row";
      const cb = document.createElement("input");
      cb.type = "checkbox";
      cb.id = "plex-srv-" + i;
      cb.value = svc.id;
      cb.checked = !!svc.selected;
      cb.addEventListener("change", plexUpdateServerUri);
      // empty label: 7.css paints the box and checkmark on it, the name sits
      // beside it. the for attribute is what makes the click actually toggle
      const label = document.createElement("label");
      label.htmlFor = cb.id;
      const name = document.createElement("span");
      name.textContent = svc.name + (svc.owned ? "" : " (shared)");
      row.append(cb, label, name);
      plexUI.serverList.append(row);
    });
    plexUI.connect.disabled = (v.servers || []).length === 0;
    plexUpdateServerUri();
  }
  function plexShowExpired() {
    plexStopPolling();
    plexUI.pending.style.display = "";
    plexUI.authorized.style.display = "none";
    plexUI.start.disabled = false;
    plexUI.pendingMsg.textContent = "that code expired, start a new sign in";
  }
  function plexUpdateServerUri() {
    const uris = [];
    for (const cb of plexUI.serverList.querySelectorAll("input:checked")) {
      const svc = plexServersById[cb.value];
      if (svc && svc.uri) uris.push(svc.uri);
    }
    plexUI.serverUri.textContent = uris.join(", ");
  }

  async function plexPollSignIn() {
    let v = null;
    let errMsg = "";
    try {
      const r = await fetch("/api/plex/signin/status", {cache: "no-store"});
      if (r.ok) {
        v = await r.json();
      } else {
        errMsg = (await r.text()).trim() || "could not check plex sign in";
      }
    } catch (e) { /* transient, keep polling */ }
    if (!v) {
      plexPollFails++;
      // after a few failed checks in a row, surface the error instead of
      // waiting silently forever. keep polling in case it recovers
      if (plexPollFails >= 3 && errMsg) {
        plexUI.pendingMsg.textContent = errMsg;
      }
      plexPollTimer = setTimeout(plexPollSignIn, 2000);
      return;
    }
    if (plexPollFails > 0) {
      plexPollFails = 0;
      plexUI.pendingMsg.textContent = "waiting for you to approve...";
    }
    if (v.state === "pending") {
      plexUI.code.textContent = v.code;
      plexSetLink(v.link);
      plexPollTimer = setTimeout(plexPollSignIn, 2000);
    } else if (v.state === "authorized") {
      plexShowAuthorized(v);
    } else if (v.state === "expired") {
      plexShowExpired();
    }
    // idle: nothing in flight, leave the current view alone
  }

  plexUI.start.addEventListener("click", async () => {
    plexUI.start.disabled = true;
    plexUI.msg.style.display = "none";
    // open the popup synchronously from the click so popup blockers accept it,
    // then send it to the auth url once the server hands back the code
    const win = window.open("", "_blank");
    try {
      const r = await fetch("/api/plex/signin", {method: "POST"});
      if (!r.ok) {
        if (win) win.close();
        showMsg(plexUI.msg, await r.text(), false);
        plexUI.start.disabled = false;
        return;
      }
      const v = await r.json();
      plexUI.code.textContent = v.code;
      plexSetLink(v.link);
      if (win && v.link) win.location.href = v.link;
      plexShowPending();
      plexPollTimer = setTimeout(plexPollSignIn, 1500);
    } catch (e) {
      if (win) win.close();
      showMsg(plexUI.msg, "could not start plex sign in", false);
      plexUI.start.disabled = false;
    }
  });

  plexUI.connect.addEventListener("click", async () => {
    const servers = [...plexUI.serverList.querySelectorAll("input:checked")].map(cb => cb.value);
    if (!servers.length) return;
    plexUI.connect.disabled = true;
    plexUI.connectThrob.style.display = "";
    try {
      const r = await fetch("/api/plex/signin/select", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({servers}),
      });
      if (!r.ok) {
        showMsg(plexUI.connectMsg, await r.text(), false);
        plexUI.connect.disabled = false;
        plexUI.connectThrob.style.display = "none";
        return;
      }
      waitRestart(plexUI.connectMsg);
    } catch (e) {
      showMsg(plexUI.connectMsg, "could not save, server unreachable", false);
      plexUI.connect.disabled = false;
      plexUI.connectThrob.style.display = "none";
    }
  });

  if (plexUI.signout) {
    plexUI.signout.addEventListener("click", async () => {
      try {
        const r = await fetch("/api/plex/signout", {method: "POST"});
        if (!r.ok) { showMsg(plexUI.msg, await r.text(), false); return; }
      } catch (e) {
        showMsg(plexUI.msg, "could not sign out", false);
        return;
      }
      waitRestart(plexUI.msg);
    });
  }

  // resume an in-flight sign in after a reload: the pending pin lives on the
  // server, so a fresh page can pick the flow back up instead of losing the code
  (async () => {
    try {
      const r = await fetch("/api/plex/signin/status", {cache: "no-store"});
      if (!r.ok) return;
      const v = await r.json();
      if (v.state === "pending") {
        plexUI.code.textContent = v.code;
        plexSetLink(v.link);
        plexShowPending();
        plexPollTimer = setTimeout(plexPollSignIn, 1500);
      } else if (v.state === "authorized") {
        plexShowAuthorized(v);
      }
    } catch (e) { /* no pending sign in */ }
  })();

  // discord device sign in (rfc 8628): the page asks the server for a user
  // code, shows it with a qr and an activation link, then polls until the
  // account is linked. the server polls discord itself and owns the session,
  // so this just mirrors it and can resume after a reload.
  const deviceUI = {
    start: $("device-start"),
    msg: $("device-msg"),
    pending: $("device-pending"),
    code: $("device-code"),
    qr: $("device-qr"),
    open: $("device-open"),
    cancel: $("device-cancel"),
    pendingMsg: $("device-pending-msg"),
    countdown: $("device-countdown"),
    fix: $("fix-connect-discord"),
  };
  let devicePollTimer = null;
  let deviceTickTimer = null;
  let devicePollFails = 0;
  let deviceExpiresAt = 0;
  let deviceQrFor = "";
  let deviceLink = "";

  function deviceStopPolling() {
    if (devicePollTimer) { clearTimeout(devicePollTimer); devicePollTimer = null; }
    if (deviceTickTimer) { clearInterval(deviceTickTimer); deviceTickTimer = null; }
  }
  function deviceTick() {
    // the countdown ticks locally from the server's expiry stamp so it stays
    // smooth between the 2s polls
    if (!deviceExpiresAt) { deviceUI.countdown.textContent = ""; return; }
    const left = deviceExpiresAt - Date.now();
    if (left <= 0) { deviceUI.countdown.textContent = ""; return; }
    const s = Math.ceil(left / 1000);
    deviceUI.countdown.textContent = "expires in " + Math.floor(s / 60) + ":" + String(s % 60).padStart(2, "0");
  }
  function deviceShowPending(v) {
    deviceStopPolling();
    devicePollFails = 0;
    deviceUI.pending.style.display = "";
    deviceUI.start.disabled = true;
    deviceUI.code.textContent = v.userCode || "";
    if (v.link) {
      deviceLink = v.link;
      // the user code picks the qr: a new session must refresh the image even
      // when the src string looks the same
      if (deviceQrFor !== v.userCode) {
        deviceQrFor = v.userCode;
        deviceUI.qr.src = "/auth/discord/device/qr?c=" + encodeURIComponent(v.userCode || "");
        deviceUI.qr.style.display = "";
      }
    }
    deviceExpiresAt = v.expiresAt || 0;
    deviceUI.pendingMsg.textContent = "waiting for you to approve...";
    deviceTick();
    deviceTickTimer = setInterval(deviceTick, 1000);
    devicePollTimer = setTimeout(devicePoll, 2000);
  }
  function deviceEnd(msg) {
    deviceStopPolling();
    deviceUI.pending.style.display = "none";
    deviceUI.start.disabled = false;
    showMsg(deviceUI.msg, msg, false);
  }

  async function devicePoll() {
    let v = null;
    let errMsg = "";
    try {
      const r = await fetch("/auth/discord/device/status", {cache: "no-store"});
      if (r.ok) {
        v = await r.json();
      } else {
        errMsg = (await r.text()).trim() || "could not check discord sign in";
      }
    } catch (e) { /* transient, keep polling */ }
    if (!v) {
      devicePollFails++;
      // after a few failed checks in a row, surface the error instead of
      // waiting silently forever. keep polling in case it recovers
      if (devicePollFails >= 3 && errMsg) {
        deviceUI.pendingMsg.textContent = errMsg;
      }
      devicePollTimer = setTimeout(devicePoll, 3000);
      return;
    }
    if (devicePollFails > 0) {
      devicePollFails = 0;
      deviceUI.pendingMsg.textContent = "waiting for you to approve...";
    }
    if (v.state === "pending") {
      if (v.expiresAt) deviceExpiresAt = v.expiresAt;
      devicePollTimer = setTimeout(devicePoll, 2000);
    } else if (v.state === "authorized") {
      deviceStopPolling();
      showMsg(deviceUI.msg, "linked as " + (v.userName || "you") + ", loading...", true);
      setTimeout(() => location.reload(), 1200);
    } else if (v.state === "expired") {
      deviceEnd("that code expired, start a new sign in");
    } else if (v.state === "denied") {
      deviceEnd("you denied the sign in request");
    } else if (v.state === "error") {
      deviceEnd(v.error || "discord sign in failed");
    }
    // idle: nothing in flight, leave the current view alone
  }

  if (deviceUI.start) {
    // a failed qr render must not leave a broken image in the panel
    deviceUI.qr.addEventListener("error", () => { deviceUI.qr.style.display = "none"; });
    deviceUI.open.addEventListener("click", () => {
      if (deviceLink) window.open(deviceLink, "_blank", "noopener");
    });
    deviceUI.cancel.addEventListener("click", async () => {
      deviceStopPolling();
      deviceUI.pending.style.display = "none";
      deviceUI.start.disabled = false;
      try { await fetch("/auth/discord/device/cancel", {method: "POST"}); } catch (e) { /* best effort */ }
    });
    deviceUI.start.addEventListener("click", async () => {
      deviceUI.start.disabled = true;
      deviceUI.msg.style.display = "none";
      try {
        const r = await fetch("/auth/discord/device", {method: "POST"});
        if (!r.ok) {
          showMsg(deviceUI.msg, (await r.text()).trim() || "could not start discord sign in", false);
          deviceUI.start.disabled = false;
          return;
        }
        deviceShowPending(await r.json());
      } catch (e) {
        showMsg(deviceUI.msg, "could not start discord sign in", false);
        deviceUI.start.disabled = false;
      }
    });
    if (deviceUI.fix) {
      // the please-fix card jumps here instead of linking discord itself
      deviceUI.fix.addEventListener("click", () => {
        deviceUI.start.scrollIntoView({behavior: "smooth", block: "center"});
        deviceUI.start.focus({preventScroll: true});
        deviceUI.start.click();
      });
    }

    // resume an in-flight sign in after a reload: the session lives on the
    // server, so a fresh page can pick the flow back up
    (async () => {
      try {
        const r = await fetch("/auth/discord/device/status", {cache: "no-store"});
        if (!r.ok) return;
        const v = await r.json();
        if (v.state === "pending") {
          deviceShowPending(v);
        } else if (v.state === "authorized") {
          // the tokens already landed, the page just doesn't know yet
          location.reload();
        }
      } catch (e) { /* no pending sign in */ }
    })();
  }
