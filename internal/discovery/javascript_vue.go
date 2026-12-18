package discovery

import (
	"io"
	"strings"

	"golang.org/x/net/html"
)

// Read only imports and uses inside a single inline Vue script. Template
// text, comments, styles and embedded examples are not JavaScript clients.
func (c *jsClientIndex) vue(file, src string) {
	if !strings.Contains(src, "import") || !strings.Contains(src, "<script") || isGeneratedJSSDK(file, src) {
		return
	}
	script, line := vueScript(src)
	if script == "" || strings.ContainsAny(script, "\u2028\u2029") || strings.Count(script, "\r") != strings.Count(script, "\r\n") {
		return
	}
	tokens, _ := jsTokens(script)
	for i := range tokens {
		tokens[i].line += line
	}
	c.consumer(file, tokens)
}

func vueScript(src string) (string, int) {
	z := html.NewTokenizer(strings.NewReader(src))
	var stack []string
	offset, start, end := 0, -1, -1
	for {
		kind := z.Next()
		size := len(z.Raw())
		switch kind {
		case html.ErrorToken:
			if z.Err() != io.EOF || len(stack) != 0 || start < 0 || end <= start {
				return "", 0
			}
			return src[start:end], strings.Count(src[:start], "\n")
		case html.SelfClosingTagToken:
			// Vue permits self-closing components such as <Textarea />. The
			// tokenizer would otherwise eat the rest of the file as raw text.
			if z.Token().Data == "script" {
				return "", 0
			}
			z.NextIsNotRawText()
		case html.StartTagToken:
			t := z.Token()
			if t.Data == "script" {
				if len(stack) != 0 || start >= 0 {
					return "", 0
				}
				for _, a := range t.Attr {
					if a.Key == "setup" || a.Key == "lang" && (a.Val == "js" || a.Val == "ts" || a.Val == "tsx" || a.Val == "jsx") {
						continue
					}
					return "", 0
				}
				start = offset + size
			}
			switch t.Data {
			case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr":
			default:
				if len(stack) >= 128 {
					return "", 0
				}
				stack = append(stack, t.Data)
			}
		case html.EndTagToken:
			name := z.Token().Data
			if len(stack) == 0 || stack[len(stack)-1] != name {
				return "", 0
			}
			stack = stack[:len(stack)-1]
			if name == "script" {
				end = offset
			}
		}
		offset += size
	}
}
