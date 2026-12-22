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
	// bits has the grams of the other names, in lower case.
	bits  filter
	words Words
}

// filter is a Bloom filter. Each hash sets two bits.
type filter []byte

// maxBits is the longest filter in bytes.
const maxBits = 1<<16 - 1

// newFilter returns a filter with room bits for each hash. With four, one in seven
// hashes that it lacks looks present. It sorts hashes.
func newFilter(hashes []uint32, room int) filter {
	slices.Sort(hashes)
	hashes = slices.Compact(hashes)
	f := make(filter, min((len(hashes)*room+7)/8, maxBits))
	for _, hash := range hashes {
		a, b := f.places(hash)
		f[a/8] |= 1 << (a % 8)
		f[b/8] |= 1 << (b % 8)
	}
	return f
}

func (f filter) places(hash uint32) (a, b uint32) {
	mixed, size := uint64(hash)*0x9e3779b97f4a7c15, uint32(len(f)*8)
	return uint32(mixed>>32) % size, uint32(mixed>>8) % size
}

func (f filter) has(hash uint32) bool {
	if len(f) == 0 {
		return false
	}
	a, b := f.places(hash)
	return f[a/8]&(1<<(a%8)) != 0 && f[b/8]&(1<<(b%8)) != 0
}

// Sign returns the signature of a file: of its symbols, and of the words in src.
func Sign(file *scopes.File, src []byte) Signature {
	s := Signature{words: WordsOf(src)}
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
	s.bits = newFilter(grams, 4)
	return s
}

// Append appends s to data, for ReadSignature.
func (s Signature) Append(data []byte) []byte {
	data = binary.LittleEndian.AppendUint64(data, s.common)
	data = binary.LittleEndian.AppendUint64(data, s.words.common)
	data = binary.LittleEndian.AppendUint16(data, uint16(len(s.bits)))
	return append(append(data, s.bits...), s.words.bits...)
}

// ReadSignature returns the Signature that Append wrote as data. It keeps data.
func ReadSignature(data []byte) (s Signature, ok bool) {
	const fixed = 8 + 8 + 2
	if len(data) < fixed {
		return s, false
	}
	split := fixed + int(binary.LittleEndian.Uint16(data[16:]))
	if len(data) < split || len(data)-split > maxBits {
		return s, false
	}
	return Signature{binary.LittleEndian.Uint64(data), data[fixed:split], Words{binary.LittleEndian.Uint64(data[8:]), data[split:]}}, true
}

// rank returns the best rank that a name of the file can have.
func (s Signature) rank(q *Query) int {
	for rank := range NoMatch {
		if s.common&q.common[rank] != 0 || len(s.bits) > 0 && s.bits.hasAll(q.grams[rank]) {
			return rank
		}
	}
	return NoMatch
}

func (f filter) hasAll(hashes []uint32) bool {
	for _, hash := range hashes {
		if !f.has(hash) {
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
	// filters holds the two filters of each file one after the other, behind their
	// sizes in two bytes each. waste counts the bytes that no entry uses any more.
	filters []byte
	waste   int
}

// entry is a Signature without pointers. The stamp is 0 when there is none.
type entry struct {
	common, words uint64
	stamp         Stamp
	at            uint32 // of the filters in Index.filters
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
		x.entries[i] = entry{s.common, s.words.common, stamp, uint32(len(x.filters))}
		x.filters = binary.LittleEndian.AppendUint16(x.filters, uint16(len(s.bits)))
		x.filters = binary.LittleEndian.AppendUint16(x.filters, uint16(len(s.words.bits)))
		x.filters = append(append(x.filters, s.bits...), s.words.bits...)
	}
	if x.waste > len(x.filters)/2 {
		x.pack()
	}
}

func (x *Index) drop(e entry) {
	if e.stamp != 0 {
		x.waste += len(x.stored(e))
	}
}

// stored returns what filters holds for a file.
func (x *Index) stored(e entry) []byte {
	at := x.filters[e.at:]
	return at[:4+int(binary.LittleEndian.Uint16(at))+int(binary.LittleEndian.Uint16(at[2:]))]
}

func (x *Index) signature(e entry) Signature {
	stored := x.stored(e)
	split := 4 + int(binary.LittleEndian.Uint16(stored))
	return Signature{e.common, stored[4:split], Words{e.words, stored[split:]}}
}

// pack drops the waste and the spare room.
func (x *Index) pack() {
	filters := make([]byte, 0, len(x.filters)-x.waste)
	for i, e := range x.entries {
		if e.stamp != 0 {
			x.entries[i].at = uint32(len(filters))
			filters = append(filters, x.stored(e)...)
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
			ranks[i] = uint8(x.signature(e).rank(q))
		}
	}
	return ranks
}

// Reject returns, for each of files, the stamp of the content whose words may turns
// down, or 0. files is sorted.
func (x *Index) Reject(files []string, may func(path string, words Words) bool) []Stamp {
	x.mu.Lock()
	defer x.mu.Unlock()
	stamps := make([]Stamp, len(files))
	at := 0
	for i, path := range files {
		for at < len(x.files) && x.files[at] < path {
			at++
		}
		if at == len(x.files) {
			break
		}
		if e := x.entries[at]; x.files[at] == path && e.stamp != 0 && !may(path, x.signature(e).words) {
			stamps[i] = e.stamp
		}
	}
	return stamps
}
