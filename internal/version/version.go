package version

// Version is the single source of truth for the panel and default agent release version.
// When releasing a new version, update this value (and push the matching v* git tag).
// Optional build-time override (used by release CI builds or explicit docker --build-arg VERSION=...):
// -ldflags "-X github.com/Nanako1900/NanakoMonitor/internal/version.Version=vX.Y.Z"
var Version = "v0.1.0"
