"use strict";
const $ = id => document.getElementById(id);
const sleep = ms => new Promise(r => setTimeout(r, ms));
const SHOW = 10; // 默认显示的记录条数

let info = {}, protocol = "", results = [], showAll = false, abort = null;

/* ---------- 显示 ---------- */

const fmtSpeed = m => m >= 100 ? Math.round(m).toString() : m >= 10 ? m.toFixed(1) : m.toFixed(2);
const fmtMs = v => (v >= 10 ? v.toFixed(0) : v.toFixed(1)) + " ms";

function setCell(kind, mbps) {
  const el = $("cell-" + kind);
  el.querySelector("b").textContent = mbps ? fmtSpeed(mbps) : "–";
  el.querySelector("span").textContent = mbps ? fmtSpeed(mbps / 8) + " MB/s" : "";
}

/* 仪表盘：刻度等距排列，相邻刻度之间按比例走 */
const STOPS = [0, 10, 100, 500, 1000, 2500, 5000, 10000];
const dial = { target: 0, now: 0, raf: 0 };

function dialPos(m) {
  const i = STOPS.findIndex(s => m < s);
  if (i < 0) return 1;
  return (i - 1 + (m - STOPS[i - 1]) / (STOPS[i] - STOPS[i - 1])) / (STOPS.length - 1);
}

STOPS.forEach((v, i) => {
  const a = (135 + 270 * i / (STOPS.length - 1)) * Math.PI / 180;
  const t = document.createElementNS("http://www.w3.org/2000/svg", "text");
  t.setAttribute("x", 200 + 123 * Math.cos(a));
  t.setAttribute("y", 205 + 123 * Math.sin(a));
  t.textContent = v;
  $("ticks").append(t);
});

function paintDial() {
  // 指针平滑追赶目标值，避免每 100 毫秒跳一下
  dial.now += (dial.target - dial.now) * 0.14;
  if (Math.abs(dial.target - dial.now) < 0.0005) dial.now = dial.target;
  $("fill").style.strokeDasharray = dial.now * 100 + " 200";
  $("needle").style.transform = `rotate(${135 + 270 * dial.now}deg)`;
  dial.raf = requestAnimationFrame(paintDial);
}

function setDial(mbps) {
  dial.target = dialPos(mbps);
  $("dial-num").textContent = mbps ? fmtSpeed(mbps) : "0";
}

function setState(state) {
  document.body.dataset.state = state;
  cancelAnimationFrame(dial.raf);
  if (state === "running") {
    dial.now = 0;
    $("dial").className = "down";
    $("dial-unit").textContent = "正在测延迟";
    setDial(0);
    paintDial();
  }
  document.querySelectorAll("#controls input[type=radio]").forEach(e => e.disabled = state === "running");
}

function say(text, bad) {
  $("verdict").textContent = text;
  $("verdict").classList.toggle("bad", !!bad);
}

const curves = { down: [], up: [] };
function drawSparks(dur) {
  // 两张小图共用纵轴，高低可以直接比较
  const top = Math.max(1, ...curves.down.map(p => p[1]), ...curves.up.map(p => p[1])) * 1.08;
  for (const k of ["down", "up"]) {
    const pts = curves[k].map(([t, v]) => Math.min(100, t / dur / 10).toFixed(2) + " " + (40 - v / top * 40).toFixed(2));
    const line = pts.length ? "M" + pts.join("L") : "";
    const el = $("cell-" + k);
    el.querySelector(".line").setAttribute("d", line);
    el.querySelector(".area").setAttribute("d", pts.length ? `${line}L${pts.at(-1).split(" ")[0]} 40L${pts[0].split(" ")[0]} 40Z` : "");
  }
}

/* ---------- 测量 ---------- */

// 延迟取“发出请求到收到首字节”，不含浏览器排队时间
async function pingOnce(signal) {
  const url = "/api/ping?" + Math.random().toString(36).slice(2);
  const t0 = performance.now();
  await (await fetch(url, { cache: "no-store", signal })).arrayBuffer();
  const whole = performance.now() - t0;
  // 浏览器要过一小会儿才写入计时数据，最多等 60 毫秒
  let e;
  for (let i = 0; i < 6 && !e; i++) {
    await sleep(i ? 12 : 0);
    e = performance.getEntriesByName(new URL(url, location.href).href).pop();
  }
  performance.clearResourceTimings();
  if (e && e.nextHopProtocol) protocol = e.nextHopProtocol;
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

const START_WAIT = 15000; // 建立连接到第一批数据，最多等多久
const STALL_WAIT = 10000; // 中途断流，最多等多久

// 上传用的随机数据只生成一次，几条连接共用，手机上省内存也省时间
let payload;
function uploadBody() {
  if (!payload) {
    const piece = new Uint8Array(1 << 20);
    for (let i = 0; i < piece.length; i += 65536) crypto.getRandomValues(piece.subarray(i, i + 65536));
    payload = new Blob(Array(32).fill(piece));
  }
  return payload;
}

class StallError extends Error {}

function transfer(kind, dur, streams, signal) {
  return new Promise((resolve, reject) => {
    const samples = [], loaded = [], workers = [];
    const stop = new AbortController();
    const limit = dur * 1000;
    let finished = false, flowing = false, lastData = performance.now();
    const timer = setInterval(() => {
      if (performance.now() - lastData > (flowing ? STALL_WAIT : START_WAIT)) finish(new StallError());
    }, 500);

    const finish = err => {
      if (finished) return;
      finished = true;
      clearInterval(timer);
      clearInterval(sampler);
      workers.forEach(w => {
        w.postMessage({ stop: true });
        setTimeout(() => w.terminate(), 1000);
      });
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
      if (bytes > (samples.length ? samples[samples.length - 1][1] : 0)) {
        flowing = true;
        lastData = performance.now();
      }
      samples.push([t, bytes]);
      const now = rate(samples, t - 600);
      curves[kind].push([t, now]);
      setCell(kind, now);
      setDial(now);
      drawSparks(dur);
      if (t >= limit) finish();
    };
    let total = 0, sampler;

    if (kind === "down") {
      let t0 = performance.now();
      spawn({ kind, url: "/api/down?sec=" + (dur + START_WAIT / 1000) });
      sampler = setInterval(() => {
        if (!total) t0 = performance.now(); // 从真正收到数据时起算
        push(performance.now() - t0, total);
      }, 100);
    } else {
      const id = Array.from(crypto.getRandomValues(new Uint8Array(12)), b => b.toString(16).padStart(2, "0")).join("");
      (async () => {
        const res = await fetch("/api/up/stat?id=" + id, { signal: stop.signal });
        if (!res.ok) throw new Error(await res.text());
        const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
        let buf = "", t0 = null;
        for (;;) {
          const { done, value } = await reader.read();
          if (done) throw new StallError();
          buf += value;
          const parts = buf.split("\n\n");
          buf = parts.pop();
          for (const p of parts) {
            const { t, b } = JSON.parse(p.slice(6));
            if (t0 === null) spawn({ kind, url: "/api/up?id=" + id, body: uploadBody() }); // 会话建立后再开始上传
            if (t0 === null || b === 0) t0 = t;   // 从真正收到数据时起算
            push(t - t0, b);
          }
        }
      })().catch(e => finish(e instanceof TypeError ? new StallError() : e)); // TypeError 是连接断开
    }

    (async () => { // 边跑满带宽边测延迟
      await sleep(1000);
      while (!finished) {
        loaded.push(await pingOnce(stop.signal));
        // 测速中显示最近 3 次的中间值，全部测完再换成整体的中间值
        if (!finished) $("m-loaded").textContent = fmtMs(median(loaded.slice(-3)));
        await sleep(250);
      }
    })().catch(() => {});
  });
}

/* ---------- 结论 ---------- */

function lanVerdict(r, top) {
  if (top >= 85 && top <= 100) return "速度停在百兆附近，多半有一段只协商到了 100M。换根网线试试（八根芯都要通），再看看交换机和路由器的网口是不是百兆。";
  if (top >= 880 && top <= 1000) return "千兆已经跑满了。";
  if (top >= 2150 && top <= 2500) return "2.5G 已经跑满了。";
  if (top >= 8800) return "万兆已经跑满了。";
  if (top < 85) return "低于百兆。用 Wi‑Fi 的话离路由器近一点、换 5 GHz 再测；插网线的话先查网线和网口。";
  if (top < 880) return "高于百兆，没跑满千兆。Wi‑Fi 下这很常见；插着千兆网线的话，看看测速时服务器的 CPU 是否已经满载。";
  return "超过了千兆。这个速度下瓶颈可能在浏览器或服务器 CPU，不一定是网络。";
}

function wanVerdict(r, top) {
  const out = [top >= 880 && top <= 1000 ? "接近千兆，这条公网线路基本跑满了。"
    : "这是你到服务器的公网速度，由你的宽带、服务器带宽和中间线路里最慢的一段决定。"];
  if (protocol === "h2" || protocol === "h3") { /* 上下行差距多半是协议造成的，由后面的提示说明 */ }
  else if (r.up * 2 <= r.down) out.push("上传比下载低很多，家用宽带通常都是这样。");
  else if (r.down * 2 <= r.up) out.push("下载比上传慢很多，可能是线路拥堵，或服务器出口限速。");
  if (r.ping >= 150) out.push(`到服务器的延迟有 ${fmtMs(r.ping)}，距离远也会拉低速度。`);
  return out.join("");
}

function verdict(r) {
  const top = Math.max(r.down, r.up), low = Math.min(r.down, r.up);
  const out = [];
  if (info.local) out.push("你是在服务器本机上测的，结果不代表网络速度。");
  else if (info.lan) {
    out.push(lanVerdict(r, top));
    if (low > 0 && top / low >= 2) out.push(`${r.down < r.up ? "下载" : "上传"}明显偏慢，只有另一方向的 ${Math.round(low / top * 100)}%。`);
  } else out.push(wanVerdict(r, top));
  if (r.loaded - r.ping >= 30) out.push(`跑满时延迟会涨到 ${fmtMs(r.loaded)}，这时打游戏或开视频会议会卡。`);
  // HTTP/2、HTTP/3 会把多条连接并成一条，延迟一高速度就上不去
  const ver = { h2: "HTTP/2", h3: "HTTP/3" }[protocol];
  if (ver) out.push(`网站反代用了 ${ver}，多条连接会并成一条，结果可能偏低。改用 HTTP/1.1 的方法见 README。`);
  return out.join("");
}

/* ---------- 流程 ---------- */

async function run(byKeyboard) {
  abort = new AbortController();
  const { signal } = abort;
  const form = new FormData($("controls")); // 要在禁用选项之前读取
  const dur = +form.get("dur"), streams = +form.get("streams");
  let state = "idle";
  curves.down = []; curves.up = [];
  drawSparks(dur);
  setCell("down", 0); setCell("up", 0);
  ["ping", "jitter", "loaded"].forEach(k => $("m-" + k).textContent = "–");
  setState("running");
  if (byKeyboard) $("stop").focus({ preventScroll: true });
  scrollTo({ top: 0, behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth" });

  try {
    await loadInfo();
    const warn = info.others ? "有别的设备也在测速，两边会互相抢带宽，结果会偏低。" : "";
    say("正在测延迟…" + warn);
    const r = await measurePing(signal);
    $("m-ping").textContent = fmtMs(r.ping);
    $("m-jitter").textContent = fmtMs(r.jitter);

    const loaded = [];
    for (const [kind, name] of [["down", "下载"], ["up", "上传"]]) {
      say(`正在测${name}…` + warn);
      $("dial").className = kind;
      $("dial-unit").textContent = name + " Mbps";
      setDial(0);
      let t;
      try {
        t = await transfer(kind, dur, streams, signal);
      } catch (e) {
        if (!(e instanceof StallError)) throw e;
        // 断流多半是线路一时不通，缓一下自动重来一次
        say(`${name}断流了，正在重试…`);
        await sleep(1500);
        if (signal.aborted) throw new DOMException("已停止", "AbortError");
        curves[kind] = [];
        setCell(kind, 0);
        t = await transfer(kind, dur, streams, signal).catch(e => {
          throw e instanceof StallError ? Object.assign(e, { phase: name, r }) : e;
        });
      }
      r[kind] = t.mbps;
      loaded.push(...t.loaded);
      setCell(kind, t.mbps);
      setDial(t.mbps);
      await sleep(500);
    }
    r.loaded = median(loaded);
    if (loaded.length) $("m-loaded").textContent = fmtMs(r.loaded);
    state = "done";
    say(verdict(r) + warn);

    const res = await fetch("/api/results", {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ...r, streams, note: $("note").value }),
    });
    if (!res.ok) say(verdict(r) + "不过这次记录没存上：" + await res.text(), true);
    await loadResults();
  } catch (e) {
    if (e.name === "AbortError") say("已停止，这次没有保存。");
    else if (e instanceof StallError) {
      const shaky = e.r.jitter >= 50 || e.r.ping >= 300;
      say(`${e.phase}没测成，重试一次后还是传不动数据，这次没有保存。` + (shaky
        ? `你到服务器的线路不稳定（延迟 ${fmtMs(e.r.ping)}，抖动 ${fmtMs(e.r.jitter)}），换个网络或过一会儿再测。`
        : "确认服务器还在运行、设备没有切换网络，然后重新测。"), true);
    } else if (e instanceof TypeError) say("连不上服务器。确认服务器还在运行、设备能上网，然后重新测。", true);
    else say(`测速中断：${e.message}。`, true);
  } finally {
    setState(state);
    $("go").firstChild.textContent = state === "done" ? "再测一次" : "开始";
    if (byKeyboard) $("go").focus({ preventScroll: true });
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
    cell(`${r.device} ${r.place}`, "dim dev");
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
  $("me").textContent = info.ip;
  $("me-place").textContent = info.place === info.ip ? "" : info.place;
  $("host").textContent = info.host;
  $("addr").textContent = location.host;
}

$("go").onclick = e => { if (!abort) run(e.detail === 0); }; // detail 为 0 表示用键盘触发，才需要移动焦点
$("stop").onclick = () => abort && abort.abort();
$("controls").onsubmit = e => e.preventDefault();
$("more").onclick = () => { showAll = true; renderResults(); };
try { $("note").value = localStorage.getItem("note") || ""; } catch {}
$("note").onchange = () => { try { localStorage.setItem("note", $("note").value.trim()); } catch {} };
loadInfo().then(() => {
  say(info.lan ? "测这台设备到服务器之间的速度，和宽带无关。" : "测你到这台服务器的公网速度。");
  return loadResults();
}).catch(() => { $("addr").textContent = "连不上服务器，刷新页面重试"; });
