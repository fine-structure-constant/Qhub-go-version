export const el = id => document.getElementById(id);
export const all = selector => [...document.querySelectorAll(selector)];
export const number = n => n == null ? "—" : n.toLocaleString("zh-CN", { maximumFractionDigits: 6 });
export const time = iso => new Date(iso).toLocaleTimeString("zh-CN", { hour12: false });
export const date = iso => iso ? new Date(iso).toLocaleString("zh-CN", { hour12: false }) : "—";
export const region = id => ({cn: "国内", intl: "国际"})[id] || "自动";
export const factor = model => model?.price_factor == null ? "—" : number(model.price_factor) + "×";
export const tokens = stats => stats?.inputs || stats?.outputs ? number(stats.input + stats.output) : "—";
export const credits = stats => stats?.charges ? number(stats.credits) : "—";

const shapes = {
  user:"M16 7a4 4 0 1 1-8 0 4 4 0 1 1 8 0ZM4 21v-1a5 5 0 0 1 5-5h6a5 5 0 0 1 5 5v1",
  lock:"M5 10h14v11H5zM8 10V7a4 4 0 0 1 8 0v3m-4 5v2",
  eye:"M2 12Q12 -4 22 12Q12 28 2 12ZM15 12a3 3 0 1 1-6 0 3 3 0 1 1 6 0Z",
  hide:"M3 3l18 18M6 6Q4 7 2 12q5 8 12 7m4-2 4-5Q17 4 10 5",
  key:"M10.5 13.5a6 6 0 1 1 3 3L9 21H3v-5l7.5-7M16 8h.1",
  menu:"M3 5h18M3 12h18M3 19h18",
  users:"M15 20v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2M12 7a3.5 3.5 0 1 1-7 0 3.5 3.5 0 1 1 7 0ZM16 4a3.5 3.5 0 0 1 0 6.5M18 14q4 .5 4 5",
  grid:"M3 3h7v7H3zM14 3h7v7h-7zM3 14h7v7H3zM14 14h7v7h-7z",
  search:"M17 10a7 7 0 1 1-14 0 7 7 0 1 1 14 0ZM15 15l6 6",
  logout:"M10 4H4v16h6M9 12h12m-5-5 5 5-5 5",
  activity:"M2 12h5l3-9 4 18 3-9h5",
  history:"M3 5v5h5M3.5 9a9 9 0 1 1 .5 7m8-9v5l3 2",
  route:"M8 17a3 3 0 1 1-6 0 3 3 0 1 1 6 0ZM22 7a3 3 0 1 1-6 0 3 3 0 1 1 6 0ZM8 17h10a2.5 2.5 0 0 0 0-5H6a2.5 2.5 0 0 1 0-5h10",
  box:"m12 2 9 5v10l-9 5-9-5V7zM3 7l9 5 9-5M12 12v10M7.5 4.5l9 5",
  settings:"M9 5l1-3h4l1 3 2 1 3-.3 2 3.6-2 2v2l2 2-2 3.5-3-.8-2 1-1 3h-4l-1-3-2-1-3 .8-2-3.5 2-2v-2l-2-2 2-3.6L7 6zM15.5 12a3.5 3.5 0 1 1-7 0 3.5 3.5 0 1 1 7 0Z",
  refresh:"M20 4v6h-6M4 20v-6h6M4 9a8.5 8.5 0 0 1 16 0M20 15a8.5 8.5 0 0 1-16 0",
  coins:"M15 9A6.5 6.5 0 1 1 2 9a6.5 6.5 0 1 1 13 0ZM8.5 6.5v5m9-3A6.5 6.5 0 1 1 9 18m8-5v4",
  copy:"M9 9h12v12H9zM5 15H3V3h12v2",
  plus:"M5 12h14M12 5v14", close:"M5 5l14 14M19 5 5 19",
  input:"M12 3v13m-5-5 5 5 5-5M4 16v5h16v-5",
  output:"M12 16V3M7 8l5-5 5 5M4 16v5h16v-5",
  down:"m6 9 6 6 6-6", arrow:"M4 12h16m-6-6 6 6-6 6", next:"m9 6 6 6-6 6",
  server:"M3 4h18v6H3zM3 14h18v6H3zM6 7h1m-1 10h1",
};

export function icon(name) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("aria-hidden", "true");
  svg.classList.add("icon", name);
  const path = document.createElementNS(ns, "path");
  path.setAttribute("d", shapes[name]);
  svg.append(path);
  return svg;
}
all("[data-icon]").forEach(item => item.replaceWith(icon(item.dataset.icon)));
for (let i = 0; i < 42; i++) {
  const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
  path.setAttribute("d", `M-20 ${65+i*6} C430 ${-130+i*13} 840 ${700-i*11} 1530 ${60+i*7}`);
  el("waves").append(path);
}

export function node(tag, cls, ...children) {
  const n = document.createElement(tag);
  n.className = cls;
  n.append(...children);
  return n;
}
export const stack = (title, sub) => node("div", "stack", node("strong", "", title), node("small", "", sub));
export const tile = name => node("span", "tile", icon(name));
export function button(label, name, action, cls = "icon-btn") {
  const b = node("button", cls);
  b.type = "button";
  b.title = label;
  b.setAttribute("aria-label", label);
  if (name) b.append(icon(name));
  if (cls !== "icon-btn") b.append(label);
  b.onclick = () => action(b);
  return b;
}
export function pairs(id, values) {
  el(id).replaceChildren(...values.flatMap(([name, value]) =>
    [node("dt", "", name), node("dd", "", value ?? "—")]));
}
export function row(id, ...fields) {
  el(id).append(node("tr", "", ...fields.map(value => node("td", "", value ?? "—"))));
}
export function empty(id, message) {
  const parent = el(id);
  const td = node("td", "empty", message);
  td.colSpan = parent.closest("table").tHead.rows[0].cells.length;
  parent.replaceChildren(node("tr", "", td));
}
export function options(id, items, preferred = el(id).value) {
  const input = el(id);
  input.replaceChildren(...items.map(([value, label]) => new Option(label ?? value, value)));
  if (items.some(([value]) => value === preferred)) input.value = preferred;
}
export function press(button) {
  for (const other of button.parentElement.children) {
    other.setAttribute("aria-pressed", other === button);
  }
}

let toastTimer;
export function toast(message) {
  const target = el("toast");
  (el("modal").open ? el("modal") : document.body).append(target);
  target.hidden = false;
  target.textContent = message;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { target.hidden = true; }, 2600);
}
export async function copy(text, source) {
  try {
    await navigator.clipboard.writeText(text);
    toast("已复制到剪贴板");
  } catch {
    const tmp = node("textarea", "clip");
    tmp.value = text;
    (el("modal").open ? el("modal") : document.body).append(tmp);
    tmp.select();
    let copied = false;
    try { copied = document.execCommand("copy"); } catch {}
    tmp.remove();
    if (!copied && source) {
      if (source.select) source.select();
      else window.getSelection().selectAllChildren(source);
    }
    toast(copied ? "已复制到剪贴板" : "浏览器未授予复制权限，请手动复制");
  }
}
