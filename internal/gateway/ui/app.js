import { el, all, node, stack, tile, icon, button, pairs, row, empty, press, copy, options,
  toast, date, time, region, number, tokens, credits, factor } from "./ui.js";
import { overview } from "./chart.js";
import { initSamples, setModels, sampleModel, modelOptions } from "./samples.js";

let data, accounts, page, grant = "", refreshID = 0, accountsID = 0;
const modal = el("modal");
const links = all("nav a");
const phone = matchMedia("(max-width: 800px)");
const catalogs = new Map();
const alias = id => data.managed_keys.find(item => item.id === id)?.name ?? id;
const values = list => list?.length ? list.join("，") : "全部";
const ready = () => !el("dashboard").hidden;

async function api(path, payload, method = payload ? "POST" : "GET") {
  const response = await fetch("./admin/" + path, {
    method, cache: "no-store", redirect: "error",
    headers: { "X-Qoder-Dashboard": "1", ...(payload && {"Content-Type": "application/json"}) },
    body: payload && JSON.stringify(payload),
  });
  const result = await response.json();
  if (response.status === 401 && result.error === "invalid admin key") {
    if (ready()) location.replace(location.pathname + "?login=expired");
    return null;
  }
  if (!response.ok) throw Error(result.error || "HTTP " + response.status);
  return result;
}

const errorText = e => e instanceof TypeError ? "无法连接网关，请检查网络和服务状态。" : e.message;
async function act(b, task) {
  if (b.disabled) return;
  b.disabled = true;
  b.setAttribute("aria-busy","true");
  const dialog = modal.open;
  if (dialog) el("modal-error").textContent = "";
  try { await task(); }
  catch (e) {
    if (dialog && modal.open) el("modal-error").textContent = errorText(e);
    else toast(errorText(e));
  } finally {
    b.disabled = false;
    b.removeAttribute("aria-busy");
  }
}

function show(id, title) {
  for (const form of all("#modal > form, #details")) form.hidden = form.id !== id;
  el("dialog-title").textContent = title;
  el("modal-error").textContent = "";
  el("close").hidden = id === "created";
  if (!modal.open) modal.showModal();
  el(id).querySelector("input:not([hidden]),select,button")?.focus();
}
modal.oncancel = e => {
  if (!el("created").hidden || modal.querySelector('[aria-busy="true"]')) e.preventDefault();
};
el("close").onclick = el("cancel").onclick = () => {
  if (!modal.querySelector('[aria-busy="true"]')) modal.close();
};
modal.onclose = () => {
  el("secret").value = el("pat").value = grant = "";
  el("grant-url").removeAttribute("href");
  el("grant").hidden = true;
  el("toast").hidden = true;
  el("details").replaceChildren();
};
function submit(id, task) {
  el(id).onsubmit = e => {
    e.preventDefault();
    void act(e.submitter || el(id).querySelector(".primary"), task);
  };
}

function drawer(open) {
  el("menu").setAttribute("aria-expanded", open);
  el("sidebar").classList.toggle("open", open);
  el("shade").hidden = !open;
  el("workspace").inert = open;
  el("sidebar").inert = phone.matches && !open;
  if (open) el("search").focus();
}
el("menu").onclick = () => drawer(el("shade").hidden);
el("shade").onclick = () => drawer(false);
phone.onchange = () => drawer(false);
document.addEventListener("keydown", e => {
  if (!ready() || modal.open) return;
  if (e.key === "Escape" && !el("shade").hidden) { drawer(false); el("menu").focus(); }
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
    e.preventDefault();
    if (phone.matches) drawer(true);
    el("search").select();
  }
});
el("search").oninput = () => {
  const term = el("search").value.trim().toLowerCase();
  for (const a of links) a.hidden = !(a.textContent + a.dataset.tags).toLowerCase().includes(term);
  for (const group of all("nav > div")) group.hidden = !group.querySelector("a:not([hidden])");
  el("no-matches").hidden = links.some(a => !a.hidden);
};
el("search").onkeydown = e => {
  if (e.key === "Enter") links.find(a => !a.hidden)?.click();
};

function navigate() {
  if (!ready()) return;
  const active = links.find(a => a.hash === location.hash) || links[0];
  page = active.hash.slice(1);
  for (const link of links) {
    if (link === active) link.setAttribute("aria-current", "page");
    else link.removeAttribute("aria-current");
    el(link.hash.slice(1)).hidden = link !== active;
  }
  el("page-title").textContent = active.textContent;
  document.title = active.textContent + " · Qoder2API Hub";
  el("search").value = "";
  el("search").oninput();
  drawer(false);
  el("workspace").scrollTop = 0;
  el("workspace").focus({preventScroll:true});
  if (page === "models" || page === "api") void loadCatalog();
}
window.onhashchange = navigate;
for (const a of all("a[href^='#']")) a.onclick = e => {
  e.preventDefault();
  if (location.hash !== a.hash) history.pushState(null, "", a.hash);
  navigate();
};

el("reveal").onclick = () => {
  const hidden = el("admin-key").type === "password";
  el("admin-key").type = hidden ? "text" : "password";
  el("reveal").replaceChildren(icon(hidden ? "hide" : "eye"));
  el("reveal").setAttribute("aria-label", hidden ? "隐藏密钥" : "显示密钥");
};
el("login").onsubmit = () => {
  el("admin-key").type = "password";
  el("admin-key").value = el("admin-key").value.trim();
};
async function boot() {
  const login = new URLSearchParams(location.search).get("login");
  if (login) history.replaceState(null, "", location.pathname + location.hash);
  try {
    if (login !== "invalid") data = await api("status");
  } catch (e) {
    el("login-error").textContent = errorText(e);
  }
  if (!data) {
    const messages = {
      invalid:"用户名或管理密钥不正确，请重试。",
      expired:"登录已失效，请重新登录。",
      ok:"未能建立登录会话，请检查浏览器是否允许 Cookie。",
    };
    if (!el("login-error").textContent) el("login-error").textContent = messages[login] || "";
    el("welcome").hidden = false;
    return;
  }
  initSamples(data.config);
  const realm = data.native_qoder ? data.default_realm : "";
  el("sample-realm").value = realm;
  selectRegion(realm || "cn");
  el("welcome").remove();
  el("dashboard").hidden = false;
  render();
  navigate();
  await loadAccounts();
}
el("logout").onclick = () => act(el("logout"),async () => {
  await api("logout",{});
  location.replace(location.pathname + "?login=out");
});
window.addEventListener("pageshow", e => { if (e.persisted) location.reload(); });

async function refresh(background = false) {
  const version = ++refreshID;
  el("refresh").disabled = true;
  try {
    const result = await api("status");
    if (version !== refreshID || background && (modal.open || !["overview","accounts"].includes(page))) return;
    data = result;
    render();
    if (!background) catalogs.clear();
    if (page === "models" || page === "api") void loadCatalog();
    await loadAccounts();
  } catch (e) {
    if (version !== refreshID) return;
    el("failure").textContent = errorText(e);
    el("connection").textContent = "连接异常";
    el("connection").closest(".server").classList.add("offline");
  } finally {
    if (version === refreshID) el("refresh").disabled = false;
  }
}
el("refresh").onclick = () => refresh();
setInterval(() => {
  if (ready() && !document.hidden && ["overview","accounts"].includes(page) && !modal.open &&
      !el("refresh").disabled && !document.querySelector('[aria-busy=true], #glance:focus-within, #account-list:focus-within')) {
    void refresh(true);
  }
}, 30000);
el("reload").onclick = () => act(el("reload"), async () => {
  await api("reload", {});
  el("decision").replaceChildren();
  await refresh();
  toast("配置已重新载入");
});

function render() {
  const {config:cfg, runtime:run} = data;
  el("failure").textContent = data.credit_error ? "积分文件无法读写，推理已暂停。请检查配置目录中的 .credits.local.json 文件。" : "";
  el("connection").textContent = "网关在线";
  el("connection").closest(".server").classList.remove("offline");
  el("host").textContent = cfg.listen;
  el("last-update").textContent = time(run.now) + " 更新";
  el("version").textContent = run.go + " · " + run.os + "/" + run.arch;
  pairs("runtime", [
    ["配置文件",cfg.source], ["生效版本",cfg.revision], ["启动时间",date(run.started_at)],
    ["推理监听",cfg.listen], ["管理监听",cfg.admin_listen], ["看板路径",cfg.admin_path],
    ["密钥文件",cfg.secrets_file || "进程环境变量"], ["托管密钥",cfg.source + ".keys.local.json"],
    ["最大并发",cfg.max_inflight], ["请求体上限",cfg.max_body_mib + " MiB"], ["请求时限",cfg.request_timeout],
    ["积分文件",cfg.source + ".credits.local.json"], ["管理凭证来源",cfg.admin_key_env],
    ["已结束请求",run.requests + " 次，失败或中断 " + run.errors + " 次"],
  ]);
  overview(data);
  renderKeys();
  renderLogs();
  renderRules();
}

function meter(label, used, total, note) {
  const value = stack(label, note);
  value.classList.add("credit-meter");
  if (total != null && used != null) {
    const bar = node("progress","");
    bar.max = total || 1;
    bar.value = total ? Math.min(used,total) : 1;
    bar.setAttribute("aria-label",label);
    if (used >= total) value.classList.add("exhausted");
    value.insertBefore(bar,value.lastChild);
  }
  return value;
}

function keyMeter(k) {
  const {limit,spent=0,unsettled} = data.key_credits[k.id] || {};
  const label = "已用 " + number(spent) + (limit == null ? "" : " / " + number(limit)) + " 积分";
  const note = limit == null ? "不限额" : unsettled ? "未收到结算，请核对" : limit === 0 ? "推理已暂停" :
    spent >= limit ? "已达上限" : "剩余 " + number(limit-spent) + " 积分";
  return meter(label,spent,limit,note);
}
const readLimit = id => el(id).value === "" ? null : el(id).valueAsNumber;
el("reset-spend").onchange = () => { el("reset-note").hidden = !el("reset-spend").checked; };
function editLimit(k) {
  el("budget").reset();
  el("reset-note").hidden = true;
  el("budget-current").replaceChildren(keyMeter(k));
  el("credit-limit").value = data.key_credits[k.id]?.limit ?? "";
  show("budget","积分设置 · " + (k.name || k.id));
  submit("budget",async () => {
    await api("keys/" + encodeURIComponent(k.id) + "/credits",{
      credit_limit:readLimit("credit-limit"), reset:el("reset-spend").checked,
    });
    modal.close();
    await refresh();
    toast("积分设置已更新");
  });
}

function tokenDetail(label, stats, suffix = "") {
  const value = tokens(stats) + suffix;
  if (!stats?.inputs && !stats?.outputs) return value;
  const b = button(value, "", () => {
    const reported = stats.cache_read + stats.cache_write + stats.uncached_input;
    const rows = [
      ["统计范围", "本次运行 · " + number(stats.requests) + " 次请求"],
      ["累计 Token", tokens(stats)],
      ["输入（含缓存）", number(stats.inputs ? stats.input : null)],
      ["输出（含思考）", number(stats.outputs ? stats.output : null)],
      ["其中思考", number(stats.reasoning_reports ? stats.reasoning_tokens : null)],
      ["上报缓存明细", number(stats.cache_reports) + " / " + number(stats.inputs) + " 次输入"],
    ];
    if (stats.cache_reports) {
      rows.push(["缓存读取",number(stats.cache_read)],["未命中输入",number(stats.uncached_input)]);
      if (stats.cache_write) rows.push(["缓存写入",number(stats.cache_write)]);
      if (reported) rows.push(["输入命中率",number(+(stats.cache_read*100/reported).toFixed(2))+"%"]);
      if (stats.cache_reports === stats.inputs && stats.inputs === stats.outputs) {
        rows.push(["未命中输入 + 输出",number(stats.uncached_input + stats.output)]);
      }
    }
    rows.push(["上游回传积分",credits(stats)]);
    pairs("details",rows);
    show("details",label + " · Token 明细");
  }, "token-detail");
  b.title = "查看 " + label + " 的 Token 明细";
  b.setAttribute("aria-label",b.title+"，"+value);
  return b;
}

function renderKeys() {
  const list = el("keys");
  list.replaceChildren();
  const entries = [...data.managed_keys].reverse().concat(data.config.keys);
  if (!entries.length) list.append(node("div","item",tile("key"),stack("还没有 API 密钥","创建一把密钥后，即可在客户端调用网关。")));
  for (const k of entries) {
    const stats = data.usage.by_key?.[k.id];
    const template = k.template && !(data.config.default_policy && k.template === "personal") ? " · " + k.template : "";
    const desc = k.name ? "sk-hub-••••" + k.suffix + template : k.secret_env;
    const title = stack(k.name || k.id, desc);
    if (k.name) title.title = k.id + "　创建于 " + date(k.created_at);
    const usage = stack(number(stats?.requests || 0) + " 次请求",tokenDetail(k.name || k.id,stats," Token"));
    usage.title = "本次运行";
    const end = k.name ? button("撤销", "", () => {
      el("revoke-message").textContent = "确定撤销「" + k.name + "」？所有使用它的新请求将立即被拒绝，撤销后无法恢复。";
      show("revoke","撤销密钥");
      submit("revoke",async () => {
        await api("keys/" + encodeURIComponent(k.id), null, "DELETE");
        modal.close();
        await refresh();
        toast("密钥已撤销");
      });
    }, "quiet remove") : node("small", "source", "配置文件");
    const actions = node("div","actions",button("限额","",()=>editLimit(k),"quiet edit-limit"),end);
    list.append(node("div", "item key-row", tile("key"), title, usage, keyMeter(k), actions));
  }
  const previous = el("preview-key").value;
  options("preview-key",entries.map(k => [k.id,k.name || k.id]));
  if (previous !== el("preview-key").value) el("decision").replaceChildren();
  el("preview").querySelector("button").disabled = !entries.length;
  const templates = data.config.keys.map(k => [k.id]);
  if (data.config.default_policy) templates.unshift(["","默认路由"]);
  options("template",templates);
  el("template-label").hidden = templates.length === 1 && !templates[0][0];
}
el("new-key").onclick = () => { el("create").reset(); show("create","创建 API 密钥"); };
submit("create",async () => {
  const limit = readLimit("new-limit");
  const result = await api("keys",{name:el("label").value.trim(),template:el("template").value,credit_limit:limit});
  el("secret").value = result.secret;
  show("created","密钥已创建");
  el("secret").select();
  data.managed_keys.push(result.key);
  data.key_credits[result.key.id] = {limit,spent:0};
  renderKeys();
  el("preview-key").value = result.key.id;
  el("decision").replaceChildren();
});
el("copy-key").onclick = () => copy(el("secret").value,el("secret"));
el("saved").onclick = () => { el("secret").value = ""; modal.close(); };
el("created").onsubmit = e => e.preventDefault();

const quotaAttempts = new Map(), quotaErrors = new Map(), syncing = new Set();
function quotaMeter(q, prefix = "") {
  const limit = q.unlimited ? "不限" : number(q.total);
  const note = q.unlimited ? "共享额度不限" : "剩余 " + number(q.remaining) + " 积分";
  return meter(prefix + "已用 " + number(q.used) + " / " + limit + " 积分",q.used,q.total,note);
}
async function syncQuota(id) {
  syncing.add(id);
  quotaAttempts.set(id,Date.now());
  quotaErrors.delete(id);
  try { await api("qoder/account",{id,quota:true}); }
  catch(e) { quotaErrors.set(id,errorText(e)); }
  finally { syncing.delete(id); }
}
async function syncStale(list) {
  const now = Date.parse(data.runtime.now);
  const stale = list.filter(a => a.ready && !syncing.has(a.id) &&
    Date.now()-(quotaAttempts.get(a.id) || 0)>300000 &&
    (!a.quota?.updated_at || (!a.quota.shared && a.quota.total == null) || now-Date.parse(a.quota.updated_at)>300000));
  if (!stale.length) return;
  for (let i=0;i<stale.length;i+=3) {
    await Promise.all(stale.slice(i,i+3).map(a=>syncQuota(a.id)));
  }
  await loadAccounts(false);
}

function accountItem(a, compact) {
  const states = {disabled:"已停用", cooldown:"冷却中", authorization_required:"需要授权"};
  const stats = data.usage.by_account?.[a.id];
  const label = a.name || a.id;
  const description = [region(a.realm),a.group,a.source].filter(Boolean).join(" · ");
  const avatar = node("span", "avatar", Array.from(label)[0].toUpperCase());
  const name = stack(label, description);
  const status = node("span", "badge" + (a.ready ? " ok" : ""), a.ready ? "可调度" : states[a.issue] || a.issue);
  const q = a.quota;
  const hasOwn = q && [q.total,q.used,q.remaining].some(n=>n!=null);
  const balance = hasOwn ? quotaMeter(q) : q?.shared ? quotaMeter(q.shared,"共享 · ") :
    stack(a.balance == null ? "暂无额度数据" : "剩余 " + number(a.balance) + " 积分",a.enabled ? "在账号管理中同步" : "账号已停用");
  const stamp = q?.updated_at || a.balance_at;
  balance.title = stamp ? "额度更新于 " + date(stamp) : "尚未同步";
  if (syncing.has(a.id)) balance.append(node("small","","正在同步…"));
  else if (quotaErrors.has(a.id)) balance.append(node("small","sync-warning","同步失败 · " + (stamp ? "保留上次数据" : "请重试")));
  const toggle = button((a.enabled ? "停用" : "启用") + " " + label, "", b => changeAccount(b,{id:a.id,enabled:!a.enabled}), "switch");
  toggle.textContent = "";
  toggle.setAttribute("role","switch");
  toggle.setAttribute("aria-checked", a.enabled);
  const line = node("div", "item account", avatar, name, status, balance, toggle);
  if (compact) return line;
  const refreshCredential = button("刷新凭证","refresh", b => changeAccount(b,{id:a.id,refresh:true}),"quiet");
  const getQuota = button("同步额度","refresh",b=>act(b,async()=>{
    if (syncing.has(a.id)) return;
    await syncQuota(a.id);
    await loadAccounts(false);
    toast(quotaErrors.get(a.id) || "额度已更新");
  }),"quiet");
  const extra = node("div","account-meta",
    stack("凭证有效期",date(a.expires_at)), stack("本次运行",tokenDetail(label,stats," Token · "+credits(stats)+" 积分")),
    stack("额度更新时间",date(stamp)), refreshCredential,getQuota);
  if (hasOwn && q.shared) extra.prepend(quotaMeter(q.shared,"共享 · "));
  return node("div","account-detail", line, extra);
}
function changeAccount(b,payload) {
  void act(b, async () => {
    await api("qoder/account", payload);
    await loadAccounts();
    catalogs.clear();
    toast(payload.refresh ? "凭证已刷新" : payload.enabled ? "账号已启用" : "账号已停用");
  });
}
async function loadAccounts(autoSync=true) {
  const version = ++accountsID;
  const enabled = data.native_qoder;
  all("[data-add-account]").forEach(b => b.hidden = !enabled);
  let info = enabled ? "尚未添加 Qoder 账号" : "当前使用 HTTP 上游，请在上游管理账号";
  let result;
  try { result = enabled ? await api("qoder/accounts") : null; }
  catch (e) { info = errorText(e); }
  if (accountsID !== version) return;
  accounts = result;
  const list = accounts?.accounts || [], health = accounts?.health;
  const title = !enabled ? "HTTP 上游" : !accounts ? "读取失败" : !list.length ? "未添加账号" :
    list.length === 1 ? list[0].name || list[0].id : list.length + " 个账号";
  el("profile-avatar").replaceChildren(list.length === 1 ? Array.from(title)[0].toUpperCase() : icon(enabled ? "users" : "server"));
  el("profile-name").textContent = title;
  el("ready").textContent = list.length ? health.accounts_ready + " / " + list.length + " 可调度" : "";
  const strategies = {"round-robin":"轮询","weighted-round-robin":"加权轮询","credit-weighted-round-robin":"额度加权轮询","fill-first":"优先填满"};
  el("account-health").textContent = health ? "调度策略 · " + (strategies[health.schedule.policy.strategy] || "轮询") +
    "　账号目录 · " + health.accounts_dir + (health.skipped_files ? "　未载入 " + health.skipped_files + " 个文件" : "") +
    "。账号额度包含套餐、资源包和专属积分，团队共享池单列。打开概览或账号页时每 5 分钟自动检查可用账号的额度。" : "";
  if (autoSync && ["overview","accounts"].includes(page)) void syncStale(list);
  for (const id of ["glance","account-list"]) {
    const compact = id === "glance";
    const parent = el(id);
    parent.replaceChildren();
    if (!list.length) {
      parent.append(node("div","item",tile("users"),stack(info,accounts ? "可通过浏览器授权或导入 PAT 添加账号。" : "请检查上游连接和配置。")));
      continue;
    }
    for (const item of compact ? list.slice(0,3) : list) parent.append(accountItem(item,compact));
    if (compact) {
      const more = node("a","more",list.length > 3 ? "查看全部 " + list.length + " 个账号" : "管理账号",icon("next"));
      more.href = "#accounts";
      parent.append(more);
    }
  }
}

function enrollmentMode(tab) {
  press(tab);
  const pat = tab === el("methods").lastElementChild;
  el("pat-field").hidden = !pat;
  el("pat").required = pat;
  el("authorize").textContent = pat ? "导入 PAT" : "生成授权链接";
  el("authorize").hidden = false;
  el("vpc-field").hidden = el("enrollment-realm").value !== "cn";
  el("grant").hidden = true;
  el("grant-url").removeAttribute("href");
  el("modal-error").textContent = grant = "";
}
for (const tab of all("#methods button")) tab.onclick = () => enrollmentMode(tab);
el("enrollment-realm").onchange = el("vpc").oninput = () => enrollmentMode(document.querySelector("#methods [aria-pressed=true]"));
for (const b of all("[data-add-account]")) b.onclick = () => {
  el("enrollment").reset();
  el("enrollment-realm").value = data.default_realm;
  enrollmentMode(el("methods").firstElementChild);
  show("enrollment","添加 Qoder 账号");
};
async function enrolled() {
  modal.close();
  catalogs.clear();
  await loadAccounts();
  toast("账号已添加");
}
submit("enrollment",async () => {
  const input = {realm:el("enrollment-realm").value, vpc:el("vpc-field").hidden ? "" : el("vpc").value.trim()};
  if (!el("pat-field").hidden) {
    input.pat = el("pat").value.trim();
    el("pat").value = "";
    await api("qoder/pat",input);
    await enrolled();
    return;
  }
  const login = await api("qoder/authorize",input);
  grant = login.state;
  el("grant-url").href = login.url;
  el("grant-status").textContent = "完成授权后，请检查授权结果。";
  el("grant").hidden = false;
  el("authorize").hidden = true;
});
el("poll-grant").onclick = () => act(el("poll-grant"), async () => {
  const result = await api("qoder/poll",{state:grant});
  if (result.status === "authorized") await enrolled();
  else el("grant-status").textContent = "等待授权，请在 Qoder 页面确认后重试。";
});

let catalogVersion = 0;
function selectRegion(realm) {
  press(all("#regions button").find(b => b.dataset.realm === realm));
}
for (const b of all("#regions button")) b.onclick = () => { press(b); void loadCatalog(); };
el("sample-realm").onchange = () => loadCatalog();
el("filter-model").oninput = () => loadCatalog();

function editModel(m, realm) {
  const opts = modelOptions(m, true);
  options("default-context",opts.windows,String(m.gateway_defaults?.context || 0));
  options("default-effort",opts.efforts,m.gateway_defaults?.effort || "");
  el("default-context-label").hidden = opts.windows.length === 1;
  el("default-effort-label").hidden = opts.efforts.length === 1;
  el("model-scope").textContent = region(realm) + " · " + m.key +
    (m.context_window_default ? "　Qoder 默认窗口 " + m.context_window_default : "") +
    (m.catalog_max_input_tokens ? "　目录原始输入值 " + number(m.catalog_max_input_tokens) : "");
  el("defaults-reset").onclick = () => {
    el("default-context").value = "0";
    el("default-effort").value = "";
  };
  submit("model-settings", async () => {
    await api("models", {realm, key:m.key, context:Number(el("default-context").value), effort:el("default-effort").value});
    catalogs.delete(realm);
    modal.close();
    await loadCatalog();
    toast("已保存 " + m.id + " 的网关默认值");
  });
  show("model-settings",m.id + " 设置");
}

async function loadCatalog() {
  const v = ++catalogVersion;
  const apiPage = page === "api";
  const realm = apiPage ? el("sample-realm").value || data.default_realm : document.querySelector("#regions [aria-pressed=true]").dataset.realm;
  const tip = el("model-tip");
  if (!data.native_qoder) {
    empty("catalog","请使用 Models 请求模板查询 HTTP 上游的可用模型");
    tip.textContent = "当前未配置原生 Qoder 上游，无法读取目录倍率。";
    setModels([]);
    return;
  }
  let items = catalogs.get(realm);
  if (!items) {
    empty("catalog","正在读取模型目录…");
    tip.textContent = "";
    if (apiPage) {
      el("sample").textContent = "";
      el("copy-sample").disabled = true;
      el("check-route").hidden = true;
      el("sample-model").disabled = true;
      el("effort-label").hidden = true;
      el("window-label").hidden = true;
      el("sample-tip").textContent = "正在读取模型目录…";
    }
    try {
      const result = await api("models?realm=" + realm);
      if (v !== catalogVersion) return;
      items = result.models;
      catalogs.set(realm,items);
    } catch (e) {
      if (v !== catalogVersion) return;
      empty("catalog",errorText(e));
      setModels([]);
      toast(errorText(e));
      return;
    }
  }
  el("sample-model").disabled = false;
  if (apiPage) {
    setModels(items);
    return;
  }
  el("catalog").replaceChildren();
  const term = el("filter-model").value.trim().toLowerCase();
  const matches = items.filter(m => (m.id+" "+m.key).toLowerCase().includes(term));
  if (!matches.length) empty("catalog",term ? "没有匹配的模型，请更换关键词" : "该区域暂无启用的模型");
  for (const m of matches) {
    const usage = data.usage.by_model?.[realm + "/" + m.id];
    const effort = m.gateway_defaults?.effort || m.reasoning_default_effort;
    const reasoning = effort === "none" ? "思考关闭" : effort ? "思考 " + effort : (m.reasoning_efforts?.length || m.reasoning) && "推理";
    const title = stack(m.id,[m.key,m.vision && "视觉",reasoning].filter(Boolean).join(" · "));
    const model = node("div","model-name",title,button("复制模型 ID","copy",() => copy(m.id)));
    if (m.context_windows?.length || m.reasoning_efforts?.length) {
      model.append(button("设置 " + m.id,"settings",() => editModel(m, realm)));
    }
    const apply = button("填入模板","",() => {
      el("sample-realm").value = realm;
      if (el("sample-path").value === "/v1/models") el("sample-path").value = "/v1/chat/completions";
      setModels(items,m.id);
      history.pushState(null,"","#api");
      navigate();
      el("sample-path").focus({preventScroll:true});
      el("sample-options").scrollIntoView({block:"center"});
    },"quiet");
    row("catalog", model, m.max_input_tokens ? number(m.max_input_tokens) : "—",factor(m), tokenDetail(m.id,usage),credits(usage),apply);
    const cells = el("catalog").lastElementChild.cells;
    const labels = el("catalog").closest("table").tHead.rows[0].cells;
    for (let i = 1; i <= 4; i++) cells[i].dataset.title = labels[i].textContent;
  }
  tip.textContent = region(realm) + "目录共 " + items.length + " 个已启用模型。点击齿轮设置默认窗口和思考强度，窗口自动取可选最大值。倍率来自 Qoder，Token 和积分仅统计本次运行上游已回传的数据。";
}
const outcomes = {http_complete:"HTTP 响应完整", gateway_error:"网关错误", client_closed:"客户端断开", response_interrupted:"响应中断", stream_error:"流内错误"};
function renderLogs() {
  const term = el("filter-log").value.trim().toLowerCase();
  el("logs").replaceChildren();
  for (const r of data.recent) {
    const name = alias(r.key_id);
    const streamError = r.usage.stream_error;
    if (![r.id,r.model,name,r.key_id,r.status,streamError,r.path,r.upstream].join(" ").toLowerCase().includes(term)) continue;
    const status = node("span","badge " + (r.status < 400 && r.outcome === "http_complete" ? "ok" : "bad"),
      streamError ? "SSE " + streamError : String(r.status));
    const inspect = button("查看请求详情","next",() => {
      pairs("details",[
        ["时间",date(r.time)],["接口",r.path],["模型",r.model || "—"],["密钥",name + (name === r.key_id ? "" : " · " + r.key_id)],
        ["规则 / 版本",(r.route || "—") + " / " + r.revision],["上游 / 尝试",(r.upstream || "—") + " / " + r.attempts],
        ["请求区域",region(r.realm)],["上游区域",r.actual_realm ? region(r.actual_realm) : "未报告"],
        ["账号",r.usage.account],["HTTP 结果",r.status + " · " + (outcomes[r.outcome] || r.outcome) + (streamError ? " " + streamError : "")],
        ["响应头耗时",r.header_ms == null ? "—" : r.header_ms+" ms"],["总耗时",r.elapsed_ms+" ms"],
        ["发送窗口",number(r.usage.context_window)],
        ["思考请求 / 发送",(r.usage.requested_effort || "—")+" / "+(r.usage.sent_effort || "—")],
        ["输入 / 输出",number(r.usage.input)+" / "+number(r.usage.output)],
        ["缓存读 / 写",number(r.usage.cache_read)+" / "+number(r.usage.cache_write)],
        ["未命中输入",number(r.usage.uncached_input)],["输出中含思考",number(r.usage.reasoning_tokens)],
        ["积分",number(r.usage.credits)],
      ]);
      show("details","请求 #" + r.id);
    });
    row("logs",stack(time(r.time),"#"+r.id),stack(r.model || r.path,name),status,
      number(r.usage.input)+" / "+number(r.usage.output),number(r.usage.credits),number(r.elapsed_ms)+" ms",inspect);
  }
  if (!el("logs").children.length) empty("logs",term ? "没有匹配的请求" : "暂无请求，调用 API 后可在这里查看记录。");
}
el("filter-log").oninput = renderLogs;

function renderRules() {
  el("rules").replaceChildren();
  for (const r of data.config.routes) {
    const keys = r.keys?.map(k=>data.config.default_policy && k==="personal" ? "默认路由" : k);
    row("rules",r.id,r.model,values(keys),values(r.endpoints),region(r.realm),r.upstreams.join(" → "));
  }
  options("preview-path", all("#sample-path option").map(o => [o.value]));
  el("upstreams").replaceChildren();
  for (const u of data.config.upstreams) {
    const probe = button("检查状态","activity", b => act(b,async () => {
      const result = await api("probe?id=" + encodeURIComponent(u.id));
      b.textContent = (result.ok ? "可达" : "状态异常") + (result.accounts_ready == null ? "" : " · 可用 " + result.accounts_ready + "/" + result.accounts);
    }),"quiet");
    const description = u.type === "qoder" ? "进程内 Qoder · 账号目录" : u.url + " · " + u.secret_env;
    el("upstreams").append(node("div","item",tile("server"),stack(u.id,description),probe));
  }
}
el("check-route").onclick = () => {
  el("preview-path").value = el("sample-path").value;
  el("preview-realm").value = el("sample-realm").value;
  el("preview-model").value = sampleModel();
  el("preview").oninput();
  history.pushState(null, "", "#routes");
  navigate();
  el("preview-key").focus({preventScroll:true});
  el("preview").scrollIntoView({block:"center"});
};
el("preview").oninput = () => {
  el("decision").replaceChildren();
  el("preview-model").disabled = el("preview-path").value === "/v1/models";
};
submit("preview",async () => {
  const p = await api("preview",{
    key_id:el("preview-key").value,path:el("preview-path").value,
    model:el("preview-model").disabled ? "" : el("preview-model").value,realm:el("preview-realm").value,
  });
  const reasons = {
    no_matching_route:"未匹配路由", unknown_key:"未知密钥", realm_conflicts_with_route:"请求区域与规则冲突",
    route_realm:"路由绑定区域", requested_realm:"按请求指定区域",upstream_auto_realm:"交由上游选区",
  };
  pairs("decision", [["结果",(p.allowed ? "允许 · " : "拒绝 · ") + (reasons[p.reason] || p.reason)],
    ["规则",p.rule],["选区",region(p.realm)],["上游顺序",p.upstreams?.join(" → ")],["配置版本",p.revision]]);
});
void boot();
