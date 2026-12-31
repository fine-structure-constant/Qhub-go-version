import { el, all, node, number, credits, date, time, press } from "./ui.js";

const canvas = el("chart"), tip = el("point");
const metrics = all("[data-series]");
const coverage = {input: "inputs", output: "outputs", credits: "charges"};
let current = metrics[0], state, hover = -1;

function value(stats, field) {
  if (!stats?.requests) return 0;
  if (coverage[field] && !stats[coverage[field]]) return null;
  return stats[field];
}

export function overview(data) {
  state = data;
  const usage = data.usage;
  const runtime = data.runtime;
  const breakdown = el("usage-breakdown");
  breakdown.replaceChildren();
  breakdown.hidden = !usage.inputs;
  const reported = usage.cache_read + usage.cache_write + usage.uncached_input;
  const partial = usage.cache_reports < usage.inputs;
  const detail = (name,value) => breakdown.append(node("span","",name+" ",node("strong","",value)));
  if (usage.cache_reports) {
    detail("缓存读取",number(usage.cache_read));
    if (usage.cache_write) detail("缓存写入",number(usage.cache_write));
    detail("未命中输入",number(usage.uncached_input));
    if (reported) detail("输入命中率",number(+(100*usage.cache_read/reported).toFixed(2))+"%");
    if (!partial && usage.outputs===usage.inputs) detail("未命中输入 + 输出",number(usage.uncached_input+usage.output));
    if (partial) detail("缓存上报",number(usage.cache_reports)+" / "+number(usage.inputs)+" 次");
  } else if (usage.inputs) breakdown.append("上游未报告输入缓存明细");
  if (usage.reasoning_reports) detail("输出中含思考",number(usage.reasoning_tokens));
  breakdown.title = "输入已包含缓存读取与写入，思考计入输出。各项仅累计上游已上报的数据。";
  el("started").textContent = "本次运行 · " + date(runtime.started_at) + " 起";
  el("total-cost").textContent = usage.requests && !usage.charges ? number(usage.requests) + " 次请求" :
    "已用 " + (usage.requests ? credits(usage) : "0") + " 积分";
  el("total-cost").parentElement.title = "本次运行 · " + number(usage.requests) + " 次请求 · 上报 " + credits(usage) + " 积分";
  el("success-rate").textContent = usage.requests ?
    `成功率 ${number(+((1 - usage.errors / usage.requests) * 100).toFixed(2))}%　·　失败或中断 ${number(usage.errors)} 次` : "暂无请求，调用 API 后将在这里统计用量";
  el("inflight").textContent = `并发 ${runtime.inflight} / ${data.config.max_inflight}`;
  const showTrend = usage.requests > 0 && Math.floor(Date.parse(runtime.now)/60000) > Math.floor(Date.parse(runtime.started_at)/60000);
  for (const b of metrics) {
    const field = b.dataset.series;
    b.querySelector("b").textContent = number(value(usage, field));
    b.title = field === "requests" ? "本次运行已结束的请求" : "本次运行有 " + usage[coverage[field]] + " 次请求上报该项";
    b.disabled = !showTrend;
  }
  canvas.closest(".trend").hidden = !showTrend;
  draw();
}

function draw() {
  const width = canvas.clientWidth, height = canvas.clientHeight;
  if (!width || !state) return;
  const {runtime, usage} = state;
  const field = current.dataset.series, label = current.querySelector("span").textContent;
  const count = +el("interval").value;
  const last = Math.floor(Date.parse(runtime.now) / 60000);
  const started = Math.floor(Date.parse(runtime.started_at) / 60000);
  const minutes = Array.from({length:count}, (_,i) => last - count + i + 1);
  const values = minutes.map(min => {
    if (min < started) return null;
    const bucket = usage.minutes[min % 60];
    return value(bucket.minute === min ? bucket : null, field);
  });
  const clock = minute => time(minute * 60000).slice(0,5);
  const reported = coverage[field] ? " · " + usage[coverage[field]] + " 次上报" : "";
  el("series-title").textContent = label + " / 分钟" + reported;
  const ctx = canvas.getContext("2d"), dpr = window.devicePixelRatio || 1;
  canvas.width = width * dpr;
  canvas.height = height * dpr;
  ctx.scale(dpr,dpr);
  ctx.font = '12px system-ui';
  const css = getComputedStyle(canvas);
  const color = css.getPropertyValue("--plot").trim();
  const muted = css.getPropertyValue("--muted");
  const peak = Math.max(...values.filter(v => v != null), field === "credits" ? 0.03 : 3);
  const step = 10 ** Math.floor(Math.log10(peak / 3));
  const max = Math.ceil(peak / (step * 3)) * step * 3;
  const left = Math.ceil(ctx.measureText(number(max)).width) + 17;
  const right = width - 18, bottom = height - 26;
  const x = i => left + (right-left) * i / (count-1);
  const y = n => bottom - (bottom - 10) * n / max;
  ctx.lineWidth = 1;
  ctx.strokeStyle = css.getPropertyValue("--line");
  ctx.fillStyle = muted;
  ctx.setLineDash([3,4]);
  for (let i = 0; i <= 3; i++) {
    const n = max*i/3;
    ctx.fillText(number(n), 0, y(n)+4);
    ctx.beginPath(); ctx.moveTo(left, y(n)); ctx.lineTo(right, y(n)); ctx.stroke();
  }
  ctx.textAlign = "center";
  const ticks = width < 500 ? 3 : 6;
  for (let i = 0; i <= ticks; i++) {
    const j = Math.round((count-1)*i/ticks);
    ctx.fillText(clock(minutes[j]), x(j), height-3);
  }
  ctx.setLineDash([]);
  ctx.strokeStyle = color;
  ctx.lineJoin = "round";
  ctx.lineWidth = 2;
  const fill = ctx.createLinearGradient(0, 0, 0, bottom);
  fill.addColorStop(0, color + "40"); fill.addColorStop(1, color + "06");
  for (let i = 0; i < count; i++) {
    if (values[i] == null) continue;
    const start = i;
    ctx.beginPath(); ctx.moveTo(x(i),y(values[i]));
    while (i+1 < count && values[i+1] != null) {
      i++;
      ctx.lineTo(x(i), y(values[i]));
    }
    ctx.stroke();
    ctx.lineTo(x(i),bottom); ctx.lineTo(x(start),bottom);
    ctx.fillStyle = fill; ctx.fill();
    if (i === start || i === count-1) {
      ctx.beginPath(); ctx.arc(x(i),y(values[i]),3,0,Math.PI*2);
      ctx.fillStyle = color; ctx.fill();
    }
  }
  tip.hidden = hover < 0;
  if (hover >= 0) {
    const idx = Math.min(count-1, Math.max(0, Math.round((hover-left)/(right-left)*(count-1))));
    ctx.lineWidth = 1;
    ctx.beginPath(); ctx.moveTo(x(idx),6); ctx.lineTo(x(idx),bottom); ctx.stroke();
    tip.textContent = clock(minutes[idx]) + " · " + (minutes[idx] < started ? "未启动" : number(values[idx]));
    tip.style.left = Math.max(0,Math.min(width-tip.offsetWidth, x(idx)-tip.offsetWidth/2))+"px";
  }
  canvas.onkeydown = event => {
    if (!["ArrowLeft","ArrowRight"].includes(event.key)) return;
    event.preventDefault();
    hover = hover < 0 ? right : Math.max(left, Math.min(right, hover + (event.key === "ArrowLeft" ? -1 : 1) * (right-left)/(count-1)));
    draw();
  };
}
metrics.forEach(b => b.onclick = () => { current = b; press(b); draw(); });
canvas.onpointermove = e => { hover = e.offsetX; draw(); };
canvas.onpointerleave = canvas.onblur = () => { hover = -1; draw(); };
el("interval").onchange = draw;
new ResizeObserver(draw).observe(canvas);
