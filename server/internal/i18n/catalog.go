// Package i18n delivers translations from the backend (PRD FR-11).
//
// All text lives in the i18n_messages table so operations can change copy without an app
// release. Keys starting with "srv." are server-side text (error details, statuses,
// diagnosis reports, e-mail); every other key belongs to the client bundles the app
// downloads. English is the fallback for any key missing in another language.
package i18n

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/language"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// ServerPrefix marks keys that are never sent in client bundles.
const ServerPrefix = "srv."

// Locale is one deliverable language.
type Locale struct {
	Code      string
	Name      string
	IsDefault bool
	Version   string // changes whenever the bundle content changes
}

// Bundle is the client-facing text of one language, already merged over the default.
type Bundle struct {
	Locale   string
	Version  string
	Messages map[string]string
}

// ETag is the HTTP entity tag for the bundle.
func (b Bundle) ETag() string { return `"` + b.Version + `"` }

type snapshot struct {
	locales     []Locale
	defaultCode string
	messages    map[string]map[string]string // locale -> key -> text, not merged
	bundles     map[string]Bundle
	codes       []string // same order as the matcher's tags, default first
	matcher     language.Matcher
}

// Catalog is an in-memory copy of the translations, refreshed from the database.
type Catalog struct {
	db  *pg.DB
	log *slog.Logger

	mu   sync.RWMutex
	snap *snapshot
}

// NewCatalog loads the catalog once. Call Run to keep it fresh.
func NewCatalog(ctx context.Context, db *pg.DB, log *slog.Logger) (*Catalog, error) {
	c := &Catalog{db: db, log: log}
	if err := c.Reload(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// Reload reads all locales and messages from the database.
func (c *Catalog) Reload(ctx context.Context) error {
	q := c.db.Q()
	locRows, err := q.ListLocales(ctx)
	if err != nil {
		return fmt.Errorf("load locales: %w", err)
	}
	msgRows, err := q.ListMessages(ctx)
	if err != nil {
		return fmt.Errorf("load messages: %w", err)
	}

	snap := &snapshot{messages: map[string]map[string]string{}, bundles: map[string]Bundle{}}
	for _, m := range msgRows {
		if snap.messages[m.Locale] == nil {
			snap.messages[m.Locale] = map[string]string{}
		}
		snap.messages[m.Locale][m.Key] = m.Value
	}
	for _, l := range locRows {
		if l.IsDefault {
			snap.defaultCode = l.Code
		}
	}
	if snap.defaultCode == "" {
		return fmt.Errorf("no default locale in i18n_locales")
	}

	var tags []language.Tag
	for _, l := range locRows { // ordered default first
		if !l.Enabled {
			continue
		}
		tag, err := language.Parse(l.Code)
		if err != nil {
			c.log.Warn("skipping locale with an unparseable code", "code", l.Code, "err", err)
			continue
		}
		bundle := buildBundle(l.Code, snap.messages[l.Code], snap.messages[snap.defaultCode])
		snap.bundles[l.Code] = bundle
		snap.locales = append(snap.locales, Locale{Code: l.Code, Name: l.Name, IsDefault: l.IsDefault, Version: bundle.Version})
		snap.codes = append(snap.codes, l.Code)
		tags = append(tags, tag)
	}
	snap.matcher = language.NewMatcher(tags)

	c.mu.Lock()
	c.snap = snap
	c.mu.Unlock()
	return nil
}

// buildBundle merges a language over the default and leaves server-side keys out.
func buildBundle(code string, own, fallback map[string]string) Bundle {
	messages := make(map[string]string, len(fallback))
	for k, v := range fallback {
		if !strings.HasPrefix(k, ServerPrefix) {
			messages[k] = v
		}
	}
	for k, v := range own {
		if !strings.HasPrefix(k, ServerPrefix) {
			messages[k] = v
		}
	}
	keys := make([]string, 0, len(messages))
	for k := range messages {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(messages[k]))
		h.Write([]byte{0})
	}
	return Bundle{Locale: code, Version: hex.EncodeToString(h.Sum(nil))[:20], Messages: messages}
}

// Run reloads the catalog every interval until ctx ends, so edits made by another
// instance (or directly in the database) show up without a restart.
func (c *Catalog) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := c.Reload(ctx); err != nil && ctx.Err() == nil {
				c.log.Warn("reload translations failed; keeping the previous copy", "err", err)
			}
		}
	}
}

func (c *Catalog) current() *snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.snap
}

// Locales lists the enabled languages, default first.
func (c *Catalog) Locales() []Locale {
	return append([]Locale(nil), c.current().locales...)
}

// LocaleCodes lists the enabled language codes, default first.
func (c *Catalog) LocaleCodes() []string {
	return append([]string(nil), c.current().codes...)
}

// Default returns the default language code.
func (c *Catalog) Default() string { return c.current().defaultCode }

// Has reports whether code is an enabled language.
func (c *Catalog) Has(code string) bool {
	_, ok := c.current().bundles[code]
	return ok
}

// Bundle returns the client bundle for an exact language code.
func (c *Catalog) Bundle(code string) (Bundle, bool) {
	b, ok := c.current().bundles[code]
	return b, ok
}

// Lookup returns the text for key in locale, falling back to the default language.
// ok is false when no language has the key.
func (c *Catalog) Lookup(locale, key string, params map[string]any) (string, bool) {
	snap := c.current()
	if text, ok := snap.messages[locale][key]; ok {
		return Format(text, params), true
	}
	if text, ok := snap.messages[snap.defaultCode][key]; ok {
		return Format(text, params), true
	}
	return "", false
}

// WithPrefix returns the texts of a language whose key starts with prefix, by key (texts
// that exist only in the default language are included). Used to search names that are
// stored as translations, such as plant types.
func (c *Catalog) WithPrefix(locale, prefix string) map[string]string {
	snap := c.current()
	out := map[string]string{}
	for _, code := range []string{snap.defaultCode, locale} { // the language's own text wins
		for key, text := range snap.messages[code] {
			if strings.HasPrefix(key, prefix) {
				out[key] = text
			}
		}
	}
	return out
}

// Text is Lookup for callers that need a string in any case: an unknown key yields the
// key itself, which is visible enough to be noticed and reported.
func (c *Catalog) Text(locale, key string, params map[string]any) string {
	if text, ok := c.Lookup(locale, key, params); ok {
		return text
	}
	return key
}

// Resolve picks the response language: an explicit ?lang, then Accept-Language, then the
// account language, then the default.
func (c *Catalog) Resolve(queryLang, acceptLanguage, accountLanguage string) string {
	snap := c.current()
	for _, candidate := range []string{queryLang, acceptLanguage} {
		if code, ok := snap.match(candidate); ok {
			return code
		}
	}
	if _, ok := snap.bundles[accountLanguage]; ok {
		return accountLanguage
	}
	return snap.defaultCode
}

// Match maps a language tag such as "de-AT" or "zh-Hans-CN" to an enabled language.
func (c *Catalog) Match(tag string) (string, bool) { return c.current().match(tag) }

func (s *snapshot) match(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 200 {
		return "", false
	}
	if _, ok := s.bundles[raw]; ok {
		return raw, true
	}
	tags, _, err := language.ParseAcceptLanguage(raw)
	if err != nil || len(tags) == 0 {
		return "", false
	}
	_, index, confidence := s.matcher.Match(tags...)
	if confidence == language.No || index >= len(s.codes) {
		return "", false
	}
	return s.codes[index], true
}

// Format fills {name} placeholders. Unknown placeholders are left untouched so that a
// missing parameter is visible instead of silently dropped.
func Format(text string, params map[string]any) string {
	if len(params) == 0 || !strings.Contains(text, "{") {
		return text
	}
	var b strings.Builder
	for {
		open := strings.IndexByte(text, '{')
		if open < 0 {
			break
		}
		end := strings.IndexByte(text[open:], '}')
		if end < 0 {
			break
		}
		name := text[open+1 : open+end]
		b.WriteString(text[:open])
		if v, ok := params[name]; ok {
			b.WriteString(formatValue(v))
		} else {
			b.WriteString(text[open : open+end+1])
		}
		text = text[open+end+1:]
	}
	b.WriteString(text)
	return b.String()
}

func formatValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		// JSON numbers arrive as float64; print whole values without a fraction.
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', 1, 64)
	default:
		return fmt.Sprint(v)
	}
}
