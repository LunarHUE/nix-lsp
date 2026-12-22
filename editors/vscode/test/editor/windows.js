// The files of each window that run.js opens, and what it opens of them. suite.js has
// the checks.

// It has a function to find in other files, and names that nothing uses.
const main = `let
  tools = import ./tools.nix;
  number = 2;
  unused = 1;
in
{
  value = tools.double number;
  names = map toString [ number ];
}
`;
const tools = `{
  double = x: x * 2;
}
`;
// Git does not know new.nix, so the flake cannot see it. The server says so at the
// import.
const user = `import ./new.nix
`;
const project = {
  "flake.nix": "{ outputs = _: { }; }\n",
  "main.nix": main,
  "tools.nix": tools,
  "user.nix": user,
  "new.nix": "{ }\n",
};
const untracked = ["new.nix"];
const within = (dir) =>
  Object.fromEntries(Object.entries(project).map(([name, text]) => [`${dir}/${name}`, text]));

const small = `let
  unused = 1;
in
map
`;

module.exports = {
  one: {
    open: "project",
    args: ["--disable-workspace-trust"],
    files: within("project"),
    repositories: ["project"],
    untracked,
  },
  two: {
    open: "two.code-workspace",
    args: ["--disable-workspace-trust"],
    files: {
      // The characters mean something in a glob, so they show if a path is used as one.
      "two.code-workspace": JSON.stringify({
        folders: [{ path: "api" }, { path: "web {a} [b]", name: "web" }, { path: "docs" }],
      }),
      ...within("api"),
      ...within("web {a} [b]"),
      "docs/only.nix": small,
      // In no folder. The first is next to the folders, the second in a directory
      // that has none of them.
      "loose.nix": small,
      "elsewhere/deep/loose.nix": small,
    },
    repositories: ["api", "web {a} [b]"],
    untracked,
  },
  untrusted: {
    open: "project",
    files: within("project"),
    repositories: ["project"],
    untracked,
  },
};
