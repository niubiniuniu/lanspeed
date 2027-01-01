// 每个连接一个 worker，收发数据不占用界面线程，高速网络下能用上多个 CPU 核心。
const ctl = new AbortController();
const sleep = ms => new Promise(r => setTimeout(r, ms));

onmessage = async ({ data }) => {
  if (data.stop) { // 主动断开再退出：有的浏览器直接结束 worker 时，连接还会占用一阵子
    ctl.abort();
    close();
    return;
  }
  const once = data.kind === "down" ? () => down(data.url) : () => up(data.url, data.body);
  // 网络差时个别连接会断，重连即可；真的传不动由界面那边计时判断
  for (let wait = 200; !ctl.signal.aborted; wait = Math.min(wait * 2, 2000)) {
    try {
      await once();
      wait = 100;
    } catch (e) {
      if (ctl.signal.aborted) return;
      if (e.status) return postMessage({ error: e.message });
      await sleep(wait);
    }
  }
};

function check(res) {
  // 502～504 是反代暂时连不上，可以重试，其他错误重试没有意义
  if (!res.ok) throw Object.assign(new Error("服务器返回 " + res.status), { status: res.status < 502 && res.status });
}

async function down(url) {
  const res = await fetch(url, { cache: "no-store", signal: ctl.signal });
  check(res);
  const reader = res.body.getReader();
  let bytes = 0, last = performance.now();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return;
    bytes += value.length;
    const now = performance.now();
    if (now - last >= 50) { postMessage({ bytes }); bytes = 0; last = now; }
  }
}

async function up(url, body) {
  check(await fetch(url, { method: "POST", body, signal: ctl.signal }));
}
