package sanitize

import (
	"strings"

	nethtml "golang.org/x/net/html"
)

// isUnknownTagToken reports whether tokenType is a tag whose name is not an
// HTML, SVG, or MathML element. Such a token is ordinary text that happens to
// contain "<", for example "<String>" in "Vec<String>".
//
// raw must be the tokenizer's raw bytes copied before Token() is called.
// Classification uses the tag name in those bytes, not Token().DataAtom:
// DataAtom is also set for attribute names such as "value", and Token() can
// rewrite the raw buffer while unescaping attributes.
func isUnknownTagToken(tokenType nethtml.TokenType, raw []byte) bool {
	switch tokenType {
	case nethtml.StartTagToken, nethtml.EndTagToken, nethtml.SelfClosingTagToken:
		name, ok := tagNameFromRaw(string(raw))
		return ok && !isMarkupElementName(name)
	default:
		return false
	}
}

// isUnterminatedUnknownTag reports whether raw is an unterminated tag left at
// the end of the input whose name is not a markup element, for example
// "<y then fail". Known elements such as "<script" stay removed.
func isUnterminatedUnknownTag(raw string) bool {
	name, ok := tagNameFromRaw(raw)
	return ok && !isMarkupElementName(name)
}

// tagNameFromRaw returns the lower-cased tag name in raw.
// A tag name starts with an ASCII letter and ends at whitespace, "/", ">",
// or the end of the input. Other characters, including "_", ".", and ":",
// stay part of the name.
func tagNameFromRaw(raw string) (string, bool) {
	if len(raw) < 2 || raw[0] != '<' {
		return "", false
	}
	i := 1
	if raw[i] == '/' {
		i++
		if i >= len(raw) {
			return "", false
		}
	}
	if !isASCIILetter(raw[i]) {
		return "", false
	}
	start := i
	for i < len(raw) && !isTagNameDelimiter(raw[i]) {
		i++
	}
	return strings.ToLower(raw[start:i]), true
}

func isASCIILetter(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func isTagNameDelimiter(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '/' || b == '>'
}

func isMarkupElementName(name string) bool {
	_, ok := markupElements[name]
	return ok
}

// markupElements are HTML, SVG, and MathML element names. Attribute names are
// intentionally absent, so text such as "Vec<Value>" is kept.
var markupElements = func() map[string]struct{} {
	names := []string{
		"a", "abbr", "address", "area", "article", "aside", "audio", "b", "base", "bdi", "bdo",
		"blockquote", "body", "br", "button", "canvas", "caption", "cite", "code", "col", "colgroup",
		"command", "data", "datalist", "dd", "del", "details", "dfn", "dialog", "div", "dl", "dt",
		"em", "embed", "fieldset", "figcaption", "figure", "footer", "form", "h1", "h2", "h3", "h4",
		"h5", "h6", "head", "header", "hgroup", "hr", "html", "i", "iframe", "img", "input", "ins",
		"kbd", "keygen", "label", "legend", "li", "link", "main", "map", "mark", "menu", "menuitem",
		"meta", "meter", "nav", "noscript", "object", "ol", "optgroup", "option", "output", "p",
		"param", "picture", "pre", "progress", "q", "rp", "rt", "ruby", "s", "samp", "script",
		"section", "select", "slot", "small", "source", "span", "strong", "style", "sub", "summary",
		"sup", "table", "tbody", "td", "template", "textarea", "tfoot", "th", "thead", "time",
		"title", "tr", "track", "u", "ul", "var", "video", "wbr",
		"acronym", "applet", "basefont", "bgsound", "big", "blink", "center", "content", "dir",
		"font", "frame", "frameset", "image", "isindex", "listing", "marquee", "multicol", "nextid",
		"nobr", "noembed", "noframes", "plaintext", "rb", "rtc", "shadow", "spacer", "strike", "tt",
		"xmp", "search", "fencedframe", "selectedcontent",
		"svg", "animate", "animatemotion", "animatetransform", "circle", "clippath", "defs", "desc",
		"ellipse", "feblend", "fecolormatrix", "fecomponenttransfer", "fecomposite", "feconvolvematrix",
		"fediffuselighting", "fedisplacementmap", "fedistantlight", "fedropshadow", "feflood",
		"fefunca", "fefuncb", "fefuncg", "fefuncr", "fegaussianblur", "feimage", "femerge",
		"femergenode", "femorphology", "feoffset", "fepointlight", "fespecularlighting", "fespotlight",
		"fetile", "feturbulence", "filter", "foreignobject", "g", "line", "lineargradient", "marker",
		"mask", "metadata", "mpath", "path", "pattern", "polygon", "polyline", "radialgradient",
		"rect", "set", "stop", "switch", "symbol", "text", "textpath", "tspan", "use", "view",
		"math", "maction", "menclose", "merror", "mfenced", "mfrac", "mglyph", "mi", "mlabeledtr",
		"mlongdiv", "mmultiscripts", "mn", "mo", "mover", "mpadded", "mphantom", "mroot", "mrow",
		"ms", "mscarries", "mscarry", "msgroup", "msline", "mspace", "msqrt", "msrow", "mstack",
		"mstyle", "msub", "msubsup", "msup", "mtable", "mtd", "mtext", "mtr", "munder", "munderover",
		"semantics", "annotation", "annotation-xml",
	}
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		set[name] = struct{}{}
	}
	return set
}()
