package syntax

/*
#include <stdbool.h>
#include <stdint.h>
#include <stdlib.h>
#ifdef __GLIBC__
#include <malloc.h>
#endif

// The part of tree-sitter's api.h used here. The library itself is compiled by
// the go-tree-sitter package, whose header cgo cannot reach from this one.
typedef struct TSParser TSParser;
typedef struct TSTree TSTree;
typedef struct TSLanguage TSLanguage;
typedef struct { uint32_t context[4]; const void *id; const TSTree *tree; } TSNode;
typedef struct { const void *tree; const void *id; uint32_t context[3]; } TSTreeCursor;
TSParser *ts_parser_new(void);
void ts_parser_delete(TSParser *);
void ts_parser_reset(TSParser *);
bool ts_parser_set_language(TSParser *, const TSLanguage *);
void ts_parser_set_cancellation_flag(TSParser *, const size_t *);
TSTree *ts_parser_parse_string(TSParser *, const TSTree *, const char *, uint32_t);
void ts_tree_delete(TSTree *);
TSNode ts_tree_root_node(const TSTree *);
TSTreeCursor ts_tree_cursor_new(TSNode);
void ts_tree_cursor_delete(TSTreeCursor *);
TSNode ts_tree_cursor_current_node(const TSTreeCursor *);
uint16_t ts_tree_cursor_current_field_id(const TSTreeCursor *);
bool ts_tree_cursor_goto_first_child(TSTreeCursor *);
bool ts_tree_cursor_goto_next_sibling(TSTreeCursor *);
bool ts_tree_cursor_goto_parent(TSTreeCursor *);
uint16_t ts_node_symbol(TSNode);
uint32_t ts_node_start_byte(TSNode);
uint32_t ts_node_end_byte(TSNode);
bool ts_node_is_named(TSNode);
bool ts_node_is_missing(TSNode);
bool ts_node_has_error(TSNode);
uint32_t ts_language_symbol_count(const TSLanguage *);
const char *ts_language_symbol_name(const TSLanguage *, uint16_t);
uint16_t ts_language_field_id_for_name(const TSLanguage *, const char *, uint32_t);

// record must match the Go type of the same name.
typedef struct {
	uint32_t start, end;
	int32_t parent, next;
	uint16_t symbol;
	uint8_t field, flags;
} record;

typedef struct {
	TSParser *parser;
	size_t cancelled;
} nix_parser;

static nix_parser *nix_parser_new(const TSLanguage *language) {
	nix_parser *p = calloc(1, sizeof *p);
	if (!p) abort();
	p->parser = ts_parser_new();
	ts_parser_set_language(p->parser, language);
	ts_parser_set_cancellation_flag(p->parser, &p->cancelled);
	return p;
}

static void nix_parser_delete(nix_parser *p) {
	ts_parser_delete(p->parser);
	free(p);
}

// nix_parse parses content and lists the nodes of its tree in depth-first order.
// The caller frees the list. It is NULL when the parse was cancelled.
static record *nix_parse(nix_parser *p, const char *content, uint32_t length, int32_t *count) {
	TSTree *tree = ts_parser_parse_string(p->parser, NULL, content, length);
	if (!tree) {
		// Without a reset the next parse would resume this one.
		ts_parser_reset(p->parser);
		return NULL;
	}
	record *nodes = NULL;
	int32_t n = 0, capacity = 0, parent = -1;
	TSTreeCursor cursor = ts_tree_cursor_new(ts_tree_root_node(tree));
	for (bool more = true; more;) {
		if (n == capacity) {
			capacity = capacity ? capacity * 2 : 256;
			nodes = realloc(nodes, capacity * sizeof *nodes);
			if (!nodes) abort();
		}
		TSNode node = ts_tree_cursor_current_node(&cursor);
		int32_t self = n++;
		nodes[self] = (record){
			.start = ts_node_start_byte(node),
			.end = ts_node_end_byte(node),
			.parent = parent,
			.next = n,
			.symbol = ts_node_symbol(node),
			.field = ts_tree_cursor_current_field_id(&cursor),
			.flags = ts_node_is_named(node) | ts_node_is_missing(node) << 1 | ts_node_has_error(node) << 2,
		};
		if (ts_tree_cursor_goto_first_child(&cursor)) {
			parent = self;
			continue;
		}
		while (!ts_tree_cursor_goto_next_sibling(&cursor)) {
			if (!ts_tree_cursor_goto_parent(&cursor)) {
				more = false;
				break;
			}
			nodes[parent].next = n;
			parent = nodes[parent].parent;
		}
	}
	ts_tree_cursor_delete(&cursor);
	ts_tree_delete(tree);
	*count = n;
	return nodes;
}

// nix_keep_less makes free return the unused end of an arena from 128 KB on. By
// default glibc raises that limit to as much as 64 MB per arena once it has freed
// a large block, and malloc_trim does not touch the end of an arena.
static void nix_keep_less(void) {
#ifdef __GLIBC__
	mallopt(M_TRIM_THRESHOLD, 128 << 10);
	// Every thread that parses would otherwise get an arena, and keep some of it.
	mallopt(M_ARENA_MAX, 4);
#endif
}

// nix_trim gives freed memory back to the system. glibc keeps it otherwise.
static void nix_trim(void) {
#ifdef __GLIBC__
	malloc_trim(0);
#endif
}
*/
import "C"

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"unsafe"

	_ "github.com/smacker/go-tree-sitter" // compiles the tree-sitter library
)

// record is one syntax node. A tree is a slice of them in depth-first order, so
// the first child of node i is i+1 and its next sibling is next. All of it is Go
// memory without pointers: the garbage collector frees a tree like any other
// value and never has to scan one.
type record struct {
	start, end uint32
	// parent is -1 at the root. next is the index after the node's last descendant.
	parent, next int32
	symbol       uint16
	// field is the id of the field the node fills in its parent, 0 for none.
	field, flags uint8
}

const (
	flagNamed = 1 << iota
	flagMissing
	flagError
)

// Both constants fail to compile when the Go and C records differ in size.
const (
	_ = uint(unsafe.Sizeof(record{}) - C.sizeof_record)
	_ = uint(C.sizeof_record - unsafe.Sizeof(record{}))
)

// maxKeptSource is the longest source after which a parser is kept for reuse. A
// parser holds on to the stacks and nodes of its largest parse.
const maxKeptSource = 256 << 10

// parsers holds the idle parsers, nil for one not created yet. Taking one out
// limits how many parses, and so how many tree-sitter trees, exist at a time.
var parsers = sync.OnceValue(func() chan *C.nix_parser {
	idle := make(chan *C.nix_parser, runtime.GOMAXPROCS(0))
	for range cap(idle) {
		idle <- nil
	}
	return idle
})

// parseWhole parses content in one go. The tree-sitter tree is gone when it
// returns.
func parseWhole(ctx context.Context, content []byte) ([]record, error) {
	if uint64(len(content)) > math.MaxInt32 {
		return nil, fmt.Errorf("source of %d bytes is too large", len(content))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var parser *C.nix_parser
	select {
	case parser = <-parsers():
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if parser == nil {
		parser = C.nix_parser_new((*C.TSLanguage)(nixLanguage()))
	}
	defer func() {
		if len(content) > maxKeptSource {
			C.nix_parser_delete(parser)
			parser = nil
		}
		parsers() <- parser
	}()

	cancelled := (*uintptr)(unsafe.Pointer(&parser.cancelled))
	atomic.StoreUintptr(cancelled, 0)
	set := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		atomic.StoreUintptr(cancelled, 1)
		close(set)
	})
	var count C.int32_t
	nodes := C.nix_parse(parser, (*C.char)(unsafe.Pointer(unsafe.SliceData(content))), C.uint32_t(len(content)), &count)
	if !stop() {
		// The flag must not be set later, during another file's parse.
		<-set
	}
	if nodes == nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("tree-sitter returned no tree")
	}
	defer C.free(unsafe.Pointer(nodes))
	return slices.Clone(unsafe.Slice((*record)(unsafe.Pointer(nodes)), int(count))), nil
}

func init() { C.nix_keep_less() }

func trimMemory() { C.nix_trim() }

// FreeMemory gives back what the idle parsers hold, about 1 MB each after a pass
// over many files. The next parse makes a new one.
func FreeMemory() {
	idle := parsers()
	for range cap(idle) {
		select {
		case parser := <-idle:
			if parser != nil {
				C.nix_parser_delete(parser)
			}
			idle <- nil
		default: // the rest are at work
		}
	}
	trimMemory()
}

// symbolError is the symbol of an ERROR node, which the language does not list.
const symbolError = math.MaxUint16

var symbolNames = sync.OnceValue(func() []string {
	language := (*C.TSLanguage)(nixLanguage())
	names := make([]string, C.ts_language_symbol_count(language))
	for i := range names {
		names[i] = C.GoString(C.ts_language_symbol_name(language, C.uint16_t(i)))
	}
	return names
})

// fieldIDs caches field ids by name.
var fieldIDs sync.Map

func fieldID(name string) uint8 {
	if id, ok := fieldIDs.Load(name); ok {
		return id.(uint8)
	}
	text := C.CString(name)
	defer C.free(unsafe.Pointer(text))
	id := uint8(C.ts_language_field_id_for_name((*C.TSLanguage)(nixLanguage()), text, C.uint32_t(len(name))))
	fieldIDs.Store(name, id)
	return id
}
