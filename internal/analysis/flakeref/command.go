package flakeref

import (
	"path"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/outputs"
)

// command.go knows the commands that take a flake output.

func (r *reader) add(w word, kind Kind, system string) {
	if r.first == nil {
		return
	}
	if ref, ok := w.installable(kind, r.cwd); ok {
		ref.System = system
		r.refs = append(r.refs, ref)
	}
}

// addWhole is add for a word that some other command may get.
func (r *reader) addWhole(w word) { r.add(w, Any, "") }

// quiet lists the programs whose arguments are text, or run on another machine.
var quiet = words(`: [ test echo printf cat head tail tee grep egrep fgrep rg sed awk gawk jq yq cut tr sort
	ssh scp rsync mosh docker podman nerdctl kubectl machinectl nixos-container incus lxc vagrant chroot
	git gh man which type whereis alias trap curl wget deploy colmena nixinate`)

// rebuilds has the programs that take one name of a set after --flake.
var rebuilds = map[string]Kind{
	"nixos-rebuild": NixOS, "nixos-rebuild-ng": NixOS, "nixos-install": NixOS, "nixos-anywhere": NixOS,
	"darwin-rebuild": Darwin, "home-manager": Home, "nix-fast-build": Literal,
}

var wrappers = words("sudo doas env command builtin exec nohup nice ionice timeout stdbuf xargs if")

func isNix(program string) bool { return program == "nix" || program == "nom" }

func words(s string) []string { return strings.Fields(s) }

// program returns the name of the program that w runs, or "".
func (w word) program() string {
	if !w.literal() || len(w.b) == 0 {
		return ""
	}
	return path.Base(w.String())
}

// runCommand looks for outputs in a command. It reports whether it was a cd.
func (r *reader) runCommand(args []word, body *text) (moved bool) {
	for len(args) > 1 && slices.Contains([]string{"command", "builtin", "exec"}, args[0].String()) {
		args = args[1:]
	}
	for _, w := range args {
		if at, ok := r.defined[w.String()]; ok {
			r.calls = append(r.calls, functionCall{r.inside, w.String(), at != r.cwd})
		}
	}
	name := args[0].String()
	defer func() {
		if r.moves[name] || r.first != nil && r.first.moves[name] {
			r.cwd = place{}
		}
	}()
	switch name {
	case "cd", "pushd", "popd":
		r.cd(args)
		return name != "popd"
	case "read", "mapfile", "readarray", "getopts", "unset", "printf":
		for _, w := range args[1:] {
			r.assigned[w.String()] += 2
		}
	case "eval":
		if len(args) == 2 {
			r.script(args[1].text, args[1].holes)
		}
		return false
	case "use":
		if r.direnv && len(args) > 2 && args[1].String() == "flake" {
			r.add(args[2], Shell, "")
		}
		return false
	}
	first := 0
	for first < len(args)-1 && (slices.Contains(wrappers, args[first].program()) || strings.HasPrefix(args[first].String(), "-") || strings.Contains(args[first].String(), "=")) {
		first++
	}
	if slices.Contains(quiet, args[first].program()) {
		return false
	}
	for i, w := range args {
		program := w.program()
		kind, rebuild := rebuilds[program]
		switch {
		case isNix(program):
			r.nix(args[i+1:], body)
		case rebuild:
			r.rebuild(kind, args[i+1:])
		case isShell(program):
			r.runShell(args[i+1:], body)
		default:
			continue
		}
		return false
	}
	_, function := r.defined[name]
	for _, w := range args[1:] {
		ref, ok := w.installable(Any, r.cwd)
		if ok && (function || strings.Contains(name, "/") || len(ref.Names) > 1 && outputs.Standard(ref.Names[0])) {
			r.addWhole(w)
		}
	}
	return false
}

func (r *reader) cd(args []word) {
	name, args := args[0].String(), args[1:]
	for len(args) > 0 && slices.Contains([]string{"-P", "-L", "-e", "--"}, args[0].String()) {
		args = args[1:]
	}
	if name == "popd" || len(args) != 1 || strings.HasPrefix(args[0].String(), "-") {
		r.cwd = place{}
		return
	}
	r.cwd = args[0].path(r.cwd)
}

// script reads a word or a here-document that a shell runs.
func (r *reader) script(t text, holes []place) {
	if r.first == nil {
		return
	}
	if len(holes) > 0 {
		var filled text
		for i, c := range t.b {
			if c == 0 {
				filled.insert("${.}", t.pos(i))
			} else {
				filled.add(t, i, i+1)
			}
		}
		t = filled
	}
	in := r.scope
	in.cwd, in.self = r.cwd, place{}
	r.refs = append(r.refs, runScript(t, in)...)
}

// runShell reads the arguments of bash and the like.
func (r *reader) runShell(args []word, body *text) {
	skip := false
	for i, w := range args {
		if skip {
			skip = false // `-o pipefail`
			continue
		}
		s := w.String()
		if !w.literal() || !strings.HasPrefix(s, "-") && !strings.HasPrefix(s, "+") {
			return // a file
		}
		if strings.HasPrefix(s, "--") {
			continue
		}
		if strings.Contains(s, "c") {
			for _, w := range args[i+1:] {
				if !strings.HasPrefix(w.String(), "-") {
					r.script(w.text, w.holes)
					return
				}
			}
			return
		}
		if strings.Contains(s, "s") {
			break
		}
		if s == "-o" || strings.HasSuffix(s, "o") {
			skip = true
		}
	}
	if body != nil {
		r.script(*body, nil)
	}
}

func (r *reader) rebuild(kind Kind, args []word) {
	for i, w := range args {
		s := w.String()
		if n := len("--flake="); strings.HasPrefix(s, "--flake=") {
			r.add(w.slice(n, len(w.b)), kind, "")
		} else if (s == "--flake" || s == "-f" && kind == Literal) && i+1 < len(args) {
			r.add(args[i+1], kind, "")
		}
	}
}

// flags has the number of arguments of the options of nix that have some.
var flags = map[string]int{}

func init() {
	for _, name := range words(`-o --out-link --profile --apply --store --eval-store --log-format -j --max-jobs
		--cores --inputs-from --reference-lock-file --output-lock-file --extra-experimental-features
		--experimental-features --substituters --extra-substituters --trusted-public-keys
		--extra-trusted-public-keys --to --from --include -I --unset -u --phase --builders --priority
		--update-input --keep --bundler --access-tokens --netrc-file --sandbox`) {
		flags[name] = 1
	}
	for _, name := range words("--option --arg --argstr --arg-from-file --arg-from-stdin --override-input --override-flake --set-env-var -s --redirect") {
		flags[name] = 2
	}
}

var nixCommands = map[string]Kind{
	"build": Package, "shell": Package, "eval": Package, "path-info": Package, "log": Package, "copy": Package,
	"why-depends": Package, "repl": Package, "edit": Package, "develop": Shell, "print-dev-env": Shell,
	"run": App, "bundle": App,
}

// nix reads the arguments of nix.
func (r *reader) nix(args []word, body *text) {
	var outputs []word
	command, system, template := "", "", false
	group := "" // `nix profile` and the like have a second command
	kind := Any
	emit := func() {
		for _, w := range outputs {
			r.add(w, kind, system)
		}
	}
	for i := 0; i < len(args); i++ {
		w := args[i]
		s := w.String()
		rest := args[i+1:]
		switch {
		case !w.literal() && !strings.Contains(s, "#"):
		case s == "-f" || s == "--file" || s == "--expr" || s == "--stdin":
			return
		case s == "-c" || s == "--command":
			emit()
			if len(rest) > 0 {
				r.runCommand(rest, body)
			}
			return
		case s == "--":
			emit()
			if len(outputs) == 1 && command == "run" {
				_, name, _ := strings.Cut(outputs[0].String(), "#")
				if kind, ok := rebuilds[name]; ok {
					r.rebuild(kind, rest)
				}
			}
			return
		case s == "--system" && len(rest) > 0:
			system = rest[0].String()
			if !rest[0].literal() {
				system = AnySystem
			}
			i++
		case s == "--option" && len(rest) > 1 && rest[0].String() == "system":
			system = rest[1].String()
			i += 2
		case group == "flake" && (s == "-t" || s == "--template"):
			template = true
		case template:
			kind, template = Template, false
			outputs = append(outputs, w)
		case strings.HasPrefix(s, "-"):
			i += flags[s]
		case command == "":
			if group == "" && slices.Contains([]string{"flake", "profile", "derivation", "store"}, s) {
				group = s
				continue
			}
			command = s
			switch {
			case group == "":
				if kind = nixCommands[s]; kind == Any {
					return
				}
			case group == "profile" && slices.Contains([]string{"install", "add"}, s), group == "derivation" && s == "show", group == "store":
				kind = Package
			case group == "flake" && (s == "init" || s == "new"):
			default:
				return
			}
		case group == "flake":
		case command == "run" && len(outputs) > 0:
			emit()
			return // the rest is for the program
		default:
			outputs = append(outputs, w)
		}
	}
	emit()
}
