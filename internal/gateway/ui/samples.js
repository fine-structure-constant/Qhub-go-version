import { el, all, node, options, copy, press, factor } from "./ui.js";

const quote = value => "'" + value.replaceAll("'", "'\\''") + "'";
const psQuote = value => "'" + value.replaceAll("'", "''") + "'";
const keyName = "QODER_API_KEY";
const effortNames = { none:"关闭", minimal:"最低", low:"低", medium:"中", high:"高", xhigh:"超高", max:"最大" };
let catalog = new Map();

export function modelOptions(m, editing = false) {
  const windows = (m?.context_windows || []).map((n, i) => [String(n), m.context_window_labels[i]]);
  const efforts = (m?.reasoning_efforts || []).map(e => [e, (effortNames[e] || e) + " · " + e]);
  const windowName = (editing ? windows.at(-1) : windows.find(([n]) => +n === m.max_input_tokens))?.[1];
  const effort = (!editing && m?.gateway_defaults?.effort) || m?.reasoning_default_effort;
  const windowLabel = editing ? "自动选最大" : "默认";
  const effortLabel = editing ? "上游默认" : "默认";
  return {
    windows: [[editing ? "0" : "", windowName ? windowLabel + " · " + windowName : windowLabel], ...windows],
    efforts: [["", effort ? effortLabel + " · " + effort : effortLabel], ...efforts],
  };
}

function request(language, url, path, realm, model, effort, context) {
  const messages = [{ role: "user", content: "只回复 OK" }];
  const info = catalog.get(model);
  const effective = effort || info?.gateway_defaults?.effort || info?.reasoning_default_effort;
  const limit = effective && effective !== "none" ? 1024 : 64;
  const bodies = {
    "/v1/chat/completions": { model, messages, max_tokens: limit },
    "/v1/responses": { model, input: messages[0].content, max_output_tokens: limit },
    "/v1/messages": { model, messages, max_tokens: limit },
    "/v1/messages/count_tokens": { model, messages },
  };
  const body = bodies[path];
  if (effort) {
    if (path === "/v1/chat/completions") body.reasoning_effort = effort;
    if (path === "/v1/responses") body.reasoning = { effort };
    if (path === "/v1/messages") body.output_config = { effort };
  }
  const method = body ? "POST" : "GET";
  const anthropic = path.startsWith("/v1/messages");
  const auth = anthropic ? "x-api-key" : "Authorization";
  const prefix = anthropic ? "" : "Bearer ";
  const headers = {};
  if (body) headers["Content-Type"] = "application/json";
  if (anthropic) headers["anthropic-version"] = "2023-06-01";
  if (realm) headers["X-Realm"] = realm;
  if (context) headers["X-QD-Context"] = context;
  const entries = Object.entries(headers);
  if (language === "Python") {
    return [
      "import os", "import requests", "",
      "headers = {", `    "${auth}": "${prefix}" + os.environ["${keyName}"],`,
      ...entries.map(([key, value]) => `    "${key}": "${value}",`), "}",
      `response = requests.${method.toLowerCase()}(`, "    " + JSON.stringify(url) + ",",
      "    headers=headers,", ...(body ? ["    json=" + JSON.stringify(body) + ","] : []),
      "    timeout=120,", ")", "response.raise_for_status()", "print(response.json())",
    ].join("\n");
  }
  if (language === "PowerShell") {
    return [
      "$headers = @{", `  '${auth}' = "${prefix}$env:${keyName}"`,
      ...entries.filter(([k]) => k !== "Content-Type").map(([k,v]) => `  '${k}' = '${v}'`), "}",
      ...(body ? ["$body = " + psQuote(JSON.stringify(body))] : []),
      `Invoke-RestMethod -Method ${method} -Uri ${psQuote(url)} -Headers $headers` +
        (body ? " -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes($body))" : ""),
    ].join("\n");
  }
  return [
    "curl -sS " + quote(url),
    `-H "${auth}: ${prefix}$${keyName}"`,
    ...entries.map(([k,v]) => "-H " + quote(k + ": " + v)),
    ...(body ? ["--data " + quote(JSON.stringify(body, null, 2))] : []),
  ].join(" \\" + "\n  ");
}

// Keep the copied text byte-for-byte identical to the generated snippet.
function renderCode(source) {
  const target = el("sample");
  const tokens = /("(?:[^"\\\n]|\\.)*"|'[^'\n]*')|(\$[\w:]+|--?\w+)|\b(curl|import|Invoke-RestMethod|requests|print)\b/g;
  let index = 0;
  for (const token of source.matchAll(tokens)) {
    const kind = token[1] ? "string" : token[2] ? "param" : "keyword";
    target.append(source.slice(index,token.index),node("span",kind,token[0]));
    index = token.index + token[0].length;
  }
  target.append(source.slice(index));
}

export function sampleModel() {
  if (el("sample-path").value === "/v1/models") return "";
  return el("sample-model").hidden ? el("custom-model").value.trim() : el("sample-model").value;
}

function updateSample() {
  const path = el("sample-path").value;
  const lang = document.querySelector("#languages [aria-pressed=true]").textContent;
  const model = sampleModel();
  const models = path === "/v1/models";
  el("model-label").hidden = models;
  const inference = !models && path !== "/v1/messages/count_tokens";
  el("effort-label").hidden = !inference || !catalog.get(model)?.reasoning_efforts?.length;
  el("window-label").hidden = !inference || !catalog.get(model)?.context_windows?.length;
  const effort = el("effort-label").hidden ? "" : el("sample-effort").value;
  const context = el("window-label").hidden ? "" : el("sample-window").value;
  el("copy-sample").disabled = true;
  el("check-route").hidden = true;
  el("sample").textContent = "";
  const tip = el("sample-tip");
  let base;
  try {
    const addr = new URL(el("base").value);
    if (!["http:", "https:"].includes(addr.protocol) || addr.username || addr.password || addr.search || addr.hash) throw Error();
    base = addr.href.replace(/\/+$/, "");
  } catch {
    tip.textContent = "请输入完整的 HTTP 或 HTTPS 接口地址，默认以 /v1 结尾。";
    return;
  }
  if (!models && el("sample-model").disabled) return;
  if (!models && !model) {
    tip.textContent = "请输入模型 ID，或切换到 Models 查看列表。";
    return;
  }
  renderCode(request(lang, base + path.slice(3), path, el("sample-realm").value, model, effort, context));
  el("copy-sample").disabled = false;
  el("check-route").hidden = false;
  tip.textContent = "将环境变量 QODER_API_KEY 设为推理密钥，" +
    (lang === "Python" ? "安装 requests 后运行。" : lang === "cURL" ? "在 Bash 或 Zsh 中运行。" : "在 PowerShell 中运行。") +
    " 请勿使用管理密钥。";
}

function updateModel() {
  const {windows, efforts} = modelOptions(catalog.get(el("sample-model").value));
  options("sample-window", windows, "");
  options("sample-effort", efforts, "");
  updateSample();
}

export function setModels(items, selected) {
  el("sample-model").disabled = false;
  el("sample-model").hidden = !items.length;
  el("custom-model").hidden = !!items.length;
  options("sample-model", items.map(m => [m.id, m.id + "  ·  " + factor(m)]), selected);
  catalog = new Map(items.map(m => [m.id, m]));
  updateModel();
}

export function initSamples(config) {
  const address = config.listen.replace(/^0\.0\.0\.0:/, location.hostname + ":");
  el("base").value = (config.admin_listen === config.listen ? location.origin : "http://" + address) + "/v1";
  el("base").oninput = updateSample;
  el("copy-base").onclick = () => copy(el("base").value, el("base"));
  el("copy-sample").onclick = () => copy(el("sample").textContent, el("sample"));
  el("sample-path").onchange = updateSample;
  el("sample-model").onchange = updateModel;
  el("sample-window").onchange = updateSample;
  el("sample-effort").onchange = updateSample;
  el("custom-model").oninput = updateSample;
  for (const tab of all("#languages button")) tab.onclick = () => { press(tab); updateSample(); };
}
