// Package links finds the text in a file that names another file or a web page.
package links

import (
	"bytes"
	"regexp"
	"strings"

	"github.com/wesleybaldwin/nix-lsp/internal/syntax"
)

// Link is a path literal or a URL. One of Path and URL is set.
type Link struct {
	Range syntax.Range
	// Path is the path as written, such as "./a.nix", "/etc/a" or "~/a".
	Path string
	URL  string
}

var (
	urlText = regexp.MustCompile("https?://[^\\s\"'<>`{}|\\\\^]+")
	hasHost = regexp.MustCompile(`^https?://[^/?#]*[\pL\pN\]]`)
)

// Links returns the links of the file in order. Paths and URLs that the code
// builds with an interpolation are left out, and so are `<nixpkgs>` paths.
func Links(tree *syntax.Tree) []Link {
	var links []Link
	content := tree.Content()
	tree.Walk(func(n syntax.Node) bool {
		switch n.Kind() {
		case "path_expression", "hpath_expression":
			if text := n.Text(); !strings.Contains(text, "${") {
				links = append(links, Link{Range: n.Range(), Path: text})
				return false
			}
		case "uri_expression":
			if text := n.Text(); urlText.FindString(text) == text && hasHost.MatchString(text) {
				links = append(links, Link{Range: n.Range(), URL: text})
			}
			return false
		case "string_fragment":
			links = appendURLs(links, tree, content, n.StartByte(), n.EndByte())
			return false
		}
		return true
	})
	return links
}

// appendURLs adds the URLs in the part of a string from start to end.
func appendURLs(links []Link, tree *syntax.Tree, content []byte, start, end int) []Link {
	rest := content[end:]
	unfinished := bytes.HasPrefix(rest, []byte("$")) || bytes.HasPrefix(rest, []byte("''$"))
	for _, at := range urlText.FindAllIndex(content[start:end], -1) {
		if unfinished && start+at[1] == end {
			break // the code or an escaped dollar goes on with this URL
		}
		from := start + at[0]
		url := trim(string(content[from : start+at[1]]))
		// A dollar begins a variable of a shell script. In git+https://... the
		// scheme is another one.
		if strings.Contains(url, "$") || !hasHost.MatchString(url) || content[from-1] == '+' {
			continue
		}
		links = append(links, Link{
			Range: syntax.Range{Start: tree.PositionAt(from), End: tree.PositionAt(from + len(url))},
			URL:   url,
		})
	}
	return links
}

// trim removes the punctuation behind a URL in a sentence, and closing brackets
// that the URL does not open.
func trim(url string) string {
	open := map[byte]int{
		')': strings.Count(url, "(") - strings.Count(url, ")"),
		']': strings.Count(url, "[") - strings.Count(url, "]"),
	}
	for url != "" {
		last := url[len(url)-1]
		if n, bracket := open[last]; bracket && n < 0 {
			open[last]++
		} else if !strings.ContainsRune(".,;:!?*", rune(last)) {
			break
		}
		url = url[:len(url)-1]
	}
	return url
}
