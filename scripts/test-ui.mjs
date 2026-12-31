// Build the local binary first. Playwright and Chrome are development-only.
import { createRequire } from "node:module";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { createServer } from "node:http";
import { join, resolve } from "node:path";
import { mkdirSync, mkdtempSync, writeFileSync, readFileSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";
import assert from "node:assert/strict";

const { chromium } = createRequire(import.meta.url)("playwright");
const root = resolve("_shots");
mkdirSync(root, { recursive: true });
const cwd = mkdtempSync(join(root, "ui-"));
const binary = resolve(process.argv[2] || "_shots/qoder-hub");
const write = (name, obj) => writeFileSync(join(cwd, name), JSON.stringify(obj));
const listen = async server => {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  return "127.0.0.1:" + server.address().port;
};
const mock = createServer((req, res) => {
  res.setHeader("content-type", "application/json");
  res.end(JSON.stringify({ usage: { prompt_tokens: 1820, completion_tokens: 461, credits: 1.5,
    prompt_tokens_details: {cached_tokens:1500}, completion_tokens_details: {reasoning_tokens:150} } }));
});
const backend = await listen(mock);
const temp = createServer();
const addr = await listen(temp);
temp.close();
const url = "http://" + addr;
const admin = "test-admin-key-for-local-ui-000";
const env = { ...process.env, TEST_ADMIN:admin, TEST_PROXY:"test-upstream-key-for-local-ui-000" };
const config = {
  listen:addr, admin_path:"/console", admin_key_env:"TEST_ADMIN",
  keys:[],
  upstreams:[{id:"qoder",type:"qoder"},{id:"local",url:"http://"+backend,secret_env:"TEST_PROXY"}],
  routes:[
    {id:"inference",model:"*",endpoints:["/v1/chat/completions"],upstreams:["local"]},
    {id:"default",model:"*",upstreams:["qoder"]},
  ],
};
write("hub.json",config);
mkdirSync(join(cwd,"accounts"));
// Mock accounts use VPC or have no access token. Catalog reads stay offline.
write("accounts/a.json",{uid:"demo",nickname:"林知远",realm:"cn",vpcEndpoint:"example",group:"个人",accessToken:"fixture",credits:{size:2000,used:720,remain:1280,remain_effective:1280,updated_at:Date.now()/1000}});
write("accounts/b.json",{uid:"test",nickname:"Dev Workspace",realm:"intl",group:"开发组",enabled:false});
let proc, browser, page;
const errors = [];
async function start() {
  proc = spawn(binary, ["-config","hub.json"], { cwd, env, windowsHide:true, stdio:["ignore","ignore","inherit"] });
  for (let i=0; i<80; i++) {
    if (proc.exitCode != null) throw Error("gateway exited");
    if (await fetch(url+"/livez").then(r=>r.ok,()=>false)) return;
    await sleep(150);
  }
  throw Error("startup timed out");
}
async function stop() {
  if (proc && proc.exitCode == null && !proc.signalCode) {
    const done = once(proc,"exit");
    proc.kill();
    await done;
  }
}
const call = (secret, path="/models") => fetch(url+"/v1"+path, {
  headers:{Authorization:"Bearer "+secret},
  ...(path === "/models" ? {} : {method:"POST",body:'{"model":"Qwen3.8-Max"}'}),
});
const shot = async name => {
  await sleep(330);
  const overflow = await page.evaluate(() => ["body","#workspace","#dashboard"].filter(s=>{
    const el=document.querySelector(s);
    return el.scrollWidth>el.clientWidth+1;
  }));
  assert.deepEqual(overflow,[],name+" overflows "+overflow);
  await page.screenshot({path:join(root, name+".png")});
};
const nav = async id => {
  if (await page.isVisible("#menu")) await page.click("#menu");
  await page.click("nav a[href='#"+id+"']");
  await page.waitForSelector("#"+id+":visible");
};
try {
  await start();
  browser = await chromium.launch({channel:"chrome",headless:true});
  page = await browser.newPage({viewport:{width:1440,height:940}, colorScheme:"light", permissions:["clipboard-read","clipboard-write"]});
  page.setDefaultTimeout(4500);
  let quotaAttempts = 0;
  await page.route("**/admin/qoder/account",route=>route.request().postDataJSON().quota ?
    route.fulfill(++quotaAttempts===1 ? {status:502,json:{error:"模拟额度服务不可用"}} : {json:{ok:true}}) : route.continue());
  page.on("pageerror", e=>errors.push(e.message));
  page.on("console", msg=>{ if (msg.type()==="error" && !msg.text().includes("Failed to load resource")) errors.push(msg.text()); });
  await page.goto(url+"/console/");
  await page.waitForSelector("#welcome");
  assert.equal(await page.inputValue("#username"),"admin");
  assert.equal(await page.getAttribute("#username","autocomplete"),"username");
  assert.equal(await page.getAttribute("#admin-key","autocomplete"),"current-password");
  await shot("login");
  await page.setViewportSize({width:360,height:760});
  await shot("login-phone");
  await page.setViewportSize({width:1440,height:940});
  await page.fill("#username","other");
  await page.fill("#admin-key",admin);
  await page.click("#login .primary");
  await page.waitForSelector("#login-error:not(:empty)");
  await page.fill("#username","admin");
  await page.fill("#admin-key","invalid");
  await page.click("#login .primary");
  await page.waitForSelector("#login-error:not(:empty)");
  await page.fill("#admin-key",admin);
  await page.click("#login .primary");
  await page.waitForSelector("#glance .account");
  await page.reload();
  await page.waitForSelector("#glance .account");
  assert.equal(await page.evaluate(()=>document.cookie),"");
  assert.equal(await page.isVisible("#runtime"),false);
  await shot("empty");
  await page.click("#config summary");
  await page.click("#reload");
  await page.waitForSelector("#reload:enabled");
  await page.click("#config summary");
  await nav("api");
  await page.waitForSelector("#sample-model:enabled");
  assert.match(await page.textContent("#keys"),/还没有 API 密钥/);
  await page.click("#new-key");
  assert(!await page.isVisible("#template"));
  await page.fill("#new-limit","15");
  await page.waitForSelector("#toast",{state:"hidden"});
  await shot("new-key");
  await page.fill("#label","工作电脑");
  await page.click("#create .primary");
  await page.waitForSelector("#created:visible");
  const secret = await page.inputValue("#secret");
  assert(secret.startsWith("sk-hub-"));
  await page.click("#copy-key");
  await page.waitForFunction(()=>document.querySelector("#toast").textContent.includes("已复制"));
  assert.equal(await page.evaluate(()=>navigator.clipboard.readText()),secret);
  await page.click("#saved");
  assert.equal(await page.inputValue("#secret"),"");
  assert.equal((await call(secret)).status,200);
  assert(!readFileSync(join(cwd,"hub.json.keys.local.json"),"utf8").includes(secret));
  await stop();
  await start();
  for (let i=0;i<6;i++) assert.equal((await call(secret,"/chat/completions")).status,200);
  await page.click("#refresh");
  await page.waitForSelector("#login-error:not(:empty)");
  await page.fill("#admin-key",admin);
  await page.click("#login .primary");
  await page.waitForSelector("#glance .account");
  await nav("api");
  await page.waitForSelector("#refresh:enabled");
  await page.waitForSelector("#sample-model:enabled");
  assert.match(await page.textContent("#keys"),/已用 9 \/ 15 积分/);
  await page.click("#keys .token-detail");
  assert.match(await page.textContent("#details"),/累计 Token13,686.*缓存读取9,000.*未命中输入1,920/);
  await shot("token-details");
  await page.keyboard.press("Escape");
  await page.click("#keys .edit-limit");
  assert.equal(await page.inputValue("#credit-limit"),"15");
  await page.fill("#credit-limit","9");
  await page.click("#budget .primary");
  await page.waitForSelector("#keys .exhausted");
  assert.equal((await call(secret,"/chat/completions")).status,429);
  assert.equal((await call(secret)).status,200);
  await page.click("#keys .edit-limit");
  await page.fill("#credit-limit","25");
  await page.waitForSelector("#toast",{state:"hidden"});
  await shot("limits");
  await page.click("#budget .primary");
  await page.waitForSelector("#budget",{state:"hidden"});
  await page.waitForSelector("#toast",{state:"hidden"});
  await page.mouse.move(0,0);
  await shot("api");
  assert(!await page.isVisible("#sample-effort"));
  await page.selectOption("#sample-model","DeepSeek-Flash");
  assert.deepEqual(await page.locator("#sample-window option").evaluateAll(list=>list.map(o=>o.value)),["","200000","400000","1000000"]);
  assert(!(await page.textContent("#sample")).includes("X-QD-Context"));
  await page.selectOption("#sample-window","400000");
  assert.deepEqual(await page.locator("#sample-effort option").evaluateAll(list=>list.map(o=>o.value)),["","none","low","high","max"]);
  assert(!(await page.textContent("#sample")).includes("reasoning_effort"));
  await page.selectOption("#sample-effort","high");
  assert.match(await page.textContent("#sample"),/"reasoning_effort": "high"/);
  assert.match(await page.textContent("#sample"),/"max_tokens": 1024/);
  await page.locator(".samples").evaluate(el=>el.scrollIntoView({block:"center"}));
  await shot("effort");
  await page.setViewportSize({width:390,height:844});
  await page.locator("#sample-options").evaluate(el=>el.scrollIntoView({block:"center"}));
  await shot("effort-mobile");
  await page.setViewportSize({width:1440,height:940});
  await page.selectOption("#sample-effort","none");
  assert.match(await page.textContent("#sample"),/"reasoning_effort": "none"/);
  await page.selectOption("#sample-effort","high");
  for (const path of await page.locator("#sample-path option").evaluateAll(options=>options.map(o=>o.value))) {
    await page.selectOption("#sample-path",path);
    const thinking = ["/v1/chat/completions","/v1/responses","/v1/messages"].includes(path);
    assert.equal(await page.isVisible("#sample-effort"),thinking);
    assert.equal(await page.isVisible("#sample-window"),thinking);
    for (const lang of await page.locator("#languages button").all()) {
      await lang.click();
      const sample=await page.textContent("#sample");
      assert(sample.includes(url+path) && sample.includes("QODER_API_KEY") && !sample.includes(admin) && !sample.includes(secret));
      assert.equal(sample.includes("X-QD-Context") && sample.includes("400000"),thinking);
      if (path==="/v1/responses") assert.match(sample,/"reasoning":\s*\{\s*"effort":\s*"high"/);
      else if (path==="/v1/messages") assert.match(sample,/"output_config":\s*\{\s*"effort":\s*"high"/);
      else if (thinking) assert.match(sample,/"reasoning_effort":\s*"high"/);
      else assert(!sample.includes("reasoning"));
    }
  }
  await page.selectOption("#sample-path","/v1/chat/completions");
  await page.selectOption("#sample-model","Qwen3.8-Max");
  assert.equal(await page.inputValue("#sample-effort"),"");
  await page.selectOption("#sample-path","/v1/models");
  await nav("models");
  await page.waitForSelector(".model-name");
  await shot("models");
  await page.click('[aria-label="设置 DeepSeek-Flash"]');
  assert.equal(await page.inputValue("#default-context"),"0");
  await page.selectOption("#default-context","400000");
  await page.selectOption("#default-effort","low");
  await shot("model-settings");
  await page.click("#model-settings .primary");
  await page.waitForSelector("#modal",{state:"hidden"});
  await page.waitForFunction(()=>document.querySelector("#catalog").textContent.includes("思考 low"));
  const models = (await (await call(secret)).json()).data;
  const flash = models.find(m=>m.id==="DeepSeek-Flash");
  assert.equal(flash.max_input_tokens,400000);
  assert.equal(flash.gateway_defaults.effort,"low");
  assert.equal(JSON.parse(readFileSync(join(cwd,"hub.json.models.local.json"),"utf8"))["cn/dfmodel"].context,400000);
  await page.click('[aria-label="设置 DeepSeek-Flash"]');
  await page.click("#defaults-reset");
  await page.click("#model-settings .primary");
  await page.waitForSelector("#modal",{state:"hidden"});
  await page.waitForFunction(()=>document.querySelector("#catalog").textContent.includes("DeepSeek-Flash"));
  assert.equal((await (await call(secret)).json()).data.find(m=>m.id==="DeepSeek-Flash").context_length,1000000);
  await page.click("[data-realm=intl]");
  await page.waitForFunction(()=>document.querySelector("#model-tip").textContent.startsWith("国际"));
  assert(!(await page.textContent("#catalog")).includes("auto"));
  await page.locator("#catalog button.quiet").first().click();
  assert.equal(await page.inputValue("#sample-realm"),"intl");
  assert.match(await page.textContent("#sample"), /Qwen3.8-Max/);
  await page.click("#check-route");
  await page.waitForSelector("#preview:visible");
  assert.equal(await page.inputValue("#preview-model"),"Qwen3.8-Max");
  assert.equal(await page.inputValue("#preview-realm"),"intl");
  await page.click("#preview button");
  await page.waitForSelector("#decision:not(:empty)");
  assert.match(await page.textContent("#decision"),/允许/);
  await nav("recent");
  await page.locator("#logs button").first().click();
  await page.waitForSelector("#details:visible");
  await page.keyboard.press("Escape");
  await nav("accounts");
  assert.match(await page.textContent("#account-list"),/已用 720 \/ 2,000 积分/);
  await shot("accounts");
  await page.getByRole("button",{name:"同步额度"}).first().click();
  await page.waitForSelector("#account-list .sync-warning");
  assert.match(await page.textContent("#account-list"),/剩余 1,280 积分/);
  await page.getByRole("button",{name:"同步额度"}).first().click();
  await page.waitForSelector("#account-list .sync-warning",{state:"detached"});
  await page.click("#accounts [data-add-account]");
  await page.click("#methods button:last-child");
  await page.waitForSelector("#pat:visible");
  await page.selectOption("#enrollment-realm","intl");
  assert(!await page.isVisible("#vpc-field"));
  await page.keyboard.press("Escape");
  await page.locator("#account-list .switch").first().click();
  await page.waitForSelector("#account-list .switch[aria-checked=false]");
  await page.waitForFunction(()=>document.querySelectorAll("#account-list .switch[aria-checked=false]").length===2);
  await page.locator("#account-list .switch").first().click();
  await page.waitForSelector("#account-list .switch[aria-checked=true]");
  await nav("overview");
  assert.match(await page.textContent("#total-cost"), /9 积分/);
  assert.match(await page.textContent("#usage-breakdown"), /缓存读取 9,000.*未命中输入 1,920.*未命中输入 \+ 输出 4,686.*输出中含思考 900/);
  // Time-series layout fixture only. Request authentication and actual counters
  // are checked above against the running gateway before this interception.
  await page.route("**/admin/status",async route=>{
    const r = await route.fetch();
    const json = await r.json();
    const now = Date.parse(json.runtime.now);
    const last = Math.floor(now/60000);
    json.runtime.started_at = new Date(now-3600000).toISOString();
    json.recent[0].outcome = "stream_error";
    json.recent[0].usage.stream_error = 400;
    const u = json.usage;
    const counts = [0,0,1,3,2,5,3,1,1,0,0,2,4,6,3,2,4,3,5,8,9,7,4,2,3,1,2,0,1,1,3,4,3,4,2,2,3,5,7,10,8,12,9,6,4,3,2,1,2,3,5,4,6,5,3,2,2,1,3,4];
    for (const k of ["requests","input","output","credits","inputs","outputs","charges"]) u[k]=0;
    counts.forEach((n,i)=>{
      const minute = last-59+i;
      const row={requests:n,input:n*1820,output:n*461,credits:n*1.5,inputs:n,outputs:n,charges:n};
      for (const [k,val] of Object.entries(row)) u[k]+=val;
      u.minutes[minute%60]={minute,...row};
    });
    Object.assign(u,{cache_read:1500*u.inputs,uncached_input:320*u.inputs,cache_reports:u.inputs,
      reasoning_reports:u.outputs,reasoning_tokens:150*u.outputs});
    await route.fulfill({response:r,json});
  });
  await page.click("#refresh");
  await page.waitForSelector("#refresh:enabled");
  await page.waitForSelector("#toast",{state:"hidden"});
  await page.mouse.move(0,0);
  await shot("overview");
  await page.click("#chart");
  await page.keyboard.press("ArrowLeft");
  await page.waitForSelector("#point:visible");
  await page.click("[data-series=credits]");
  await page.selectOption("#interval","15");
  await page.mouse.move(0,0);
  await page.evaluate(()=>document.activeElement.blur());
  await page.locator("#workspace").evaluate(main=>main.scrollTop=0);
  await page.setViewportSize({width:390,height:844});
  await shot("mobile");
  await nav("recent");
  await page.fill("#filter-log","400");
  await page.waitForSelector("#logs .bad");
  assert.equal(await page.textContent("#logs .bad"),"SSE 400");
  await page.locator("#logs button").first().click();
  await page.waitForSelector("#details:visible");
  assert.match(await page.textContent("#details"),/200 · 流内错误 400/);
  await page.keyboard.press("Escape");
  await page.unroute("**/admin/status");
  await nav("api");
  await shot("mobile-api");
  await page.click("#keys .edit-limit");
  await page.check("#reset-spend");
  assert(await page.isVisible("#reset-note"));
  await page.click("#budget .primary");
  await page.waitForFunction(()=>document.getElementById("keys").textContent.includes("已用 0 / 25 积分"));
  await nav("models");
  await page.mouse.move(0,0);
  await page.waitForSelector("#toast",{state:"hidden"});
  await shot("mobile-models");
  await page.emulateMedia({colorScheme:"dark", reducedMotion:"reduce"});
  await nav("overview");
  await shot("dark");
  await nav("api");
  await page.click("#keys .remove");
  await page.click("#revoke .danger");
  await page.waitForSelector("#keys .remove",{state:"detached"});
  assert.equal((await call(secret)).status,401);
  await page.click("#menu");
  await page.click("#logout");
  await page.waitForSelector("#welcome");
  assert.deepEqual(errors,[]);
  console.log("Dashboard browser checks passed", browser.version());
} catch (e) {
  console.error(e,errors);
  if (page && !await page.isVisible("#created")) await page.screenshot({path:join(root,"failure.png")});
  process.exitCode=1;
} finally {
  await browser?.close();
  await stop();
  mock.close();
}
