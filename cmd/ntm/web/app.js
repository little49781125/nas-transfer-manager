"use strict";

const byId = id => document.getElementById(id);
const loginPanel = byId("login");
const workspace = byId("workspace");
const notice = byId("notice");
const copyButton = byId("copy");
let nodes = [];
let localNode = "";
let active = false;
let jobsLoading = false;
let jobsPending = false;
let jobsViewToken = 0;
let displayedJobs = [];
let displayedJobsIdentity = "";
let jobsSnapshot = null;
let showAllJobs = false;
let historyNotice = "";
const pendingJobActions = new Set();
let copyPending = false;
let folderPending = false;
let folderTarget = null;
let pairIdentity = null;
let pairingPending = false;
let pasteGeneration = 0;
let settingsToken = 0;
let discoveryToken = 0;
let discoveryEnabled = false;
let discoveryPending = false;
let shareApprovalBusy = false;
let updateDiscoveryBatch = () => {};
let uploadPending = false;
let uploadAbort = null;
let uploadPane = null;
let passwordPending = false;
let copyPlan = null;
let copyRecovery = null;
let dragSession = null;
let copyAbort = null;
let loginEpoch = 0;
const selectionLimit = 100;

function clearPasswordForm() {
  for (const id of ["current-password", "new-password", "confirm-password"]) byId(id).value = "";
}

function pane(id) {
  const root = byId(id);
  return {
    root, node: root.querySelector(".node"), share: root.querySelector(".share"),
    path: ".", token: 0, identity: "", selection: null, list: root.querySelector(".files"),
    entries: null, truncated: false, filter: root.querySelector(".file-filter"), sort: root.querySelector(".file-sort"),
    searchInfo: null, searchAbort: null,
    cursor: "", listingVersion: "", pageLoading: false, pageError: "", skipped: 0, destinationState: "unverified",
    selected: new Map(), visibleEntries: [], anchor: null, history: [], historyIndex: -1,
  };
}
const source = pane("source");
const target = pane("target");
const narrowView = matchMedia("(max-width: 720px)");
let lastFocusedPane = "source";
source.root.addEventListener("focusin", () => { lastFocusedPane = "source"; });
target.root.addEventListener("focusin", () => { lastFocusedPane = "target"; });

function selectMobilePane(name) {
  if (name !== "source" && name !== "target") return;
  lastFocusedPane = name;
  const hiddenPane = name === "source" ? target.root : source.root;
  document.querySelector(".panes").dataset.mobilePane = name;
  byId("mobile-source").setAttribute("aria-pressed", String(name === "source"));
  byId("mobile-target").setAttribute("aria-pressed", String(name === "target"));
  if (active && narrowView.matches && hiddenPane.contains(document.activeElement)) byId("mobile-" + name).focus();
  const shown = name === "source" ? source : target;
  if (active && shown.restoreWhenVisible) requestAnimationFrame(() => {
    if (active && document.querySelector(".panes").dataset.mobilePane === name && shown.restoreWhenVisible) void restoreListPosition(shown);
  });
}

byId("mobile-source").addEventListener("click", () => selectMobilePane("source"));
byId("mobile-target").addEventListener("click", () => selectMobilePane("target"));
narrowView.addEventListener("change", event => {
  if (event.matches) selectMobilePane(lastFocusedPane);
});

function pathURL(route, parameters) {
  return route + "?" + new URLSearchParams(parameters);
}

async function api(route, payload, signal, headers = {}) {
  const response = await fetch(route, payload === undefined ? {signal, headers} : {
    method: "POST", headers: { "Content-Type": "application/json", ...headers }, body: JSON.stringify(payload), signal,
  });
  const data = await response.json();
  if (!response.ok) {
    if (response.status === 401 && route !== "/api/login") showLogin();
    const error = new Error(data.error || "요청에 실패했습니다.");
    error.status = response.status;
    throw error;
  }
  return data;
}

function showLogin() {
  active = false;
  dragSession = null;
  ++loginEpoch;
  ++jobsViewToken; displayedJobs = []; displayedJobsIdentity = "";
  jobsSnapshot = null;
  showAllJobs = false; byId("jobs-more").hidden = true;
  historyNotice = "";
  byId("jobs-state").value = ""; byId("jobs-filter").value = ""; byId("jobs-count").textContent = "";
  byId("jobs-message").textContent = ""; updateJobControls();
  copyAbort?.abort(); clearCopyPlan(); clearCopyRecovery();
  byId("file-details").textContent = "";
  byId("selection-summary").textContent = "선택 0개";
  byId("selection-summary-target").textContent = "선택 0개";
  byId("jobs").replaceChildren();
  for (const panel of [source,target]) {
    panel.searchAbort?.abort(); panel.searchAbort = null; ++panel.token;
    panel.entries = null; panel.searchInfo = null; panel.selection = null; panel.identity = "";
    panel.restoringPosition = null; panel.restoreWhenVisible = false;
    panel.history = []; panel.historyIndex = -1; updateHistoryButtons(panel);
    resetPages(panel);
    panel.selected.clear(); panel.visibleEntries = []; panel.anchor = null;
    panel.list.replaceChildren(); panel.root.querySelector(".list-status").textContent = "";
    panel.root.querySelector(".search-form").hidden = true;
    panel.root.querySelector(".search-query").value = ""; panel.filter.value = "";
  }
  uploadAbort?.abort();
  byId("upload-file").value = "";
  byId("upload-pane").value = "target";
  byId("upload-name").value = "";
  byId("upload-rename").checked = false;
  byId("upload-name-label").hidden = true;
  byId("upload-status").textContent = "";
  byId("pc-upload").open = false;
  folderTarget = null;
  byId("folder-form").hidden = true;
  workspace.hidden = true;
  loginPanel.hidden = false;
  byId("logout").hidden = true;
  byId("security").hidden = true;
  byId("security-panel").hidden = true;
  clearPasswordForm();
  byId("connections").hidden = true;
  byId("discovery").hidden = true;
  byId("trash").hidden = true;
  byId("discovery-panel").hidden = true;
  byId("trash-panel").hidden = true;
  byId("dsm-password").value = "";
  byId("dsm-otp").value = "";
  byId("dsm-account").value = "";
  byId("discovery-results").replaceChildren();
  byId("approved-shares").replaceChildren();
  byId("discovery-message").textContent = "";
  ++discoveryToken;
  byId("connection-settings").hidden = true;
  lastFocusedPane = "source";
  selectMobilePane("source");
  ++settingsToken; ++pasteGeneration;
  pairIdentity = null;
  byId("peer-identity").value = "";
  byId("confirm-peer").checked = false;
  byId("confirm-peer").disabled = true;
  byId("register-peer").disabled = true;
  byId("pair-preview").textContent = "";
}

function element(tag, text, className) {
  const node = document.createElement(tag);
  node.textContent = text;
  if (className) node.className = className;
  return node;
}

function nodeLabel(id) {
  return ({"demo-a":"연습용 NAS A", "demo-b":"연습용 NAS B"})[id] || (id.endsWith("-mvp") ? id.slice(0,-4) : id);
}

function shareLabel(share) {
  return share.name && share.name !== share.id ? share.name : ({fixtures:"연습용 파일",received:"받은 파일"})[share.id] || share.id;
}

function updateHistoryButtons(panel) {
  panel.root.querySelector(".history-back").disabled = !active || paneLocked(panel) || panel.historyIndex <= 0;
  panel.root.querySelector(".history-forward").disabled = !active || paneLocked(panel) || panel.historyIndex < 0 || panel.historyIndex >= panel.history.length - 1;
}

function paneLocked(panel) { return copyPending || uploadPending && uploadPane === panel; }

function rememberListPosition(panel) {
  const location = panel.history[panel.historyIndex];
  const query = panel.searchInfo?.query ?? null;
  if (!panel.restoringPosition && !panel.restoreWhenVisible && panel.entries !== null && location && location.node === panel.node.value &&
      location.share === panel.share.value && location.path === panel.path && location.query === query) {
    location.scrollTop = panel.list.scrollTop;
    location.loadedEntries = panel.entries.length;
  }
}

async function restoreListPosition(panel) {
  if (panel.list.clientHeight <= 0) { panel.restoreWhenVisible = true; return; }
  panel.restoreWhenVisible = false;
  const location = panel.history[panel.historyIndex];
  const wanted = location?.scrollTop || 0, loaded = location?.loadedEntries || 0;
  const restoration = {};
  panel.restoringPosition = restoration;
  const current = () => active && panel.restoringPosition === restoration &&
    panel.history[panel.historyIndex] === location && panel.node.value === location?.node &&
    panel.share.value === location?.share && panel.path === location?.path;
  try {
    // Reload only pages that were already displayed in this location. Stop on
    // errors, navigation, or lack of progress; never retry a failed request.
    while (current() && panel.list.clientHeight > 0 && panel.entries && panel.cursor && !panel.pageError &&
           panel.entries.length < loaded && wanted > panel.list.scrollHeight - panel.list.clientHeight + 1) {
      const count = panel.entries.length;
      await moreFiles(panel);
      if (!panel.entries || panel.entries.length <= count) break;
    }
    if (current()) panel.list.scrollTop = wanted;
  } finally {
    if (panel.restoringPosition === restoration) panel.restoringPosition = null;
  }
}

function recordLocation(panel, query = null) {
  if (!panel.node.value || !panel.share.value) { updateHistoryButtons(panel); return; }
  const location = {node: panel.node.value, share: panel.share.value, path: panel.path, query};
  const current = panel.history[panel.historyIndex];
  if (!current || current.node !== location.node || current.share !== location.share || current.path !== location.path || current.query !== location.query) {
    const previous = panel.history.slice(0,panel.historyIndex + 1).reverse().find(item =>
      item.node === location.node && item.share === location.share && item.path === location.path && item.query === location.query);
    if (previous) { location.scrollTop = previous.scrollTop; location.loadedEntries = previous.loadedEntries; }
    panel.history.splice(panel.historyIndex + 1);
    panel.history.push(location);
    if (panel.history.length > 100) panel.history.shift();
    panel.historyIndex = panel.history.length - 1;
  }
  updateHistoryButtons(panel);
}

async function travelHistory(panel, delta) {
  if (!active || paneLocked(panel)) return;
  const index = panel.historyIndex + delta;
  const location = panel.history[index];
  if (!location) return;
  if (![...panel.node.options].some(option => option.value === location.node)) {
    historyNotice = "이전 서버에 연결할 수 없습니다.";
    notice.textContent = historyNotice;
    return;
  }
  if (panel.node.value === location.node && ![...panel.share.options].some(option => option.value === location.share)) {
    historyNotice = "이전 공유 폴더에 연결할 수 없습니다.";
    notice.textContent = historyNotice;
    return;
  }
  if (historyNotice && notice.textContent === historyNotice) notice.textContent = "";
  historyNotice = "";
  rememberListPosition(panel);
  panel.historyIndex = index;
  updateHistoryButtons(panel);
  panel.filter.value = "";
  if (panel.node.value !== location.node) {
    panel.node.value = location.node;
    await loadShares(panel, location);
  } else {
    panel.share.value = location.share;
    panel.path = location.path;
    if (location.query !== null) await searchFiles(panel, location.query);
    else await listFiles(panel);
  }
}

function navigateFolder(panel, path) {
  if (!active || paneLocked(panel)) return;
  rememberListPosition(panel);
  panel.path = path;
  panel.filter.value = "";
  listFiles(panel);
}

function showFolderLocation(panel) {
  const trail = panel.root.querySelector(".folder-trail");
  const parts = panel.path === "." ? [] : panel.path.split("/");
  const root = element("button", panel.share.selectedOptions[0]?.textContent || "공유 폴더");
  root.type = "button"; root.addEventListener("click", () => navigateFolder(panel,"."));
  const buttons = [root];
  for (let i=0;i<parts.length;i++) {
    const button = element("button",parts[i]); button.type = "button";
    const path = parts.slice(0,i+1).join("/");
    button.addEventListener("click",()=>navigateFolder(panel,path));
    buttons.push(element("span","›"),button);
  }
  buttons.at(-1).setAttribute("aria-current","page");
  trail.replaceChildren(...buttons);
  for (const button of panel.root.querySelectorAll(".share-shortcuts button")) {
    button.setAttribute("aria-pressed",String(button.dataset.share === panel.share.value));
  }
}

function setOptions(select, values) {
  select.replaceChildren(...values.map(value => {
    const option = element("option", value.label);
    option.value = value.id;
    option.dataset.writable = String(value.writable === true);
    return option;
  }));
  select.disabled = !values.length;
}

function updateCopy() {
  if (folderTarget && (folderTarget.node !== folderTarget.panel.node.value || folderTarget.share !== folderTarget.panel.share.value || folderTarget.path !== folderTarget.panel.path || folderTarget.identity !== folderTarget.panel.identity)) {
    folderTarget = null;
    byId("folder-form").hidden = true;
  }
  byId("mobile-source").textContent = source.selected.size ? "왼쪽 · " + source.selected.size : "왼쪽";
  byId("mobile-target").textContent = target.selected.size ? "오른쪽 · " + target.selected.size : "오른쪽";
  const sourceReady = !source.pageLoading && /^[a-f0-9]{64}$/.test(source.identity);
  const writable = !target.pageLoading && target.destinationState === "ready" && target.share.selectedOptions[0]?.dataset.writable === "true" && /^[a-f0-9]{64}$/.test(target.identity);
  copyButton.disabled = !active || copyPending || uploadPending || Boolean(copyRecovery) || source.selected.size === 0 || !sourceReady || !writable;
  byId("reverse-copy-action").hidden = target.selected.size === 0;
  byId("copy-to-source").disabled = !active || copyPending || uploadPending || Boolean(copyRecovery) || target.selected.size === 0 ||
    target.pageLoading || !/^[a-f0-9]{64}$/.test(target.identity) || !writablePane(source);
  byId("copy-to-source").textContent = target.selected.size > 1 ? "선택한 " + target.selected.size + "개를 여기에 복사" : "여기에 복사";
  byId("copy-retry").disabled = !active || copyPending || uploadPending || !copyRecovery;
  byId("copy-dismiss").disabled = copyPending;
  byId("download").disabled = !active || paneLocked(source) || !sourceReady || !source.selection || source.selection.directory === true;
  byId("download-target").disabled = !active || paneLocked(target) || target.pageLoading || !/^[a-f0-9]{64}$/.test(target.identity) || !target.selection || target.selection.directory === true;
  byId("swap-panes").disabled = !active || copyPending || uploadPending || folderPending || Boolean(folderTarget) || Boolean(copyRecovery) ||
    !source.node.value || !source.share.value || !target.node.value || !target.share.value ||
    !sourceReady || target.pageLoading || !/^[a-f0-9]{64}$/.test(target.identity);
  copyButton.textContent = source.selected.size > 1 ? "선택한 " + source.selected.size + "개를 여기에 복사" : "여기에 복사";
  const destinationMessages = {
    checking: "저장할 폴더를 확인하는 중입니다.",
    read_only: "이 폴더는 보기만 가능합니다. 저장할 수 있는 다른 폴더를 선택하세요.",
    permissions: "현재 이 폴더에 안전하게 저장할 수 없습니다. 다른 폴더를 선택해 주세요.",
    staging: "파일을 안전하게 받을 준비가 되지 않았습니다. 앱의 저장 공간 상태를 확인해 주세요.",
    unavailable: "폴더의 연결 상태가 바뀌었습니다. 새로고침해 다시 열어 주세요.",
    unverified: "저장 가능 여부를 확인할 수 없습니다. 양쪽 앱의 버전을 확인해 주세요.",
  };
  function destinationText(panel, selectionCount) {
    const location = nodeLabel(panel.node.value) + " › " + (panel.share.selectedOptions[0]?.textContent || "공유 폴더 선택") +
      (panel.path === "." ? "" : " › " + panel.path.split("/").join(" › "));
    const state = panel.share.selectedOptions[0]?.dataset.writable === "false" ? "read_only" : panel.destinationState;
    return !panel.share.value ? "저장할 폴더를 선택해 주세요." : panel.searchInfo ? "검색 결과에서 저장할 폴더를 열어 주세요." :
      state !== "ready" ? destinationMessages[state] || destinationMessages.unverified :
        (selectionCount ? "선택한 " + selectionCount + "개 항목 → " : "저장할 위치: ") + location;
  }
  byId("copy-route").textContent = destinationText(target, source.selected.size);
  byId("reverse-copy-route").textContent = destinationText(source, target.selected.size);
  byId("new-folder").disabled = !active || folderPending || copyPending || uploadPending || !writable;
  byId("new-folder-source").disabled = !active || folderPending || copyPending || uploadPending || !writablePane(source);
  byId("folder-form").querySelector("button").disabled = !active || folderPending || copyPending || uploadPending || !folderTarget || !writablePane(folderTarget.panel);
  byId("folder-cancel").disabled = folderPending;
  byId("folder-name").disabled = folderPending;
  source.root.inert = paneLocked(source);
  target.root.inert = paneLocked(target);
  const chosenUploadPane = byId("upload-pane").value === "source" ? source : target;
  byId("upload-location").textContent = chosenUploadPane.share.value ?
    nodeLabel(chosenUploadPane.node.value) + " › " + chosenUploadPane.share.selectedOptions[0].textContent +
      (chosenUploadPane.path === "." ? "" : " › " + chosenUploadPane.path.split("/").join(" › ")) : "";
  byId("upload-start").disabled = !active || uploadPending || copyPending || !writablePane(chosenUploadPane) || !byId("upload-file").files.length;
  byId("upload-stop").disabled = !uploadPending;
  byId("upload-form").querySelectorAll("input, select").forEach(input => { input.disabled = uploadPending || !active; });
  byId("refresh").disabled = copyPending;
  byId("copy-stop").hidden = !copyPending;
  byId("select-visible").disabled = !active || paneLocked(source) || source.entries === null || source.visibleEntries.length === 0 || source.visibleEntries.length > selectionLimit;
  byId("clear-selection").disabled = paneLocked(source) || source.selected.size === 0;
  byId("select-visible-target").disabled = !active || paneLocked(target) || target.entries === null || target.visibleEntries.length === 0 || target.visibleEntries.length > selectionLimit;
  byId("clear-selection-target").disabled = paneLocked(target) || target.selected.size === 0;
  updateMutationButtons(source, "source");
  updateMutationButtons(target, "target");
  byId("copy-rate").disabled = !active || copyPending;
  for (const panel of [source,target]) { updatePageControls(panel); updateHistoryButtons(panel); }
}

function updateMutationButtons(panel, name) {
  const allowed = active && !paneLocked(panel) && panel.selected.size === 1 && writablePane(panel) && !copyPending && !uploadPending;
  byId("rename-" + name).disabled = !allowed;
  byId("remove-" + name).disabled = !allowed;
}

async function mutateSelected(panel, action) {
  if (!active || paneLocked(panel) || panel.selected.size !== 1 || !writablePane(panel) || copyPending || uploadPending) return;
  const item = [...panel.selected.values()][0];
  const label = item.label || item.selection.path;
  let newName = "";
  if (action === "rename") {
    newName = window.prompt("새 이름", label);
    if (newName === null) return;
    newName = newName.trim();
    if (!newName) { notice.textContent = "새 이름을 입력하세요."; return; }
  } else if (!window.confirm("'" + label + "'을(를) 휴지통으로 옮길까요? 휴지통에서 복구할 수 있습니다.")) {
    return;
  }
  const suffix = panel === source ? "source" : "target";
  const button = byId((action === "rename" ? "rename-" : "remove-") + suffix);
  button.disabled = true;
  try {
    const route = action === "rename" ? "/api/files/rename" : "/api/files/remove";
    const payload = {...item.selection, ...(action === "rename" ? {new_name:newName} : {})};
    await api(route, payload, undefined, {"X-NTM-Target-Identity":panel.identity});
    notice.textContent = action === "rename" ? "이름을 바꿨습니다." : "휴지통으로 이동했습니다.";
    clearFileSelection(panel);
    await listFiles(panel);
  } catch (error) {
    notice.textContent = error.message;
  } finally {
    updateMutationButtons(panel, suffix);
  }
}

function trashPane() {
  if (writablePane(target)) return target;
  if (writablePane(source)) return source;
  return null;
}

async function loadTrash() {
  const panel = trashPane();
  const list = byId("trash-list");
  list.replaceChildren();
  if (!panel) {
    byId("trash-message").textContent = "쓰기 가능한 폴더를 선택하세요.";
    return;
  }
  const share = panel.share.value;
  if (!share) {
    byId("trash-message").textContent = "공유 폴더를 선택하세요.";
    return;
  }
  try {
    const rows = await api(pathURL("/api/trash", {node: panel.node.value, share}), undefined, undefined,
      panel.identity ? {"X-NTM-Target-Identity": panel.identity} : {});
    if (!Array.isArray(rows)) throw new Error("휴지통 목록을 확인할 수 없습니다.");
    byId("trash-message").textContent = rows.length ? (shareLabel(share) + " · " + rows.length + "개") : "휴지통이 비어 있습니다.";
    for (const row of rows) {
      if (!row || typeof row.id !== "string" || typeof row.original_path !== "string") continue;
      const item = document.createElement("li");
      item.append(element("span", row.original_path));
      const restore = element("button", "복구", "quiet");
      restore.type = "button";
      restore.addEventListener("click", async () => {
        restore.disabled = true;
        try {
          await api("/api/files/restore", {node: panel.node.value, share, trash_id: row.id}, undefined,
            panel.identity ? {"X-NTM-Target-Identity": panel.identity} : {});
          byId("trash-message").textContent = "복구했습니다.";
          await loadTrash();
          await listFiles(panel);
        } catch (error) {
          byId("trash-message").textContent = error.message;
          restore.disabled = false;
        }
      });
      item.append(restore);
      list.append(item);
    }
  } catch (error) {
    byId("trash-message").textContent = error.message;
  }
}

function size(bytes) {
  if (bytes < 1024) return bytes + " B";
  const unit = bytes < 1024 ** 2 ? 1024 : bytes < 1024 ** 3 ? 1024 ** 2 :
    bytes < 1024 ** 4 ? 1024 ** 3 : bytes < 1024 ** 5 ? 1024 ** 4 : 1024 ** 5;
  const labels = {1024:" KB", 1048576:" MB", 1073741824:" GB", 1099511627776:" TB", 1125899906842624:" PB"};
  return (bytes / unit).toFixed(1) + labels[unit];
}

function clearFileSelection(panel) {
  panel.selection = null;
  panel.selected.clear(); panel.anchor = null;
  clearCopyPlan();
  byId(panel === source ? "selection-summary" : "selection-summary-target").textContent = "선택 0개";
  if (panel === source) byId("file-details").textContent = "";
  updateCopy();
}

function clearCopyPlan() {
  copyPlan = null;
  byId("copy-confirmation").hidden = true;
  byId("copy-preview").replaceChildren();
}

function updateSelection(panel) {
  const chosen = [...panel.selected.values()];
  panel.selection = chosen.length === 1 ? {...chosen[0].selection} : null;
  for (const row of panel.list.querySelectorAll("li[data-path]")) {
    const selected = panel.selected.has(row.dataset.path);
    row.querySelector(".row").classList.toggle("selected",selected);
    const checkbox = row.querySelector(".select-file");
    if (checkbox) checkbox.checked = selected;
  }
  clearCopyPlan();
  const files = chosen.filter(item => !item.selection.directory);
  const total = files.reduce((sum, item) => Number.isSafeInteger(item.bytes) && item.bytes >= 0 && Number.isSafeInteger(sum + item.bytes) ? sum + item.bytes : NaN, 0);
  const selectedSize = files.length && Number.isSafeInteger(total) ? " · 파일 합계 " + size(total) : "";
  byId(panel === source ? "selection-summary" : "selection-summary-target").textContent = "선택 " + chosen.length + "개" + selectedSize;
  if (panel === source) {
    const folders = chosen.filter(item=>item.selection.directory).length;
    byId("file-details").textContent = chosen.length > 1 ? "파일 " + (chosen.length-folders) + "개 · 폴더 " + folders + "개 선택" : chosen.length ? chosen[0].detail : "";
  }
  updateCopy();
}

function selectEntry(panel, item, mode) {
  if (!active || paneLocked(panel)) return;
  let chosen = new Map(panel.selected);
  if (mode === "single") chosen = new Map([[item.selection.path,item]]);
  else if (mode === "range" && panel.anchor !== null) {
    const a = panel.visibleEntries.findIndex(value=>value.selection.path===panel.anchor);
    const b = panel.visibleEntries.indexOf(item);
    for (const value of panel.visibleEntries.slice(Math.min(a,b),Math.max(a,b)+1)) chosen.set(value.selection.path,value);
  } else if (chosen.has(item.selection.path)) chosen.delete(item.selection.path);
  else chosen.set(item.selection.path,item);
  if (chosen.size > selectionLimit) {
    notice.textContent = "한 번에 최대 " + selectionLimit + "개까지 선택할 수 있습니다.";
    updateSelection(panel); return;
  }
  panel.selected = chosen;
  if (mode !== "range" || panel.anchor === null) panel.anchor = item.selection.path;
  updateSelection(panel);
}

const columnSorts = {name:["name", "name-desc"], modified:["modified", "modified-asc"], size:["size", "size-asc"]};
const columnLabels = {name:"이름", modified:"수정한 날짜", size:"크기"};

function updateSortHeaders(panel) {
  for (const button of panel.root.querySelectorAll(".column-sort")) {
    const column = button.dataset.column, choices = columnSorts[column];
    const index = choices.indexOf(panel.sort.value);
    const ascending = index >= 0 && (column === "name" ? index === 0 : index === 1);
    button.textContent = columnLabels[column] + (index < 0 ? "" : ascending ? " ↑" : " ↓");
    button.setAttribute("aria-label", columnLabels[column] + " 정렬" + (index < 0 ? "" : ascending ? " · 오름차순" : " · 내림차순"));
  }
}

function renderFiles(panel, preserveSelection = false) {
  updateSortHeaders(panel);
  if (!preserveSelection) clearFileSelection(panel);
  if (panel.entries === null) return;
  const query = panel.filter.value.normalize("NFC").toLocaleLowerCase("ko-KR");
  const entries = panel.entries.filter(entry => entry.name.normalize("NFC").toLocaleLowerCase("ko-KR").includes(query));
  const collator = new Intl.Collator("ko-KR", {numeric:true});
  entries.sort((a,b) => {
    if (a.dir !== b.dir) return a.dir ? -1 : 1;
    const nameOrder = collator.compare(a.name,b.name) || ((a.path || a.name) < (b.path || b.name) ? -1 : (a.path || a.name) > (b.path || b.name) ? 1 : 0);
    if (panel.sort.value === "name-desc") return -nameOrder;
    if (panel.sort.value === "size" || panel.sort.value === "size-asc") return (panel.sort.value === "size" ? b.size - a.size : a.size - b.size) || nameOrder;
    if (panel.sort.value === "modified" || panel.sort.value === "modified-asc") {
      const am = Date.parse(a.modified_at), bm = Date.parse(b.modified_at);
      if (!Number.isFinite(am) || !Number.isFinite(bm)) return Number.isFinite(am) ? -1 : Number.isFinite(bm) ? 1 : nameOrder;
      return (panel.sort.value === "modified" ? bm - am : am - bm) || nameOrder;
    }
    return nameOrder;
  });
  panel.root.querySelector(".list-status").textContent = "현재 폴더 " + entries.length.toLocaleString("ko-KR") + " / " + panel.entries.length.toLocaleString("ko-KR") + "개" +
    (panel.truncated ? panel.cursor ? " · 더 보기가 있습니다. 검색·정렬은 불러온 항목에 적용합니다." : " · 일부 항목만 표시합니다. 이 NAS 앱을 업데이트하면 이어서 볼 수 있습니다." : "") +
    (panel.skipped ? " · 접근할 수 없거나 숨긴 항목 " + panel.skipped + "개 제외" : "");
  if (panel.searchInfo) {
    const info = panel.searchInfo;
    const limits = {time_limit:"시간",entry_limit:"항목 수",directory_limit:"폴더 수",depth_limit:"깊이",list_limit:"폴더별 목록",match_limit:"결과 수"};
    panel.root.querySelector(".list-status").textContent = "검색 결과 " + entries.length + " / " + panel.entries.length + "개 · 검사 " + info.examined + "개 · 폴더 " + info.directories + "개" +
      (info.limits.length ? " · 일부 범위만 검색: " + info.limits.map(limit=>limits[limit] || "제한").join(", ") : "") +
      (info.skipped ? " · 권한·안전 정책 등으로 제외 " + info.skipped + "개" : "");
  }
  panel.visibleEntries = [];
  const rows = entries.map(entry => {
      const relative = panel.searchInfo ? entry.path : panel.path === "." ? entry.name : panel.path + "/" + entry.name;
      const label = panel.searchInfo ? entry.path : entry.name;
      const row = document.createElement("li");
      row.dataset.path = relative;
      const date = entry.modified_at ? new Date(entry.modified_at) : null;
      const item = {selection:{node:panel.node.value,share:panel.share.value,path:relative,...(entry.dir ? {directory:true} : {})},
        detail:label + " · " + (entry.dir ? "폴더" : size(entry.size) + (date && !Number.isNaN(date.valueOf()) ? " · 수정 " + date.toLocaleString("ko-KR") : "")),label,bytes:entry.dir ? null : entry.size};
      panel.visibleEntries.push(item);
      {
        const checkbox = document.createElement("input");
        checkbox.type = "checkbox"; checkbox.className = "select-file";
        checkbox.setAttribute("aria-label",label + " 복사 선택");
        checkbox.addEventListener("change",()=>selectEntry(panel,item,"toggle"));
        const hitArea = document.createElement("label");
        hitArea.className = "select-file-hit";
        hitArea.append(checkbox);
        row.append(hitArea);
      }
      const button = document.createElement("button");
      button.className = "row";
      {
        button.draggable = true;
        button.addEventListener("dragstart", event => {
          if (!active || copyPending || uploadPending || !event.dataTransfer) { event.preventDefault(); return; }
          if (!panel.selected.has(relative)) selectEntry(panel,item,"single");
          if (!panel.selected.has(relative)) { event.preventDefault(); return; }
          const token = Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2,"0")).join("");
          dragSession = {token,epoch:loginEpoch,from:panel,sourceToken:panel.token,identity:panel.identity,
            selection:panel.selected,paths:JSON.stringify([...panel.selected.keys()]),
            items:[...panel.selected.values()].map(value=>({...value.selection}))};
          event.dataTransfer.effectAllowed = "copy";
          event.dataTransfer.setData("application/x-ntm-selection",token);
        });
        button.addEventListener("dragend", () => { dragSession = null; source.root.classList.remove("drop-ready"); target.root.classList.remove("drop-ready"); });
      }
      button.title = label;
      button.append(element("span", (entry.dir ? "📁 " : "📄 ") + label));
      button.append(element("span", date && !Number.isNaN(date.valueOf()) ? date.toLocaleDateString("ko-KR") : "—", "file-date"));
      button.append(element("span", entry.dir ? "폴더" : size(entry.size), "size file-size"));
      button.addEventListener("click", event => {
        if (event.ctrlKey || event.metaKey || event.shiftKey) {
          selectEntry(panel,item,event.shiftKey ? "range" : "toggle");
        } else if (entry.dir) {
          navigateFolder(panel,relative);
        } else {
          selectEntry(panel,item,"single");
        }
      });
      row.append(button);
      return row;
  });
  if (!rows.length) rows.push(element("li", query ? "이름이 일치하는 항목이 없습니다." : panel.searchInfo ? "검색된 항목이 없습니다." : "표시할 파일이 없습니다.", "empty"));
  panel.list.replaceChildren(...rows);
  if (preserveSelection) updateSelection(panel);
  else updateCopy();
}

function validDrag(session) {
  return active && session && session.epoch === loginEpoch && !copyPending && !uploadPending && !copyRecovery &&
    !session.from.pageLoading && /^[a-f0-9]{64}$/.test(session.identity) &&
    session.from.token === session.sourceToken && session.from.identity === session.identity &&
    session.items.every(item => item.node === session.from.node.value && item.share === session.from.share.value) &&
    session.from.selected === session.selection && JSON.stringify([...session.from.selected.keys()]) === session.paths;
}

function writablePane(panel) {
  return !panel.pageLoading && panel.destinationState === "ready" &&
    panel.share.selectedOptions[0]?.dataset.writable === "true" && /^[a-f0-9]{64}$/.test(panel.identity);
}

for (const destination of [source,target]) {
  destination.root.addEventListener("dragover", event => {
    event.preventDefault();
    const allowed = validDrag(dragSession) && dragSession.from !== destination && writablePane(destination) &&
      event.dataTransfer && [...event.dataTransfer.types].includes("application/x-ntm-selection");
    destination.root.classList.toggle("drop-ready",Boolean(allowed));
    if (event.dataTransfer) event.dataTransfer.dropEffect = allowed ? "copy" : "none";
  });
  destination.root.addEventListener("dragleave", event => {
    if (!event.relatedTarget || !destination.root.contains(event.relatedTarget)) destination.root.classList.remove("drop-ready");
  });
  destination.root.addEventListener("drop", async event => {
    event.preventDefault();
    destination.root.classList.remove("drop-ready");
    const session = dragSession;
    dragSession = null;
    if (!validDrag(session) || session.from === destination || event.dataTransfer?.getData("application/x-ntm-selection") !== session.token) return;
    if (!writablePane(destination)) { notice.textContent = "이 폴더에는 복사할 수 없습니다."; return; }
    const row = event.target.closest("li[data-path]");
    if (row && destination.list.contains(row)) {
      const folder = destination.visibleEntries.find(item => item.selection.path === row.dataset.path);
      if (!folder?.selection.directory) return;
      const node = destination.node.value, share = destination.share.value, path = folder.selection.path;
      rememberListPosition(destination);
      destination.path = path; destination.filter.value = "";
      const request = listFiles(destination), token = destination.token;
      const loaded = await request;
      if (!loaded || destination.token !== token || destination.node.value !== node || destination.share.value !== share || destination.path !== path) return;
    }
    if (validDrag(session) && writablePane(destination)) void prepareCopy(copyPlanFor(session.items,session.from,destination));
  });
}

function resetPages(panel) {
  panel.cursor = ""; panel.listingVersion = ""; panel.pageLoading = false; panel.pageError = ""; panel.skipped = 0; panel.destinationState = "unverified";
  updatePageControls(panel);
}

function checkedDestinationState(data) {
  const state = data?.destination?.state;
  return ["ready", "read_only", "permissions", "staging", "unavailable"].includes(state) ? state : "unverified";
}

function updatePageControls(panel) {
  const button = panel.root.querySelector(".more-files");
  button.hidden = !panel.cursor || Boolean(panel.searchInfo);
  button.disabled = !active || panel.pageLoading || copyPending || uploadPending;
  button.textContent = panel.pageLoading ? "목록을 불러오는 중…" : panel.pageError ? "다시 불러오기" : "목록 더 보기";
  panel.root.querySelector(".page-message").textContent = panel.pageError;
}

function checkedFilePage(data, previous = null) {
  if (!data || !Array.isArray(data.entries) || typeof data.truncated !== "boolean" ||
      data.next_cursor && (typeof data.next_cursor !== "string" || data.next_cursor.length > 1024) ||
      data.listing_version && !/^[a-f0-9]{64}$/.test(data.listing_version) ||
      data.next_cursor && (!data.truncated || !data.listing_version) ||
      previous && (data.listing_version !== previous.listingVersion || data.next_cursor === previous.cursor)) {
    throw new Error("목록의 이어진 위치를 확인하지 못했습니다. 새로고침해서 다시 열어 주세요.");
  }
  const names = new Set(previous ? previous.entries.map(entry=>entry.name) : []);
  for (const entry of data.entries) {
    if (!entry || typeof entry.name !== "string" || !entry.name || /[\\/\0]/.test(entry.name) ||
        [".",".."].includes(entry.name) || typeof entry.dir !== "boolean" || names.has(entry.name)) {
      throw new Error("목록에 겹치거나 잘못된 항목이 있습니다. 새로고침해서 다시 열어 주세요.");
    }
    names.add(entry.name);
  }
  return data;
}

async function moreFiles(panel) {
  if (!active || panel.pageLoading || !panel.cursor || copyPending || uploadPending || panel.entries === null) return;
  const token = ++panel.token, node = panel.node.value, share = panel.share.value, path = panel.path, cursor = panel.cursor;
  panel.pageLoading = true; panel.pageError = ""; clearCopyPlan(); updateCopy();
  try {
    const data = await api(pathURL("/api/files",{node,share,path,page:"1",cursor,readiness:"1"}),undefined,undefined,{"X-NTM-Source-Identity":panel.identity});
    if (token !== panel.token || !active) return;
    checkedFilePage(data,panel);
    panel.entries.push(...data.entries); panel.cursor = data.next_cursor || ""; panel.truncated = data.truncated;
    panel.destinationState = checkedDestinationState(data);
    panel.skipped += data.skipped || 0;
    const scrollTop = panel.list.scrollTop;
    const focused = document.activeElement;
    const focusedRow = panel.list.contains(focused) ? focused.closest("li[data-path]") : null;
    const focusedPath = focusedRow?.dataset.path;
    const focusedSelector = focused?.classList.contains("select-file") ? ".select-file" : ".row";
    renderFiles(panel,true);
    if (focusedPath) {
      const restored = [...panel.list.querySelectorAll("li[data-path]")].find(row => row.dataset.path === focusedPath);
      restored?.querySelector(focusedSelector)?.focus({preventScroll:true});
    }
    panel.list.scrollTop = scrollTop;
  } catch (error) {
    if (token !== panel.token || !active) return;
    panel.pageError = error.message;
    panel.destinationState = "unverified";
    if (![429,503].includes(error.status)) {
      panel.entries = null; panel.identity = ""; panel.cursor = ""; panel.listingVersion = "";
      clearFileSelection(panel);
      panel.list.replaceChildren(element("li","목록을 새로고침해서 폴더를 다시 열어 주세요.","empty"));
    }
  } finally {
    if (token === panel.token) { panel.pageLoading = false; updateCopy(); }
  }
}

async function nodeViewIdentity(node, signal) {
  const result = await api(pathURL("/api/uploads/target", {node}), undefined, signal);
  if (result.node !== node || !/^[a-f0-9]{64}$/.test(result.receiver_identity)) throw new Error("파일 서버의 등록 정보를 확인할 수 없습니다.");
  return result.receiver_identity;
}

async function listFiles(panel) {
  panel.restoringPosition = null;
  panel.restoreWhenVisible = false;
  recordLocation(panel);
  panel.searchAbort?.abort(); panel.searchAbort = null; panel.searchInfo = null;
  panel.root.querySelector(".search-form").hidden = true;
  const token = ++panel.token;
  panel.entries = null; panel.identity = "";
  resetPages(panel);
  panel.destinationState = "checking";
  panel.root.querySelector(".list-status").textContent = "";
  clearFileSelection(panel);
  panel.root.querySelector(".path").textContent = "/" + (panel.path === "." ? "" : panel.path);
  showFolderLocation(panel);
  panel.root.querySelector(".up").disabled = panel.path === ".";
  panel.list.replaceChildren(element("li", "파일 목록을 불러오는 중입니다.", "empty"));
  updateCopy();
  if (!panel.share.value) {
    panel.list.replaceChildren(element("li", "표시할 공유 폴더가 없습니다.", "empty"));
    return false;
  }
  try {
    const node = panel.node.value, share = panel.share.value, path = panel.path;
    const identity = await nodeViewIdentity(node);
    if (panel.token !== token || !active) return;
    const data = await api(pathURL("/api/files", {node,share,path,page:"1",readiness:"1"}), undefined, undefined, {"X-NTM-Source-Identity":identity});
    if (panel.token !== token || !active) return;
    checkedFilePage(data);
    panel.entries = data.entries; panel.identity = identity;
    panel.destinationState = checkedDestinationState(data);
    panel.cursor = data.next_cursor || ""; panel.listingVersion = data.listing_version || ""; panel.skipped = data.skipped || 0;
    panel.truncated = data.truncated === true;
    renderFiles(panel);
    await restoreListPosition(panel);
    return true;
  } catch (error) {
    if (panel.token === token) {
      panel.destinationState = "unavailable";
      panel.list.replaceChildren(element("li", error.message, "error"));
      updateCopy();
      return false;
    }
  }
}

async function searchFiles(panel, query) {
  if (!active || !panel.share.value || !query.trim()) return;
  rememberListPosition(panel);
  panel.restoringPosition = null;
  panel.restoreWhenVisible = false;
  panel.searchAbort?.abort();
  const controller = new AbortController();
  panel.searchAbort = controller;
  const token = ++panel.token;
  panel.entries = null; panel.identity = ""; panel.searchInfo = null; panel.filter.value = "";
  resetPages(panel);
  clearFileSelection(panel);
  panel.root.querySelector(".search-form").hidden = false;
  panel.root.querySelector(".search-query").value = query;
  panel.root.querySelector(".search-form button").disabled = true;
  panel.root.querySelector(".path").textContent = "/" + (panel.path === "." ? "" : panel.path);
  showFolderLocation(panel);
  panel.root.querySelector(".up").disabled = panel.path === ".";
  panel.root.querySelector(".list-status").textContent = "";
  panel.list.replaceChildren(element("li", "하위 폴더를 검색하는 중입니다.", "empty"));
  try {
    const node = panel.node.value, share = panel.share.value, path = panel.path;
    const identity = await nodeViewIdentity(node,controller.signal);
    if (panel.token !== token || !active) return;
    const result = await api(pathURL("/api/search",{node,share,path,query}),undefined,controller.signal,{"X-NTM-Source-Identity":identity});
    if (panel.token !== token || !active) return;
    panel.searchInfo = {...result,query}; panel.entries = result.entries; panel.identity = identity; panel.truncated = false;
    recordLocation(panel, query);
    renderFiles(panel);
    await restoreListPosition(panel);
  } catch(error) {
    if (panel.token === token && active) panel.list.replaceChildren(element("li",error.name === "AbortError" ? "검색을 중단했습니다." : error.message,"error"));
  } finally {
    if (panel.token === token) {
      panel.searchAbort = null;
      panel.root.querySelector(".search-form button").disabled = false;
    }
  }
}

function setShareChoices(panel, data, selected) {
  setOptions(panel.share, data.map(share => ({ id: share.id, writable: share.writable,
    label: shareLabel(share) + (share.writable ? "" : " · 보기만 가능") })));
  if (selected !== undefined) panel.share.value = selected;
  const shortcuts = data.length <= 5 ? data : [];
  panel.root.querySelector(".share-shortcuts").replaceChildren(...shortcuts.map(share => {
    const button = element("button","📁 " + shareLabel(share),"quiet");
    button.type = "button"; button.dataset.share = share.id;
    button.addEventListener("click",()=>{
      if (!active || paneLocked(panel)) return;
      panel.share.value = share.id; navigateFolder(panel,".");
    });
    return button;
  }));
}

async function refreshSharesAfterDiscovery(panel, token, removedID = "") {
  if (!active || token !== discoveryToken || panel.node.value !== localNode) return;
  if (removedID && panel.share.value === removedID) { await loadShares(panel); return; }
  const panelToken = panel.token, node = panel.node.value, selected = panel.share.value;
  const data = await api(pathURL("/api/shares", {node}));
  if (!active || token !== discoveryToken || panel.token !== panelToken || panel.node.value !== node || panel.share.value !== selected) return;
  if (selected && !data.some(share => share.id === selected)) { await loadShares(panel); return; }
  setShareChoices(panel, data, selected);
  showFolderLocation(panel);
  updateCopy();
}

async function loadShares(panel, historyLocation = null) {
  panel.restoringPosition = null;
  panel.restoreWhenVisible = false;
  panel.searchAbort?.abort(); panel.searchAbort = null; panel.searchInfo = null;
  panel.root.querySelector(".search-form").hidden = true;
  const token = ++panel.token;
  panel.entries = null; panel.identity = "";
  resetPages(panel);
  panel.root.querySelector(".list-status").textContent = "";
  panel.path = ".";
  clearFileSelection(panel);
  setOptions(panel.share, []);
  panel.root.querySelector(".share-shortcuts").replaceChildren();
  panel.list.replaceChildren(element("li", "공유 폴더를 불러오는 중입니다.", "empty"));
  updateCopy();
  try {
    const data = await api(pathURL("/api/shares", { node: panel.node.value }));
    if (token !== panel.token || !active) return;
    setShareChoices(panel, data);
    if (historyLocation) {
      if (!data.some(share => share.id === historyLocation.share)) {
        panel.share.value = "";
        panel.path = historyLocation.path;
        panel.root.querySelector(".path").textContent = "/" + (panel.path === "." ? "" : panel.path);
        showFolderLocation(panel);
        panel.list.replaceChildren(element("li", "이전 공유 폴더에 연결할 수 없습니다.", "error"));
        updateCopy();
        return false;
      }
      panel.share.value = historyLocation.share;
      panel.path = historyLocation.path;
    } else if (panel === target) {
      const writable = data.find(share => share.writable);
      if (writable) panel.share.value = writable.id;
    }
    panel.filter.value = "";
    if (historyLocation?.query != null) return await searchFiles(panel, historyLocation.query);
    return await listFiles(panel);
  } catch (error) {
    if (token === panel.token) {
      panel.list.replaceChildren(element("li", error.message, "error"));
      return false;
    }
  }
}

// Estimate payload reception only. Hashing, fsync and publication may continue
// after all bytes arrive; only the server's complete state proves completion.
function transferEstimate(job) {
  if (!["running", "receiving"].includes(job.state)) return "";
  const total = job.source_meta?.size, done = job.bytes;
  if (!Number.isSafeInteger(total) || !Number.isSafeInteger(done) || total < 0 || done < 0 || done > total) return "";
  if (done === total) {
    return total > 0 || job.tree || /^[a-f0-9]{64}$/.test(job.source_meta?.sha256 || "") ? "파일 확인 중" : "";
  }
  const rate = job.bytes_per_second;
  if (!Number.isFinite(rate) || rate <= 0) return "";
  const seconds = Math.ceil((total - done) / rate);
  const duration = !Number.isFinite(seconds) || seconds >= 365 * 86400 ? "1년 이상" :
    seconds >= 86400 ? Math.ceil(seconds / 86400) + "일" :
    seconds >= 3600 ? Math.ceil(seconds / 3600) + "시간" :
    seconds >= 60 ? Math.ceil(seconds / 60) + "분" : Math.max(1, seconds) + "초";
  return "남은 전송 시간 약 " + duration;
}

function transferRateText(job) {
  const rate = job.bytes_per_second, total = job.source_meta?.size, done = job.bytes;
  if (!["running", "receiving"].includes(job.state) || !Number.isFinite(rate) || rate <= 0 ||
      !Number.isSafeInteger(total) || !Number.isSafeInteger(done) || done < 0 || done >= total) return "";
  return " · 현재 " + (rate < 1 ? "1 B/s 미만" : size(Math.round(rate)) + "/s");
}

function renderJobs() {
  if (!active || !jobsSnapshot || jobsSnapshot.selectedNode !== byId("jobs-node").value) return;
  const {results,requestedNodes,selectedNode} = jobsSnapshot;
  const expandedProofs = new Set([...byId("jobs").querySelectorAll("li[data-job] .job-proof[open]")].map(proof=>proof.closest("li").dataset.job));
  const epoch = loginEpoch, viewToken = jobsViewToken;
  const jobs = results.flatMap(result => result.status === "fulfilled" ? result.value.jobs : []);
  const identities = new Map(results.filter(result => result.status === "fulfilled").map(result => [result.value.node,result.value.identity]));
  jobs.sort((a, b) => b.updated.localeCompare(a.updated));
  const state = byId("jobs-state").value;
  const query = byId("jobs-filter").value.trim().normalize("NFC").toLocaleLowerCase("ko-KR");
  const matching = jobs.filter(job => (!state || (state === "active" ? ["queued","running","receiving","reconnecting"].includes(job.state) : job.state === state)) &&
    (!query || job.spec.name.normalize("NFC").toLocaleLowerCase("ko-KR").includes(query)));
  const completeCount = matching.filter(job => job.state === "complete").length;
  let shownComplete = 0;
  const compact = !state && !query && completeCount > 5;
  const visible = compact && !showAllJobs ? matching.filter(job => job.state !== "complete" || ++shownComplete <= 5) : matching;
  const more = byId("jobs-more");
  more.hidden = !compact;
  more.disabled = jobsPending;
  more.textContent = showAllJobs ? "접기" : "이전 복사 더 보기 (" + (completeCount - 5) + "개)";
  displayedJobs = visible;
  byId("jobs-count").textContent = "최근 복사 " + visible.length + "개" + (visible.length !== jobs.length ? " / 전체 " + jobs.length + "개" : "");
  displayedJobsIdentity = selectedNode && results.every(result => result.status === "fulfilled") ? identities.get(selectedNode) : "";
  const rows = visible.map(job => {
    const row = document.createElement("li");
    row.dataset.job = job.spec.id;
    const heading = element("div", "", "job-title");
    heading.append(element("strong", job.spec.name));
    const state = { queued: "대기", running: "복사 중", receiving: "PC 파일 받는 중", reconnecting: "연결을 다시 시도하는 중", complete: "복사 완료", paused: "일시정지", failed: "복사하지 못함" };
    heading.append(element("span", (state[job.state] || job.state) + " · " + nodeLabel(job.spec.target_node)));
    const action = ["running", "queued", "reconnecting", "receiving"].includes(job.state) ? "pause" :
      !job.spec.upload && (job.state === "failed" || job.state === "paused") ? "resume" : null;
    if (action) {
      const identity = identities.get(job.spec.target_node);
      const actionKey = identity + ":" + job.spec.id;
      const button = element("button", action === "pause" ? "중단" : "이어받기", "quiet");
      button.disabled = pendingJobActions.has(actionKey);
      button.addEventListener("click", async () => {
        if (!active || epoch !== loginEpoch || viewToken !== jobsViewToken || !button.isConnected || pendingJobActions.has(actionKey)) return;
        pendingJobActions.add(actionKey);
        button.disabled = true;
        try {
          const reply = await api(pathURL("/api/jobs/action", { node: job.spec.target_node }), { id: job.spec.id, action }, undefined, {"X-NTM-Target-Identity":identity});
          if (reply.spec?.id !== job.spec.id || reply.spec?.target_node !== job.spec.target_node) throw new Error("작업 응답의 서버 또는 ID가 다릅니다.");
        } catch (error) {
          if (active && epoch === loginEpoch) notice.textContent = error.message + " 자동 재시도하지 않았습니다. 새로고침 후 상태를 확인하세요.";
        } finally {
          pendingJobActions.delete(actionKey);
          if (active && epoch === loginEpoch) await refreshJobs();
        }
      });
      heading.append(button);
    }
    const progress = document.createElement("progress");
    progress.max = Math.max(1, job.source_meta.size);
    progress.value = job.state === "complete" ? progress.max : job.bytes;
    progress.setAttribute("aria-label", "복사 진행률");
    const rate = transferRateText(job);
    row.append(heading, element("p", size(job.bytes) + " / " + size(job.source_meta.size) + rate, "job-detail"), progress);
    const estimate = transferEstimate(job);
    if (estimate) row.append(element("p", estimate, "job-detail transfer-estimate"));
    if (job.spec.max_bytes_per_second > 0) row.append(element("p", "설정 속도 · " + size(job.spec.max_bytes_per_second) + "/s", "job-detail copy-rate-detail"));
    row.append(element("p", nodeLabel(job.spec.target_node) + " / " + shareLabel({id:job.spec.target_share}) + " / " +
      (job.spec.target_path && job.spec.target_path !== "." ? job.spec.target_path + "/" : "") + job.spec.name, "job-detail"));
    if (job.reason) row.append(element("p", job.reason, "job-detail"));
    if (job.spec.upload && job.state !== "complete") row.append(element("p", "같은 대상·저장 이름으로 PC 파일을 다시 선택하고 업로드하면 검증 후 재개합니다.", "job-detail"));
    if (job.tree) row.append(element("p", "폴더 " + job.tree.directories + "개 · 파일 검증 " + job.tree.verified + "/" + job.tree.files + (job.tree.current ? " · " + job.tree.current : ""), "job-detail"));
    const proof = element("details","","job-proof");
    proof.open = expandedProofs.has(job.spec.id);
    proof.append(element("summary","파일 확인 결과 자세히 보기"));
    if (job.state === "complete") {
      const original = job.source_meta?.sha256;
      const received = job.received_sha256;
      const recordedMatch = /^[a-f0-9]{64}$/.test(original || "") && received === original;
      if (job.spec.directory) {
        row.append(element("p","파일별 내용이 같은지 확인했습니다.","job-detail"));
        proof.append(element("p","파일별 SHA-256 검증 완료 · 목록 SHA-256 " + job.tree.manifest_sha256,"job-detail"));
      } else if (recordedMatch) {
        row.append(element("p","원본과 받은 파일의 확인값이 일치합니다.","job-detail verification-match"));
        proof.append(element("p","파일 검증 완료 · SHA-256 " + original,"job-detail"));
        proof.append(element("p",(job.spec.upload ? "PC 원본 SHA-256 · " : "보내는 NAS의 원본 SHA-256 · ") + original,"job-detail source-checksum"));
        proof.append(element("p","받는 NAS에서 계산한 SHA-256 · " + received,"job-detail received-checksum"));
      } else if (!received && /^[a-f0-9]{64}$/.test(original || "")) {
        row.append(element("p","이전 버전의 완료 기록입니다.","job-detail legacy-verification"));
        proof.append(element("p","저장된 원본 SHA-256 · " + original,"job-detail source-checksum"));
        proof.append(element("p","이 기록에는 받는 NAS의 확인값이 따로 저장되지 않았습니다. 파일을 다시 읽어 확인한 결과로 표시하지 않습니다.","job-detail"));
      } else {
        row.append(element("p","저장된 파일 확인 결과가 올바르지 않습니다. 새로고침 후 작업 상태를 확인하세요.","job-detail error"));
      }
    }
    if (job.state === "complete" && !job.spec.directory && job.source_meta.modified_at) {
      const modified = new Date(job.source_meta.modified_at);
      if (!Number.isNaN(modified.valueOf())) proof.append(element("p", (job.spec.upload ? "PC 수정 시각 보존 · " : "원본 수정 시각 보존 · ") + modified.toLocaleString("ko-KR"), "job-detail"));
    }
    if (job.state === "complete") row.append(proof);
    return row;
  });
  results.forEach((result, index) => {
    if (result.status === "rejected") rows.push(element("li", requestedNodes[index] + " 작업 기록을 연결할 수 없습니다.", "error"));
  });
  if (!rows.length) rows.push(element("li", jobs.length ? "이름·상태 조건에 맞는 작업이 없습니다." : "아직 복사 작업이 없습니다.", "empty"));
  byId("jobs").replaceChildren(...rows);
}

async function refreshJobs() {
  if (!active || jobsLoading) return;
  jobsLoading = true;
  updateJobControls();
  const epoch = loginEpoch;
  const viewToken = jobsViewToken;
  const selectedNode = byId("jobs-node").value;
  const requestedNodes = selectedNode ? [selectedNode] : [...nodes];
  try {
    const results = await Promise.allSettled(requestedNodes.map(async node => {
      const target = await api(pathURL("/api/uploads/target", {node}));
      if (target.node !== node || !/^[a-f0-9]{64}$/.test(target.receiver_identity)) throw new Error("작업 서버의 등록 정보를 확인할 수 없습니다.");
      const identity = target.receiver_identity;
      const jobs = await api(pathURL("/api/jobs", {node}), undefined, undefined, {"X-NTM-Target-Identity":identity});
      if (!Array.isArray(jobs) || jobs.some(job => job.spec?.target_node !== node || !/^[a-f0-9]{64}$/.test(job.spec?.id))) throw new Error("작업 목록의 서버가 요청한 대상과 다릅니다.");
      return {node,identity,jobs};
    }));
    if (!active || epoch !== loginEpoch || viewToken !== jobsViewToken || selectedNode !== byId("jobs-node").value) return;
    jobsSnapshot = {results,requestedNodes,selectedNode};
    renderJobs();
  } catch (error) {
    if (active && epoch === loginEpoch && viewToken === jobsViewToken) {
      jobsSnapshot = null; displayedJobs = []; displayedJobsIdentity = "";
      byId("jobs-more").hidden = true;
      byId("jobs-count").textContent = "";
      byId("jobs").replaceChildren(element("li", error.message, "error"));
    }
  } finally {
    jobsLoading = false;
    updateJobControls();
    if (active && epoch === loginEpoch && viewToken !== jobsViewToken) void refreshJobs();
  }
}

function jobBatchIDs(action) {
  return displayedJobs.filter(job => !job.spec.upload && job.spec.target_node === byId("jobs-node").value &&
    (action === "pause" ? ["queued","running","reconnecting"].includes(job.state) : job.state === "paused"))
    .map(job => job.spec.id);
}
function updateJobControls() {
  const enabled = active && !jobsLoading && !jobsPending && Boolean(displayedJobsIdentity) && Boolean(byId("jobs-node").value);
  byId("jobs-more").disabled = jobsPending;
  for (const action of ["pause","resume"]) {
    const ids = jobBatchIDs(action);
    byId("jobs-" + action).disabled = !enabled || ids.length === 0;
  }
  for (const id of ["jobs-node","jobs-state","jobs-filter"]) byId(id).disabled = jobsPending;
}
byId("jobs-node").addEventListener("change", () => {
  jobsSnapshot = null; byId("jobs-count").textContent = "";
  byId("jobs-more").hidden = true;
  ++jobsViewToken; displayedJobs = []; displayedJobsIdentity = "";
  byId("jobs").replaceChildren(); byId("jobs-message").textContent = "";
  updateJobControls(); void refreshJobs();
});
function filterJobs() {
  ++jobsViewToken;
  renderJobs();
  byId("jobs-message").textContent = "";
  updateJobControls();
}
byId("jobs-state").addEventListener("change", filterJobs);
byId("jobs-filter").addEventListener("input", filterJobs);
byId("jobs-more").addEventListener("click", () => {
  if (!active || jobsPending) return;
  showAllJobs = !showAllJobs; renderJobs(); updateJobControls();
});

async function commandDisplayedCopies(action) {
  if (byId("jobs-" + action).disabled || jobsPending) return;
  const ids = jobBatchIDs(action), node = byId("jobs-node").value, identity = displayedJobsIdentity;
  const epoch = loginEpoch;
  jobsPending = true; updateJobControls();
  try {
    const result = await api(pathURL("/api/jobs/batch", {node}), {ids, action}, undefined, {"X-NTM-Target-Identity":identity});
    if (!active || epoch !== loginEpoch) return;
    if (result.node !== node || result.action !== action || !Number.isInteger(result.changed) || !Number.isInteger(result.skipped) ||
        result.changed < 0 || result.skipped < 0 || typeof result.active_cancellation_requested !== "boolean" ||
        result.changed + result.skipped + Number(result.active_cancellation_requested) !== ids.length) throw new Error("응답 결과를 확인할 수 없습니다.");
    byId("jobs-message").textContent = result.changed + "개 상태 변경 · " + result.skipped + "개 현재 상태 유지" +
      (result.active_cancellation_requested ? " · 실행 중인 복사에 중단을 요청했습니다. 완료 직전이면 끝날 수 있습니다." : "") +
      (action === "resume" ? " · 대기열에서 순차 재개합니다." : "");
  } catch (error) {
    if (active && epoch === loginEpoch) byId("jobs-message").textContent = error.message + " 자동 재시도하지 않았습니다. 새로고침 후 상태를 확인하세요.";
  } finally {
    jobsPending = false;
    if (active && epoch === loginEpoch) await refreshJobs();
    updateJobControls();
  }
}
byId("jobs-pause").addEventListener("click", () => void commandDisplayedCopies("pause"));
byId("jobs-resume").addEventListener("click", () => void commandDisplayedCopies("resume"));

async function openWorkspace() {
  const data = await api("/api/nodes");
  nodes = data.nodes;
  localNode = data.local;
  active = true;
  ++loginEpoch;
  loginPanel.hidden = true;
  workspace.hidden = false;
  byId("logout").hidden = false;
  byId("security").hidden = false;
  byId("connections").hidden = false;
  byId("discovery").hidden = false;
  byId("trash").hidden = false;
  byId("connected-node").textContent = "현재 서버: " + nodeLabel(data.local);
  setOptions(byId("jobs-node"), [{id:"",label:"모든 NAS"}, ...nodes.map(id => ({id,label:nodeLabel(id)}))]);
  for (const panel of [source, target]) {
    setOptions(panel.node, nodes.map(id => ({ id, label: nodeLabel(id) })));
  }
  target.node.value = nodes.find(id => id !== data.local) || data.local;
  await Promise.all([loadShares(source), loadShares(target), refreshJobs()]);
}

async function refreshNodesAfterPeerChange(epoch) {
  const data = await api("/api/nodes");
  if (!active || epoch !== loginEpoch) return false;
  if (data.local !== localNode || !Array.isArray(data.nodes) || !data.nodes.includes(localNode)) throw new Error("서버 목록을 확인할 수 없습니다.");
  nodes = data.nodes;
  const changed = [];
  for (const panel of [source, target]) {
    const selected = panel.node.value;
    setOptions(panel.node, nodes.map(id => ({id, label:nodeLabel(id)})));
    panel.node.value = nodes.includes(selected) ? selected : localNode;
    if (panel.node.value !== selected) changed.push(loadShares(panel));
  }
  const jobsNode = byId("jobs-node").value;
  setOptions(byId("jobs-node"), [{id:"",label:"모든 NAS"}, ...nodes.map(id => ({id,label:nodeLabel(id)}))]);
  byId("jobs-node").value = nodes.includes(jobsNode) ? jobsNode : "";
  ++jobsViewToken;
  displayedJobs = []; displayedJobsIdentity = ""; jobsSnapshot = null;
  updateCopy();
  await Promise.all([...changed, refreshJobs()]);
  return active && epoch === loginEpoch;
}

async function openDiscoveredShare(id, token) {
  if (!active || copyPending || token !== discoveryToken) return;
  try {
    source.node.value = localNode;
    const loaded = await loadShares(source, {share:id, path:".", query:null});
    if (loaded && active && token === discoveryToken && source.node.value === localNode &&
        source.share.value === id && source.path === "." && !source.searchInfo &&
        source.identity?.length === 64 && Array.isArray(source.entries)) {
      closeDiscovery();
      selectMobilePane("source");
      source.root.parentElement.scrollIntoView({block:"start"});
    } else if (loaded === false && active && token === discoveryToken && source.node.value === localNode &&
        source.path === "." && (!source.share.value || source.share.value === id)) {
      byId("discovery-message").textContent = source.share.value ?
        source.list.querySelector(".error")?.textContent || "공유 폴더를 열 수 없습니다." : "공유 폴더를 열 수 없습니다.";
    }
  } catch(error) { if (active && token === discoveryToken) byId("discovery-message").textContent = error.message; }
}

function closeDiscovery() {
  ++discoveryToken;
  byId("discovery-panel").hidden = true;
  byId("dsm-password").value = ""; byId("dsm-otp").value = "";
  byId("approved-shares").replaceChildren();
  byId("discovery-results").replaceChildren();
  byId("discovery-batch").hidden = true;
  updateDiscoveryBatch = () => {};
}

function renderDiscoveryResult(result, token) {
    const candidates = [];
    function updateBatch() {
      const available = candidates.filter(item => item.row.isConnected && item.row.dataset.state === "candidate" && !item.blocked);
      const selected = available.filter(item => item.confirm.checked);
      byId("discovery-batch").hidden = available.length < 2;
      byId("discovery-select-all").disabled = shareApprovalBusy || available.length === 0;
      byId("discovery-connect-selected").disabled = shareApprovalBusy || selected.length === 0;
      byId("discovery-connect-selected").textContent = selected.length ? "선택한 " + selected.length + "개 연결" : "선택한 폴더 연결";
      for (const item of candidates) {
        item.confirm.disabled = shareApprovalBusy || item.blocked || item.row.dataset.state !== "candidate";
        item.approve.disabled = shareApprovalBusy || item.blocked || (item.row.dataset.state === "candidate" && !item.confirm.checked);
      }
    }
    const labels = {configured: "열 수 있는 폴더", candidate: "읽기 전용으로 연결할 수 있는 폴더", unmapped: "아직 연결하지 않은 공유 · 설치 시 접근 범위 선택 필요", unavailable: "경로 또는 컨테이너 읽기 권한 확인 필요", restricted: "DSM 목록·읽기 권한 제한", excluded: "접근 대상에서 제외"};
    byId("discovery-results").replaceChildren(...result.shares.map(share => {
      const row = element("li", "");
      row.dataset.state = share.state;
      const status = element("p", labels[share.state] || "상태 확인 필요", "job-detail");
      row.append(element("strong", share.name), status);
      if (share.state === "configured" && share.export_id) {
        const browse = element("button", "이 공유 열기", "quiet");
        browse.addEventListener("click", () => void openDiscoveredShare(share.export_id, token));
        row.append(browse);
      }
      if (share.state === "candidate" && share.approval_token) {
        const label = element("label", "", "check");
        const confirm = document.createElement("input");
        confirm.type = "checkbox";
        label.append(confirm, document.createTextNode("이 공유를 관리자와 등록된 상대 서버에 읽기 전용으로 공개합니다."));
        const approve = element("button", "이 폴더 연결", "quiet approve-share");
        approve.disabled = true;
        const item = {share, row, confirm, approve, blocked:false};
        item.connected = approved => {
          row.dataset.state = "configured";
          row.dataset.exportId = approved.id;
          status.textContent = "승인 완료 · 읽기 전용 연결";
          approve.textContent = "폴더 열기";
          label.hidden = true;
        };
        candidates.push(item);
        confirm.addEventListener("change", updateBatch);
        approve.addEventListener("click", async () => {
          if (shareApprovalBusy) return;
          if (row.dataset.state === "configured") { await openDiscoveredShare(row.dataset.exportId, token); return; }
          if (!active || token !== discoveryToken || byId("discovery-panel").hidden || !row.isConnected || !confirm.checked || item.blocked) return;
          shareApprovalBusy = true; updateBatch();
          try {
            const approved = await api("/api/discovery/approve", {token:share.approval_token, dsm_path:share.dsm_path, confirmed:true});
            if (!active || token !== discoveryToken) return;
            if (!/^dsm-[a-f0-9]{24}$/.test(approved?.id || "") || approved.dsm_path !== share.dsm_path) throw new Error("연결 결과를 확인할 수 없습니다.");
            item.connected(approved);
            await Promise.all([refreshApprovedShares(), refreshSharesAfterDiscovery(target, token)]);
            byId("discovery-message").textContent = "읽기 전용으로 연결했습니다.";
            await openDiscoveredShare(approved.id, token);
          } catch(error) { if (active && token === discoveryToken) { item.blocked = true; byId("discovery-message").textContent = error.message + " 연결 상태를 다시 확인하세요."; } }
          finally { shareApprovalBusy = false; if (active) updateDiscoveryBatch(); }
        });
        row.append(label, approve);
      }
      return row;
    }));
    byId("discovery-select-all").onclick = () => {
      if (shareApprovalBusy || token !== discoveryToken || byId("discovery-panel").hidden) return;
      for (const item of candidates) if (item.row.dataset.state === "candidate" && !item.blocked) item.confirm.checked = true;
      updateBatch();
    };
    byId("discovery-connect-selected").onclick = async () => {
      if (shareApprovalBusy || !active || token !== discoveryToken || byId("discovery-panel").hidden) return;
      const selected = candidates.filter(item => item.row.isConnected && item.row.dataset.state === "candidate" && item.confirm.checked && !item.blocked);
      if (!selected.length) return;
      shareApprovalBusy = true; updateBatch();
      let completed = 0;
      try {
        for (const item of selected) {
          if (!active || token !== discoveryToken || byId("discovery-panel").hidden || !item.row.isConnected) return;
          try {
            const approved = await api("/api/discovery/approve", {token:item.share.approval_token, dsm_path:item.share.dsm_path, confirmed:true});
            if (!active || token !== discoveryToken || byId("discovery-panel").hidden || !item.row.isConnected) return;
            if (!/^dsm-[a-f0-9]{24}$/.test(approved?.id || "") || approved.dsm_path !== item.share.dsm_path) throw new Error("연결 결과를 확인할 수 없습니다.");
            item.connected(approved); completed++;
            byId("discovery-message").textContent = completed + " / " + selected.length + "개 연결";
          } catch(error) {
            item.blocked = true;
            throw error;
          }
        }
        await Promise.all([refreshApprovedShares(), refreshSharesAfterDiscovery(source, token), refreshSharesAfterDiscovery(target, token)]);
        if (active && token === discoveryToken) byId("discovery-message").textContent = completed + "개 폴더를 읽기 전용으로 연결했습니다.";
      } catch(error) {
        // A request can fail after the server saved it. Re-read current state,
        // without repeating any approval, before showing the partial result.
        if (active && token === discoveryToken) {
          await Promise.allSettled([refreshApprovedShares(), refreshSharesAfterDiscovery(source, token), refreshSharesAfterDiscovery(target, token)]);
        }
        if (active && token === discoveryToken) byId("discovery-message").textContent = completed + " / " + selected.length + "개 연결 · 중단됨. 연결 상태를 다시 확인하세요.";
      } finally {
        shareApprovalBusy = false;
        if (active) updateDiscoveryBatch();
      }
    };
    updateDiscoveryBatch = updateBatch;
    updateBatch();
    byId("discovery-message").textContent = result.source === "mounted" ? "열 폴더를 선택하세요." : "공유 " + result.shares.length + "개 확인 · DSM 로그아웃 완료.";
}

function enableDiscoveryForm() {
  byId("discovery-form").querySelectorAll("input, button").forEach(field => { field.disabled = !active || !discoveryEnabled || discoveryPending; });
}
async function refreshApprovedShares() {
  const token = discoveryToken;
  const rows = await api("/api/discovery/approved");
  if (!active || token !== discoveryToken) return;
  byId("approved-shares").replaceChildren(...rows.map(share => {
    const row = element("li", "");
    row.dataset.share = share.id;
    row.append(element("strong", share.name), element("p", (share.state === "active" ? "읽기 전용 연결" : "연결 상태 확인 필요"), "job-detail"));
    const remove = element("button", "연결 해제", "quiet remove-share");
    let confirmed = false;
    remove.addEventListener("click", async () => {
      if (!active || token !== discoveryToken || byId("discovery-panel").hidden || !row.isConnected) return;
      if (!confirmed) { confirmed = true; remove.textContent = "새 접근 차단 확인 · 해제"; return; }
      remove.disabled = true;
      try {
        await api("/api/discovery/remove", {id:share.id, identity:share.identity});
        if (!active || token !== discoveryToken) return;
        await Promise.all([refreshApprovedShares(), refreshSharesAfterDiscovery(source, token, share.id), refreshSharesAfterDiscovery(target, token, share.id)]);
        byId("discovery-results").replaceChildren();
        byId("discovery-message").textContent = "공유 연결을 해제했습니다. 파일은 보존했습니다.";
      } catch(error) { if (active && token === discoveryToken) byId("discovery-message").textContent = error.message; }
      finally { remove.disabled = false; }
    });
    row.append(remove);
    return row;
  }));
}
byId("discovery").addEventListener("click", async () => {
  const panel = byId("discovery-panel");
  if (!panel.hidden) { closeDiscovery(); return; }
  panel.hidden = false;
  const token = discoveryToken;
  discoveryEnabled = false;
  enableDiscoveryForm();
  try {
    const settings = await api("/api/discovery");
    if (!active || token !== discoveryToken) return;
    discoveryEnabled = settings.enabled;
    byId("discovery-origin").textContent = settings.enabled ? "DSM 주소 · " + settings.origin : (settings.mounted_shares || []).length ? "연결된 폴더" : "DSM 주소와 접근을 허용할 공유를 먼저 설정하세요.";
    const mappings = [...(settings.volumes || []).map(volume => ({...volume, scope:"볼륨"})),
      ...(settings.mounted_shares || []).map(share => ({...share, scope:"지정 공유"}))];
    byId("discovery-volumes").replaceChildren(...mappings.map(mapping => element("li", mapping.scope + " · " + mapping.dsm_path, "job-detail")));
    enableDiscoveryForm();
    await refreshApprovedShares();
    const mounted = await api("/api/discovery/mounted");
    if (active && token === discoveryToken) renderDiscoveryResult(mounted, token);
  } catch (error) { if (active && token === discoveryToken) byId("discovery-message").textContent = error.message; }
});
byId("discovery-form").addEventListener("submit", async event => {
  event.preventDefault();
  if (!active || !discoveryEnabled || discoveryPending) return;
  const token = ++discoveryToken;
  discoveryPending = true;
  const credentials = {account: byId("dsm-account").value, password: byId("dsm-password").value, otp: byId("dsm-otp").value};
  byId("dsm-password").value = "";
  byId("dsm-otp").value = "";
  enableDiscoveryForm();
  byId("discovery-results").replaceChildren();
  byId("discovery-batch").hidden = true;
  updateDiscoveryBatch = () => {};
  byId("discovery-message").textContent = "공유 목록을 조회하고 있습니다.";
  try {
    const result = await api("/api/discovery/scan", credentials);
    if (!active || token !== discoveryToken) return;
    renderDiscoveryResult(result, token);
    await refreshApprovedShares();
  } catch (error) {
    if (active && token === discoveryToken) byId("discovery-message").textContent = error.message;
  } finally {
    credentials.password = ""; credentials.otp = "";
    discoveryPending = false;
    enableDiscoveryForm();
  }
});

async function loadConnectionSettings() {
  const token = ++settingsToken;
  const list = byId("connection-list");
  list.replaceChildren(element("li", "연결 정보를 불러오는 중입니다.", "empty"));
  try {
    const settings = await api("/api/settings");
    if (!active || token !== settingsToken) return;
    byId("local-identity").value = JSON.stringify(settings.identity, null, 2);
    byId("local-fingerprint").textContent = settings.identity.fingerprint;
    byId("local-shares").textContent = "허용 공유 · " + settings.shares.map(share => share.id + (share.writable ? " (읽기·쓰기)" : " (읽기 전용)")).join(", ");
    const rows = settings.peers.map(peer => {
      const row = element("li", "");
      row.dataset.node = peer.id;
      row.append(element("strong", peer.id), element("p", "연결 확인 중", "connection-state muted"));
      const details = element("details", "", "peer-details");
      const summary = element("summary", "연결 정보");
      summary.setAttribute("aria-label", peer.id + " 연결 정보");
      details.append(summary, element("p", peer.origin, "job-detail"), element("p", "확인값 " + peer.fingerprint, "job-detail peer-fingerprint"));
      row.append(details);
      if (peer.removable) {
        const remove = element("button", "등록 해제", "quiet remove-peer");
        const warning = element("p", "연결만 해제됩니다. 파일과 작업 기록은 유지됩니다.", "job-detail");
        warning.hidden = true;
        let confirmed = false;
        const resetConfirmation = () => { confirmed = false; remove.textContent = "등록 해제"; warning.hidden = true; };
        details.querySelector("summary").addEventListener("click", () => { if (details.open) resetConfirmation(); });
        details.addEventListener("toggle", () => { if (!details.open) resetConfirmation(); });
        remove.addEventListener("click", async () => {
          if (!confirmed) {
            confirmed = true;
            remove.textContent = "해제 확인";
            warning.hidden = false;
            return;
          }
          const epoch = loginEpoch;
          remove.disabled = true;
          try {
            await api("/api/peers/remove", {id: peer.id, fingerprint: peer.fingerprint, origin: peer.origin});
            if (!active || epoch !== loginEpoch) return;
            notice.textContent = peer.id + " 서버 등록을 해제했습니다. 상대 서버의 등록은 해당 서버에서 관리하세요.";
            if (await refreshNodesAfterPeerChange(epoch) && !byId("connection-settings").hidden) await loadConnectionSettings();
          } catch (error) {
            if (!active || epoch !== loginEpoch) return;
            notice.textContent = error.message;
            confirmed = false;
            remove.textContent = "등록 해제";
            remove.disabled = false;
            if (!byId("connection-settings").hidden) await loadConnectionSettings();
          }
        });
        details.append(remove, warning);
      } else details.append(element("p", "설정 파일에서 등록한 서버입니다.", "muted"));
      return row;
    });
    list.replaceChildren(...(rows.length ? rows : [element("li", "등록된 상대 서버가 없습니다.", "empty")]));
    await Promise.all(settings.peers.map(async (peer, index) => {
      const status = rows[index].querySelector(".connection-state");
      try {
        const result = await api(pathURL("/api/peers/status", { node: peer.id }));
        if (!active || token !== settingsToken) return;
        status.textContent = ({connected: "연결됨", draining: "연결 해제 중", unavailable: "연결할 수 없음", identity_mismatch: "서버 확인값이 다릅니다."})[result.state] || "상태 확인 실패";
        rows[index].dataset.state = result.state;
      } catch (error) {
        if (active && token === settingsToken) status.textContent = error.message;
      }
    }));
  } catch (error) {
    if (active && token === settingsToken) list.replaceChildren(element("li", error.message, "error"));
  }
}

byId("connections").addEventListener("click", () => {
  const panel = byId("connection-settings");
  panel.hidden = !panel.hidden;
  ++pasteGeneration;
  if (!panel.hidden) loadConnectionSettings();
  else {
    ++settingsToken;
    pairIdentity = null;
    byId("peer-identity").value = "";
    byId("confirm-peer").checked = false;
    byId("confirm-peer").disabled = true;
    byId("register-peer").disabled = true;
    byId("pair-preview").textContent = "";
  }
});
byId("swap-panes").addEventListener("click", async () => {
  if (byId("swap-panes").disabled) return;
  const from = {node:source.node.value, share:source.share.value, path:source.path, query:source.searchInfo?.query ?? null};
  const to = {node:target.node.value, share:target.share.value, path:target.path, query:target.searchInfo?.query ?? null};
  source.node.value = to.node;
  target.node.value = from.node;
  await Promise.all([loadShares(source,to), loadShares(target,from)]);
});
byId("check-connections").addEventListener("click", loadConnectionSettings);
byId("copy-identity").addEventListener("click", async () => {
  const field = byId("local-identity");
  if (!field.value) return;
  try {
    if (!navigator.clipboard?.writeText) throw new Error("clipboard unavailable");
    await navigator.clipboard.writeText(field.value);
    notice.textContent = "연결 정보를 복사했습니다.";
  } catch {
    byId("local-identity-details").open = true;
    field.focus();
    field.select();
    notice.textContent = "선택한 연결 정보를 복사하세요.";
  }
});
byId("paste-peer").addEventListener("click", async () => {
  if (!active || pairingPending || byId("connection-settings").hidden) return;
  const generation = ++pasteGeneration, epoch = loginEpoch;
  const field = byId("peer-identity");
  byId("confirm-peer").checked = false;
  byId("register-peer").disabled = true;
  try {
    if (!navigator.clipboard?.readText) throw new Error("clipboard unavailable");
    const value = await navigator.clipboard.readText();
    if (!active || epoch !== loginEpoch || generation !== pasteGeneration || pairingPending || byId("connection-settings").hidden) return;
    if (value.length > field.maxLength) {
      field.value = "";
      field.dispatchEvent(new Event("input", {bubbles:true}));
      byId("pair-preview").textContent = "연결 정보가 너무 깁니다.";
    } else {
      field.value = value;
      field.dispatchEvent(new Event("input", {bubbles:true}));
    }
    field.focus();
  } catch {
    if (!active || epoch !== loginEpoch || generation !== pasteGeneration || pairingPending || byId("connection-settings").hidden) return;
    byId("pair-preview").textContent = "연결 정보를 직접 붙여넣으세요.";
    field.focus();
  }
});
byId("peer-identity").addEventListener("input", () => {
  ++pasteGeneration;
  pairIdentity = null;
  byId("confirm-peer").checked = false;
  byId("confirm-peer").disabled = true;
  byId("register-peer").disabled = true;
  try {
    const identity = JSON.parse(byId("peer-identity").value);
    if (identity?.version !== 1 || typeof identity.id !== "string" || typeof identity.origin !== "string" ||
      !/^https:\/\//.test(identity.origin) || !/^[a-f0-9]{64}$/.test(identity.fingerprint) || typeof identity.certificate !== "string") throw new Error();
    pairIdentity = identity;
    byId("pair-preview").textContent = identity.id + " · " + identity.origin + " · SHA-256 " + identity.fingerprint;
    byId("confirm-peer").disabled = false;
  } catch {
    byId("pair-preview").textContent = "다른 서버의 연결 정보를 붙여넣으세요.";
  }
});
byId("confirm-peer").addEventListener("change", () => { byId("register-peer").disabled = pairingPending || !pairIdentity || !byId("confirm-peer").checked; });
byId("pair-form").addEventListener("submit", async event => {
  event.preventDefault();
  if (pairingPending || !pairIdentity || !byId("confirm-peer").checked) return;
  const identity = pairIdentity, epoch = loginEpoch;
  pairingPending = true;
  byId("paste-peer").disabled = true;
  byId("peer-identity").disabled = true;
  byId("confirm-peer").disabled = true;
  byId("register-peer").disabled = true;
  try {
    await api("/api/peers", { identity, confirmed_fingerprint: identity.fingerprint });
    if (!active || epoch !== loginEpoch) return;
    notice.textContent = identity.id + " 서버를 등록했습니다. 상대 서버에서도 이 서버를 등록하세요.";
    byId("peer-identity").value = "";
    pairIdentity = null;
    byId("confirm-peer").checked = false;
    byId("confirm-peer").disabled = true;
    byId("pair-preview").textContent = "";
    if (await refreshNodesAfterPeerChange(epoch) && !byId("connection-settings").hidden) await loadConnectionSettings();
  } catch (error) {
    if (active && epoch === loginEpoch) notice.textContent = error.message;
  } finally {
    pairingPending = false;
    byId("paste-peer").disabled = false;
    byId("peer-identity").disabled = false;
    byId("confirm-peer").disabled = !pairIdentity;
    byId("register-peer").disabled = !pairIdentity || !byId("confirm-peer").checked;
  }
});

for (const panel of [source, target]) {
  panel.root.querySelector(".search-open").addEventListener("click", () => {
    panel.root.querySelector(".search-form").hidden = false;
    panel.root.querySelector(".search-form button").disabled = !!panel.searchAbort;
    panel.root.querySelector(".search-query").focus();
  });
  panel.root.querySelector(".search-form").addEventListener("submit", event => {
    event.preventDefault(); searchFiles(panel,panel.root.querySelector(".search-query").value);
  });
  panel.root.querySelector(".search-close").addEventListener("click", () => listFiles(panel));
  panel.filter.addEventListener("input", () => renderFiles(panel));
  panel.sort.addEventListener("change", () => renderFiles(panel,true));
  for (const button of panel.root.querySelectorAll(".column-sort")) button.addEventListener("click", () => {
    const choices = columnSorts[button.dataset.column];
    panel.sort.value = panel.sort.value === choices[0] ? choices[1] : choices[0];
    renderFiles(panel,true);
  });
  for (const button of panel.root.querySelectorAll(".reload-files")) button.addEventListener("click", () => panel.searchInfo ? searchFiles(panel,panel.searchInfo.query) : listFiles(panel));
  panel.root.querySelector(".more-files").addEventListener("click",()=>moreFiles(panel));
  for (const type of ["wheel", "touchstart", "pointerdown", "keydown"]) {
    panel.list.addEventListener(type, () => { panel.restoringPosition = null; }, {passive:true});
  }
  panel.list.addEventListener("scroll", () => {
    rememberListPosition(panel);
    if (panel.pageError || panel.list.clientHeight <= 0 || panel.list.scrollHeight <= panel.list.clientHeight) return;
    if (panel.list.scrollHeight - panel.list.scrollTop - panel.list.clientHeight <= 120) void moreFiles(panel);
  }, {passive:true});
  panel.list.addEventListener("keydown", event => {
    if (!active || copyPending || event.altKey || event.shiftKey) return;
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "a") {
      event.preventDefault();
      const select = byId(panel === source ? "select-visible" : "select-visible-target");
      if (!select.disabled) select.click();
      else if (panel.visibleEntries.length > selectionLimit) notice.textContent = "한 번에 100개까지 선택할 수 있습니다.";
    } else if (!event.ctrlKey && !event.metaKey && event.key === "Escape" && panel.selected.size) {
      event.preventDefault();
      byId(panel === source ? "clear-selection" : "clear-selection-target").click();
    } else if (!event.ctrlKey && !event.metaKey && ["ArrowUp", "ArrowDown", "Home", "End"].includes(event.key)) {
      const rows = [...panel.list.querySelectorAll("li[data-path] .row:not(:disabled)")];
      const row = event.target.closest("li[data-path]")?.querySelector(".row");
      const index = rows.indexOf(row);
      if (index < 0) return;
      const next = event.key === "Home" ? 0 : event.key === "End" ? rows.length - 1 :
        Math.max(0, Math.min(rows.length - 1, index + (event.key === "ArrowUp" ? -1 : 1)));
      event.preventDefault();
      rows[next].focus();
      const path = rows[next].closest("li").dataset.path;
      const item = panel.visibleEntries.find(entry => entry.selection.path === path);
      if (item) selectEntry(panel, item, "single");
    } else if (!event.ctrlKey && !event.metaKey && event.key === " " && event.target.classList.contains("row")) {
      const path = event.target.closest("li[data-path]")?.dataset.path;
      const item = panel.visibleEntries.find(entry => entry.selection.path === path);
      if (item) { event.preventDefault(); selectEntry(panel, item, "toggle"); }
    }
  });
  panel.root.querySelector(".history-back").addEventListener("click", () => travelHistory(panel,-1));
  panel.root.querySelector(".history-forward").addEventListener("click", () => travelHistory(panel,1));
  panel.root.addEventListener("keydown", event => {
    if (event.target.closest("input, textarea, select, [contenteditable]:not([contenteditable=false])")) return;
    if (event.altKey && !event.ctrlKey && !event.metaKey && !event.shiftKey && ["ArrowLeft", "ArrowRight", "ArrowUp"].includes(event.key)) {
      event.preventDefault();
      if (event.key === "ArrowUp") panel.root.querySelector(".up").click();
      else void travelHistory(panel, event.key === "ArrowLeft" ? -1 : 1);
    } else if (!event.altKey && !event.ctrlKey && !event.metaKey && !event.shiftKey && event.key === "Backspace" &&
               panel.list.contains(event.target) && !panel.root.querySelector(".history-back").disabled) {
      event.preventDefault();
      void travelHistory(panel, -1);
    }
  });
  panel.node.addEventListener("change", () => loadShares(panel));
  panel.share.addEventListener("change", () => navigateFolder(panel,"."));
  panel.root.querySelector(".up").addEventListener("click", () => {
    navigateFolder(panel,panel.path.split("/").slice(0, -1).join("/") || ".");
  });
}
byId("rename-source").addEventListener("click", () => void mutateSelected(source, "rename"));
byId("remove-source").addEventListener("click", () => void mutateSelected(source, "remove"));
byId("rename-target").addEventListener("click", () => void mutateSelected(target, "rename"));
byId("remove-target").addEventListener("click", () => void mutateSelected(target, "remove"));
byId("trash").addEventListener("click", async () => {
  const panel = byId("trash-panel");
  panel.hidden = !panel.hidden;
  byId("discovery-panel").hidden = true;
  if (!panel.hidden) await loadTrash();
});
byId("trash-refresh").addEventListener("click", () => void loadTrash());
byId("sign-in").addEventListener("submit", async event => {
  event.preventDefault();
  const password = byId("password");
  const button = event.target.querySelector("button");
  button.disabled = true;
  byId("login-error").textContent = "";
  byId("login-info").textContent = "";
  try {
    await api("/api/login", { password: password.value });
    await openWorkspace();
  } catch (error) {
    byId("login-error").textContent = error.message;
  } finally {
    password.value = "";
    button.disabled = false;
  }
});
byId("security").addEventListener("click", () => {
  if (passwordPending) return;
  const panel = byId("security-panel");
  panel.hidden = !panel.hidden;
  clearPasswordForm();
  byId("password-message").textContent = "";
  if (!panel.hidden) byId("current-password").focus();
});
byId("password-cancel").addEventListener("click", () => {
  if (passwordPending) return;
  clearPasswordForm(); byId("security-panel").hidden = true;
});
byId("password-change").addEventListener("submit", async event => {
  event.preventDefault();
  if (!active || passwordPending) return;
  byId("password-message").textContent = "";
  let current = byId("current-password").value;
  let replacement = byId("new-password").value;
  let confirmation = byId("confirm-password").value;
  clearPasswordForm();
  if (replacement !== confirmation || new TextEncoder().encode(replacement).length < 12 || new TextEncoder().encode(replacement).length > 1024) {
    current = replacement = confirmation = "";
    byId("password-message").textContent = "새 비밀번호의 길이와 확인 입력이 일치하는지 확인하세요.";
    return;
  }
  passwordPending = true;
  const controls = [...event.target.querySelectorAll("input, button")];
  controls.forEach(control => { control.disabled = true; });
  try {
    const pending = api("/api/password", {current_password: current, new_password: replacement});
    current = replacement = confirmation = "";
    await pending;
    showLogin();
    byId("login-error").textContent = "";
    byId("login-info").textContent = "비밀번호를 변경했습니다. 새 비밀번호로 다시 로그인하세요.";
    byId("password").focus();
  } catch (error) {
    byId("password-message").textContent = error.message;
  } finally {
    current = replacement = confirmation = "";
    passwordPending = false;
    controls.forEach(control => { control.disabled = false; });
    clearPasswordForm();
  }
});
function copyViewUnchanged(plan) {
  const from = plan.from, to = plan.to;
  return active && plan.epoch === loginEpoch && from.token === plan.sourceToken && to.token === plan.targetToken &&
    to.node.value === plan.node && to.share.value === plan.share && to.path === plan.path &&
    from.identity === plan.sourceIdentity && to.identity === plan.identity && Number(byId("copy-rate").value) === plan.rate;
}

function clearCopyRecovery() {
  copyRecovery = null;
  byId("copy-recovery").hidden = true;
  byId("copy-recovery-path").textContent = "";
  byId("copy-recovery-message").textContent = "";
}

async function keyedCopyRequest(plan, item) {
  const {directory = false, ...selection} = item;
  const key = Array.from(crypto.getRandomValues(new Uint8Array(32)), byte => byte.toString(16).padStart(2,"0")).join("");
  const encoded = new TextEncoder().encode("ntm-copy-request-v1\n" + plan.identity + "\n" + key);
  const id = Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",encoded)), byte => byte.toString(16).padStart(2,"0")).join("");
  const body = {source:selection,directory,target_node:plan.node,target_share:plan.share,target_path:plan.path,
    expected_source_identity:plan.sourceIdentity,request_key:key,...(plan.rate ? {max_bytes_per_second:plan.rate} : {})};
  return {body,id,identity:plan.identity,epoch:plan.epoch};
}

function validateCopyReply(reply, request) {
  const expected = request.body;
  if (!reply?.spec || reply.spec.id !== request.id || reply.spec.upload || reply.spec.target_node !== expected.target_node || reply.spec.target_share !== expected.target_share ||
      (reply.spec.target_path || ".") !== expected.target_path || reply.spec.source?.node !== expected.source.node || reply.spec.source?.share !== expected.source.share ||
      reply.spec.source?.path !== expected.source.path || reply.spec.name !== expected.source.path.split("/").at(-1) || Boolean(reply.spec.directory) !== expected.directory ||
      reply.spec.expected_source_identity !== expected.expected_source_identity || (reply.spec.max_bytes_per_second || 0) !== (expected.max_bytes_per_second || 0)) {
    throw new Error("복사 응답이 원래 요청의 ID·원본·대상과 다릅니다. 작업 기록을 확인하세요.");
  }
}

function showCopyRecovery(request, message) {
  copyRecovery = request;
  const body = request.body;
  byId("copy-recovery-path").textContent = body.source.node + " / " + body.source.share + " / " + body.source.path + " → " +
    body.target_node + " / " + body.target_share + " / " + (body.target_path === "." ? "" : body.target_path + "/") + body.source.path.split("/").at(-1);
  byId("copy-recovery-message").textContent = message;
  byId("copy-recovery").hidden = false;
}

async function recoverCopyRequest() {
  if (!active || copyPending || uploadPending || !copyRecovery) return;
  const request = copyRecovery;
  copyPending = true; copyAbort = new AbortController(); updateCopy();
  try {
    const reply = await api("/api/jobs",request.body,copyAbort.signal,{"X-NTM-Target-Identity":request.identity});
    validateCopyReply(reply,request);
    if (active && request.epoch === loginEpoch && copyRecovery === request) {
      clearCopyRecovery();
      notice.textContent = "같은 요청의 작업 " + request.id.slice(0,12) + "을 확인했습니다. 일시정지 상태라면 작업 기록에서 이어받기를 선택하세요.";
    }
  } catch (error) {
    if (active && request.epoch === loginEpoch && copyRecovery === request) byId("copy-recovery-message").textContent = error.message + " 자동 재시도하지 않았습니다.";
  } finally {
    copyPending = false; copyAbort = null; updateCopy();
    if (active) await refreshJobs();
  }
}

byId("copy-retry").addEventListener("click",recoverCopyRequest);
byId("copy-dismiss").addEventListener("click",()=>{ if (!copyPending) { clearCopyRecovery(); updateCopy(); } });

async function submitCopyPlan(plan) {
  if (!copyViewUnchanged(plan) || copyPending) { clearCopyPlan(); return; }
  clearCopyPlan();
  copyPending = true; copyAbort = new AbortController(); updateCopy();
  let registered = 0;
  let attempted = "";
  let request = null;
  try {
    for (const item of plan.items) {
      if (!copyViewUnchanged(plan)) throw new Error("파일 창 또는 로그인 상태가 바뀌어 후속 등록을 중단했습니다.");
      attempted = item.path;
      const candidate = await keyedCopyRequest(plan,item);
      if (!copyViewUnchanged(plan)) throw new Error("파일 창 또는 로그인 상태가 바뀌어 후속 등록을 중단했습니다.");
      request = candidate;
      const reply = await api("/api/jobs",request.body,copyAbort.signal,{"X-NTM-Target-Identity":plan.identity});
      validateCopyReply(reply,request);
      request = null;
      ++registered;
      if (plan.epoch === loginEpoch) notice.textContent = "복사 등록 " + registered + " / " + plan.items.length + "개";
    }
    if (plan.epoch === loginEpoch) notice.textContent = plan.items.length === 1 ? "복사 작업을 등록했습니다." : plan.items.length + "개 복사 작업을 대기열에 등록했습니다.";
  } catch (error) {
    if (request && plan.epoch === loginEpoch && active && (!error.status || error.status >= 500)) showCopyRecovery(request,error.message);
    if (plan.epoch === loginEpoch && active) notice.textContent = "등록 확인 " + registered + " / " + plan.items.length + "개 · " + attempted + "에서 중단했습니다. " +
      error.message + " 현재 항목의 등록 여부를 작업 기록에서 확인하세요. 이후 항목은 등록하지 않았고, 이미 등록된 작업은 계속합니다.";
  } finally {
    copyPending = false; copyAbort = null;
    if (plan.epoch === loginEpoch && (plan.items.length > 1 || registered !== plan.items.length)) { clearFileSelection(plan.from); updateSelection(plan.from); }
    updateCopy();
    if (active) await refreshJobs();
  }
}

function copyPlanFor(items, from, to) {
  return {items,node:to.node.value,share:to.share.value,path:to.path,from,to,
    sourceToken:from.token,targetToken:to.token,epoch:loginEpoch,rate:Number(byId("copy-rate").value),sourceIdentity:from.identity,identity:to.identity};
}

async function prepareCopy(plan) {
  if (!copyViewUnchanged(plan) || copyPending || uploadPending || copyRecovery || plan.from.pageLoading ||
      !/^[a-f0-9]{64}$/.test(plan.sourceIdentity) || !writablePane(plan.to) || !plan.items.length) return;
  const names = plan.items.map(item=>item.path.split("/").at(-1));
  if (new Set(names).size !== names.length) { notice.textContent = "선택한 항목에 같은 저장 이름이 있습니다. 항목을 나누거나 다른 대상 폴더를 사용하세요."; return; }
  copyPending = true; copyAbort = new AbortController(); updateCopy();
  try {
    const identity = await api(pathURL("/api/uploads/target",{node:plan.node}),undefined,copyAbort.signal);
    if (!copyViewUnchanged(plan)) return;
    if (identity.node !== plan.node || identity.receiver_identity !== plan.identity) throw new Error("대상 서버의 등록 정보가 바뀌었습니다. 파일 목록을 새로고침하세요.");
  } catch (error) { if (plan.epoch === loginEpoch) notice.textContent = error.name === "AbortError" ? "복사 등록 준비를 중단했습니다." : error.message; return; }
  finally { copyPending = false; copyAbort = null; updateCopy(); }
  if (plan.items.length === 1) { await submitCopyPlan(plan); return; }
  copyPlan = plan;
  byId("copy-destination").textContent = plan.items.length + "개 → " + plan.node + " / " + plan.share + " / " + (plan.path === "." ? "" : plan.path) + " · 속도 " + (plan.rate ? size(plan.rate) + "/s" : "제한 없음");
  byId("copy-preview").replaceChildren(...plan.items.map(item=>element("li",(item.directory ? "폴더 · " : "파일 · ")+item.path)));
  byId("copy-confirmation").hidden = false;
  byId("copy-confirm").focus();
}
copyButton.addEventListener("click", () => {
  if (!copyButton.disabled) void prepareCopy(copyPlanFor([...source.selected.values()].map(item=>({...item.selection})),source,target));
});
byId("copy-to-source").addEventListener("click", () => {
  if (!byId("copy-to-source").disabled) void prepareCopy(copyPlanFor([...target.selected.values()].map(item=>({...item.selection})),target,source));
});
byId("copy-cancel").addEventListener("click",clearCopyPlan);
byId("copy-rate").addEventListener("change",clearCopyPlan);
byId("copy-stop").addEventListener("click",()=>copyAbort?.abort());
byId("copy-confirm").addEventListener("click",()=>{ if (copyPlan) submitCopyPlan(copyPlan); });
byId("select-visible").addEventListener("click",()=>{
  if (byId("select-visible").disabled) return;
  source.selected = new Map(source.visibleEntries.map(item=>[item.selection.path,item]));
  source.anchor = null; updateSelection(source);
});
byId("clear-selection").addEventListener("click",()=>{ if (!paneLocked(source)) { clearFileSelection(source); updateSelection(source); } });
byId("select-visible-target").addEventListener("click",()=>{
  if (byId("select-visible-target").disabled) return;
  target.selected = new Map(target.visibleEntries.map(item=>[item.selection.path,item]));
  target.anchor = null; updateSelection(target);
});
byId("clear-selection-target").addEventListener("click",()=>{ if (!paneLocked(target)) { clearFileSelection(target); updateSelection(target); } });
function downloadFrom(panel) {
  if (!active || paneLocked(panel) || panel.pageLoading || !panel.selection || panel.selection.directory || !/^[a-f0-9]{64}$/.test(panel.identity)) return;
  const link = document.createElement("a");
  link.href = pathURL("/api/download", {...panel.selection,source_identity:panel.identity});
  link.download = panel.selection.path.split("/").at(-1);
  document.body.append(link);
  link.click();
  link.remove();
  notice.textContent = "PC에 저장을 시작했습니다. 브라우저의 다운로드 목록에서 확인할 수 있습니다.";
}
byId("download").addEventListener("click", () => downloadFrom(source));
byId("download-target").addEventListener("click", () => downloadFrom(target));

function hashUploadFile(file, signal, epoch) {
  return new Promise((resolve, reject) => {
    const worker = new Worker("/upload-hash-worker.js", {type:"module"});
    const abort = () => { cleanup(); reject(new DOMException("Upload stopped", "AbortError")); };
    const cleanup = () => { worker.terminate(); signal.removeEventListener("abort", abort); };
    if (signal.aborted) { abort(); return; }
    signal.addEventListener("abort", abort, {once:true});
    worker.onerror = () => { cleanup(); reject(new Error("파일 해시 계산기를 시작할 수 없습니다.")); };
    worker.onmessage = ({data}) => {
      if (data.error) { cleanup(); reject(new Error(data.error)); }
      else if (data.sha256) { cleanup(); resolve(data.sha256); }
      else if (active && epoch === loginEpoch) byId("upload-status").textContent = "보낼 파일을 확인하는 중 · " + Math.floor(data.bytes / Math.max(1,file.size) * 100) + "%";
    };
    worker.postMessage(file);
  });
}
function validateUploadReply(item, destination, file, digest) {
  if (!item?.spec?.upload || !/^[a-f0-9]{64}$/.test(item.spec.id) || item.spec.target_node !== destination.node ||
      item.spec.target_share !== destination.share || (item.spec.target_path || ".") !== destination.path || item.spec.name !== destination.name ||
      item.receiver_identity !== destination.receiverIdentity || item.source_meta?.sha256 !== digest || item.source_meta?.size !== file.size || !Number.isSafeInteger(item.bytes) || item.bytes < 0 || item.bytes > file.size) {
    throw new Error("업로드 응답이 선택한 파일·대상과 다릅니다. 자동 재시도하지 않았습니다.");
  }
  if (Date.parse(item.source_meta.modified_at) !== file.lastModified) throw new Error("수신 응답의 수정 시각이 선택한 PC 파일과 다릅니다. 부분 파일을 보존했습니다.");
}
byId("upload-file").addEventListener("change", () => {
  byId("upload-name").value = byId("upload-file").files[0]?.name || "";
  byId("upload-rename").checked = false;
  byId("upload-name-label").hidden = true;
  updateCopy();
});
byId("upload-pane").addEventListener("change",updateCopy);
byId("upload-rename").addEventListener("change",()=>{
  byId("upload-name-label").hidden = !byId("upload-rename").checked;
  if (byId("upload-rename").checked) byId("upload-name").focus();
  else byId("upload-name").value = byId("upload-file").files[0]?.name || "";
});
byId("upload-stop").addEventListener("click", () => uploadAbort?.abort());
byId("upload-form").addEventListener("submit", async event => {
  event.preventDefault();
  if (!active || uploadPending || byId("upload-start").disabled) return;
  const file = byId("upload-file").files[0];
  if (!file || !Number.isSafeInteger(file.size) || file.size > 64 * 1024 ** 3) { byId("upload-status").textContent = "파일 크기는 최대 64 GB입니다."; return; }
  const chosenPane = byId("upload-pane").value === "source" ? source : target;
  const destination = {node:chosenPane.node.value,share:chosenPane.share.value,path:chosenPane.path,
    name:byId("upload-rename").checked ? byId("upload-name").value : file.name,receiverIdentity:chosenPane.identity};
  if (!destination.name.trim()) { byId("upload-status").textContent = "다른 이름으로 저장하려면 새 파일 이름을 입력하세요."; return; }
  uploadPane = chosenPane; uploadPending = true;
  const epoch = loginEpoch;
  const controller = uploadAbort = new AbortController();
  let current = null;
  let complete = false;
  updateCopy();
  try {
    const targetIdentity = await api(pathURL("/api/uploads/target", {node:destination.node}), undefined, controller.signal);
    if (targetIdentity.node !== destination.node || targetIdentity.receiver_identity !== destination.receiverIdentity) throw new Error("대상 서버의 등록 정보가 바뀌었습니다. 파일 목록을 새로고침하세요.");
    byId("upload-status").textContent = "보낼 파일을 확인하고 있습니다. 저장할 NAS: " + nodeLabel(destination.node);
    const digest = await hashUploadFile(file, controller.signal, epoch);
    if (controller.signal.aborted) throw new DOMException("Upload stopped", "AbortError");
    byId("upload-status").textContent = "이전에 보낸 부분이 있는지 확인하고 있습니다.";
    current = await api("/api/uploads/begin", {target_node:destination.node,target_share:destination.share,target_path:destination.path,
      name:destination.name,size:file.size,sha256:digest,modified_at:new Date(file.lastModified).toISOString(),receiver_identity:destination.receiverIdentity}, controller.signal);
    validateUploadReply(current,destination,file,digest);
    for (let offset = current.bytes; offset < file.size;) {
      const buffer = await file.slice(offset, offset + 1048576).arrayBuffer();
      try {
        const chunkHash = Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",buffer)),byte => byte.toString(16).padStart(2,"0")).join("");
        const response = await fetch(pathURL("/api/uploads/chunk", {node:destination.node,id:current.spec.id,offset,sha256:chunkHash,receiver:destination.receiverIdentity}),
          {method:"POST",headers:{"Content-Type":"application/octet-stream"},body:buffer,signal:controller.signal});
        const reply = await response.json();
        if (!response.ok) { if (response.status === 401) showLogin(); throw new Error(reply.error || "청크 수신 결과를 확인할 수 없습니다."); }
        validateUploadReply(reply,destination,file,digest);
        if (reply.bytes !== offset + buffer.byteLength) throw new Error("청크 수신 위치가 일치하지 않습니다. 다시 파일을 선택해 검증하세요.");
        current = reply; offset = current.bytes;
        byId("upload-status").textContent = "파일 보내는 중 · " + size(offset) + " / " + size(file.size) + " · " + nodeLabel(destination.node);
      } finally { new Uint8Array(buffer).fill(0); }
    }
    byId("upload-status").textContent = "파일을 모두 보냈습니다. 내용이 같은지 마지막으로 확인하고 있습니다.";
    const result = await api("/api/uploads/finish", {target_node:destination.node,id:current.spec.id,receiver_identity:destination.receiverIdentity},controller.signal);
    validateUploadReply(result,destination,file,digest);
    if (result.state !== "complete" || result.bytes !== file.size || result.received_sha256 !== digest) throw new Error("파일 확정 결과를 작업 목록에서 확인하세요.");
    complete = true;
    if (active && epoch === loginEpoch) { byId("upload-status").textContent = "파일 저장 완료 · 파일 내용과 수정한 날짜를 확인했습니다."; await listFiles(chosenPane); }
  } catch(error) {
    if (active && epoch === loginEpoch) byId("upload-status").textContent = error.name === "AbortError" ? "요청을 중단했습니다. 작업 목록과 수신 위치를 확인하세요." : error.message;
  } finally {
    if (!complete && current && active && epoch === loginEpoch) { try { await api(pathURL("/api/jobs/action",{node:destination.node}),{id:current.spec.id,action:"pause"},undefined,{"X-NTM-Target-Identity":destination.receiverIdentity}); } catch {} }
    if (uploadAbort === controller) {
      uploadPending = false; uploadAbort = null; uploadPane = null;
      updateCopy();
      if (active && epoch === loginEpoch) await refreshJobs();
    }
  }
});
byId("logout").addEventListener("click", async () => {
  copyAbort?.abort(); clearCopyPlan();
  try {
    await api("/api/logout", {});
    showLogin();
  } catch (error) {
    notice.textContent = error.message;
  }
});
function openFolderForm(panel) {
  if (!active || folderPending || copyPending || uploadPending || !writablePane(panel)) return;
  folderTarget = { panel, node: panel.node.value, share: panel.share.value, path: panel.path, identity:panel.identity };
  panel.root.querySelector(".file-columns").before(byId("folder-form"));
  byId("folder-name").value = "";
  byId("folder-form").hidden = false;
  updateCopy();
  byId("folder-name").focus();
}
byId("new-folder").addEventListener("click", () => openFolderForm(target));
byId("new-folder-source").addEventListener("click", () => openFolderForm(source));
function cancelFolderForm() {
  if (folderPending || !folderTarget) return;
  const panel = folderTarget.panel;
  folderTarget = null;
  byId("folder-name").value = "";
  byId("folder-form").hidden = true;
  updateCopy();
  byId(panel === source ? "new-folder-source" : "new-folder").focus();
}
byId("folder-cancel").addEventListener("click", cancelFolderForm);
byId("folder-form").addEventListener("keydown", event => {
  if (event.key !== "Escape" || folderPending) return;
  event.preventDefault();
  event.stopPropagation();
  cancelFolderForm();
});
byId("folder-form").addEventListener("submit", async event => {
  event.preventDefault();
  if (!active || folderPending || copyPending || uploadPending || !folderTarget || !writablePane(folderTarget.panel)) return;
  const {identity,panel,...chosenTarget} = folderTarget;
  const epoch = loginEpoch;
  const request = { ...chosenTarget, name: byId("folder-name").value };
  folderPending = true;
  updateCopy();
  try {
    const created = await api("/api/folders", request, undefined, {"X-NTM-Target-Identity":identity});
    if (!active || epoch !== loginEpoch) return;
    notice.textContent = request.node + " / " + request.share + " / " + created.path + " 폴더를 만들었습니다.";
    byId("folder-name").value = "";
    folderTarget = null;
    byId("folder-form").hidden = true;
    if (panel.node.value === request.node && panel.share.value === request.share && panel.path === request.path && panel.identity === identity) {
      await listFiles(panel);
    }
  } catch (error) {
    if (active && epoch === loginEpoch) notice.textContent = error.message;
  } finally {
    folderPending = false;
    updateCopy();
  }
});
byId("refresh").addEventListener("click", () => { refreshJobs(); listFiles(target); });
setInterval(refreshJobs, 1600);
openWorkspace().catch(() => showLogin()).finally(() => {
  byId("sign-in").querySelector("button").disabled = false;
});

