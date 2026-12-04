package extensions

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

type firstPartyPortfolio struct {
	SchemaVersion string `json:"schemaVersion"`
	ID            string `json:"id"`
	Defaults      struct {
		CatalogAdditionInstalls bool     `json:"catalogAdditionInstalls"`
		InstalledPluginIDs      []string `json:"installedPluginIds"`
		EnabledPluginIDs        []string `json:"enabledPluginIds"`
	} `json:"defaults"`
	Publisher struct {
		ID         string `json:"id"`
		Repository string `json:"repository"`
	} `json:"publisher"`
	SupportPolicy struct {
		StableCoreReleaseCount int `json:"stableCoreReleaseCount"`
		StableSupportMonths    int `json:"stableSupportMonths"`
		DeprecationNoticeDays  int `json:"deprecationNoticeDays"`
		DeprecationCoreMinors  int `json:"deprecationCoreMinors"`
	} `json:"supportPolicy"`
	PublicationGates  []string             `json:"publicationGates"`
	Plugins           []firstPartyPlugin   `json:"plugins"`
	WorkflowDecisions []firstPartyWorkflow `json:"workflowDecisions"`
}

type firstPartyPlugin struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Problem           string   `json:"problem"`
	Classification    string   `json:"classification"`
	Distribution      string   `json:"distribution"`
	Status            string   `json:"status"`
	CatalogVisibility string   `json:"catalogVisibility"`
	Installable       bool     `json:"installable"`
	DefaultInstalled  bool     `json:"defaultInstalled"`
	DefaultEnabled    bool     `json:"defaultEnabled"`
	Repository        string   `json:"repository"`
	PackagePath       string   `json:"packagePath"`
	License           string   `json:"license"`
	BlockedBy         []string `json:"blockedBy"`
	Compatibility     struct {
		CoreAPIRange              string `json:"coreApiRange"`
		ExtensionContractRange    string `json:"extensionContractRange"`
		ClientPluginContractRange string `json:"clientPluginContractRange"`
	} `json:"compatibility"`
	Permissions struct {
		V1              []string `json:"v1"`
		RequiredBrokers []string `json:"requiredBrokers"`
	} `json:"permissions"`
	Network struct {
		Mode           string   `json:"mode"`
		AllowedHosts   []string `json:"allowedHosts"`
		ExternalUpload bool     `json:"externalUpload"`
	} `json:"network"`
	OwnedData     []string `json:"ownedData"`
	DataLifecycle struct {
		Retention string `json:"retention"`
		Export    string `json:"export"`
		Erasure   string `json:"erasure"`
		Disable   string `json:"disable"`
		Uninstall string `json:"uninstall"`
	} `json:"dataLifecycle"`
	ResourceProfile struct {
		CPU            string `json:"cpu"`
		Memory         string `json:"memory"`
		Storage        string `json:"storage"`
		BackgroundWork string `json:"backgroundWork"`
	} `json:"resourceProfile"`
	Review struct {
		PrivacyRisk       string `json:"privacyRisk"`
		SensitiveData     bool   `json:"sensitiveData"`
		AdminConsent      bool   `json:"adminConsent"`
		ManualAuthority   string `json:"manualAuthority"`
		MaintenanceStatus string `json:"maintenanceStatus"`
	} `json:"review"`
	DatabaseSupport        map[string]string `json:"databaseSupport,omitempty"`
	ReplacesStashWorkflows []string          `json:"replacesStashWorkflows"`
}

type firstPartyWorkflow struct {
	Workflow string `json:"workflow"`
	Decision string `json:"decision"`
	OwnerID  string `json:"ownerId,omitempty"`
}

func TestFirstPartyPluginPortfolioIsExplicitAndDefaultEmpty(t *testing.T) {
	t.Parallel()
	portfolio := loadFirstPartyPortfolio(t)
	if portfolio.SchemaVersion != "1" || portfolio.ID != "org.velvet-project.first-party" {
		t.Fatalf("unexpected portfolio identity: %#v", portfolio)
	}
	if portfolio.Defaults.CatalogAdditionInstalls || len(portfolio.Defaults.InstalledPluginIDs) != 0 ||
		len(portfolio.Defaults.EnabledPluginIDs) != 0 {
		t.Fatal("adding the first-party catalog must not install or enable plugins")
	}
	if portfolio.Publisher.ID != "org.velvet-project" ||
		portfolio.Publisher.Repository != "https://github.com/Velvet-Project/velvet-plugins" {
		t.Fatalf("unexpected first-party publisher: %#v", portfolio.Publisher)
	}
	if portfolio.SupportPolicy.StableCoreReleaseCount != 2 || portfolio.SupportPolicy.StableSupportMonths != 12 ||
		portfolio.SupportPolicy.DeprecationNoticeDays != 180 || portfolio.SupportPolicy.DeprecationCoreMinors != 2 {
		t.Fatalf("support policy changed without an explicit decision: %#v", portfolio.SupportPolicy)
	}
	if len(portfolio.PublicationGates) < 8 {
		t.Fatalf("publication review is incomplete: %v", portfolio.PublicationGates)
	}
}

func TestFirstPartyPluginPortfolioPinsProductsAndBoundaries(t *testing.T) {
	t.Parallel()
	portfolio := loadFirstPartyPortfolio(t)
	wantIDs := []string{
		"app.velvetproject.interactive.local-drivers",
		"app.velvetproject.metadata.babepedia",
		"app.velvetproject.metadata.boobpedia",
		"app.velvetproject.metadata.stashdb",
		"app.velvetproject.metadata.theporndb",
		"app.velvetproject.metadata.timestamp-trade",
		"app.velvetproject.metadata.tmdb",
		"app.velvetproject.migration.stash-compat",
		"app.velvetproject.people-identification",
		"app.velvetproject.protocol.dlna",
		"app.velvetproject.user-data",
		"app.velvetproject.webxr-hub",
	}
	gotIDs := make([]string, 0, len(portfolio.Plugins))
	seenPaths := map[string]struct{}{}
	allowedClassifications := map[string]bool{
		"recommended": true, "optional": true, "experimental": true, "migration-only": true,
	}
	allowedV1 := map[string]bool{
		"catalog:read": true, "catalog:write": true, "events:read": true, "tasks:run": true,
		"resources:write": true, "user-data:store": true, "http-fetch:allowlist": true,
		"secret:provider-credential": true,
	}
	for _, plugin := range portfolio.Plugins {
		gotIDs = append(gotIDs, plugin.ID)
		if !allowedClassifications[plugin.Classification] {
			t.Errorf("%s has invalid classification %q", plugin.ID, plugin.Classification)
		}
		if plugin.Installable || plugin.DefaultInstalled || plugin.DefaultEnabled {
			t.Errorf("unreleased portfolio entry %s must fail closed", plugin.ID)
		}
		if plugin.Repository != portfolio.Publisher.Repository || plugin.License != "AGPL-3.0-only" ||
			plugin.PackagePath == "" || plugin.Name == "" || plugin.Problem == "" {
			t.Errorf("%s has incomplete release identity", plugin.ID)
		}
		if plugin.Compatibility.CoreAPIRange == "" || plugin.Compatibility.ExtensionContractRange == "" ||
			plugin.Compatibility.ClientPluginContractRange == "" {
			t.Errorf("%s has incomplete install-time compatibility", plugin.ID)
		}
		if _, duplicate := seenPaths[plugin.PackagePath]; duplicate {
			t.Errorf("duplicate package path %q", plugin.PackagePath)
		}
		seenPaths[plugin.PackagePath] = struct{}{}
		for _, permission := range plugin.Permissions.V1 {
			if !allowedV1[permission] {
				t.Errorf("%s invents unsupported v1 permission %q", plugin.ID, permission)
			}
		}
		if len(plugin.Permissions.RequiredBrokers) != 0 && len(plugin.BlockedBy) == 0 {
			t.Errorf("%s requires unimplemented brokers without a publication blocker", plugin.ID)
		}
		if plugin.Network.ExternalUpload || strings.Contains(strings.Join(plugin.Network.AllowedHosts, ","), "*") {
			t.Errorf("%s has unsafe outbound defaults", plugin.ID)
		}
		if plugin.DataLifecycle.Retention == "" || plugin.DataLifecycle.Export == "" ||
			plugin.DataLifecycle.Erasure == "" || plugin.DataLifecycle.Disable == "" ||
			plugin.DataLifecycle.Uninstall == "" || len(plugin.OwnedData) == 0 {
			t.Errorf("%s has an incomplete owned-data lifecycle", plugin.ID)
		}
		if plugin.ResourceProfile.CPU == "" || plugin.ResourceProfile.Memory == "" ||
			plugin.ResourceProfile.Storage == "" || plugin.ResourceProfile.BackgroundWork == "" ||
			plugin.Review.AdminConsent == false || plugin.Review.ManualAuthority == "" {
			t.Errorf("%s lacks reviewable resource/privacy facts", plugin.ID)
		}
	}
	sort.Strings(gotIDs)
	if strings.Join(gotIDs, "\n") != strings.Join(wantIDs, "\n") {
		t.Fatalf("first-party plugin set changed:\n got %v\nwant %v", gotIDs, wantIDs)
	}
}

func TestPeopleIdentificationAndWorkflowOwnershipRemainExplicit(t *testing.T) {
	t.Parallel()
	portfolio := loadFirstPartyPortfolio(t)
	plugins := map[string]firstPartyPlugin{}
	for _, plugin := range portfolio.Plugins {
		plugins[plugin.ID] = plugin
	}
	people := plugins["app.velvetproject.people-identification"]
	if people.Classification != "experimental" || people.Network.Mode != "none" ||
		people.Review.PrivacyRisk != "biometric-high" || !people.Review.SensitiveData ||
		people.DatabaseSupport["postgresql"] != "recommended-pgvector" ||
		people.DatabaseSupport["sqlite"] != "supported-sqlite-vec" {
		t.Fatalf("People Identification boundary changed: %#v", people)
	}
	userData := plugins["app.velvetproject.user-data"]
	if userData.Classification != "recommended" || userData.Network.Mode != "none" ||
		strings.Join(userData.Permissions.V1, ",") != "tasks:run,user-data:store" {
		t.Fatalf("User Data boundary changed: %#v", userData)
	}

	decisions := map[string]firstPartyWorkflow{}
	for _, decision := range portfolio.WorkflowDecisions {
		if _, duplicate := decisions[decision.Workflow]; duplicate {
			t.Fatalf("duplicate Stash-era workflow decision for %q", decision.Workflow)
		}
		decisions[decision.Workflow] = decision
	}
	for _, workflow := range []string{
		"Babepedia Gallery", "Performer Gallery Scraper", "StashDB Performer Gallery",
		"Stash Matched Performer Scrape", "The Porn DB Markers", "timestamp.trade",
		"Stash User Data", "Extended Stats", "Tag Graph", "Duplicate Tag Finder",
	} {
		if decisions[workflow].Decision == "" {
			t.Errorf("missing explicit decision for Stash workflow %q", workflow)
		}
	}
}

func TestFirstPartyPortfolioDocumentationAndSchemaStayPublished(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"../../docs/plugins/first-party-portfolio.md",
		"../../docs/plugins/first-party-portfolio.schema.json",
	} {
		payload, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if len(payload) < 1000 {
			t.Fatalf("%s is unexpectedly incomplete", path)
		}
	}
	documentation, err := os.ReadFile("../../docs/plugins/first-party-portfolio.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"Adding a catalog never installs a plugin",
		"Core ships with zero plugins installed or enabled",
		"private and operator extensions",
		"No planned entry is installable",
	} {
		if !strings.Contains(string(documentation), required) {
			t.Errorf("portfolio policy is missing %q", required)
		}
	}
	var schema map[string]any
	schemaPayload, _ := os.ReadFile("../../docs/plugins/first-party-portfolio.schema.json")
	if err := json.Unmarshal(schemaPayload, &schema); err != nil {
		t.Fatalf("decode portfolio schema: %v", err)
	}
	if schema["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
		t.Fatalf("unexpected portfolio schema: %#v", schema["$schema"])
	}

	var instance any
	portfolioPayload, err := os.ReadFile("../../docs/plugins/first-party-portfolio.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(portfolioPayload, &instance); err != nil {
		t.Fatalf("decode portfolio instance: %v", err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("portfolio.schema.json", schema); err != nil {
		t.Fatalf("add portfolio schema: %v", err)
	}
	compiled, err := compiler.Compile("portfolio.schema.json")
	if err != nil {
		t.Fatalf("compile portfolio schema: %v", err)
	}
	if err := compiled.Validate(instance); err != nil {
		t.Fatalf("validate portfolio against published schema: %v", err)
	}
}

func loadFirstPartyPortfolio(t *testing.T) firstPartyPortfolio {
	t.Helper()
	payload, err := os.ReadFile("../../docs/plugins/first-party-portfolio.json")
	if err != nil {
		t.Fatalf("read first-party portfolio: %v", err)
	}
	var portfolio firstPartyPortfolio
	if err := json.Unmarshal(payload, &portfolio); err != nil {
		t.Fatalf("decode first-party portfolio: %v", err)
	}
	return portfolio
}
