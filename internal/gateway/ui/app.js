"use strict";

const el = id => document.getElementById(id);
let key = "";
let authVersion = 0;
let pending = false;
let loginGrant = "";

async function api(path, options = {}) {
  const response = await fetch("." + path, {
    ...options,
    headers: { Authorization: "Bearer " + key, ...options.headers },
    cache: "no-store",
  });
  const json = await response.json();
  if (!response.ok) {
    throw new Error(json.error || "HTTP " + response.status);
  }
  return json;
}

function pairs(parent, values) {
  const fragment = document.createDocumentFragment();
  for (const [label, value] of values) {
    const dt = document.createElement("dt");
    const dd = document.createElement("dd");
    dt.textContent = label;
    dd.textContent = value ?? "—";
    fragment.append(dt, dd);
  }
  parent.replaceChildren(fragment);
}

function row(parent, values) {
  const tr = document.createElement("tr");
  for (const value of values) {
    const td = document.createElement("td");
    if (value instanceof Node) {
      td.append(value);
    } else {
      td.textContent = value ?? "—";
    }
    tr.append(td);
  }
  parent.append(tr);
}

function region(value) {
  return { cn: "国内", intl: "国际" }[value] || "由上游选择";
}

function list(values) {
  return values?.length ? values.join(", ") : "全部";
}

const reasons = {
  no_matching_route: "未匹配路由",
  unknown_key: "未知 Key",
  realm_conflicts_with_route: "请求区域与规则冲突",
  route_realm: "路由绑定区域",
  requested_realm: "按请求指定区域",
  upstream_auto_realm: "交由上游选区",
};
const outcomes = {
  http_complete: "HTTP 已收齐",
  gateway_error: "网关错误",
  client_closed: "客户端断开",
  response_interrupted: "响应中断",
};

function probeButton(upstream) {
  const button = document.createElement("button");
  button.type = "button";
  button.textContent = "读取健康状态";
  button.addEventListener("click", async () => {
    button.disabled = true;
    try {
      const state = await api("/admin/probe?id=" + encodeURIComponent(upstream.id));
      const ready = state.accounts_ready == null ? "" : " · 可用 " + state.accounts_ready + "/" + state.accounts;
      button.textContent = (state.ok ? "可达" : "状态异常") + ready;
    } catch (error) {
      button.textContent = error.message;
    } finally {
      button.disabled = false;
    }
  });
  return button;
}

function render(data) {
  const cfg = data.config;
  const run = data.runtime;
  pairs(el("runtime"), [
    ["配置文件", cfg.source],
    ["生效版本", cfg.revision],
    ["运行环境", run.go + " · " + run.os + "/" + run.arch],
    ["启动时间", new Date(run.started_at).toLocaleString()],
    ["推理监听", cfg.listen],
    ["管理监听", cfg.admin_listen],
    ["看板路径", cfg.admin_path],
    ["密钥文件", cfg.secrets_file ?? "进程环境变量"],
    ["并发", run.inflight + " / " + cfg.max_inflight],
    ["请求体上限", cfg.max_body_mib + " MiB"],
    ["请求时限", cfg.request_timeout],
    ["凭证来源", cfg.keys.map(k => k.id + " ← " + k.secret_env).join("，")],
    ["管理凭证来源", cfg.admin_key_env],
    ["本次运行已结束请求", run.requests + " · " + run.errors + " 个 HTTP 错误或中断"],
  ]);
  el("upstreams").replaceChildren();
  for (const upstream of cfg.upstreams) {
    row(el("upstreams"), [
      upstream.id, upstream.type === "qoder" ? "进程内 Qoder" : upstream.url,
      upstream.secret_env ?? "Qoder 账号目录", probeButton(upstream),
    ]);
  }
  el("qoder-accounts").hidden = !data.native_qoder;
  el("routes").replaceChildren();
  for (const rule of cfg.routes) {
    row(el("routes"), [rule.id, rule.model, list(rule.keys), list(rule.endpoints), region(rule.realm), rule.upstreams.join(" → ")]);
  }
  const select = el("preview-key");
  const previous = select.value;
  select.replaceChildren();
  for (const item of cfg.keys) {
    select.add(new Option(item.id, item.id));
  }
  if (cfg.keys.some(item => item.id === previous)) {
    select.value = previous;
  }
  el("recent").replaceChildren();
  if (!data.recent.length) {
    const tr = el("recent").insertRow();
    const td = tr.insertCell();
    td.colSpan = 7;
    td.textContent = "暂无请求";
  }
  for (const request of data.recent) {
    const header = request.header_ms == null ? "—" : request.header_ms + " ms";
    row(el("recent"), [
      new Date(request.time).toLocaleTimeString() + " · " + request.id,
      (request.model || "—") + " · " + request.key_id,
      (request.route || "—") + " · " + request.revision,
      (request.upstream || "—") + " · " + request.attempts,
      region(request.realm) + " / " + (request.actual_realm ? region(request.actual_realm) : "未报告"),
      request.status + " · " + (outcomes[request.outcome] || request.outcome),
      header + " / " + request.elapsed_ms + " ms",
    ]);
  }
}

async function refresh() {
  if (pending || !key) return;
  const version = authVersion;
  pending = true;
  try {
    const result = await api("/admin/status");
    if (version !== authVersion) return;
    render(result);
    if (result.native_qoder) void loadAccounts();
    el("dashboard").hidden = false;
    el("login").hidden = true;
    el("status").textContent = "已更新 · " + new Date().toLocaleTimeString();
  } catch (error) {
    if (version === authVersion) el("status").textContent = error.message;
  } finally {
    pending = false;
  }
}

el("login").addEventListener("submit", event => {
  event.preventDefault();
  key = el("admin-key").value;
  el("admin-key").value = "";
  authVersion++;
  void refresh();
});
el("logout").addEventListener("click", () => {
  key = "";
  authVersion++;
  loginGrant = "";
  el("grant").hidden = true;
  el("grant-url").removeAttribute("href");
  el("pat").value = "";
  el("dashboard").hidden = true;
  el("login").hidden = false;
  for (const id of ["runtime", "upstreams", "routes", "preview-key", "decision", "recent", "accounts"]) {
    el(id).replaceChildren();
  }
  el("account-health").textContent = "";
  el("status").textContent = "";
  el("admin-key").focus();
});

function accountButton(label, payload) {
  const button = document.createElement("button");
  button.type = "button";
  button.textContent = label;
  button.addEventListener("click", () => accountAction(button, async () => {
    await postAccount("/admin/qoder/account", payload);
    await loadAccounts();
  }));
  return button;
}

async function loadAccounts() {
  const version = authVersion;
  try {
    const view = await api("/admin/qoder/accounts");
    if (version !== authVersion) return;
    const health = view.health;
    const strategy = health.schedule.policy.strategy || "轮询";
    el("account-health").textContent = health.accounts_dir + " · " + health.accounts_ready + " / " +
      health.accounts + " 可调度 · " + strategy +
      (health.skipped_files ? " · 未载入文件 " + health.skipped_files : "");
    el("accounts").replaceChildren();
    for (const account of view.accounts) {
      const actions = document.createElement("div");
      actions.className = "actions";
      actions.append(
        accountButton(account.enabled ? "停用" : "启用", {id: account.id, enabled: !account.enabled}),
        accountButton("刷新凭证", {id: account.id, refresh: true}),
      );
      const states = {disabled: "停用", cooldown: "冷却", authorization_required: "需要授权"};
      row(el("accounts"), [
        account.name || account.id, region(account.realm) + " / " + (account.group || "—"),
        account.expires_at ? new Date(account.expires_at).toLocaleString() : "—",
        account.ready ? "可调度" : states[account.issue] || account.issue, actions,
      ]);
    }
  } catch (error) {
    if (version === authVersion) el("account-health").textContent = error.message;
  }
}

function postAccount(path, data) {
  return api(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(data),
  });
}

function enrollment() {
  return { realm: el("enrollment-realm").value, vpc: el("enrollment-vpc").value.trim() };
}

async function accountAction(button, operation) {
  button.disabled = true;
  try {
    await operation();
  } catch (error) {
    if (key) el("account-health").textContent = error.message;
  } finally {
    button.disabled = false;
  }
}

el("refresh-accounts").addEventListener("click", loadAccounts);
el("authorize").addEventListener("click", event => accountAction(event.currentTarget, async () => {
  const version = authVersion;
  const grant = await postAccount("/admin/qoder/authorize", enrollment());
  if (version !== authVersion) return;
  loginGrant = grant.state;
  el("grant-url").href = grant.url;
  el("grant").hidden = false;
  el("account-health").textContent = "在 Qoder 页面完成授权后，检查授权结果。";
}));
el("poll-grant").addEventListener("click", event => accountAction(event.currentTarget, async () => {
  const version = authVersion;
  const grant = loginGrant;
  const result = await postAccount("/admin/qoder/poll", {state: grant});
  if (version !== authVersion || grant !== loginGrant) return;
  if (result.status === "authorized") {
    loginGrant = "";
    el("grant").hidden = true;
    el("grant-url").removeAttribute("href");
    await loadAccounts();
  } else {
    el("account-health").textContent = "等待 Qoder 授权。";
  }
}));
el("enrollment").addEventListener("submit", event => {
  event.preventDefault();
  if (!el("pat").value.trim()) return;
  const pat = el("pat").value;
  el("pat").value = "";
  return accountAction(event.submitter ?? el("authorize"), async () => {
    await postAccount("/admin/qoder/pat", {...enrollment(), pat});
    await loadAccounts();
  });
});
el("refresh").addEventListener("click", refresh);
el("reload").addEventListener("click", async () => {
  el("reload").disabled = true;
  try {
    await api("/admin/reload", { method: "POST" });
    el("decision").replaceChildren();
    await refresh();
  } catch (error) {
    el("status").textContent = error.message;
  } finally {
    el("reload").disabled = false;
  }
});
el("preview").addEventListener("submit", async event => {
  event.preventDefault();
  const version = authVersion;
  try {
    const plan = await api("/admin/preview", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        key_id: el("preview-key").value,
        path: el("preview-path").value,
        model: el("preview-model").value,
        realm: el("preview-realm").value,
      }),
    });
    if (version !== authVersion) return;
    pairs(el("decision"), [
      ["结果", reasons[plan.reason] || plan.reason],
      ["规则", plan.rule],
      ["选区", plan.allowed || plan.realm ? region(plan.realm) : "—"],
      ["上游顺序", plan.upstreams?.join(" → ")],
      ["配置版本", plan.revision],
    ]);
  } catch (error) {
    if (version === authVersion) pairs(el("decision"), [["预览失败", error.message]]);
  }
});
