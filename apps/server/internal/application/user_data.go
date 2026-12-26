package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"

	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// errUserDataHandoffPermanent is a configuration or plugin refusal that will
// not succeed by trying again. The operator has to change it.
var errUserDataHandoffPermanent = errors.New("user-data handoff cannot succeed until an operator changes the configuration")

// userDataProvider is the userdata operation catalog, or a test double with the
// same operations. Import goes straight to the catalog; the HTTP gate is
// separate so a pending handoff cannot block its own acknowledgment.
type userDataProvider interface {
	Available(context.Context) error
	Capabilities(context.Context) userdata.Capabilities
	Invoke(context.Context, string, string, userdata.Request) (userdata.Result, error)
}

// configureUserDataPrivacy unlocks personal storage. Without its key sync stays off, and the log says why.
func configureUserDataPrivacy(ctx context.Context, registry *extensions.Registry, configuration config.Config) {
	if err := registry.ConfigureUserDataPrivacy(ctx, configuration.UserDataKey, configuration.PreviousUserDataKey); err != nil {
		slog.Warn("User Data sync disabled", "reason", extensions.UserDataFailureReason(err))
		return
	}
	if len(configuration.UserDataKey) != 0 || configuration.UserDataKeyRefused {
		return
	}
	installed, err := registry.List(ctx)
	if err != nil || !slices.ContainsFunc(installed, func(item extensions.Installation) bool {
		return item.Manifest.ID == extensions.UserDataPluginID
	}) {
		return
	}
	slog.Warn("User Data sync is off: VELVET_USER_DATA_KEY is not set. Data already stored is unchanged. " +
		"Back up before you set the key: the next start encrypts that data, and older versions cannot read it. " +
		"Create the key with openssl rand -base64 32, keep a copy, and recreate the container " +
		"(docker compose up -d; a restart does not read .env again). See apps/server/docs/user-data-privacy.md.")
}

func exportUserData(ctx context.Context, provider userDataProvider, configuration config.Config, handoff storage.UserDataHandoff) error {
	if provider == nil {
		return userdata.ErrUnavailable
	}
	// Old rows recorded only sub. Multiple issuers cannot be disambiguated safely.
	for _, client := range configuration.OIDCAdditionalClients {
		if client.Issuer != configuration.OIDCIssuer {
			return fmt.Errorf("%w: legacy user-data subjects require a single OIDC issuer for handoff", errUserDataHandoffPermanent)
		}
	}
	requests := map[string]userdata.Request{}
	for _, row := range handoff.Resume {
		request := requests[row.Subject]
		request.Resume = append(request.Resume, userdata.Resume{LibraryID: row.LibraryID, SceneID: row.SceneID,
			PositionMS: row.PositionMS, DurationMS: row.DurationMS, UpdatedAt: row.UpdatedAt})
		requests[row.Subject] = request
	}
	for _, row := range handoff.Favorites {
		request := requests[row.Subject]
		request.Favorites = append(request.Favorites, userdata.Favorite{LibraryID: row.LibraryID, SceneID: row.SceneID, CreatedAt: row.CreatedAt})
		requests[row.Subject] = request
	}
	subjects := make([]string, 0, len(requests))
	for subject := range requests {
		subjects = append(subjects, subject)
	}
	sort.Strings(subjects)
	for _, subject := range subjects {
		request := requests[subject]
		actor := extensions.ActorSubject(configuration.OIDCIssuer != "", configuration.OIDCIssuer, subject)
		if err := importUserData(ctx, provider, actor, request); err != nil {
			if errors.Is(err, userdata.ErrRejected) || errors.Is(err, errUserDataHandoffPermanent) {
				return fmt.Errorf("%w: %s", errUserDataHandoffPermanent, err.Error())
			}
			return err
		}
	}
	return nil
}

// maximumImportAttempts bounds how often one account's import is prepared
// again after the plugin refused it for a clear made since its generations
// were read.
const maximumImportAttempts = 3

// clearEvidenceSource reads what the plugin's stored clear generations show
// about an account (extensions.Registry.UserDataClearEvidence), and holds
// restores of the plugin's data off while one account is handed off
// (extensions.Registry.HoldUserDataRestores).
type clearEvidenceSource interface {
	UserDataClearEvidence(context.Context, string) (extensions.ClearEvidence, error)
	HoldUserDataRestores(context.Context, func() error) error
}

// importUserData hands one account's legacy rows to the plugin under its clear
// generations. The legacy rows are older than any clear or
// restore advance the plugin has recorded: Core stopped writing them before
// the plugin kept generations. So a category's rows are imported only with
// positive evidence that nothing cleared or advanced it since: its generation
// is 0, and the account's tombstone shows no lost or lowered counters. Without
// that evidence (a non-zero generation, all-equal or not; a high-water mark
// above the counters; counters lost; a file that cannot be read) the clear
// wins: the rows are dropped, never sent, counted in the log, and the handoff
// goes on, so it always completes and Core then drops its tables. The
// evidence is read again after a refusal (a clear landed between the read and
// the import) and on any later attempt, so no retry brings a cleared category
// back. The rest is sent in batches of at most 1000 rows per category, each
// with the map just read; batches already acknowledged are not sent again. A
// refusal outlasting the attempts is returned, and the handoff is tried again
// later. The map is read before any restore advance: the advance is held while
// the handoff has rows.
//
// The evidence, the map and every import of one account are one snapshot: the
// whole account runs while restores of the plugin's data are held off
// (HoldUserDataRestores), so no restore can publish older counters, or a
// tombstone without counters, between them. If the map still cannot be read
// because the account's counters are lost, that is no evidence either: the
// rows are dropped and the handoff goes on, never failing for good over it.
func importUserData(ctx context.Context, provider userDataProvider, actor string, rows userdata.Request) error {
	source, _ := provider.(clearEvidenceSource)
	if source == nil {
		return importAccount(ctx, provider, nil, actor, rows)
	}
	return source.HoldUserDataRestores(ctx, func() error {
		return importAccount(ctx, provider, source, actor, rows)
	})
}

func importAccount(ctx context.Context, provider userDataProvider, source clearEvidenceSource, actor string, rows userdata.Request) error {
	drop := func(category, reason string) {
		count := 0
		switch category {
		case userdata.CategoryResume:
			count, rows.Resume = len(rows.Resume), nil
		case userdata.CategorySceneFavorites:
			count, rows.Favorites = len(rows.Favorites), nil
		}
		if count > 0 {
			slog.Info("legacy user data not handed off: the category was cleared, or cannot be shown never cleared",
				"category", category, "rows", count, "reason", reason)
		}
	}
	checkEvidence := func() error {
		if source == nil {
			return nil
		}
		evidence, err := source.UserDataClearEvidence(ctx, actor)
		if err != nil && ctx.Err() != nil {
			return err
		}
		for _, category := range userdata.ImportCategories {
			switch {
			case err != nil:
				drop(category, "unreadable clear generations")
			case !evidence.NeverCleared(category):
				drop(category, "cleared, advanced or recovered")
			}
		}
		return nil
	}
	var err error
	for range maximumImportAttempts {
		if err := checkEvidence(); err != nil {
			return err
		}
		if len(rows.Resume)+len(rows.Favorites) == 0 {
			return nil
		}
		var status userdata.Result
		status, err = provider.Invoke(ctx, actor, "user", userdata.Request{Operation: userdata.OpGetClearGenerations})
		if errors.Is(err, userdata.ErrRejected) && source != nil {
			// The plugin cannot read the account's counters (lost, or a
			// tombstone without them): read the evidence again; if it shows
			// no positive evidence the rows are dropped and the account is
			// done. Otherwise the read failed for another reason, which a
			// later attempt may not repeat; it is not a lasting refusal.
			if evidenceErr := checkEvidence(); evidenceErr != nil {
				return evidenceErr
			}
			if len(rows.Resume)+len(rows.Favorites) == 0 {
				return nil
			}
			return fmt.Errorf("%w: the account's clear generations could not be read", userdata.ErrUnavailable)
		}
		if err != nil {
			return err
		}
		generations := status.ClearGenerations
		if !generations.Valid() {
			return userdata.ErrUnavailable
		}
		for _, category := range userdata.ImportCategories {
			if generations[category] != 0 {
				drop(category, "cleared")
			}
		}
		for len(rows.Resume)+len(rows.Favorites) > 0 {
			resumeCount, favoriteCount := min(1000, len(rows.Resume)), min(1000, len(rows.Favorites))
			_, err = provider.Invoke(ctx, actor, "user", userdata.Request{Operation: userdata.OpImport,
				Resume: rows.Resume[:resumeCount], Favorites: rows.Favorites[:favoriteCount], ClearGenerations: generations})
			if err != nil {
				break
			}
			rows.Resume, rows.Favorites = rows.Resume[resumeCount:], rows.Favorites[favoriteCount:]
		}
		var cleared *userdata.ErrCleared
		if !errors.As(err, &cleared) {
			return err
		}
	}
	return err
}

// handoffImporter is the handoff's catalog together with the registry it reads
// the clear-generation evidence from.
type handoffImporter struct {
	*userdata.Catalog
	Registry *extensions.Registry
}

func (importer handoffImporter) UserDataClearEvidence(ctx context.Context, actor string) (extensions.ClearEvidence, error) {
	return importer.Registry.UserDataClearEvidence(ctx, actor)
}

func (importer handoffImporter) HoldUserDataRestores(ctx context.Context, fn func() error) error {
	return importer.Registry.HoldUserDataRestores(ctx, fn)
}
