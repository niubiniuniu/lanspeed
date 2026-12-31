// 每个连接一个 worker，收发数据不占用界面线程，高速网络下能用上多个 CPU 核心。
onmessage = async ({ data }) => {
  try {
    if (data.kind === "down") await down();
    else await up(data.id);
  } catch (e) {
    postMessage({ error: String(e && e.message || e) });
  }
};

async function down() {
  const res = await fetch("/api/down", { cache: "no-store" });
  if (!res.ok) throw new Error("HTTP " + res.status);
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

async function up(id) {
  const piece = new Uint8Array(1 << 20);
  for (let i = 0; i < piece.length; i += 65536) crypto.getRandomValues(piece.subarray(i, i + 65536));
  const body = new Blob(Array(32).fill(piece));
  for (;;) {
    const res = await fetch("/api/up?id=" + id, { method: "POST", body });
    if (!res.ok) throw new Error("HTTP " + res.status);
  }
}
