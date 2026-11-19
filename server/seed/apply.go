package seed

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/plant"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// Apply loads all reference data. It is idempotent and is run by `server seed`, by
// MIGRATE_ON_START in local/test, and when a test database template is built.
func Apply(ctx context.Context, database *pg.DB, logger *slog.Logger, now time.Time) error {
	result, err := i18n.Seed(ctx, database, FS, "i18n", now)
	if err != nil {
		return fmt.Errorf("seed translations: %w", err)
	}
	logger.Info("translations seeded", "locales", result.Locales, "keys_per_locale", result.Messages, "stale_removed", result.Removed)

	species, err := plant.SeedSpecies(ctx, database, FS, "species.json", now)
	if err != nil {
		return fmt.Errorf("seed plant species: %w", err)
	}
	logger.Info("plant species seeded", "count", species)
	return nil
}
