package i18n

import (
	"context"
	"net/http"
	"strings"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
)

// CodeLocaleNotFound is returned for a language the backend does not deliver.
const CodeLocaleNotFound = "locale_not_found"

// Handler serves the translation endpoints.
type Handler struct {
	Catalog *Catalog
}

// ListLocales implements GET /i18n/locales.
func (h *Handler) ListLocales(_ context.Context, _ apigen.ListLocalesRequestObject) (apigen.ListLocalesResponseObject, error) {
	locales := h.Catalog.Locales()
	items := make([]apigen.Locale, 0, len(locales))
	for _, l := range locales {
		items = append(items, apigen.Locale{Code: l.Code, Name: l.Name, IsDefault: l.IsDefault, Version: l.Version})
	}
	return apigen.ListLocales200JSONResponse{Items: items}, nil
}

// GetBundle implements GET /i18n/bundles/{locale}.
func (h *Handler) GetBundle(_ context.Context, req apigen.GetBundleRequestObject) (apigen.GetBundleResponseObject, error) {
	// Accept regional variants ("de-AT") as well as exact codes.
	code, ok := h.Catalog.Match(req.Locale)
	if !ok {
		return nil, httpx.Err(http.StatusNotFound, CodeLocaleNotFound).With("locale", req.Locale)
	}
	bundle, ok := h.Catalog.Bundle(code)
	if !ok {
		return nil, httpx.Err(http.StatusNotFound, CodeLocaleNotFound).With("locale", req.Locale)
	}
	etag := bundle.ETag()
	if req.Params.IfNoneMatch != nil && etagMatches(*req.Params.IfNoneMatch, etag) {
		return apigen.GetBundle304Response{Headers: apigen.GetBundle304ResponseHeaders{ETag: etag}}, nil
	}
	return apigen.GetBundle200JSONResponse{
		Body: apigen.Bundle{Locale: bundle.Locale, Version: bundle.Version, Messages: bundle.Messages},
		Headers: apigen.GetBundle200ResponseHeaders{
			ETag: etag,
			// Revalidate on every launch; the 304 path makes that cheap.
			CacheControl: "no-cache",
		},
	}, nil
}

// etagMatches implements the weak comparison of If-None-Match (RFC 9110 section 13.1.2).
func etagMatches(header, etag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" {
			return true
		}
		if strings.TrimPrefix(candidate, "W/") == etag {
			return true
		}
	}
	return false
}
