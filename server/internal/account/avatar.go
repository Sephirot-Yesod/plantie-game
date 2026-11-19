package account

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png" // PNG uploads
	"io"
	"net/http"

	"github.com/google/uuid"
	"golang.org/x/image/draw"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// Error codes.
const (
	CodeImageInvalid       = "image_invalid"
	CodeStorageUnavailable = "storage_unavailable"
)

const (
	// MaxAvatarBytes is the largest upload accepted (PRD-independent; documented in the API).
	MaxAvatarBytes = 5 << 20
	// maxAvatarPixels guards against images that are small on the wire and huge in memory.
	maxAvatarPixels = 40_000_000
	// avatarSize is the longest side of the stored picture.
	avatarSize = 512
)

// SetAvatar stores a new profile picture. The upload is decoded, turned upright, scaled
// down and re-encoded as JPEG, which also drops any metadata (location, device) the
// original file carried.
func (s *Service) SetAvatar(ctx context.Context, userID uuid.UUID, body io.Reader) (*View, error) {
	if s.Blobs == nil {
		return nil, httpx.Err(http.StatusServiceUnavailable, CodeStorageUnavailable)
	}
	raw, err := io.ReadAll(io.LimitReader(body, MaxAvatarBytes+1))
	if err != nil {
		return nil, httpx.AsAPIError(err)
	}
	if len(raw) > MaxAvatarBytes {
		return nil, httpx.Err(http.StatusRequestEntityTooLarge, httpx.CodePayloadTooLarge).With("max_bytes", MaxAvatarBytes)
	}
	encoded, err := normaliseAvatar(raw)
	if err != nil {
		return nil, httpx.Err(http.StatusUnprocessableEntity, CodeImageInvalid).Because(err)
	}

	key := fmt.Sprintf("avatars/%s/%s.jpg", userID, uuid.Must(uuid.NewV7()))
	if err := s.Blobs.Put(ctx, key, encoded, "image/jpeg"); err != nil {
		return nil, httpx.Err(http.StatusServiceUnavailable, CodeStorageUnavailable).Because(err)
	}
	return s.replaceAvatar(ctx, userID, &key)
}

// RemoveAvatar deletes the profile picture.
func (s *Service) RemoveAvatar(ctx context.Context, userID uuid.UUID) (*View, error) {
	return s.replaceAvatar(ctx, userID, nil)
}

func (s *Service) replaceAvatar(ctx context.Context, userID uuid.UUID, key *string) (*View, error) {
	q := s.DB.Q()
	before, err := q.GetUser(ctx, userID)
	if pg.NoRows(err) {
		return nil, httpx.Unauthorized()
	}
	if err != nil {
		return nil, httpx.Internal(err)
	}
	user, err := q.SetUserAvatar(ctx, db.SetUserAvatarParams{ID: userID, AvatarKey: key, Now: s.Clock.Now()})
	if err != nil {
		return nil, httpx.Internal(err)
	}
	if before.AvatarKey != nil && s.Blobs != nil && (key == nil || *before.AvatarKey != *key) {
		if err := s.Blobs.Delete(ctx, *before.AvatarKey); err != nil {
			s.Log.Warn("could not delete the previous avatar", "key", *before.AvatarKey, "err", err)
		}
	}
	return s.viewOf(ctx, q, user)
}

// normaliseAvatar decodes a JPEG or PNG and returns an upright JPEG no larger than
// avatarSize on its longest side.
func normaliseAvatar(raw []byte) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if format != "jpeg" && format != "png" {
		return nil, fmt.Errorf("unsupported image format %q", format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxAvatarPixels {
		return nil, errors.New("image dimensions out of range")
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}

	// Scale first (cheap to rotate afterwards), keeping the aspect ratio.
	w, h := cfg.Width, cfg.Height
	if longest := max(w, h); longest > avatarSize {
		w, h = max(1, w*avatarSize/longest), max(1, h*avatarSize/longest)
	}
	scaled := image.NewRGBA(image.Rect(0, 0, w, h))
	// White background for transparent PNGs, since JPEG has no alpha.
	draw.Draw(scaled, scaled.Bounds(), image.White, image.Point{}, draw.Src)
	draw.CatmullRom.Scale(scaled, scaled.Bounds(), src, src.Bounds(), draw.Over, nil)

	upright := applyOrientation(scaled, jpegOrientation(raw))

	var out bytes.Buffer
	if err := jpeg.Encode(&out, upright, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// jpegOrientation returns the EXIF orientation (1 to 8) of a JPEG, or 1 when there is
// none. Phones store photos unrotated plus this tag; since re-encoding drops the tag, the
// rotation has to be applied to the pixels.
func jpegOrientation(raw []byte) int {
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return 1
	}
	pos := 2
	for pos+4 <= len(raw) {
		if raw[pos] != 0xFF {
			return 1
		}
		marker := raw[pos+1]
		if marker == 0xDA || marker == 0xD9 { // start of scan / end of image: no EXIF ahead
			return 1
		}
		size := int(binary.BigEndian.Uint16(raw[pos+2 : pos+4]))
		if size < 2 || pos+2+size > len(raw) {
			return 1
		}
		segment := raw[pos+4 : pos+2+size]
		if marker == 0xE1 && len(segment) >= 14 && string(segment[:6]) == "Exif\x00\x00" {
			return tiffOrientation(segment[6:])
		}
		pos += 2 + size
	}
	return 1
}

func tiffOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	offset := int(order.Uint32(tiff[4:8]))
	if offset < 8 || offset+2 > len(tiff) {
		return 1
	}
	entries := int(order.Uint16(tiff[offset : offset+2]))
	for i := 0; i < entries; i++ {
		entry := offset + 2 + i*12
		if entry+12 > len(tiff) {
			return 1
		}
		if order.Uint16(tiff[entry:entry+2]) == 0x0112 { // Orientation
			if v := int(order.Uint16(tiff[entry+8 : entry+10])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

// applyOrientation returns the image as it is meant to be seen.
func applyOrientation(src *image.RGBA, orientation int) image.Image {
	if orientation <= 1 || orientation > 8 {
		return src
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	swap := orientation >= 5 // orientations 5 to 8 exchange width and height
	dw, dh := w, h
	if swap {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch orientation {
			case 2: // mirrored horizontally
				dx, dy = w-1-x, y
			case 3: // rotated 180°
				dx, dy = w-1-x, h-1-y
			case 4: // mirrored vertically
				dx, dy = x, h-1-y
			case 5: // mirrored along the main diagonal
				dx, dy = y, x
			case 6: // needs 90° clockwise
				dx, dy = h-1-y, x
			case 7: // mirrored along the other diagonal
				dx, dy = h-1-y, w-1-x
			case 8: // needs 90° counter-clockwise
				dx, dy = y, w-1-x
			}
			dst.SetRGBA(dx, dy, src.RGBAAt(x, y))
		}
	}
	return dst
}
