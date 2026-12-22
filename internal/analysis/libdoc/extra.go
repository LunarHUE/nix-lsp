package libdoc

// extra.go describes names that have no doc comment for gen.go to read: types of
// which the source only has a `description`, and what the flake of nixpkgs adds to
// lib outside the lib directory.

// extraDocs documents values of the index, by their path below lib.
var extraDocs = map[string]string{
	"types.ints.unsigned":       "An integer that is not negative (>= 0).",
	"types.ints.positive":       "An integer above zero (> 0).",
	"types.ints.u8":             "An 8 bit unsigned integer, between 0 and 255.",
	"types.ints.u16":            "A 16 bit unsigned integer, between 0 and 65535.",
	"types.ints.s8":             "An 8 bit signed integer, between -128 and 127.",
	"types.ints.s16":            "A 16 bit signed integer, between -32768 and 32767.",
	"types.ints.s32":            "A 32 bit signed integer, between -2147483648 and 2147483647.",
	"types.numbers.nonnegative": "An integer or floating point number that is not negative (>= 0).",
	"types.numbers.positive":    "An integer or floating point number above zero (> 0).",
	"types.nonEmptyStr":         "A string with something other than spaces, tabs and line breaks in it.",
	"types.shellPackage":        "A package that is a shell, which means that it has a `shellPath`.",
	"types.fileset":             "A file set, as the functions in `lib.fileset` make them.",
}

// flakeOnly are the functions of `nixpkgs.lib` in a flake that the lib directory
// does not have.
var flakeOnly = map[string]Record{
	"nixosSystem": {
		Name: "lib.nixosSystem",
		Head: "args:",
		Type: "nixosSystem :: AttrSet -> AttrSet",
		Doc: "Creates a NixOS configuration, for `nixosConfigurations.<name>` in the outputs of a flake.\n\n" +
			"Only the `lib` of the nixpkgs flake has it, not `pkgs.lib`.\n\n" +
			"- `modules`: the modules of the system, as paths or written in place\n" +
			"- `specialArgs`: more arguments for all modules, which `imports` can use too\n" +
			"- `modulesLocation`: the file to name in errors about modules that are not paths\n" +
			"- `system`: the older way to set `nixpkgs.hostPlatform`\n\n" +
			"```nix\nlib.nixosSystem {\n  modules = [ ./configuration.nix ];\n}\n```",
	},
}
