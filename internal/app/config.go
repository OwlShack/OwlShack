package app

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"

	"github.com/OwlShack/OwlShack/internal/config"
	"github.com/OwlShack/OwlShack/internal/store"
)

// The database is the source of truth for config; files are one-time imports.

func saveConfig(ctx context.Context, db *store.Store, cfg *config.Config) error {
	return persistToTables(ctx, db, cfg)
}

func loadConfigFromDB(ctx context.Context, db *store.Store) (*config.Config, error) {
	return readConfigFromTables(ctx, db)
}

// resolveConfig imports and overwrites from an explicit -config flag; otherwise the database wins.
func resolveConfig(ctx context.Context, db *store.Store, importPath string) (*config.Config, error) {
	if importPath != "" {
		return importConfigFile(ctx, db, importPath, false)
	}
	cfg, err := initConfigTables(ctx, db)
	if err != nil {
		return nil, err
	}
	// A restored database can arrive with keys stripped; mint before Validate, which reads two blank keys as duplicates.
	if err := mintMissingKeys(ctx, db, cfg); err != nil {
		return nil, err
	}
	if verr := cfg.Validate(); verr != nil {
		return nil, fmt.Errorf("stored config invalid: %w", verr)
	}
	return cfg, nil
}

// seedListenAddr stores LISTEN_DEFAULT when no address is configured; Settings owns it after.
func seedListenAddr(ctx context.Context, db *store.Store, cfg *config.Config) error {
	seed := os.Getenv("LISTEN_DEFAULT")
	if seed == "" || (cfg.ListenAddr != nil && *cfg.ListenAddr != "") {
		return nil
	}
	if _, _, err := net.SplitHostPort(seed); err != nil {
		return fmt.Errorf("LISTEN_DEFAULT %q is not host:port: %w", seed, err)
	}

	var settings *store.Settings
	var err error
	db.WriteSync(func() {
		settings, err = db.Settings.Get(ctx)
		if err != nil {
			return
		}
		settings.ListenAddr = &seed
		err = db.Settings.Set(ctx, settings)
	})
	if err != nil {
		return err
	}
	cfg.ListenAddr = &seed
	slog.Info("seeded listen address", "addr", seed)
	return nil
}

// mintMissingKeys persists identities for stored nodes that have none, so they survive a restart.
func mintMissingKeys(ctx context.Context, db *store.Store, cfg *config.Config) error {
	missing := 0
	for _, c := range cfg.Companions {
		if c.PrivateKey == "" {
			missing++
		}
	}
	if cfg.Repeater != nil && cfg.Repeater.PrivateKey == "" {
		missing++
	}
	for _, r := range cfg.Rooms {
		if r.PrivateKey == "" {
			missing++
		}
	}
	if missing == 0 {
		return nil
	}
	if err := cfg.EnsureNodeKeys(); err != nil {
		return err
	}
	if err := persistToTables(ctx, db, cfg); err != nil {
		return fmt.Errorf("persisting generated identities: %w", err)
	}
	slog.Warn("generated missing node identities; this node has a new address on the mesh", "count", missing)
	return nil
}

// importConfigFile reads a config file into the tables. An uploaded one may not name key files, which would have it read this host's files.
func importConfigFile(ctx context.Context, db *store.Store, path string, uploaded bool) (*config.Config, error) {
	cfg, resolved, err := config.LoadFromPath(path)
	if err != nil {
		return nil, err
	}
	if uploaded {
		for _, c := range cfg.Companions {
			if c.KeyFile != "" && c.PrivateKey == "" {
				return nil, fmt.Errorf("companion %q: keyFile can't be used in an uploaded file, so put the key itself in privateKey", c.Name)
			}
		}
	}
	// Even an unnamed key file is looked for, under the companion's name, which could point anywhere.
	if !uploaded {
		if err := cfg.MigrateKeyFiles(filepath.Dir(resolved)); err != nil {
			return nil, err
		}
	}
	// An import adds web addresses but never removes one, which could lock out whoever is importing.
	hosts, err := db.Settings.AllowedHosts(ctx)
	if err != nil {
		return nil, err
	}
	for _, h := range hosts {
		if !slices.Contains(cfg.AllowedHosts, h) {
			cfg.AllowedHosts = append(cfg.AllowedHosts, h)
		}
	}
	if err := cfg.EnsureNodeKeys(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("config %s: %w", resolved, err)
	}
	if m := cfg.Mqtt; m != nil {
		if err := config.ValidateFeed(m.IataCode, m.StatusInterval); err != nil {
			return nil, fmt.Errorf("config %s: mqtt: %w", resolved, err)
		}
	}
	nameImportedMqttNode(cfg)
	// Importing a file is a deliberate configuration step, so skip the wizard.
	complete := true
	cfg.SetupComplete = &complete
	if err := saveConfig(ctx, db, cfg); err != nil {
		return nil, err
	}
	slog.Info("imported config file into database; the file is no longer read at runtime", "path", resolved)
	// Re-read from the tables for the surrogate companion ids the runtime keys history on; the parsed file has none.
	return readConfigFromTables(ctx, db)
}
