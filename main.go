// Command pacemake maps ported code to its origin in another repository via
// source-map-like comments, tracks coverage of the origin, and detects when
// the origin drifts.
package main

import (
	"os"

	"github.com/ryangarber/pacemake/internal/cli"

	// Language modules (self-register).
	_ "github.com/ryangarber/pacemake/internal/lang/dart"
	_ "github.com/ryangarber/pacemake/internal/lang/generic"
	_ "github.com/ryangarber/pacemake/internal/lang/javascript"

	// Report formats (self-register).
	_ "github.com/ryangarber/pacemake/internal/report/html"
	_ "github.com/ryangarber/pacemake/internal/report/jsonfmt"
	_ "github.com/ryangarber/pacemake/internal/report/markdown"
	_ "github.com/ryangarber/pacemake/internal/report/text"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
