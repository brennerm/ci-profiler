var __create = Object.create;
var __defProp = Object.defineProperty;
var __getOwnPropDesc = Object.getOwnPropertyDescriptor;
var __getOwnPropNames = Object.getOwnPropertyNames;
var __getProtoOf = Object.getPrototypeOf;
var __hasOwnProp = Object.prototype.hasOwnProperty;
var __copyProps = (to, from, except, desc) => {
  if (from && typeof from === "object" || typeof from === "function") {
    for (let key of __getOwnPropNames(from))
      if (!__hasOwnProp.call(to, key) && key !== except)
        __defProp(to, key, { get: () => from[key], enumerable: !(desc = __getOwnPropDesc(from, key)) || desc.enumerable });
  }
  return to;
};
var __toESM = (mod, isNodeMode, target) => (target = mod != null ? __create(__getProtoOf(mod)) : {}, __copyProps(
  // If the importer is in node compatibility mode or this is not an ESM
  // file that has been converted to a CommonJS file using a Babel-
  // compatible transform (i.e. "__esModule" has not been set), then set
  // "default" to the CommonJS "module.exports" for node compatibility.
  isNodeMode || !mod || !mod.__esModule ? __defProp(target, "default", { value: mod, enumerable: true }) : target,
  mod
));

// action/main.js
var import_node_child_process = require("node:child_process");
var import_node_crypto = require("node:crypto");
var import_node_fs2 = __toESM(require("node:fs"), 1);

// action/common.js
var import_node_fs = __toESM(require("node:fs"), 1);
var import_node_path = __toESM(require("node:path"), 1);
var input = (name) => (process.env[`INPUT_${name.toUpperCase()}`] ?? "").trim();
var dir = import_node_path.default.join(process.env.RUNNER_TEMP ?? "/tmp", "ci-profiler");
var file = (name) => import_node_path.default.join(dir, name);
var sleep = (ms) => new Promise((r) => setTimeout(r, ms));
var escape = (s) => String(s).replace(/%/g, "%25").replace(/\r/g, "%0D").replace(/\n/g, "%0A");
var warn = (msg) => console.log(`::warning title=CI profiler::${escape(msg)}`);
var read = (name) => import_node_fs.default.existsSync(file(name)) ? import_node_fs.default.readFileSync(file(name), "utf8") : "";
async function guard(fn) {
  try {
    await fn();
  } catch (e) {
    warn(`No profile for this job: ${e?.message ?? e}`);
  }
  process.exit(0);
}
function otlpEnv(env = process.env) {
  const set = ["endpoint", "traces-endpoint", "metrics-endpoint", "headers"].map((n) => [n, input(`otlp-${n}`)]).filter(([, v]) => v);
  if (!set.some(([n]) => n.endsWith("endpoint"))) return;
  return {
    ...Object.fromEntries(Object.entries(env).filter(([k]) => !k.startsWith("OTEL_EXPORTER_OTLP_"))),
    ...Object.fromEntries(set.map(([n, v]) => [`OTEL_EXPORTER_OTLP_${n.toUpperCase().replace("-", "_")}`, v]))
  };
}
function outputs() {
  const on = (name) => {
    const value = input(name).toLowerCase();
    if (!["true", "false", ""].includes(value)) throw new Error(`"${name}" must be true or false`);
    return value === "true";
  };
  const res = { summary: on("summary"), html: on("html"), artifact: on("artifact"), otlp: otlpEnv() };
  if (!Object.values(res).some(Boolean)) throw new Error('no output is on: set "summary", "html", "artifact" or "otlp-endpoint"');
  return res;
}

// action/release.json
var release_default = {
  version: "v1.0.0-beta.4",
  sha256: {
    amd64: "7fb1f5da2f9386e39142737de50cf76f60f6f90b35e10b40c87b5b02c814c9fa",
    arm64: "963d02cf73a4752f00389a252be1d8cdb46abc5ffb8181b887aa52e6d6954fff"
  }
};

// action/main.js
async function getAgent() {
  if (input("agent-path")) return import_node_fs2.default.realpathSync(input("agent-path"));
  const arch = { x64: "amd64", arm64: "arm64" }[process.arch];
  if (!arch) throw new Error(`unsupported architecture ${process.arch}`);
  if (!release_default.version) throw new Error("this version of the action has no released agent");
  const url = `https://github.com/brennerm/ci-profiler/releases/download/${release_default.version}/agent-linux-${arch}`;
  const res = await fetch(url, { signal: AbortSignal.timeout(3e4) });
  if (!res.ok) throw new Error(`downloading the agent failed with HTTP ${res.status}`);
  const body = Buffer.from(await res.arrayBuffer());
  const sum = (0, import_node_crypto.createHash)("sha256").update(body).digest("hex");
  if (sum !== release_default.sha256[arch]) throw new Error(`the agent's checksum is wrong: ${sum}`);
  import_node_fs2.default.writeFileSync(file("agent"), body, { mode: 493 });
  return file("agent");
}
guard(async () => {
  const started = Date.now() - process.uptime() * 1e3;
  if (process.platform !== "linux") throw new Error("only Linux runners are supported");
  const { summary, artifact, otlp } = outputs();
  const places = [summary && "the job summary", artifact && "an artifact", otlp && "OpenTelemetry"].filter(Boolean);
  import_node_fs2.default.mkdirSync(dir, { recursive: true });
  const agent = await getAgent();
  import_node_fs2.default.chmodSync(agent, 493);
  const log = import_node_fs2.default.openSync(file("agent.log"), "w");
  const child = (0, import_node_child_process.spawn)(
    "sudo",
    ["-n", agent, "record", "-out", file("recording.json"), "-ready", file("ready"), "-interval", input("sample-interval") || "100ms"],
    { detached: true, stdio: ["ignore", log, log] }
  );
  let exited = false;
  child.on("error", () => exited = true);
  child.on("exit", () => exited = true);
  child.unref();
  for (let i = 0; i < 100 && !exited; i++) {
    if (import_node_fs2.default.existsSync(file("ready"))) {
      import_node_fs2.default.appendFileSync(process.env.GITHUB_STATE, `agent=${agent}
pid=${read("ready")}
started=${started}
`);
      console.log(`Recording. At the end of the job, the profile goes to ${places.join(" and ")}.`);
      return;
    }
    await sleep(100);
  }
  throw new Error(`the agent didn't start. ${read("agent.log").slice(0, 4e3)}`);
});
