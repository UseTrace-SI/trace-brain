// Package version reports which trace-brain build is running.
//
// Release builds set the variables with the linker, for example:
//
//	go build -ldflags "-X github.com/UseTrace-SI/trace-brain/internal/version.Version=0.0.1 \
//	  -X github.com/UseTrace-SI/trace-brain/internal/version.Commit=$(git rev-parse HEAD) \
//	  -X github.com/UseTrace-SI/trace-brain/internal/version.Date=2026-12-06T00:00:00Z" ./cmd/trace-brain
//
// A `go install module@version` build reports the module version. A build
// from a Git checkout reports "dev" (or its clean release tag) with the commit
// Go recorded. Otherwise the version is "dev".
package version

import (
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
)

// Set with -ldflags -X at release time.
var (
	Version = "dev"
	Commit  = ""
	Date    = ""
)

// CompanionProtocol is the JSON protocol trace-brain speaks to the Trace CLI
// (the "protocol" field of context, refresh and capabilities replies).
const CompanionProtocol = 1

// Info describes the running build.
type Info struct {
	Name              string `json:"name"`
	Version           string `json:"version"`
	Commit            string `json:"commit,omitempty"`
	Date              string `json:"date,omitempty"`
	Modified          bool   `json:"modified,omitempty"`
	Go                string `json:"go"`
	CompanionProtocol int    `json:"companion_protocol"`
}

// Get returns the build's version information. override, when not "dev" or
// empty, takes precedence over Version (the coordinated Trace bundle sets
// the older internal/cli.Version symbol).
func Get(override string) Info {
	info := Info{Name: "trace-brain", Version: Version, Commit: Commit, Date: Date, Go: runtime.Version(), CompanionProtocol: CompanionProtocol}
	if override != "" && override != "dev" {
		info.Version = override
	}
	build, ok := debug.ReadBuildInfo()
	if !ok {
		return info
	}
	vcs := false
	for _, setting := range build.Settings {
		switch setting.Key {
		case "vcs.revision":
			vcs = true
			if info.Commit == "" {
				info.Commit = setting.Value
			}
		case "vcs.time":
			if info.Date == "" {
				info.Date = setting.Value
			}
		case "vcs.modified":
			info.Modified = setting.Value == "true"
		}
	}
	if info.Version == "dev" {
		info.Version = moduleVersion(build.Main.Version, vcs)
	}
	return info
}

// pseudoVersion matches the timestamp and commit of a Go pseudo-version
// (v0.0.0-20261206071910-2168ab7ced0c).
var pseudoVersion = regexp.MustCompile(`-(?:0\.)?[0-9]{14}-[0-9a-f]{12}`)

// moduleVersion is the version Go recorded for the main module, or "dev".
// `go install module@version` records the requested version and no VCS
// details. A build in a Git checkout records a pseudo-version derived from
// the commit (with +dirty for local changes); that is not a release, so it
// stays "dev" and the commit is reported separately. A checkout of a clean
// release tag reports the tag.
func moduleVersion(main string, vcs bool) string {
	if main == "" || main == "(devel)" {
		return "dev"
	}
	if vcs && (strings.Contains(main, "+dirty") || pseudoVersion.MatchString(main)) {
		return "dev"
	}
	return main
}
