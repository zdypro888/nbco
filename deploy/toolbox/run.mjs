// One request per container. Child stdout is data and never protocol traffic.
import { spawn } from "node:child_process";
import { constants, closeSync, fstatSync, mkdirSync, openSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { createInterface } from "node:readline";
import { extname } from "node:path";
import { runBrowser } from "./browser.mjs";

const maxFiles = 8;
const maxBytes = 8 * 1024 * 1024;
const python = "/opt/python/bin/python";
const packages = new Set(["openpyxl", "xlsxwriter", "pypdf", "python-docx", "pillow", "beautifulsoup4"]);
const languages = new Map([
  ["python", [python, "program.py"]],
  ["javascript", [process.execPath, "program.mjs"]],
  ["shell", ["/bin/sh", "program.sh"]],
]);

function run(program, args, timeout, env = process.env) {
  return new Promise((resolve, reject) => {
    const child = spawn(program, args, { stdio: ["ignore", "pipe", "pipe"], env, detached: true });
    let truncated = false;
    let timedOut = false;
    function capture(stream) {
      const data = [];
      let remaining = 24 * 1024;
      stream.on("data", chunk => {
        if (chunk.length > remaining) truncated = true;
        if (remaining > 0) data.push(chunk.subarray(0, remaining));
        remaining = Math.max(0, remaining - chunk.length);
      });
      return () => Buffer.concat(data).toString("utf8");
    }
    const stdout = capture(child.stdout);
    const stderr = capture(child.stderr);
    const killGroup = () => {
      try { process.kill(-child.pid, "SIGKILL"); } catch { /* already stopped */ }
    };
    const timer = setTimeout(() => { timedOut = true; killGroup(); }, timeout);
    child.once("error", reject);
    child.once("exit", killGroup);
    child.once("close", code => {
      clearTimeout(timer);
      resolve({
        exit_code: timedOut ? 124 : (code ?? 137), stdout: stdout(),
        stderr: timedOut ? "运行超时，已停止。" : stderr(), truncated,
      });
    });
  });
}

async function runCode(job) {
  const inputs = job.inputs || [];
  let total = 0;
  if (inputs.length > maxFiles || !languages.has(job.language)) throw new Error("无效的运行参数");
  mkdirSync("input");
  const manifest = inputs.map(({id, name, data}, i) => {
    const buf = Buffer.from(data, "base64");
    total += buf.length;
    if (total > maxBytes) throw new Error("输入文件过大");
    const ext = extname(name);
    const path = "input/" + (i + 1) + (/^\.[a-z0-9]{1,12}$/i.test(ext) ? ext : "");
    writeFileSync(path, buf, { flag: "wx" });
    return { id, name, path };
  });
  writeFileSync("files.json", JSON.stringify(manifest));
  // Arguments stay data, including when a saved program is a shell script.
  writeFileSync("args.json", job.args_json || "{}", { flag: "wx" });
  const env = { ...process.env, PYTHONPATH: "/work/deps" };
  if (job.packages?.length) {
    if (job.language !== "python" || !job.packages.every(x => packages.has(x))) {
      throw new Error("不支持的离线依赖");
    }
    const install = await run(python, ["-m", "pip", "install", "--no-index", "--no-cache-dir",
      "--find-links=/opt/wheels", "--target=/work/deps", "--no-compile", "--no-warn-script-location", ...job.packages], 12000);
    if (install.exit_code !== 0) return install;
  }
  const [program, file] = languages.get(job.language);
  writeFileSync(file, job.code, { flag: "wx" });
  return run(program, [file], 25000, env);
}

// No symlinks, devices, pipes or nested paths. Output is never mounted back
// into a host directory. The receiver enforces its own names and byte limits.
function outputs() {
  const dir = openSync("output", constants.O_DIRECTORY | constants.O_NOFOLLOW);
  const base = "/proc/self/fd/" + dir + "/";
  try {
    const entries = readdirSync(base, { withFileTypes: true });
    if (entries.length > maxFiles) throw new Error("最多导出 8 个文件");
    let total = 0;
    return entries.map(entry => {
      if (!entry.isFile()) throw new Error("output 只能包含普通文件");
      const fd = openSync(base + entry.name, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
      try {
        const info = fstatSync(fd);
        total += info.size;
        if (!info.isFile() || info.nlink !== 1 || total > maxBytes) throw new Error("导出文件无效或总大小超过 8 MiB");
        const bytes = readFileSync(fd);
        if (bytes.length !== info.size) throw new Error("导出文件仍在写入");
        return { name: entry.name, data: bytes.toString("base64") };
      } finally { closeSync(fd); }
    });
  } finally { closeSync(dir); }
}

setTimeout(() => process.exit(124), 45000).unref();
const lines = createInterface({ input: process.stdin, crlfDelay: Infinity });
const pending = new Map();
let started = false;
let nextID = 0;
function write(object) { process.stdout.write(JSON.stringify(object) + "\n"); }
function fetchFromHost(request) {
  if (nextID >= 80 || request.url.length > 4096 || (request.body?.length || 0) > 12000) return Promise.resolve({ status: 0 });
  const id = ++nextID;
  return new Promise(resolve => {
    pending.set(id, resolve);
    write({ type: "http", request: { id, ...request } });
  });
}
async function main(job) {
  const status = readFileSync("/proc/self/status", "utf8");
  if (process.getuid() !== 10001 || process.cwd() !== "/work" ||
      readdirSync("/sys/class/net").some(name => name !== "lo") ||
      !/^CapEff:\s+0+$/m.test(status) || !/^NoNewPrivs:\s+1$/m.test(status) ||
      !/^Seccomp:\s+2$/m.test(status)) throw new Error("隔离环境配置不正确");
  mkdirSync("output");
  if (job.mode === "probe") return {exit_code: 0, stdout: "nbco-toolbox/1"};
  let result;
  if (job.mode === "code") result = await runCode(job);
  else if (job.mode === "browser") result = await runBrowser(job.browser, fetchFromHost);
  else throw new Error("无效的运行模式");
  if (result.exit_code === 0) result.files = outputs();
  return result;
}
lines.on("line", line => {
  const value = JSON.parse(line);
  if (started) {
    pending.get(value.id)?.(value);
    pending.delete(value.id);
    return;
  }
  started = true;
  main(value).catch(error => ({ exit_code: 1, stderr: String(error.message).slice(0, 800) }))
    .then(result => {
      lines.close();
      process.stdin.destroy();
      process.stdout.write(JSON.stringify({ type: "result", result }) + "\n", () => process.exit(0));
    });
});
