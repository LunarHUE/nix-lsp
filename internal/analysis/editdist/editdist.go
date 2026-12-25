// Package editdist measures how far apart two names are, for did-you-mean
// suggestions.
package editdist

// Levenshtein returns the edit distance between a and b in runes, using a
// rolling row.
func Levenshtein(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := range ar {
		curr := make([]int, len(br)+1)
		curr[0] = i + 1
		for j := range br {
			cost := 1
			if ar[i] == br[j] {
				cost = 0
			}
			curr[j+1] = min(prev[j+1]+1, curr[j]+1, prev[j]+cost)
		}
		prev = curr
	}
	return prev[len(br)]
}

// Nearest returns the candidates one typing mistake away from target, in order.
func Nearest(target string, candidates []string) []string {
	var out []string
	for _, name := range candidates {
		if OneMistake(target, name) {
			out = append(out, name)
		}
	}
	return out
}

// OneMistake reports whether adding, dropping or changing one character, or
// swapping two neighbours, turns a into b. Names two mistakes apart are mostly two
// different names.
func OneMistake(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if a == b || len(b)-len(a) > 1 {
		return false
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	if len(a) < len(b) {
		return a[i:] == b[i+1:]
	}
	return a[i+1:] == b[i+1:] ||
		i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
}
