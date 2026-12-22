import * as vscode from "vscode";

// folders.ts says which server a file belongs to. The server knows one root, so
// each folder of the window gets a server of its own, except for a folder inside
// another one. The outer server reads that already.

// Root is what one server reads. Without a folder on disk there is one root that
// has none.
export interface Root {
  key: string;
  folder?: vscode.WorkspaceFolder;
}

// Area is a directory outside of every folder.
export interface Area {
  dir: vscode.Uri;
  // Whether it stands for the directories below it too.
  deep: boolean;
}

// roots returns at least one root, in the order of the window. The first one also
// gets the files that are in no folder.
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
// that was never saved.
export function rootFor(uri: vscode.Uri): Root | undefined {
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

function contains(dir: vscode.Uri, uri: vscode.Uri): boolean {
  // Names that differ only in case are the same file on most Macs and on Windows.
  const fold = (path: string) => (process.platform === "linux" ? path : path.toLowerCase());
  const [outer, inner] = [fold(dir.path), fold(uri.path)];
  return (
    dir.authority === uri.authority &&
    (inner === outer || inner.startsWith(outer.endsWith("/") ? outer : `${outer}/`))
  );
}
