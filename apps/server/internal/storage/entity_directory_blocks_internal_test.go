package storage

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// Without blocks every directory read sends the statements it sent before there were any, as many of them, in that
// order and with the same arguments.
func TestDirectoriesWithoutBlocksSendTheSameStatements(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newBlockFixture(t, rand.New(rand.NewSource(5)))
	traced, trace := tracedDatabase(t, fixture.database)
	traced.claimClock = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	after := &EntityDirectoryCursor{SortValue: "entity-03", NameKey: "entity-03", ID: "entity-03"}
	counted := &EntityDirectoryCursor{SortValue: "2", NameKey: "entity-03", ID: "entity-03"}
	page := func(kind CatalogEntityKind, filters EntityDirectoryFilters) func() error {
		return func() error {
			_, err := traced.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, kind, filters)
			return err
		}
	}
	order := func(kind CatalogEntityKind, filters EntityDirectoryFilters) func() error {
		return func() error {
			_, err := traced.ListCatalogEntityDirectoryOrder(ctx, defaultLibraryID, kind, filters)
			return err
		}
	}
	letters := func(kind CatalogEntityKind, filters EntityDirectoryFilters) func() error {
		return func() error {
			_, err := traced.ListCatalogEntityDirectoryLetters(ctx, defaultLibraryID, kind, filters)
			return err
		}
	}
	for name, read := range map[string]func() error{
		"performers, page":         page(CatalogEntityPerformer, EntityDirectoryFilters{Limit: 2}),
		"performers, later":        page(CatalogEntityPerformer, EntityDirectoryFilters{Limit: 2, After: after}),
		"performers, most scenes":  page(CatalogEntityPerformer, EntityDirectoryFilters{Limit: 2, Sort: "sceneCount", Direction: "desc", After: counted}),
		"performers, birth date":   page(CatalogEntityPerformer, EntityDirectoryFilters{Limit: 2, Sort: "birth_date"}),
		"performers, search":       page(CatalogEntityPerformer, EntityDirectoryFilters{Limit: 2, Query: "entity"}),
		"performers, choice":       page(CatalogEntityPerformer, EntityDirectoryFilters{Limit: 2, Category: contentcategory.Straight, Video: "flat"}),
		"performers, gender":       page(CatalogEntityPerformer, EntityDirectoryFilters{Limit: 2, Gender: []string{"female"}}),
		"performers, order":        order(CatalogEntityPerformer, EntityDirectoryFilters{}),
		"performers, choice order": order(CatalogEntityPerformer, EntityDirectoryFilters{Category: contentcategory.Straight}),
		"performers, letters":      letters(CatalogEntityPerformer, EntityDirectoryFilters{Query: "entity"}),
		"studios, page":            page(CatalogEntityStudio, EntityDirectoryFilters{Limit: 2, Parent: "top"}),
		"studios, VR order":        order(CatalogEntityStudio, EntityDirectoryFilters{Video: "vr", Sort: "sceneCount"}),
		"tags, page":               page(CatalogEntityTag, EntityDirectoryFilters{Limit: 2, Sort: "created_at", Direction: "desc"}),
		"tags, order":              order(CatalogEntityTag, EntityDirectoryFilters{}),
	} {
		trace.statements = nil
		if err := read(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		text := ""
		for _, statement := range trace.statements {
			text += fmt.Sprintf("%s\n%v\n--\n", statement.SQL, statement.Args)
		}
		got := fmt.Sprintf("%d %x", len(trace.statements), sha256.Sum256([]byte(text)))[:18]
		if want := directoryStatementsWithoutBlocks[name]; got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

// directoryStatementsWithoutBlocks is how many statements each read sent, and the start of the SHA-256 of them and
// their arguments, before blocks reached the directories.
var directoryStatementsWithoutBlocks = map[string]string{
	"performers, birth date":   "14 a7cd5187689ac2b",
	"performers, choice":       "6 948346224a570ad8",
	"performers, choice order": "6 03626352edc2028d",
	"performers, gender":       "5 1a2fd2a525cc6fe0",
	"performers, later":        "14 aecab59960b9d1a",
	"performers, letters":      "5 728e47c83cca46dd",
	"performers, most scenes":  "14 0954742eaad3a2c",
	"performers, order":        "5 631d31049f40fa64",
	"performers, page":         "14 868c7b72089dd31",
	"performers, search":       "14 1518b98406b0f4f",
	"studios, VR order":        "5 e50408132d222dda",
	"studios, page":            "15 787ba548abe6017",
	"tags, order":              "5 080ab426ce8c9ee7",
	"tags, page":               "13 a6ddf56822888d8",
}
