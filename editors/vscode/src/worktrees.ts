import * as fs from "fs";
import * as path from "path";

// worktrees.ts knows which directories are linked worktrees of git. A repository can
// have hundreds of them inside its main checkout, and an event comes for each file that
// changes in them. So it remembers what it read, until told that a directory changed.

// Far more than the directories that change in a day.
const most = 10_000;

// Whether a directory is a linked worktree. Who asks about a directory asks about its
// parents up to the folder first, so forget can go by the parent.
const known = new Map<string, boolean>();

// gitDirOf returns the directory where git keeps the index of a linked worktree, or
// nothing if dir is none. The .git of a linked worktree is a file that names it. The
// server leaves worktrees out by the same rule, isWorktree in internal/project. A
// submodule has a .git file too, but it leads elsewhere.
export function gitDirOf(dir: string): string | undefined {
  let content: string;
  try {
    const file = path.join(dir, ".git");
    if (!fs.statSync(file, { throwIfNoEntry: false })?.isFile()) {
      return undefined;
    }
    content = fs.readFileSync(file, "utf8");
  } catch {
    return undefined;
  }
  const gitDir = /^gitdir: (.*)$/.exec(content.trim())?.[1].replace(/[\\/]+$/, "");
  return gitDir && gitDir.split(/[\\/]+/).slice(-2, -1)[0] === "worktrees" ? path.resolve(dir, gitDir) : undefined;
}

export function isWorktree(dir: string): boolean {
  let answer = known.get(dir);
  if (answer === undefined) {
    answer = gitDirOf(dir) !== undefined;
    if (known.size >= most) {
      known.clear();
    }
    known.set(dir, answer);
  }
  return answer;
}

export function forgetAll(): void {
  known.clear();
}

// forgetAround forgets the directories that a file is in.
export function forgetAround(file: string): void {
  for (let dir = path.dirname(file); ; dir = path.dirname(dir)) {
    known.delete(dir);
    if (dir === path.dirname(dir)) {
      return;
    }
  }
}

// forget forgets a directory and all that is in it. It is also called for each deleted
// file, which costs only a look, because files are not known.
export function forget(dir: string): void {
  if (known.delete(dir)) {
    for (const one of [...known.keys()]) {
      if (one.startsWith(dir + path.sep)) {
        known.delete(one);
      }
    }
  }
}
