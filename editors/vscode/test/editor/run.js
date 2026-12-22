// Starts a real editor for each window of suite.js and checks what it leaves behind.
// The windows run side by side, each with its own profile and folders in a temporary
// directory. To run it, with Nix on Linux:
//
//   nix run .#test-editor
//
// Or without a build of the VSIX, for an extension directory with out/ and bin/nixls:
//
//   xvfb-run -a node test/editor/run.js CODIUM EXTENSION [WINDOW...]
//
// CODIUM is lib/vscode/codium of the editor, because bin/codium returns before the
// window closes. WINDOW is a name from windows.js.
const { execFileSync, spawn } = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const windows = require("./windows");

// The machine may be busy. A good run takes a small part of this.
const limitMs = 360_000;

const [editor, extension, ...only] = process.argv.slice(2);
if (!editor || !extension) {
  console.error("usage: run.js CODIUM EXTENSION [WINDOW...]");
  process.exit(2);
}

const settings = {
  "telemetry.telemetryLevel": "off",
  "update.mode": "none",
  "extensions.autoCheckUpdates": false,
  "extensions.autoUpdate": false,
  "workbench.enableExperiments": false,
  "workbench.startupEditor": "none",
  "security.workspace.trust.startupPrompt": "never",
  "files.hotExit": "off",
  "git.enabled": false,
  "nixls.optionsPath": "off",
  "nixls.packagesPath": "off",
};

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const quote = (text) => `'${text.replaceAll("'", `'\\''`)}'`;

function write(dir, files) {
  for (const [name, text] of Object.entries(files)) {
    const file = path.join(dir, name);
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, text);
  }
}

function alive(pid) {
  try {
    return process.kill(pid, 0);
  } catch {
    return false;
  }
}

// The extension runs the server in its bin directory. This one writes down each
// start first, so the test can count the processes.
function prepare(dir) {
  const copy = path.join(dir, "extension");
  fs.cpSync(extension, copy, { recursive: true });
  // The Nix store has no write permission, and the copy keeps that.
  fs.chmodSync(path.join(copy, "bin"), 0o755);
  const server = path.join(copy, "bin", "nixls");
  fs.renameSync(server, `${server}-real`);
  fs.writeFileSync(
    server,
    `#!/bin/sh\necho "$$ $PWD" >> "$NIXLS_TEST_STARTS"\nexec ${quote(`${server}-real`)} "$@"\n`,
    { mode: 0o755 }
  );
  return copy;
}

// problems returns the errors about the extension in the editor's own log.
function problems(logs) {
  // There is no directory if the editor did not start.
  const all = fs.existsSync(logs) ? fs.readdirSync(logs, { recursive: true }) : [];
  const names = all.filter((name) => path.basename(name) === "exthost.log");
  if (names.length === 0) {
    return ["there is no exthost.log"];
  }
  return names
    .flatMap((name) => fs.readFileSync(path.join(logs, name), "utf8").split(/\n(?=\d{4}-)/))
    .filter((entry) => /\[error\]/.test(entry) && /nixls|nix-lsp/i.test(entry));
}

// The editors do not get a Ctrl-C, because each has a process group of its own. Once
// they end, the run fails and removes its files as usual.
const editors = new Set();
for (const signal of ["SIGINT", "SIGTERM", "SIGHUP"]) {
  process.on(signal, () => editors.forEach((end) => end()));
}

async function run(name, dir, copy) {
  const home = path.join(dir, name);
  const profile = path.join(home, "p");
  const logs = path.join(home, "logs");
  const files = path.join(home, "files");
  const starts = path.join(home, "starts");
  const report = path.join(home, "report");
  const { files: contents, open, args = [], repositories = [], untracked = [], worktrees = {} } = windows[name];
  write(files, contents);
  for (const repository of repositories) {
    const git = (...rest) => execFileSync("git", ["-C", path.join(files, repository), ...rest]);
    git("init", "--quiet");
    git("add", ".");
    untracked.forEach((file) => git("rm", "--quiet", "--cached", file));
    for (const [at, changes] of Object.entries(worktrees)) {
      git("-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "--quiet", "--message=test");
      git("worktree", "add", "--quiet", "--detach", at);
      write(path.join(files, repository, at), changes);
    }
  }
  write(profile, { "User/settings.json": JSON.stringify(settings) });
  write(home, { starts: "", report: "" });

  const began = Date.now();
  const child = spawn(
    editor,
    [
      path.join(files, open),
      `--extensionDevelopmentPath=${copy}`,
      `--extensionTestsPath=${path.join(__dirname, "suite.js")}`,
      `--user-data-dir=${profile}`,
      `--logsPath=${logs}`,
      `--extensions-dir=${path.join(home, "extensions")}`,
      "--disable-extensions",
      "--disable-updates",
      "--disable-telemetry",
      "--disable-gpu",
      // Chromium's own sandbox needs rights that containers and CI often lack.
      "--no-sandbox",
      // /dev/shm is small in containers.
      "--disable-dev-shm-usage",
      "--skip-welcome",
      "--skip-release-notes",
      ...args,
    ],
    {
      // A group of its own, so that all of it can be ended.
      detached: true,
      env: {
        ...process.env,
        // The editor then keeps this environment, and does not ask a login shell for one.
        VSCODE_CLI: "1",
        HOME: home,
        XDG_CACHE_HOME: path.join(home, "cache"),
        XDG_CONFIG_HOME: path.join(home, "config"),
        XDG_RUNTIME_DIR: home,
        NIXLS_TEST_WINDOW: name,
        NIXLS_TEST_FILES: files,
        NIXLS_TEST_STARTS: starts,
        NIXLS_TEST_REPORT: report,
      },
    }
  );
  let output = "";
  child.stdout.on("data", (data) => (output += data));
  child.stderr.on("data", (data) => (output += data));
  const killGroup = () => {
    try {
      process.kill(-child.pid, "SIGKILL");
    } catch {
      // It is gone.
    }
  };
  editors.add(killGroup);
  const failures = [];
  const timer = setTimeout(() => {
    failures.push(`the editor still ran after ${limitMs / 1000} s`);
    killGroup();
  }, limitMs);
  const code = await new Promise((resolve) => {
    child.on("error", (error) => resolve(error.message));
    child.on("exit", (status, signal) => resolve(status ?? signal));
  });
  clearTimeout(timer);
  editors.delete(killGroup);

  const pids = fs.readFileSync(starts, "utf8").split("\n").filter(Boolean).map((line) => parseInt(line, 10));
  for (const deadline = Date.now() + 10_000; pids.some(alive) && Date.now() < deadline; ) {
    await sleep(50);
  }
  const left = pids.filter(alive);
  if (left.length > 0) {
    failures.push(`${left.length} of ${pids.length} servers outlive the editor`);
    left.forEach((pid) => process.kill(pid, "SIGKILL"));
  }
  killGroup();
  if (code !== 0) {
    failures.push(`the editor ended with ${code}`);
  }
  const lines = fs.readFileSync(report, "utf8");
  if (!lines.endsWith("done\n")) {
    failures.push("the checks did not reach their end");
  }
  failures.push(...problems(logs).map((entry) => `in the log of the editor: ${entry}`));

  console.log(`\n${name}: ${((Date.now() - began) / 1000).toFixed(1)} s, ${pids.length} server starts`);
  console.log(lines.replace(/done\n$/, "").replace(/^/gm, "  ").trimEnd());
  failures.forEach((failure) => console.log(`  FAILED ${failure}`));
  if (failures.length > 0) {
    console.log(`  output of the editor:\n${output.slice(-6000)}`);
  }
  return failures.length === 0;
}

async function main() {
  const dir = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), "nixls-")));
  try {
    const copy = prepare(dir);
    const names = only.length > 0 ? only : Object.keys(windows);
    const results = await Promise.all(names.map((name) => run(name, dir, copy)));
    process.exitCode = results.every(Boolean) ? 0 : 1;
  } finally {
    if (process.env.NIXLS_TEST_KEEP) {
      console.log(`kept ${dir}`);
    } else {
      fs.rmSync(dir, { recursive: true, force: true, maxRetries: 5 });
    }
  }
}

void main();
