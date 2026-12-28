package sanitize

import (
	"strings"

	nethtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// isUnknownTagToken reports whether tokenType is a tag whose name is not an
// HTML element. Such a token is ordinary text that happens to contain "<",
// for example "<String>" in "Vec<String>".
func isUnknownTagToken(tokenType nethtml.TokenType, tokenizer *nethtml.Tokenizer) bool {
	switch tokenType {
	case nethtml.StartTagToken, nethtml.EndTagToken, nethtml.SelfClosingTagToken:
		return tokenizer.Token().DataAtom == 0
	default:
		return false
	}
}

// isUnterminatedUnknownTag reports whether raw is an unterminated tag left at
// the end of the input whose name is not an HTML element, for example
// "<y then fail". Known elements such as "<script" stay removed.
func isUnterminatedUnknownTag(raw string) bool {
	if len(raw) < 2 || raw[0] != '<' {
		return false
	}
	i := 1
	if raw[i] == '/' {
		i++
		if i >= len(raw) {
			return false
		}
	}
	if !isASCIILetter(raw[i]) {
		return false
	}
	start := i
	for i < len(raw) && isTagNameByte(raw[i]) {
		i++
	}
	name := strings.ToLower(raw[start:i])
	return atom.Lookup([]byte(name)) == 0
}

func isASCIILetter(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func isTagNameByte(b byte) bool {
	return isASCIILetter(b) || b >= '0' && b <= '9' || b == '-'
}
