// homelabRPC dashboard - core: dom helper, csrf fetch wrapper, details persistence, status text/dots, master switch
  const $ = (id) => document.getElementById(id);
  // dashboard auth: when a session is active every mutating fetch carries
  // its csrf token, and a 401 (session expired or signed out elsewhere)
  // sends the browser back to the login page. empty token = auth disabled,
  // the wrapper is then a plain passthrough.
  const CSRF_TOKEN = window.HOMELAB.csrf;
  const rawFetch = window.fetch.bind(window);
  window.fetch = (input, init) => {
    init = init || {};
    const method = (init.method || "GET").toUpperCase();
    if (CSRF_TOKEN && method !== "GET" && method !== "HEAD") {
      const headers = new Headers(init.headers || {});
      headers.set("X-CSRF-Token", CSRF_TOKEN);
      init.headers = headers;
    }
    return rawFetch(input, init).then((res) => {
      if (res.status === 401) window.location.href = "/login";
      return res;
    });
  };
  let lastLinked = HOMELAB.linked;

  // remember which disclosure sections are open across page reloads
  (function () {
    let open = {};
    try { open = JSON.parse(localStorage.getItem("details-open") || "{}"); } catch (e) { open = {}; }
    document.querySelectorAll("details[id]").forEach((d) => {
      if (d.id in open) d.open = !!open[d.id];
      d.addEventListener("toggle", () => {
        open[d.id] = d.open;
        localStorage.setItem("details-open", JSON.stringify(open));
      });
    });
  })();

  const setText = (el, txt) => { if (el.textContent !== txt) el.textContent = txt; };
  const setDot = (el, state) => {
    el.classList.toggle("ok", state === "ok");
    el.classList.toggle("warn", state === "warn");
    el.classList.toggle("bad", state === "bad");
  };
  const gwText = {ok: "gateway connected", warn: "gateway starting up...", idle: "gateway idle, nothing playing", bad: "gateway offline"};
  const jfText = {ok: "reachable", warn: "checking...", bad: "unreachable"};
  const plexText = {ok: "reachable", warn: "checking...", bad: "unreachable"};

  // master switch: a win7-style power button. it goes through
  // /api/settings, so it applies live and persists, no restart involved.
  // the state rides along on every status poll, so other tabs and the
  // poll itself keep this button in sync
  const masterBtn = $("master-toggle");
  const masterText = masterBtn.querySelector(".master-text");
  let masterOn = HOMELAB.enabled;
  function renderMaster(on) {
    masterOn = on;
    masterBtn.classList.toggle("off", !on);
    masterBtn.setAttribute("aria-checked", on ? "true" : "false");
    setText(masterText, on ? "on" : "off");
  }
  masterBtn.addEventListener("click", async () => {
    masterBtn.disabled = true;
    try {
      const r = await fetch("/api/settings", {
        method: "POST",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({enabled: !masterOn}),
      });
      if (!r.ok) {
        showMsg($("master-msg"), (await r.text()).trim() || "could not flip the master switch", false);
        return;
      }
      const status = await r.json();
      settingsRevision++;
      renderStatus(status);
    } catch (e) {
      showMsg($("master-msg"), "could not flip the master switch, server unreachable", false);
    } finally {
      masterBtn.disabled = false;
    }
  });
