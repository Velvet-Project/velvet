package pluginsources

import (
	"context"
	"errors"
)

const OfficialID = "official"
const DefaultOfficialURL = "https://github.com/Velvet-Project/velvet-plugin-releases/releases/latest/download/index.json"

var ErrNotFound = errors.New("plugin source not found")
var ErrOfficial = errors.New("official plugin source cannot be disabled or deleted")
var ErrConflict = errors.New("plugin source already exists")

// BundledID names the read-only source synthesized from the plugins shipped
// with the server. It is never persisted.
const BundledID = "bundled"
const BundledName = "Bundled with Velvet"

var ErrBundled = errors.New("the bundled plugin source cannot be disabled or deleted")

type Source struct {
	Private  bool   `json:"private,omitempty"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Enabled  bool   `json:"enabled"`
	Official bool   `json:"official"`
	Bundled  bool   `json:"bundled"`
}
type Store interface {
	EnsureOfficialPluginSource(context.Context, string) error
	ListPluginSources(context.Context) ([]Source, error)
	AddPluginSource(context.Context, string, string) (Source, error)
	SetPluginSourceEnabled(context.Context, string, bool) (Source, error)
	RemovePluginSource(context.Context, string) error
}

// Config is the plugin source policy, read once from server configuration.
// BundledDir holds the plugins shipped with the server; an empty directory
// or one without an index offers no bundled source.
//
// AutoUpgradeBundled lets the server upgrade installed plugins to newer
// versions in its bundle at start (Catalog.UpgradeBundled).
//
// AutoUpdateOfficial lets the server apply newer signed versions of official
// plugins from the official source (Catalog.UpdateOfficial).
type Config struct {
	PrivateTokenFile   string
	OfficialURL        string
	AllowLoopbackHTTP  bool
	BundledDir         string
	AutoUpgradeBundled bool
	AutoUpdateOfficial bool
}
