package symbols

import (
	"encoding/binary"
	"io/fs"
	"slices"
	"sync"
	"time"

	"github.com/wesleybaldwin/nix-lsp/internal/analysis/scopes"
)

// commonNames are names that a large part of the files in nixpkgs define. A
// signature has one bit for each. Without them it would take three times the
// space.
var commonNames = [...]string{
	"description", "meta", "version", "pname", "src", "license", "homepage", "maintainers",
	"hash", "owner", "repo", "nativebuildinputs", "platforms", "mainprogram", "tag", "changelog",
	"buildinputs", "pyproject", "rev", "pythonimportscheck", "build-system", "nativecheckinputs", "url", "dependencies",
	"docheck", "postpatch", "installphase", "name", "postinstall", "passthru.updatescript", "sha256", "patches",
	"strictdeps", "__structuredattrs", "passthru", "longdescription", "propagatedbuildinputs", "vendorhash", "cargohash", "enable",
	"doinstallcheck", "updatescript", "type", "outputs", "config", "package", "nativeinstallcheckinputs", "default",
	"cmakeflags", "cfg", "teams", "disabledtests", "ldflags", "makeflags", "enableparallelbuilding", "sourceroot",
	"format", "options", "configureflags", "wantedby", "testscript", "serviceconfig", "env", "sourceprovenance",
}

// Every name gets these around it, so that three bytes can say how it begins or
// ends.
const nameStart, nameEnd = 1, 2

// appendGrams appends every three bytes in a row of text to grams.
func appendGrams(grams []uint32, text []byte) []uint32 {
	for i := 2; i < len(text); i++ {
		grams = append(grams, uint32(text[i-2])<<16|uint32(text[i-1])<<8|uint32(text[i]))
	}
	return grams
}

// Signature tells which names a file cannot have.
type Signature struct {
	common uint64
	// bits is a Bloom filter of the grams of the other names, in lower case. It
	// has four bits for each gram and sets two: one in seven grams that a file
	// lacks looks present.
	bits []byte
}

// maxBits is the longest filter in bytes.
const maxBits = 1<<16 - 1

// Sign returns the signature of the symbols in file.
func Sign(file *scopes.File) Signature {
	var s Signature
	var grams []uint32
	var lower []byte
	limit := maxBits
	Of(file, func(name string, _ *scopes.Binding) {
		lower = append(appendLower(append(lower[:0], nameStart), []byte(name)), nameEnd)
		if i := slices.Index(commonNames[:], string(lower[1:len(lower)-1])); i >= 0 {
			s.common |= 1 << i
		} else {
			grams = appendGrams(grams, lower)
		}
		if len(grams) > limit { // many names of a long file are alike
			slices.Sort(grams)
			grams = slices.Compact(grams)
			limit = max(limit, 2*len(grams))
		}
	})
	slices.Sort(grams)
	grams = slices.Compact(grams)
	s.bits = make([]byte, min((len(grams)+1)/2, maxBits))
	for _, gram := range grams {
		a, b := places(gram, len(s.bits))
		s.bits[a/8] |= 1 << (a % 8)
		s.bits[b/8] |= 1 << (b % 8)
	}
	return s
}

// places returns the two bits of a gram in a filter of size bytes.
func places(gram uint32, size int) (a, b uint32) {
	hash := uint64(gram) * 0x9e3779b97f4a7c15
	return uint32(hash>>32) % uint32(size*8), uint32(hash>>8) % uint32(size*8)
}

// rank returns the best rank that a name of the file can have.
func (s Signature) rank(q *Query) int {
	for rank := range NoMatch {
		if s.common&q.common[rank] != 0 || len(s.bits) > 0 && s.hasAll(q.grams[rank]) {
			return rank
		}
	}
	return NoMatch
}

func (s Signature) hasAll(grams []uint32) bool {
	for _, gram := range grams {
		a, b := places(gram, len(s.bits))
		if s.bits[a/8]&(1<<(a%8)) == 0 || s.bits[b/8]&(1<<(b%8)) == 0 {
			return false
		}
	}
	return true
}

// Stamp stands for the content of a file, as far as its size and its time of
// change tell. No file has the stamp 0.
type Stamp uint32

// StampOf returns the stamp of a file.
func StampOf(info fs.FileInfo) Stamp {
	hash := (uint64(info.ModTime().UnixNano())*31 + uint64(info.Size())) * 0x9e3779b97f4a7c15
	return max(1, Stamp(hash>>32))
}

// SettledStamp returns the stamp of a file that is about to be read. It is 0 for a
// file so new that a later write may leave it the same stamp.
func SettledStamp(info fs.FileInfo) Stamp {
	if time.Since(info.ModTime()) < 100*time.Millisecond {
		return 0
	}
	return StampOf(info)
}

// Index keeps the signatures of the files on disk. The zero value is empty.
type Index struct {
	mu      sync.Mutex
	files   []string // sorted; mostly the list of the caller, to save the space
	entries []entry  // of each file
	// filters holds the filters one after the other, each behind its size in two
	// bytes. waste counts the bytes that no entry uses any more.
	filters []byte
	waste   int
}

// entry is a Signature without pointers. The stamp is 0 when there is none.
type entry struct {
	common uint64
	stamp  Stamp
	at     uint32 // of the filter in filters
}

// Put sets the signature of path, which is one of files. A stamp of 0 removes it.
func (x *Index) Put(files []string, path string, stamp Stamp, s Signature) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.files) == 0 {
		x.follow(files)
	}
	i, found := slices.BinarySearch(x.files, path)
	if !found {
		x.files = slices.Insert(x.files, i, path)
		x.entries = slices.Insert(x.entries, i, entry{})
	}
	x.drop(x.entries[i])
	if x.entries[i] = (entry{}); stamp != 0 {
		x.entries[i] = entry{s.common, stamp, uint32(len(x.filters))}
		x.filters = append(binary.LittleEndian.AppendUint16(x.filters, uint16(len(s.bits))), s.bits...)
	}
	if x.waste > len(x.filters)/2 {
		x.pack()
	}
}

func (x *Index) drop(e entry) {
	if e.stamp != 0 {
		x.waste += 2 + len(x.filter(e))
	}
}

func (x *Index) filter(e entry) []byte {
	size := binary.LittleEndian.Uint16(x.filters[e.at:])
	return x.filters[e.at+2:][:size]
}

// pack drops the waste and the spare room.
func (x *Index) pack() {
	filters := make([]byte, 0, len(x.filters)-x.waste)
	for i, e := range x.entries {
		if e.stamp != 0 {
			x.entries[i].at = uint32(len(filters))
			filters = append(filters, x.filters[e.at:][:2+len(x.filter(e))]...)
		}
	}
	x.filters, x.waste = filters, 0
}

// follow makes files the list of files, with the signatures that it had.
func (x *Index) follow(files []string) {
	if len(files) == len(x.files) && (len(files) == 0 || &files[0] == &x.files[0]) {
		return
	}
	entries := make([]entry, len(files))
	old := 0
	for i, path := range files {
		for ; old < len(x.files) && x.files[old] < path; old++ {
			x.drop(x.entries[old])
		}
		if old < len(x.files) && x.files[old] == path {
			entries[i] = x.entries[old]
			old++
		}
	}
	for ; old < len(x.files); old++ {
		x.drop(x.entries[old])
	}
	// The list belongs to the caller, so an insert must copy it.
	x.files, x.entries = slices.Clip(files), entries
}

// Compact gives back what is not needed when files is the list of files.
func (x *Index) Compact(files []string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.follow(files)
	x.pack()
}

// Unknown is what Ranks returns for a file without a signature for its stamp.
const Unknown = NoMatch + 1

// Ranks returns, for each of files, the best rank that one of its names can have,
// or Unknown.
func (x *Index) Ranks(files []string, stamps []Stamp, q *Query) []uint8 {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.follow(files)
	ranks := make([]uint8, len(files))
	for i, e := range x.entries {
		ranks[i] = Unknown
		if e.stamp != 0 && e.stamp == stamps[i] {
			ranks[i] = uint8(Signature{e.common, x.filter(e)}.rank(q))
		}
	}
	return ranks
}
