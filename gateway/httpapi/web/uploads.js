import { newRequestID } from "./http-client.js";

// Keep each file's transport identity until the user picks a new batch.
// Retries skip completed uploads even when the final task submission failed.
export function uploadBatch(files, { limit = Infinity, purpose = "material" } = {}) {
  const items = Array.from(files, file => ({ file, key: newRequestID(), id: 0 }));
  if (items.length > limit) throw new Error(`一次最多选择 ${limit} 个文件。`);
  return { ref: newRequestID(), purpose, items };
}

export async function sendBatch(batch, api, signal, progress = () => {}) {
  const ids = [];
  for (const item of batch.items) {
    signal.throwIfAborted();
    if (!item.id) {
      const { file, key } = item;
      progress(`正在上传 ${ids.length + 1}/${batch.items.length} · ${file.name}`);
      const body = new FormData();
      body.append("file", file);
      body.append("batch_ref", batch.ref);
      body.append("purpose", batch.purpose);
      try {
        const { file: saved } = await api("/api/files", {
          method: "POST", headers: { "Idempotency-Key": key }, body,
        });
        if (!Number.isSafeInteger(saved?.id) || saved.id <= 0) throw new Error("没有收到文件编号，请重试。");
        item.id = saved.id;
      } catch (err) {
        if (signal.aborted) throw err;
        const saved = ids.length ? `已有 ${ids.length} 个文件保存到文件中心。` : "";
        throw new Error(`${file.name} 上传失败。${err.message} ${saved}重试会从这个文件继续。`, { cause: err });
      }
    }
    ids.push(item.id);
  }
  signal.throwIfAborted();
  return ids;
}
