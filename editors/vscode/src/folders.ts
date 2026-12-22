import * as path from "path";
import * as vscode from "vscode";
import { isWorktree } from "./worktrees";

// folders.ts says which server a file belongs to. The server knows one root, so
// each folder of the window gets a server of its own, except for a folder inside
// another one. The outer server reads that already.
//
// A linked git worktree inside a folder is a root of its own too, because it is another
// checkout, with its own flake.lock. The server of the folder leaves it out.

// Root is what one server reads. Without a folder on disk there is one root that
// has none.
export interface Root {
  key: string;
  // For a worktree this is no folder of the window, but says the same about it.
  folder?: vscode.WorkspaceFolder;
  // Whether it is a linked worktree inside a folder of the window.
  worktree?: boolean;
}

// Area is a directory outside of every folder.
export interface Area {
  dir: vscode.Uri;
  // Whether it stands for the directories below it too.
  deep: boolean;
}

// roots returns at least one root, in the order of the window. The first one also
// gets the files that are in no folder. Worktrees are not among them.
export function roots(): Root[] {
  const folders = (vscode.workspace.workspaceFolders ?? []).filter(
    (folder) => folder.uri.scheme === "file" && same(outermost(folder), folder)
  );
  return folders.length > 0 ? folders.map(rootOf) : [{ key: "" }];
}

export function several(): boolean {
  return roots().length > 1;
}

// rootFor returns the root whose server reads uri. With several folders there is
// none for a file that is not on disk, such as an old version from git or a new file
// that was never saved. With enter, the search goes only into the worktrees that it
// agrees to, and returns the last one found.
export function rootFor(uri: vscode.Uri, enter?: (worktree: vscode.Uri) => boolean): Root | undefined {
  const worktree = uri.scheme === "file" ? worktreeAround(uri, enter) : undefined;
  if (worktree) {
    return worktree;
  }
  const all = roots();
  if (all.length === 1) {
    return all[0];
  }
  if (uri.scheme !== "file") {
    return undefined;
  }
  const folder = vscode.workspace.getWorkspaceFolder(uri);
  return folder ? rootOf(outermost(folder)) : all[0];
}

// worktreeAround returns the innermost worktree around a file that is below its folder
// of the window.
function worktreeAround(file: vscode.Uri, enter?: (worktree: vscode.Uri) => boolean): Root | undefined {
  const folder = vscode.workspace.getWorkspaceFolder(file);
  if (!folder) {
    return undefined;
  }
  let found: vscode.Uri | undefined;
  let dir = folder.uri;
  for (const name of file.path.slice(dir.path.length).split("/").filter(Boolean).slice(0, -1)) {
    dir = vscode.Uri.joinPath(dir, name);
    if (isWorktree(dir.fsPath)) {
      found = dir;
      if (enter && !enter(dir)) {
        break;
      }
    }
  }
  return (
    found && { ...rootOf({ uri: found, name: path.basename(found.fsPath), index: folder.index }), worktree: true }
  );
}

// areaOf returns the largest directory around a file that has no folder of the
// window in it. So one area is enough for all of /nix/store.
export function areaOf(file: vscode.Uri): Area {
  const holdsFolder = (dir: vscode.Uri) =>
    roots().some(({ folder }) => folder !== undefined && contains(dir, folder.uri));
  let dir = vscode.Uri.joinPath(file, "..");
  if (holdsFolder(dir)) {
    return { dir, deep: false };
  }
  for (;;) {
    const up = vscode.Uri.joinPath(dir, "..");
    if (up.path === dir.path || holdsFolder(up)) {
      return { dir, deep: true };
    }
    dir = up;
  }
}

export function covers({ dir, deep }: Area, file: vscode.Uri): boolean {
  const parent = vscode.Uri.joinPath(file, "..");
  return contains(dir, parent) && (deep || contains(parent, dir));
}

// overlaps reports whether a folder has files of the area.
export function overlaps({ dir, deep }: Area, folder: vscode.Uri): boolean {
  return contains(folder, dir) || (deep && contains(dir, folder));
}

function rootOf(folder: vscode.WorkspaceFolder): Root {
  return { key: folder.uri.toString(), folder };
}

function outermost(folder: vscode.WorkspaceFolder): vscode.WorkspaceFolder {
  for (;;) {
    const outer = vscode.workspace.getWorkspaceFolder(vscode.Uri.joinPath(folder.uri, ".."));
    if (!outer || same(outer, folder)) {
      return folder;
    }
    folder = outer;
  }
}

function same(a: vscode.WorkspaceFolder, b: vscode.WorkspaceFolder): boolean {
  return a.uri.toString() === b.uri.toString();
}

export function contains(dir: vscode.Uri, uri: vscode.Uri): boolean {
  // Names that differ only in case are the same file on most Macs and on Windows.
  const fold = (path: string) => (process.platform === "linux" ? path : path.toLowerCase());
  const [outer, inner] = [fold(dir.path), fold(uri.path)];
  return (
    dir.authority === uri.authority &&
    (inner === outer || inner.startsWith(outer.endsWith("/") ? outer : `${outer}/`))
  );
}
