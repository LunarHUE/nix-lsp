package symbols

import (
	"bytes"
	"path"
	"slices"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Words tells which names the code of a file cannot have, and to which files its
// paths cannot lead. Comments and long strings do not count.
type Words struct {
	common uint64 // has a bit for each of commonWords
	bits   filter // has two hashes for each of the other words
}

// commonWords are in a large part of the files in nixpkgs. Without them the filters
// would take 60% more space.
var commonWords = [...]string{
	"lib", "meta", "description", "version", "pname", "src", "license", "licenses",
	"homepage", "maintainers", "hash", "with", "true", "owner", "repo", "fetchFromGitHub",
	"finalAttrs", "nativeBuildInputs", "platforms", "mainProgram", "stdenv", "tag", "mkDerivation", "v",
	"changelog", "buildInputs", "mit", "inherit", "passthru", "pyproject", "rev", "buildPythonPackage",
	"let", "in", "false", "pythonImportsCheck", "build-system", "rec", "nativeCheckInputs", "setuptools",
	"url", "updateScript", "doCheck", "dependencies", "postPatch", "pkg-config", "hostPlatform", "name",
	"pytestCheckHook", "linux", "installPhase", "fetchurl", "pkgs", "patches", "optionals", "nix-update-script",
	"postInstall", "sha256", "asl20", "strictDeps", "out", "__structuredAttrs", "unix", "optionalString",
}

// commonHashes has the hash of each of commonWords.
var commonHashes = func() (hashes [len(commonWords)]uint32) {
	for i, word := range commonWords {
		hashes[i], _ = hashOf(fnvBasis, []byte(word))
	}
	return hashes
}()

// Word is a name or the end of a path in a form that Words can look up. The common
// words are 1 to 64. No filter can tell whether a file has the word 0.
type Word uint32

// longestWord is where hashes and other data begin. They would only take space.
const longestWord = 40

// wordBits is how many bits the filter has for each of the two hashes of a word. With
// six, one file in 170 in nixpkgs looks as if it had a word that it lacks.
const wordBits = 6

// NameWord returns the word of an identifier or of the text of a string.
func NameWord(name string) Word { return wordOf(fnvBasis, []byte(name)) }

// PathWord returns the word of a path with slashes, which is its last name. A folder
// stands for its default.nix. A path of only dots gives Dots.
func PathWord(name string) Word {
	name = path.Join(".", name)
	if path.Base(name) == "default.nix" {
		name = path.Dir(name)
	}
	if name = path.Base(name); name == ".." {
		name = "."
	}
	return wordOf(fnvBasis^'/', []byte(name))
}

// Dots is the word of a path that leads to a folder around its file.
var Dots = PathWord(".")

// Flake is the word of a file that can use the outputs of its own flake. It has the
// name self, or the name outputs without a value, unlike `outputs = [ "out" ];`.
var Flake = wordOf(fnvBasis^':', []byte("self"))

// Computed is the word of a file with a path that a value completes: `./hosts/${name}`.
var Computed = wordOf(fnvBasis^'$', []byte("path"))

// Arguments is the word of a file for which TakesMore is true.
var Arguments = wordOf(fnvBasis^':', []byte("arguments"))

var selfWord, outputsWord = NameWord("self"), NameWord("outputs")

const fnvBasis = 2166136261

// wordOf returns the word of text, or 0 if it has none.
func wordOf(basis uint32, text []byte) Word {
	hash, ok := hashOf(basis, text)
	if !ok {
		return 0
	}
	if i := slices.Index(commonHashes[:], hash); i >= 0 {
		return Word(i + 1)
	}
	return Word(max(hash, uint32(len(commonHashes)+1)))
}

// hashOf leaves out quotes and backslashes, so that a string with escapes has the
// hash of the name that it stands for. Text with other special bytes has none.
func hashOf(hash uint32, text []byte) (_ uint32, ok bool) {
	size := 0
	for _, c := range text {
		switch {
		case c == '\'' || c == '\\':
			continue
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '_', c == '-', c == '.', c == '+':
		default:
			return 0, false
		}
		hash = (hash ^ uint32(c)) * 16777619
		size++
	}
	return hash, 0 < size && size < longestWord
}

// WordsOf returns the words of a source.
func WordsOf(src []byte) Words {
	var w Words
	var others []uint32
	add := func(word Word) {
		switch {
		case word == 0:
		case word <= Word(len(commonWords)):
			w.common |= 1 << (word - 1)
		default:
			others = append(others, uint32(word), ^uint32(word))
		}
	}
	if TakesMore(src) {
		add(Arguments)
	}
	limit := maxBits
	outputs := false        // the last token is the name outputs
	pathEnd := -1           // of the last path
	pathLast := false       // the last token outside of strings is a path
	var before, last []byte // the token before the open string, and the last one outside of strings
	for lexer := syntax.NewLexer(src); ; {
		token, ok := lexer.Next()
		if !ok {
			break
		}
		text := src[token.Start:token.End]
		switch token.Kind {
		case syntax.TokenInterpOpen:
			if token.Start == pathEnd || len(before) > 0 {
				add(Computed)
			}
		case syntax.TokenStringOpen:
			before = last
			if !mayLoad(string(before)) {
				before = nil
			}
		case syntax.TokenStringText:
			if len(before) > 0 && text[0] == '/' || bytes.HasSuffix(text, []byte(".nix")) {
				add(PathWord(string(text)))
				add(PathWord(path.Dir(string(text))))
			}
		case syntax.TokenIdent, syntax.TokenPunct:
			if last = text; pathEnd >= 0 && pathLast && string(text) == "+" {
				add(Computed)
			}
			pathLast = false
		}
		if outputs && string(text) != "=" {
			add(Flake)
		}
		outputs = false
		switch token.Kind {
		case syntax.TokenIdent, syntax.TokenStringText:
			word := wordOf(fnvBasis, bytes.TrimSpace(text))
			add(word)
			outputs = word == outputsWord
			if word == selfWord {
				add(Flake)
			}
		case syntax.TokenPath:
			add(PathWord(string(text)))
			pathEnd, last, pathLast = token.End, text, true
		}
		if len(others) > limit { // a long file repeats its words
			slices.Sort(others)
			others = slices.Compact(others)
			limit = max(limit, 2*len(others))
		}
	}
	w.bits = newFilter(others, wordBits)
	return w
}

// mayLoad reports whether a string after the token before may be the path of a file that
// is loaded.
func mayLoad(before string) bool {
	return before == "+" || before == "[" || before == "(" || before == "import" || strings.HasSuffix(before, "callPackage")
}

// Has reports whether the file can have word.
func (w Words) Has(word Word) bool {
	switch {
	case word == 0:
		return true
	case word <= Word(len(commonWords)):
		return w.common&(1<<(word-1)) != 0
	}
	return w.bits.has(uint32(word)) && w.bits.has(^uint32(word))
}
