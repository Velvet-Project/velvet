// Command velvet-sigstore-root writes the Sigstore public-good trusted root,
// fetched and verified through Sigstore's TUF repository, for embedding.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
)

func main() {
	out := flag.String("out", "internal/pluginsign/trusted_root.json", "output path")
	flag.Parse()
	if err := run(*out); err != nil {
		fmt.Fprintln(os.Stderr, "velvet-sigstore-root:", err)
		os.Exit(1)
	}
}

func run(out string) error {
	client, err := tuf.New(tuf.DefaultOptions().WithDisableLocalCache())
	if err != nil {
		return fmt.Errorf("TUF client: %w", err)
	}
	body, err := client.GetTarget("trusted_root.json")
	if err != nil {
		return fmt.Errorf("fetch trusted root: %w", err)
	}
	if _, err := root.NewTrustedRootFromJSON(body); err != nil {
		return fmt.Errorf("parse trusted root: %w", err)
	}
	return os.WriteFile(out, body, 0o644)
}
