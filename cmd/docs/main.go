// Command docs builds Delta Agent's static documentation site from
// docs/site.json into docs/site-dist (or -out). With -hosted it builds the site
// for its own domain, which scripts/site.sh deploys.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"deltaagent.app/delta-agent/internal/docssite"
)

func main() {
	root := flag.String("root", ".", "repository root")
	manifest := flag.String("manifest", "", "site manifest (default <root>/docs/site.json)")
	out := flag.String("out", "", "output directory (default <root>/docs/site-dist)")
	version := flag.String("version", "dev", "version shown in the site chrome and archive")
	hosted := flag.Bool("hosted", false, "build for the site's own domain; SITE_OPERATOR_NAME, SITE_OPERATOR_ADDRESS and SITE_CONTACT_EMAIL fill in its privacy page")
	flag.Parse()

	rootPath, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "docs:", err)
		os.Exit(1)
	}
	opts := docssite.Options{
		Root:         rootPath,
		ManifestPath: *manifest,
		OutDir:       *out,
		Version:      *version,
	}
	if *hosted {
		opts.Hosted = &docssite.Hosted{
			OperatorName:    os.Getenv("SITE_OPERATOR_NAME"),
			OperatorAddress: os.Getenv("SITE_OPERATOR_ADDRESS"),
			ContactEmail:    os.Getenv("SITE_CONTACT_EMAIL"),
		}
	}
	if err := docssite.Build(opts); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
