// homelabRPC dashboard - activity preview, status polling, fix hints, artwork crop preview
  const previewImages = ["activity-avatar", "activity-img", "activity-badge"].map($);
  for (const img of previewImages) {
    img.addEventListener("error", () => { img.hidden = true; });
  }
  function setPreviewImage(img, url, text = "") {
    img.title = text;
    img.alt = text;
    if (url === (img.getAttribute("src") || "")) return;
    img.hidden = !url;
    if (url) img.setAttribute("src", url);
    else img.removeAttribute("src");
  }

  function setPreviewLine(id, text, title = text) {
    const line = $(id);
    setText(line, text);
    line.title = title;
    line.hidden = !text;
  }

  let playbackTime;
  function formatPlaybackTime(ms) {
    const seconds = Math.floor(ms / 1000);
    const hours = Math.floor(seconds / 3600);
    const minutes = Math.floor(seconds / 60) % 60;
    const clock = `${String(minutes).padStart(2, "0")}:${String(seconds % 60).padStart(2, "0")}`;
    return hours ? `${hours}:${clock}` : clock;
  }

  function updatePlaybackTime() {
    if (!playbackTime?.start) return;
    const {start, end} = playbackTime;
    const duration = Math.max(0, (end || start) - start);
    let elapsed = Math.max(0, Date.now() - start);
    if (end) elapsed = Math.min(elapsed, duration);
    setText($("activity-elapsed"), formatPlaybackTime(elapsed));
    if (end) {
      const percent = duration ? 100 * elapsed / duration : 0;
      setText($("activity-duration"), formatPlaybackTime(duration));
      $("activity-fill").style.width = `${percent}%`;
      $("activity-track").setAttribute("aria-valuenow", Math.round(percent));
    }
  }

  function renderActivity(activity, userName, avatar, online) {
    $("activity-member").hidden = !userName;
    $("activity-online").hidden = !online;
    setPreviewLine("activity-member-name", userName);
    setPreviewImage($("activity-avatar"), avatar);
    $("activity-member-status").hidden = !activity;
    $("activity-card").hidden = !activity;
    $("activity-empty").hidden = !!activity;

    playbackTime = activity?.timestamps;
    if (!activity) return;
    $("activity-note").toggleAttribute("hidden", !activity.listening);
    $("activity-screen").toggleAttribute("hidden", activity.listening);
    setPreviewLine("activity-member-text", activity.name, activity.heading);
    setPreviewLine("activity-heading", activity.heading);
    setPreviewLine("activity-details", activity.details);
    setPreviewLine("activity-state", activity.state);
    setPreviewLine("activity-third", activity.listening ? activity.coverText : "");
    setPreviewImage($("activity-img"), activity.coverUrl, activity.coverText);
    setPreviewImage($("activity-badge"), activity.badgeUrl, activity.badgeText);

    const hasEnd = !!playbackTime?.end;
    $("activity-time").hidden = !playbackTime?.start;
    $("activity-track").hidden = !hasEnd;
    $("activity-duration").hidden = !hasEnd;
    $("activity-time-label").hidden = hasEnd;
    updatePlaybackTime();
  }

  renderActivity(HOMELAB.activity, HOMELAB.userName, HOMELAB.userAvatar, HOMELAB.gatewayUp);
  setInterval(updatePlaybackTime, 1000);

  function renderStatus(d) {
    if (d.linked !== lastLinked) {
      // link state changed, the auth buttons need a real reload
      location.reload();
      return;
    }
    renderMaster(!!d.enabled);
    setDot($("gw-dot"), d.gwState);
    setText($("gw-text"), gwText[d.gwState] || d.gwState);
    setText($("last-error"), d.lastError);
    $("last-error").style.display = d.lastError ? "" : "none";
    renderActivity(d.activity, d.userName, d.userAvatar, d.gatewayUp);
    setDot($("jf-dot"), d.jfState);
    setText($("jf-text"), jfText[d.jfState] || d.jfState);
    // the plex section only renders its dot when plex is configured
    const plexDot = $("plex-dot");
    if (plexDot) {
      setDot(plexDot, d.plexState);
      setText($("plex-text"), plexText[d.plexState] || d.plexState);
    }
    // the please fix aside: each item shows while its issue applies, and
    // the whole aside leaves the layout once nothing is left to fix, which
    // lets the main window re-center. these mirror the template conditions
    // above so polls keep the cards in sync
    const fixServer = d.jellyfinURL === "" && !d.plexConfigured;
    const fixJFKey = d.jellyfinURL !== "" && !d.jellyfinConfigured;
    $("fix-discord").hidden = d.linked;
    $("fix-connect-server").hidden = !fixServer;
    $("fix-jf-api-key").hidden = !fixJFKey;
    $("fix-jf-users").hidden = !d.jellyfinMultiUser;
    $("fix-plex-lan-art").hidden = !d.plexLANArt;
    // same ordering as the template: the test card waits for every other
    // card to resolve so it never contradicts them. the master switch
    // having been flipped off is no mystery to solve, so it stays hidden
    $("fix-test-presence").hidden = !(d.enabled && d.linked && (d.jellyfinConfigured || d.plexConfigured) && !d.activity && !fixServer && !fixJFKey && !d.jellyfinMultiUser && !d.plexLANArt);
    $("fixes-aside").hidden = [...document.querySelectorAll(".fix-item")].every((el) => el.hidden);
  }

  let settingsRevision = 0;
  async function poll() {
    const revision = settingsRevision;
    try {
      const r = await fetch("/api/status", {cache: "no-store"});
      if (!r.ok) return;
      const status = await r.json();
      // an older poll may finish after the save response
      if (revision === settingsRevision) renderStatus(status);
    } catch (e) { /* server hiccup, try again next tick */ }
  }

  setInterval(poll, 3000);

  // please fix links: open the settings sections the issue lives in, scroll
  // to the field and flash it so the fix is easy to spot
  function flashFix(sectionIds, targetId) {
    for (const id of sectionIds) $(id).open = true;
    const el = $(targetId);
    const field = el.closest(".field");
    el.scrollIntoView({behavior: "smooth", block: "center"});
    el.focus({preventScroll: true});
    field.classList.remove("flash");
    void field.offsetWidth; // restart the animation if the link is clicked again
    field.classList.add("flash");
    clearTimeout(field._flashTimer);
    field._flashTimer = setTimeout(() => field.classList.remove("flash"), 2000);
  }
  const jfConnSections = ["jf-details", "jf-conn-details"];
  $("fix-jf-users-link").addEventListener("click", (e) => {
    e.preventDefault();
    flashFix(jfConnSections, "cfg-jellyfin-username");
  });
  $("fix-jf-api-key-link").addEventListener("click", (e) => {
    e.preventDefault();
    flashFix(jfConnSections, "cfg-jellyfin-api-key");
  });
  $("fix-plex-lan-art-link").addEventListener("click", (e) => {
    e.preventDefault();
    flashFix(["general-details"], "cfg-art-relay");
  });
  $("fix-connect-jf").addEventListener("click", () => {
    flashFix(jfConnSections, "cfg-jellyfin-url");
  });
  $("fix-connect-plex").addEventListener("click", () => {
    flashFix(["plex-details", "plex-conn-details"], "plex-signin-start");
  });

  const artPrefSel = $("art-pref");
  const artPreviewImg = $("art-preview-img");
  const artPreviewNote = $("art-preview-note");
  const artCropWindow = $("art-crop-window");
  // size the crop window to the 1x1 square in the middle of the sample
  const fitCropWindow = () => {
    const r = artPreviewImg.getBoundingClientRect();
    const side = Math.min(r.width, r.height);
    artCropWindow.style.width = side + "px";
    artCropWindow.style.height = side + "px";
  };
  artPreviewImg.addEventListener("load", fitCropWindow);
  if (artPreviewImg.complete) fitCropWindow();
  artPrefSel.addEventListener("change", () => {
    const pref = artPrefSel.value;
    artPreviewNote.style.display = "none";
    artPreviewImg.style.display = "";
    artCropWindow.style.display = "";
    artPreviewImg.src = "/api/art-preview/" + pref;
  });
  artPreviewImg.addEventListener("error", () => {
    artPreviewImg.style.display = "none";
    artCropWindow.style.display = "none";
    artPreviewNote.textContent = "preview unavailable";
    artPreviewNote.style.display = "";
  });
