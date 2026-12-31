"use strict";
const $ = id => document.getElementById(id);
const sleep = ms => new Promise(r => setTimeout(r, ms));
const SHOW = 10; // 默认显示的记录条数

let info = {}, results = [], showAll = false, abort = null;

/* ---------- 显示 ---------- */

const fmtSpeed = m => m >= 100 ? Math.round(m).toString() : m >= 10 ? m.toFixed(1) : m.toFixed(2);
const fmtMs = v => (v >= 10 ? v.toFixed(0) : v.toFixed(1)) + " ms";
// 对数刻度：1 Mbps 在最左，10 Gbps 在最右
const place = m => Math.min(100, Math.max(0, Math.log10(Math.max(m, 1)) * 25));

function setLane(kind, mbps) {
  const el = $("lane-" + kind);
  el.querySelector("b").textContent = mbps ? fmtSpeed(mbps) : "0";
  el.querySelector("span").textContent = mbps ? fmtSpeed(mbps / 8) + " MB/s" : "";
  el.querySelector(".wire div").style.width = place(mbps) + "%";
}

function say(text, bad) {
  $("verdict").textContent = text;
  $("verdict").classList.toggle("bad", !!bad);
}

function niceMax(v) {
  const p = 10 ** Math.floor(Math.log10(v));
  return [1, 1.5, 2, 3, 4, 5, 6, 8, 10].find(k => k * p >= v) * p;
}

const curves = { down: [], up: [] };
function drawTrace(dur) {
  const top = niceMax(Math.max(10, ...curves.down.map(p => p[1]), ...curves.up.map(p => p[1])));
  for (const k of ["down", "up"]) {
    $("p-" + k).setAttribute("d", curves[k].map(([t, v], i) =>
      (i ? "L" : "M") + Math.min(1000, t / dur).toFixed(1) + " " + (200 - v / top * 200).toFixed(1)).join(""));
  }
  const plot = document.querySelector(".plot");
  plot.querySelector(".ymax").textContent = top + " Mbps";
  plot.querySelector(".ymid").textContent = top / 2;
  plot.querySelector(".x1").textContent = dur + " 秒";
}

/* ---------- 测量 ---------- */

// 延迟取“发出请求到收到首字节”，不含浏览器排队时间
async function pingOnce(signal) {
  const url = "/api/ping?" + Math.random().toString(36).slice(2);
  const t0 = performance.now();
  await fetch(url, { cache: "no-store", signal });
  const whole = performance.now() - t0;
  const e = performance.getEntriesByName(new URL(url, location.href).href).pop();
  performance.clearResourceTimings();
  return e && e.requestStart > 0 && e.responseStart > e.requestStart ? e.responseStart - e.requestStart : whole;
}

const median = a => a.length ? [...a].sort((x, y) => x - y)[a.length >> 1] : 0;

async function measurePing(signal) {
  const xs = [];
  for (let i = 0; i < 23; i++) {
    const v = await pingOnce(signal);
    if (i > 2) xs.push(v); // 前几次含建立连接的开销
    await sleep(20);
  }
  let j = 0;
  for (let i = 1; i < xs.length; i++) j += Math.abs(xs[i] - xs[i - 1]);
  return { ping: median(xs), jitter: j / (xs.length - 1) };
}

// samples 是累计值 [毫秒, 字节]；取窗口内的平均速度
function rate(samples, from) {
  const b = samples[samples.length - 1];
  let a = samples[0];
  for (const s of samples) { if (s[0] <= from) a = s; else break; }
  return b[0] > a[0] ? (b[1] - a[1]) * 8 / (b[0] - a[0]) / 1000 : 0;
}

function transfer(kind, dur, streams, signal) {
  return new Promise((resolve, reject) => {
    const samples = [], loaded = [], workers = [];
    const stop = new AbortController();
    const limit = dur * 1000;
    let finished = false, timer, lastData = performance.now();

    const finish = err => {
      if (finished) return;
      finished = true;
      clearInterval(timer);
      workers.forEach(w => w.terminate());
      stop.abort();
      signal.removeEventListener("abort", onAbort);
      if (err) return reject(err);
      // 开头的提速阶段不计入平均值
      resolve({ mbps: rate(samples, Math.min(2000, limit * 0.2)), loaded });
    };
    const onAbort = () => finish(new DOMException("已停止", "AbortError"));
    signal.addEventListener("abort", onAbort);

    const spawn = msg => {
      for (let i = 0; i < streams; i++) {
        const w = new Worker("worker.js");
        w.onmessage = ({ data }) => data.error ? finish(new Error(data.error)) : (total += data.bytes);
        w.onerror = () => finish(new Error("测速线程启动失败"));
        w.postMessage(msg);
        workers.push(w);
      }
    };
    const push = (t, bytes) => {
      if (finished) return;
      if (!samples.length || bytes > samples[samples.length - 1][1]) lastData = performance.now();
      samples.push([t, bytes]);
      const now = rate(samples, t - 600);
      curves[kind].push([t, now]);
      setLane(kind, now);
      drawTrace(dur);
      if (t >= limit) finish();
    };
    let total = 0;

    if (kind === "down") {
      const t0 = performance.now();
      spawn({ kind });
      timer = setInterval(() => {
        push(performance.now() - t0, total);
        if (performance.now() - lastData > 6000) finish(new Error("6 秒没有收到数据"));
      }, 100);
    } else {
      const id = Array.from(crypto.getRandomValues(new Uint8Array(12)), b => b.toString(16).padStart(2, "0")).join("");
      timer = setInterval(() => {
        if (performance.now() - lastData > 6000) finish(new Error("6 秒没有传出数据"));
      }, 500);
      (async () => {
        const res = await fetch("/api/up/stat?id=" + id, { signal: stop.signal });
        if (!res.ok) throw new Error(await res.text());
        const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
        let buf = "", t0 = null;
        for (;;) {
          const { done, value } = await reader.read();
          if (done) throw new Error("服务器中断了连接");
          buf += value;
          const parts = buf.split("\n\n");
          buf = parts.pop();
          for (const p of parts) {
            const { t, b } = JSON.parse(p.slice(6));
            if (t0 === null) spawn({ kind, id }); // 会话建立后再开始上传
            if (t0 === null || b === 0) t0 = t;   // 从真正收到数据时起算
            push(t - t0, b);
          }
        }
      })().catch(finish);
    }

    (async () => { // 边跑满带宽边测延迟
      await sleep(1000);
      while (!finished) {
        loaded.push(await pingOnce(stop.signal));
        await sleep(250);
      }
    })().catch(() => {});
  });
}

/* ---------- 结论 ---------- */

function verdict(r) {
  const top = Math.max(r.down, r.up), low = Math.min(r.down, r.up);
  const out = [];
  if (info.local) out.push("你是在服务器本机上测的，结果不代表网络速度。");
  else if (top >= 85 && top <= 100) out.push("速度停在百兆附近，多半有一段只协商到了 100M。换根网线试试（八根芯都要通），再看看交换机和路由器的网口是不是百兆。");
  else if (top >= 880 && top <= 1000) out.push("千兆已经跑满了。");
  else if (top >= 2150 && top <= 2500) out.push("2.5G 已经跑满了。");
  else if (top >= 8800) out.push("万兆已经跑满了。");
  else if (top < 85) out.push("低于百兆。用 Wi‑Fi 的话离路由器近一点、换 5 GHz 再测；插网线的话先查网线和网口。");
  else if (top < 880) out.push("高于百兆，没跑满千兆。Wi‑Fi 下这很常见；插着千兆网线的话，看看测速时服务器的 CPU 是否已经满载。");
  else out.push("超过了千兆。这个速度下瓶颈可能在浏览器或服务器 CPU，不一定是网络。");
  if (low > 0 && top / low >= 2) out.push(`${r.down < r.up ? "下载" : "上传"}明显偏慢，只有另一方向的 ${Math.round(low / top * 100)}%。`);
  if (r.loaded - r.ping >= 30) out.push(`跑满时延迟会涨到 ${fmtMs(r.loaded)}，这时打游戏或开视频会议会卡。`);
  return out.join("");
}

/* ---------- 流程 ---------- */

async function run() {
  abort = new AbortController();
  const { signal } = abort;
  const dur = +$("dur").value, streams = +$("streams").value;
  const fields = [$("dur"), $("streams")];
  fields.forEach(f => f.disabled = true);
  $("go").textContent = "停止";
  curves.down = []; curves.up = [];
  setLane("down", 0); setLane("up", 0);
  ["ping", "jitter", "loaded"].forEach(k => $("m-" + k).textContent = "–");

  try {
    await loadInfo();
    const warn = info.others ? "有别的设备也在测速，两边会互相抢带宽，结果会偏低。" : "";
    say("正在测延迟…" + warn);
    const r = await measurePing(signal);
    $("m-ping").textContent = fmtMs(r.ping);
    $("m-jitter").textContent = fmtMs(r.jitter);
    $("trace").hidden = false;

    const loaded = [];
    for (const [kind, name] of [["down", "下载"], ["up", "上传"]]) {
      say(`正在测${name}…` + warn);
      $("lane-" + kind).classList.add("running");
      const t = await transfer(kind, dur, streams, signal);
      $("lane-" + kind).classList.remove("running");
      r[kind] = t.mbps;
      loaded.push(...t.loaded);
      setLane(kind, t.mbps);
      await sleep(300);
    }
    r.loaded = median(loaded);
    if (loaded.length) $("m-loaded").textContent = fmtMs(r.loaded);
    say(verdict(r) + warn);

    const res = await fetch("/api/results", {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ...r, streams, note: $("note").value }),
    });
    if (!res.ok) say(verdict(r) + "不过这次记录没存上：" + await res.text(), true);
    await loadResults();
  } catch (e) {
    if (e.name === "AbortError") say("已停止，这次没有保存。");
    else say(`测速中断：${e.message}。确认服务器还在运行、设备没有切换网络，然后重新测。`, true);
  } finally {
    document.querySelectorAll(".running").forEach(el => el.classList.remove("running"));
    fields.forEach(f => f.disabled = false);
    $("go").textContent = "重新测速";
    abort = null;
  }
}

/* ---------- 记录 ---------- */

function fmtTime(s) {
  const d = new Date(s), now = new Date();
  const hm = d.toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit", hour12: false });
  if (d.toDateString() === now.toDateString()) return "今天 " + hm;
  const y = d.getFullYear() === now.getFullYear() ? "" : d.getFullYear() + "/";
  return `${y}${d.getMonth() + 1}/${d.getDate()} ${hm}`;
}

function renderResults() {
  const table = document.querySelector("#history table");
  $("empty").hidden = results.length > 0;
  table.hidden = !results.length;
  $("more").hidden = showAll || results.length <= SHOW;
  $("more").textContent = `显示全部 ${results.length} 条`;
  table.tBodies[0].replaceChildren(...(showAll ? results : results.slice(0, SHOW)).map(r => {
    const tr = document.createElement("tr");
    const cell = (text, cls) => { const td = tr.insertCell(); td.textContent = text; td.className = cls || ""; return td; };
    cell(r.note || "未填写", r.note ? "" : "dim");
    cell(fmtSpeed(r.down), "n d").title = "下载 Mbps";
    cell(fmtSpeed(r.up), "n u").title = "上传 Mbps";
    cell(fmtMs(r.ping), "n ping");
    cell(`${r.device} ${r.ip}`, "dim dev");
    cell(fmtTime(r.time), "dim time");
    const del = document.createElement("button");
    del.type = "button"; del.className = "del"; del.textContent = "删除";
    del.onclick = async () => {
      if (!confirm(`删除“${r.note || "未填写"}”${fmtTime(r.time)} 的记录？`)) return;
      const res = await fetch("/api/results/" + r.id, { method: "DELETE" }).catch(() => null);
      if (!res || !res.ok) return say("没删掉，请检查服务器是否还在运行、数据目录能否写入。", true);
      loadResults();
    };
    cell("").append(del);
    return tr;
  }));
}

async function loadResults() {
  const res = await fetch("/api/results");
  if (res.ok) { results = await res.json(); renderResults(); }
}

async function loadInfo() {
  const res = await fetch("/api/info");
  if (!res.ok) throw new Error("HTTP " + res.status);
  info = await res.json();
  $("route").textContent = `本机 ${info.ip} 连到 ${info.host}（${location.host}）`;
}

$("controls").onsubmit = e => { e.preventDefault(); abort ? abort.abort() : run(); };
$("more").onclick = () => { showAll = true; renderResults(); };
try { $("note").value = localStorage.getItem("note") || ""; } catch {}
$("note").onchange = () => { try { localStorage.setItem("note", $("note").value.trim()); } catch {} };
loadInfo().then(loadResults).catch(() => { $("route").textContent = "连不上服务器，刷新页面重试"; });
