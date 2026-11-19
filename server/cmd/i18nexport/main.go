// Command i18nexport extracts the UI strings from the saved interactive prototype
// (doc/prototype/plantemoji-prototype.html) into seed/i18n/<locale>.json.
//
// The PRD (FR-11) names the prototype's keys as the baseline catalogue. They live in the
// page as JavaScript object literals (I18N, I18N2, ...), each `{locale: {key: 'text'}}`,
// merged in order. This tool reads those literals with a small parser; it never executes
// the page's script.
//
// Usage: go run ./cmd/i18nexport -in ../doc/prototype/plantemoji-prototype.html -out seed/i18n
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

func main() {
	in := flag.String("in", "../doc/prototype/plantemoji-prototype.html", "saved prototype page")
	out := flag.String("out", "seed/i18n", "directory for <locale>.json files")
	flag.Parse()
	if err := run(*in, *out); err != nil {
		fmt.Fprintln(os.Stderr, "i18nexport:", err)
		os.Exit(1)
	}
}

var (
	declaration = regexp.MustCompile(`const\s+(I18N\d*)\s*=\s*\{`)
	keyPattern  = regexp.MustCompile(`^[a-z0-9_.]{1,80}$`)
)

func run(in, out string) error {
	page, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	catalog, order, err := extract(string(page))
	if err != nil {
		return err
	}
	if len(catalog) == 0 {
		return errors.New("no I18N object literal found in the page")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	for _, locale := range order {
		messages := catalog[locale]
		for key := range messages {
			if !keyPattern.MatchString(key) {
				return fmt.Errorf("locale %s: key %q does not match %s", locale, key, keyPattern)
			}
		}
		if err := writeJSON(filepath.Join(out, locale+".json"), messages); err != nil {
			return err
		}
		fmt.Printf("%s: %d keys\n", locale, len(messages))
	}
	return nil
}

// extract returns locale -> key -> text, merged across all I18N literals in page order,
// and the locales in order of first appearance.
func extract(page string) (map[string]map[string]string, []string, error) {
	catalog := map[string]map[string]string{}
	var order []string
	for _, loc := range declaration.FindAllStringSubmatchIndex(page, -1) {
		name := page[loc[2]:loc[3]]
		p := &parser{src: page, pos: loc[1] - 1} // at the opening brace
		literal, err := p.object(2)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		for _, locale := range literal.keys {
			inner, ok := literal.values[locale].(*object)
			if !ok {
				return nil, nil, fmt.Errorf("%s.%s is not an object", name, locale)
			}
			if catalog[locale] == nil {
				catalog[locale] = map[string]string{}
				order = append(order, locale)
			}
			for _, key := range inner.keys {
				text, ok := inner.values[key].(string)
				if !ok {
					return nil, nil, fmt.Errorf("%s.%s.%s is not a string", name, locale, key)
				}
				catalog[locale][key] = text
			}
		}
	}
	return catalog, order, nil
}

type object struct {
	keys   []string
	values map[string]any // string or *object
}

type parser struct {
	src string
	pos int
}

func (p *parser) errorf(format string, a ...any) error {
	line := 1 + strings.Count(p.src[:p.pos], "\n")
	return fmt.Errorf("line %d: %s", line, fmt.Sprintf(format, a...))
}

func (p *parser) skipSpace() {
	for p.pos < len(p.src) {
		switch c := p.src[p.pos]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			p.pos++
		case strings.HasPrefix(p.src[p.pos:], "//"):
			if end := strings.IndexByte(p.src[p.pos:], '\n'); end >= 0 {
				p.pos += end
			} else {
				p.pos = len(p.src)
			}
		case strings.HasPrefix(p.src[p.pos:], "/*"):
			if end := strings.Index(p.src[p.pos+2:], "*/"); end >= 0 {
				p.pos += end + 4
			} else {
				p.pos = len(p.src)
			}
		default:
			return
		}
	}
}

// object parses `{ key: value, ... }` where a value is a string literal or, while depth
// allows, a nested object.
func (p *parser) object(depth int) (*object, error) {
	if p.pos >= len(p.src) || p.src[p.pos] != '{' {
		return nil, p.errorf("expected '{'")
	}
	p.pos++
	obj := &object{values: map[string]any{}}
	for {
		p.skipSpace()
		if p.pos >= len(p.src) {
			return nil, p.errorf("unterminated object")
		}
		if p.src[p.pos] == '}' {
			p.pos++
			return obj, nil
		}
		key, err := p.key()
		if err != nil {
			return nil, err
		}
		p.skipSpace()
		if p.pos >= len(p.src) || p.src[p.pos] != ':' {
			return nil, p.errorf("expected ':' after key %q", key)
		}
		p.pos++
		p.skipSpace()
		if p.pos >= len(p.src) {
			return nil, p.errorf("missing value for key %q", key)
		}
		var value any
		switch c := p.src[p.pos]; {
		case c == '{' && depth > 1:
			value, err = p.object(depth - 1)
		case c == '\'' || c == '"':
			value, err = p.str()
		default:
			err = p.errorf("key %q: only string and object values are supported", key)
		}
		if err != nil {
			return nil, err
		}
		if _, dup := obj.values[key]; !dup {
			obj.keys = append(obj.keys, key)
		}
		obj.values[key] = value
		p.skipSpace()
		if p.pos < len(p.src) && p.src[p.pos] == ',' {
			p.pos++
		}
	}
}

func (p *parser) key() (string, error) {
	if c := p.src[p.pos]; c == '\'' || c == '"' {
		return p.str()
	}
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == '_' || c == '$' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			p.pos++
			continue
		}
		break
	}
	if p.pos == start {
		return "", p.errorf("expected a key")
	}
	return p.src[start:p.pos], nil
}

// str parses a JavaScript string literal in single or double quotes.
func (p *parser) str() (string, error) {
	quote := p.src[p.pos]
	p.pos++
	var b strings.Builder
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == quote:
			p.pos++
			return b.String(), nil
		case c == '\n':
			return "", p.errorf("newline in string literal")
		case c == '\\':
			p.pos++
			if p.pos >= len(p.src) {
				return "", p.errorf("unterminated escape")
			}
			esc := p.src[p.pos]
			p.pos++
			switch esc {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'u', 'x':
				digits := 4
				if esc == 'x' {
					digits = 2
				}
				if p.pos+digits > len(p.src) {
					return "", p.errorf("short \\%c escape", esc)
				}
				n, err := strconv.ParseUint(p.src[p.pos:p.pos+digits], 16, 32)
				if err != nil {
					return "", p.errorf("bad \\%c escape", esc)
				}
				p.pos += digits
				b.WriteRune(rune(n))
			default: // \' \" \\ and any other escaped character stand for themselves
				_, size := utf8.DecodeRuneInString(p.src[p.pos-1:])
				b.WriteString(p.src[p.pos-1 : p.pos-1+size])
				p.pos += size - 1
			}
		default:
			_, size := utf8.DecodeRuneInString(p.src[p.pos:])
			b.WriteString(p.src[p.pos : p.pos+size])
			p.pos += size
		}
	}
	return "", p.errorf("unterminated string literal")
}

func writeJSON(name string, messages map[string]string) error {
	keys := make([]string, 0, len(messages))
	for k := range messages {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	// Hand-rolled so that keys stay sorted and non-ASCII text and HTML stay readable.
	var buf bytes.Buffer
	buf.WriteString("{\n")
	for i, k := range keys {
		kb, _ := marshalPlain(k)
		vb, _ := marshalPlain(messages[k])
		fmt.Fprintf(&buf, "  %s: %s", kb, vb)
		if i < len(keys)-1 {
			buf.WriteByte(',')
		}
		buf.WriteByte('\n')
	}
	buf.WriteString("}\n")
	return os.WriteFile(name, buf.Bytes(), 0o644)
}

func marshalPlain(s string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
