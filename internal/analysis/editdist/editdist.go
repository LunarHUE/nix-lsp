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
