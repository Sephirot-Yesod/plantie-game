package server

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/blob"
)

// mediaKey is the shape of the keys profile pictures are stored under (package account):
// avatars/<user id>/<upload id>.jpg. Nothing else in the bucket is ever handed out.
var mediaKey = regexp.MustCompile(`^avatars/[0-9a-f-]{36}/[0-9a-f-]{36}\.jpg$`)

// media hands out a profile picture from object storage (MEDIA_SERVED_BY_API). It is for
// deployments without a public bucket or a CDN; with one of those the pictures are fetched
// from there and this route is not mounted. The pictures are public by design: the address
// contains two random ids and is only given to the account it belongs to.
func (a *App) media(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if a.Deps.Blobs == nil || !mediaKey.MatchString(key) {
		a.Responder.Error(w, r, httpx.NotFound())
		return
	}
	obj, err := a.Deps.Blobs.Get(r.Context(), key)
	if errors.Is(err, blob.ErrNotFound) {
		a.Responder.Error(w, r, httpx.NotFound())
		return
	}
	if err != nil {
		a.Responder.Error(w, r, httpx.Internal(err))
		return
	}
	// A key names one upload for ever, so the picture never changes.
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(obj.Data)))
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodHead {
		_, _ = w.Write(obj.Data)
	}
}
